package channels

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"aktenfuchs/docs"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	flowCookie  = "af_mailbox"
	flowPath    = "/api/v1/mailboxes"
	flowContext = "mailbox-flow"
	flowTTL     = 10 * time.Minute

	// Shorter than an access token lives, so that one for a login is never renewed.
	loginTTL      = 40 * time.Minute
	looksPerMin   = 40
	maxFolderName = 100
)

// Reasons why signing in at a provider did not work. The page shows them.
const (
	signinCancelled = "cancelled" // by the person
	signinLate      = "late"      // took too long, or came from elsewhere
	signinScope     = "scope"     // the right to read mails was left out
	signinMailbox   = "mailbox"   // the mail server refuses: another account, or IMAP is off
	signinOperator  = "operator"  // the registration of this instance is wrong
	signinPolicy    = "policy"    // the company of the person does not allow it
	signinFailed    = "failed"
)

// login is a mailbox somebody has signed in to. It lives in mailbox_logins
// until a channel is made of it.
type login struct {
	feed.Channel
	expires time.Time
}

// flow is kept in a sealed cookie while the browser is at the provider.
type flow struct {
	State    string    `json:"s"`
	Verifier string    `json:"v"`
	Auth     string    `json:"a"`
	Address  string    `json:"m"`
	Channel  model.ID  `json:"c,omitempty"` // to sign in again
	User     model.ID  `json:"u"`
	Session  string    `json:"h"` // hash
	Expires  time.Time `json:"e"`

	// Of a sign-in at a mail server.
	Server *serverFlow `json:"o,omitempty"`
}

type loginAnswer struct {
	ID       model.ID          `json:"id,omitempty"` // empty: it did not work
	Kind     model.ChannelKind `json:"kind,omitempty"`
	Provider string            `json:"provider,omitempty"`
	Username string            `json:"username,omitempty"`
	Auth     string            `json:"auth,omitempty"`
	Problem  *feed.Code        `json:"problem,omitempty"`
	Detail   string            `json:"detail,omitempty"`
}

func loginContext(id model.ID) string { return "mailbox-login:" + string(id) }

func loginTokenContext(id model.ID) string { return "mailbox-login-token:" + string(id) }

// ways says where people can sign in.
func (m *module) ways(w http.ResponseWriter, _ *http.Request) error {
	cfg := m.app.Config
	out := map[string]any{"signIn": map[string]bool{signin.Google: signin.Available(cfg, signin.Google), signin.Microsoft: signin.Available(cfg, signin.Microsoft)}}
	if cfg.MailServer != "" {
		out["server"] = map[string]string{"host": cfg.MailServer, "name": cfg.MailServerName}
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// guide shows a text for the person who runs this instance.
func (m *module) guide(text string) httpx.HandlerFunc {
	text = strings.ReplaceAll(text, docs.ExampleURL, strings.TrimSuffix(m.app.Config.BaseURL, "/"))
	return func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, err := io.WriteString(w, text)
		return err
	}
}

func (m *module) find(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Address string `json:"address"`
	}](r)
	if err != nil {
		return err
	}
	if err := limit(r, m.looks); err != nil {
		return err
	}
	found, ok := mail.Find(r.Context(), m.dns, m.app.Config, in.Address)
	if !ok {
		return httpx.Invalid("address", "invalid")
	}
	return httpx.JSON(w, http.StatusOK, found)
}

// login tries a user name and password, and keeps them for the next steps.
func (m *module) login(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Provider string            `json:"provider"`
		Kind     model.ChannelKind `json:"kind"`
		Config   map[string]any    `json:"config"` // as for a channel
	}](r)
	if err != nil {
		return err
	}
	if err := limit(r, m.tries); err != nil {
		return err
	}
	if in.Config == nil {
		in.Config = map[string]any{}
	}
	address, _ := in.Config["username"].(string)
	if in.Provider != mail.Other {
		host, ok := mail.ServerOf(in.Provider, address)
		if !ok || mail.AuthOf(in.Provider) == signin.Microsoft {
			return httpx.Invalid("provider", "invalid")
		}
		in.Kind = model.ChannelIMAP
		in.Config = map[string]any{"host": host, "port": 993, "username": address, "password": in.Config["password"]}
	}
	if in.Kind != model.ChannelIMAP && in.Kind != model.ChannelJMAP {
		return httpx.Invalid("kind", "invalid")
	}
	if p, ok := in.Config["password"].(string); ok {
		in.Config["password"] = mail.CleanPassword(in.Provider, p)
	}
	actor, _ := tenancy.For(r.Context())
	id := model.NewID()
	wrong := map[string]string{}
	next, err := m.settings(actor, feed.Channel{ID: id, Kind: in.Kind}, true, in.Config, wrong)
	if err != nil {
		return err
	}
	if len(wrong) > 0 {
		return invalid(wrong)
	}
	password, _ := in.Config["password"].(string)
	l := login{Channel: feed.Channel{ID: id, Trial: true, Kind: in.Kind, Config: next.Config, Password: password}}
	l.Config.Guard(m.app.Config)

	err = mail.Enter(r.Context(), m.app, l.Channel)
	// Some accounts of Apple want only the part before the @.
	if name, _, ok := strings.Cut(address, "@"); ok && in.Provider == mail.ICloud && feed.CodeOf(err) == feed.CodeLoginRefused {
		l.Config.Username = name
		err = mail.Enter(r.Context(), m.app, l.Channel)
	}
	if err != nil {
		return m.failed(w, r, err)
	}
	if err := m.keep(r.Context(), l); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, l.answer())
}

// failed answers a request that a mail server has refused. That is no error of
// the request.
func (m *module) failed(w http.ResponseWriter, r *http.Request, err error) error {
	if r.Context().Err() != nil {
		return r.Context().Err()
	}
	detail, known := feed.Explain(err)
	if !known {
		m.app.Log.ErrorContext(r.Context(), "open mailbox", "err", err)
	}
	code := feed.CodeOf(err)
	return httpx.JSON(w, http.StatusOK, loginAnswer{Problem: &code, Detail: detail})
}

func (l login) answer() loginAnswer {
	return loginAnswer{ID: l.ID, Kind: l.Kind, Provider: mail.ProviderOf(l.Config.Host), Username: l.Config.Username, Auth: l.Config.Auth}
}

func (m *module) keep(ctx context.Context, l login) error {
	var secret, token []byte
	var err error
	ttl := loginTTL
	if l.Config.Auth != "" {
		ttl = min(ttl, time.Until(l.Token.Expires))
		token, err = l.Token.Seal(m.app, loginTokenContext(l.ID))
	} else {
		secret, err = m.app.Config.Seal(loginContext(l.ID), []byte(l.Password))
	}
	if err != nil {
		return err
	}
	return m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into mailbox_logins (id, user_id, kind, config, secret, token, expires_at)
			values ($1, app_user(), $2, $3::jsonb, $4, $5, now() + make_interval(secs => $6))`,
			l.ID, string(l.Kind), db.JSON(l.Config), secret, token, ttl.Seconds())
		return err
	})
}

// kept reads a login of the caller.
func (m *module) kept(ctx context.Context, id model.ID) (l login, err error) {
	var secret, token []byte
	err = m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select id, kind, config, secret, token, expires_at from mailbox_logins where id = $1 and expires_at > now()`, id).
			Scan(&l.ID, &l.Kind, &l.Config, &secret, &token, &l.expires)
	})
	if err != nil {
		return l, err
	}
	l.Trial = true
	l.Config.Guard(m.app.Config)
	if token != nil {
		l.Token, err = feed.OpenToken(m.app, loginTokenContext(id), token)
		return l, err
	}
	plain, err := m.app.Config.Open(loginContext(id), secret)
	l.Password = string(plain)
	return l, err
}

// use turns a login into the settings of a channel. The page chooses the folder
// and what happens there, the server stays the one that was signed in to.
func (m *module) use(ctx context.Context, channel, id model.ID, kind model.ChannelKind, in map[string]any, wrong map[string]string) (out settings, err error) {
	l, err := m.kept(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (l.Kind != kind || l.Config.Auth == signin.MailServer) {
		wrong["login"] = "invalid"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	merged := map[string]any{"username": l.Config.Username, "certSha256": l.Config.CertSHA256, "allowLocal": l.Config.AllowLocal}
	if kind == model.ChannelJMAP {
		merged["url"] = l.Config.URL
	} else {
		merged["host"], merged["port"] = l.Config.Host, l.Config.Port
	}
	for _, k := range []string{"folder", "folders", "keyword", "moveTo", "sinceDays", "choose"} {
		if v, ok := in[k]; ok {
			merged[k] = v
		}
	}
	next, bad := feed.ParseConfig(kind, merged)
	for k, v := range bad {
		wrong[k] = v
	}
	if len(bad) > 0 {
		return out, nil
	}
	next.Auth = l.Config.Auth
	out.Config, out.login = next, id
	if next.Auth != "" {
		out.token, err = l.Token.Seal(m.app, feed.TokenContext(channel))
	} else {
		out.secret, err = m.app.Config.Seal(feed.SecretContext(channel), []byte(l.Password))
	}
	return out, err
}

// spend removes a login that became a channel. Two requests cannot both use it.
func spend(ctx context.Context, tx pgx.Tx, id model.ID) error {
	if id == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, `delete from mailbox_logins where id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return httpx.Invalid("login", "invalid")
	}
	return err
}

func (m *module) showLogin(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	l, err := m.kept(r.Context(), id)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, l.answer())
}

// mailbox finds what a request about folders is about: a login or a channel.
func (m *module) mailbox(r *http.Request) (feed.Channel, error) {
	if err := limit(r, m.looks); err != nil {
		return feed.Channel{}, err
	}
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return feed.Channel{}, err
	}
	if strings.HasPrefix(r.URL.Path, flowPath) {
		l, err := m.kept(r.Context(), id)
		return l.Channel, err
	}
	c, err := m.allowed(r, tenancy.Actor.CanAdmin)
	if err == nil && c.Kind != model.ChannelIMAP && c.Kind != model.ChannelJMAP {
		return c, httpx.ErrConflict.With("This channel is no mailbox.")
	}
	if err != nil {
		return c, err
	}
	return c, m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error { return onlyMine(ctx, tx, c, true) })
}

func (m *module) folders(w http.ResponseWriter, r *http.Request) error {
	c, err := m.mailbox(r)
	var list []mail.Folder
	if err == nil {
		list, err = mail.Folders(r.Context(), m.app, c)
	}
	if err != nil {
		return m.refused(r, err)
	}
	return httpx.JSON(w, http.StatusOK, model.Page[mail.Folder]{Items: list, Total: len(list)})
}

func (m *module) createFolder(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Name string `json:"name"`
	}](r)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > maxFolderName || feed.Clean(name) != name || strings.ContainsAny(name, `*%"\`) {
		return httpx.Invalid("name", "invalid")
	}
	c, err := m.mailbox(r)
	if err == nil {
		err = mail.CreateFolder(r.Context(), m.app, c, name)
	}
	if err != nil {
		return m.refused(r, err)
	}
	return httpx.NoContent(w)
}

func (m *module) preview(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Folder    string `json:"folder"`
		SinceDays int    `json:"sinceDays"`
	}](r)
	if err != nil {
		return err
	}
	c, err := m.mailbox(r)
	if err != nil {
		return m.refused(r, err)
	}
	if in.SinceDays < 0 || in.SinceDays > 36500 || feed.Clean(in.Folder) != in.Folder {
		return httpx.ErrUnprocessable
	}
	c.Config.Folder, c.Config.Folders, c.Config.SinceDays = in.Folder, nil, &in.SinceDays
	if in.Folder == "" {
		c.Config.Folder = "INBOX"
	}
	p, err := mail.Look(r.Context(), m.app, c)
	if err != nil {
		return m.refused(r, err)
	}
	return httpx.JSON(w, http.StatusOK, p)
}

// refused makes a conflict of what a mail server said.
func (m *module) refused(r *http.Request, err error) error {
	var known *httpx.Error
	if errors.As(err, &known) || errors.Is(err, pgx.ErrNoRows) || r.Context().Err() != nil {
		return err
	}
	text, ok := feed.Explain(err)
	if !ok {
		return err
	}
	e := httpx.ErrConflict.With("%s", text)
	if code := feed.CodeOf(err); code != "" {
		e.Fields = map[string]string{"problem": string(code)}
	}
	return e
}

// signIn starts signing in at a provider and says where the browser has to go.
func (m *module) signIn(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Auth      string   `json:"auth"`
		Address   string   `json:"address"`
		ChannelID model.ID `json:"channelId"` // to sign in again
		serverBody
	}](r)
	if err != nil {
		return err
	}
	if err := limit(r, m.tries); err != nil {
		return err
	}
	if in.Auth != signin.MailServer && !signin.Available(m.app.Config, in.Auth) {
		return httpx.ErrConflict.With("Signing in there is not set up on this server.")
	}
	actor, _ := tenancy.For(r.Context())
	var old feed.Channel
	if in.ChannelID != "" {
		err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			c, err := feed.Get(ctx, m.app, tx, in.ChannelID)
			var problem feed.Problem
			if err != nil && !errors.As(err, &problem) {
				return err
			}
			if !actor.CanAdmin(c.Tenant) {
				return httpx.ErrForbidden
			}
			in.Address, old = c.Config.Username, c
			return nil
		})
		if err != nil {
			return err
		}
	}
	in.Address = strings.TrimSpace(in.Address)
	f := flow{State: rand.Text(), Verifier: oauth2.GenerateVerifier(), Auth: in.Auth, Address: in.Address, Channel: in.ChannelID,
		User: actor.UserID, Session: session(r), Expires: time.Now().Add(flowTTL)}
	if in.Auth == signin.MailServer {
		return m.signInAtServer(w, r, f, in.serverBody, old)
	}
	if _, wrong := feed.ParseConfig(model.ChannelIMAP, map[string]any{"host": "example.org", "username": in.Address}); len(wrong) > 0 || !strings.Contains(in.Address, "@") {
		return httpx.Invalid("address", "invalid")
	}
	target, err := signin.URL(m.app.Config, in.Auth, f.State, f.Verifier, in.Address)
	if err != nil {
		return err
	}
	return m.leave(w, f, target)
}

// leave sends the browser to the provider.
func (m *module) leave(w http.ResponseWriter, f flow, target string) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	sealed, err := m.app.Config.Seal(flowContext, b)
	if err != nil {
		return err
	}
	m.setFlow(w, base64.RawURLEncoding.EncodeToString(sealed), int(flowTTL.Seconds()))
	return httpx.JSON(w, http.StatusOK, map[string]string{"url": target})
}

// callback is where the provider sends the browser. Whatever happens, it ends on
// a page of ours, so the route is public: a session that ended meanwhile must not
// show an error in JSON. The page then asks to log in.
func (m *module) callback(w http.ResponseWriter, r *http.Request) error {
	m.setFlow(w, "", -1)
	var f flow
	actor, err := m.app.Auth.Authenticate(w, r)
	if err == nil {
		r = r.WithContext(tenancy.With(r.Context(), actor))
		f, err = m.readFlow(r)
	}
	item, query := "new", url.Values{}
	if f.Channel != "" {
		item = string(f.Channel)
	}
	if f.Auth != "" {
		query.Set("auth", f.Auth)
	}
	var id model.ID
	code := signinLate
	if err == nil {
		id, code, err = m.finish(r, f)
	}
	if err != nil {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		m.app.Log.WarnContext(r.Context(), "sign in to a mailbox", "auth", f.Auth, "reason", code, "err", err)
		query.Set("signin", code)
	} else {
		query.Set("login", string(id))
	}
	http.Redirect(w, r, "/settings/channels/"+item+"?"+query.Encode(), http.StatusSeeOther)
	return nil
}

func (m *module) finish(r *http.Request, f flow) (id model.ID, code string, err error) {
	q := r.URL.Query()
	if f.Auth == signin.MailServer {
		return m.finishAtServer(r, f)
	}
	if code, err := refusal(q.Get("error")); err != nil {
		return "", code, err
	}
	token, err := signin.Exchange(r.Context(), m.app.Config, f.Auth, q.Get("code"), f.Verifier)
	switch {
	case errors.Is(err, signin.ErrScope):
		return "", signinScope, err
	case errors.Is(err, signin.ErrOperator):
		return "", signinOperator, err
	case err != nil:
		return "", signinFailed, err
	}
	l := login{Channel: feed.Channel{ID: model.NewID(), Trial: true, Kind: model.ChannelIMAP, Config: signin.Server(m.app.Config, f.Auth), Token: token}}
	l.Config.Username = f.Address
	l.Config.Guard(m.app.Config)
	// Only this shows that the account at the provider is the one of the address.
	if err := mail.Enter(r.Context(), m.app, l.Channel); err != nil {
		if feed.CodeOf(err) == feed.CodeMailboxRefused {
			return "", signinMailbox, err
		}
		return "", signinFailed, err
	}
	return l.ID, "", m.keep(r.Context(), l)
}

// refusal explains the error that a provider has sent the browser back with.
func refusal(e string) (code string, err error) {
	switch e {
	case "":
		return "", nil
	case "access_denied": // also after Microsoft's page that asks for an administrator
		return signinCancelled, errors.New(e)
	case "admin_policy_enforced", "org_internal", "consent_required", "interaction_required":
		return signinPolicy, errors.New(e)
	case "invalid_client", "unauthorized_client", "redirect_uri_mismatch", "invalid_scope":
		return signinOperator, errors.New(feed.Clean(e))
	}
	return signinFailed, errors.New(feed.Clean(e))
}

func (m *module) readFlow(r *http.Request) (f flow, err error) {
	c, err := r.Cookie(flowCookie)
	if err != nil {
		return f, errors.New("no sign-in in progress")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return f, err
	}
	b, err := m.app.Config.Open(flowContext, sealed)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return flow{}, err
	}
	actor, _ := tenancy.For(r.Context())
	if f.User != actor.UserID || !same(f.Session, session(r)) {
		return flow{}, errors.New("another person has started this sign-in")
	}
	if time.Now().After(f.Expires) || !same(f.State, r.URL.Query().Get("state")) {
		return f, errors.New("too late, or state does not match")
	}
	return f, nil
}

func (m *module) setFlow(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Value: value, Path: flowPath, MaxAge: maxAge,
		HttpOnly: true, Secure: m.app.Config.Secure(), SameSite: http.SameSiteLaxMode})
}

// session binds the way to the provider and back to one login on one browser.
func session(r *http.Request) string {
	c, err := r.Cookie(auth.SessionCookie)
	if err != nil {
		return ""
	}
	return auth.HashToken(c.Value)
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
