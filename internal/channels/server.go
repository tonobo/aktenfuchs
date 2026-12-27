package channels

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const maxConnect = 50

// serverBody names a mail server to sign in at.
type serverBody struct {
	Host       string `json:"host"` // with a port if it is not 443
	CertSHA256 string `json:"certSha256"`
	AllowLocal bool   `json:"allowLocal"`
}

// serverFlow is where a sign-in takes place. Exactly this server gets the code.
type serverFlow struct {
	URL        string      `json:"u"`
	CertSHA256 string      `json:"p,omitempty"`
	AllowLocal bool        `json:"l,omitempty"`
	Account    string      `json:"i,omitempty"` // of the channel, to sign in again
	Client     feed.Client `json:"c"`
}

func (m *module) serverConfig(s serverFlow) feed.Config {
	c := feed.Config{URL: s.URL, CertSHA256: s.CertSHA256, AllowLocal: s.AllowLocal, Auth: signin.MailServer}
	c.Guard(m.app.Config)
	return c
}

// check returns how to connect to the server, without its address.
func (b serverBody) check(actor tenancy.Actor) (s serverFlow, err error) {
	if b.AllowLocal && !actor.InstanceAdmin {
		return s, httpx.ErrForbidden.With("Only an administrator of the instance may allow connections into our own network.")
	}
	c, wrong := feed.ParseConfig(model.ChannelESCL, map[string]any{"url": "https://example.org", "certSha256": b.CertSHA256})
	if len(wrong) > 0 {
		return s, invalid(wrong)
	}
	return serverFlow{CertSHA256: c.CertSHA256, AllowLocal: b.AllowLocal}, nil
}

// server says whether people can sign in at their mail server. Why not is not
// told: the server may be one that nobody should know of.
func (m *module) server(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Address string `json:"address"`
		serverBody
	}](r)
	if err != nil {
		return err
	}
	if err := limit(r, m.looks); err != nil {
		return err
	}
	actor, _ := tenancy.For(r.Context())
	s, err := in.check(actor)
	if err != nil {
		return err
	}
	found := mail.SignInServer(r.Context(), m.dns, m.app.Config, m.serverConfig(s), in.Address, in.Host)
	return httpx.JSON(w, http.StatusOK, map[string]string{"host": strings.TrimPrefix(found, "https://")})
}

// signInAtServer is signIn for a mail server; old is the channel to sign in for
// again.
func (m *module) signInAtServer(w http.ResponseWriter, r *http.Request, f flow, in serverBody, old feed.Channel) error {
	actor, _ := tenancy.For(r.Context())
	var s serverFlow
	if old.ID != "" {
		if old.Config.Auth != signin.MailServer {
			return httpx.ErrConflict.With("Nobody has signed in to this mailbox at the mail server.")
		}
		f.Address = "" // the mailbox may have another name than the person
		s = serverFlow{URL: old.Config.URL, CertSHA256: old.Config.CertSHA256, AllowLocal: old.Config.AllowLocal, Account: old.Config.AccountID}
	} else {
		var err error
		if s, err = in.check(actor); err != nil {
			return err
		}
		var ok bool
		if s.URL, ok = signin.Origin(in.Host); !ok {
			return httpx.Invalid("host", "invalid")
		}
	}
	if len(f.Address) > maxPassword || feed.Clean(f.Address) != f.Address {
		return httpx.Invalid("address", "invalid")
	}
	h, err := signin.Discover(r.Context(), m.serverConfig(s))
	var target string
	if err == nil {
		target, s.Client, err = h.URL(r.Context(), m.app, f.State, f.Verifier, f.Address)
	}
	if err != nil {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		m.app.Log.WarnContext(r.Context(), "sign in at a mail server", "err", err)
		text, known := feed.Explain(err)
		if !known {
			text = "One cannot sign in at this mail server."
		}
		return httpx.ErrConflict.With("%s", text)
	}
	f.Server = &s
	return m.leave(w, f, target)
}

func (m *module) finishAtServer(r *http.Request, f flow) (id model.ID, code string, err error) {
	ctx, q := r.Context(), r.URL.Query()
	if f.Server == nil {
		return "", signinFailed, errors.New("no server")
	}
	conf := m.serverConfig(*f.Server)
	h, err := signin.Discover(ctx, conf)
	if err != nil {
		return "", signinFailed, err
	}
	if err := h.Answered(q); err != nil {
		return "", signinFailed, err
	}
	if code, err := refusal(q.Get("error")); err != nil {
		if code == signinOperator { // there is no operator, the next try registers anew
			code = signinFailed
		}
		return "", code, errors.Join(err, h.Refused(ctx, m.app, q.Get("error")))
	}
	token, err := h.Exchange(ctx, m.app, f.Server.Client, q.Get("code"), f.Verifier)
	if errors.Is(err, signin.ErrScope) {
		return "", signinScope, err
	}
	if err != nil {
		return "", signinFailed, err
	}
	conf.AccountID = f.Server.Account
	l := login{Channel: feed.Channel{ID: model.NewID(), Trial: true, Kind: model.ChannelJMAP, Config: conf, Token: token}}
	user, list, err := mail.Accounts(ctx, m.app, l.Channel)
	if err == nil && len(list) == 0 {
		err = errors.New("the sign-in opens no mailbox")
	} else if err != nil && feed.CodeOf(err) != feed.CodeMailboxRefused {
		return "", signinFailed, err
	}
	if err != nil {
		return "", signinMailbox, err
	}
	l.Token.Login = user
	l.Config.Username = user
	if user == "" {
		l.Config.Username = list[0].Name
	}
	return l.ID, "", m.keep(ctx, l)
}

// atServer reads a login of the caller that was made at a mail server.
func (m *module) atServer(r *http.Request) (l login, err error) {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return l, err
	}
	if l, err = m.kept(r.Context(), id); err == nil && l.Config.Auth != signin.MailServer {
		err = httpx.ErrConflict.With("This sign-in opens one mailbox only.")
	}
	return l, err
}

func (m *module) accounts(w http.ResponseWriter, r *http.Request) error {
	if err := limit(r, m.looks); err != nil {
		return err
	}
	l, err := m.atServer(r)
	var list []mail.Account
	if err == nil {
		_, list, err = mail.Accounts(r.Context(), m.app, l.Channel)
	}
	if err != nil {
		return m.refused(r, err)
	}
	return httpx.JSON(w, http.StatusOK, model.Page[mail.Account]{Items: list, Total: len(list)})
}

// connect makes a channel of each chosen mailbox. Its mails are only listed:
// nothing is taken before a person chooses.
func (m *module) connect(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Accounts []struct {
			ID       string   `json:"id"`
			TenantID model.ID `json:"tenantId"`
			Name     string   `json:"name"` // default: that of the mailbox
		} `json:"accounts"`
	}](r)
	if err != nil {
		return err
	}
	if err := limit(r, m.changes); err != nil {
		return err
	}
	if len(in.Accounts) == 0 || len(in.Accounts) > maxConnect {
		return httpx.Invalid("accounts", "invalid")
	}
	actor, _ := tenancy.For(r.Context())
	for _, x := range in.Accounts {
		if !actor.CanRead(x.TenantID) {
			return httpx.Invalid("tenantId", "invalid")
		}
		if !actor.CanAdmin(x.TenantID) {
			return httpx.ErrForbidden
		}
	}
	l, err := m.atServer(r)
	var list []mail.Account
	if err == nil {
		_, list, err = mail.Accounts(r.Context(), m.app, l.Channel)
	}
	if err != nil {
		return m.refused(r, err)
	}
	out := model.Page[model.Channel]{Items: []model.Channel{}, Total: len(in.Accounts)}
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := spend(ctx, tx, l.ID); err != nil {
			return err
		}
		signIn, err := signin.KeepSignIn(ctx, m.app, tx, l.Token)
		if err != nil {
			return err
		}
		for _, x := range in.Accounts {
			i := slices.IndexFunc(list, func(a mail.Account) bool { return a.ID == x.ID })
			if i < 0 { // unknown, or named twice
				return httpx.Invalid("accounts", "invalid")
			}
			account := list[i]
			list = slices.Delete(list, i, i+1)
			c, err := m.connectOne(ctx, tx, l, signIn, x.TenantID, account, x.Name)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, c)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

func (m *module) connectOne(ctx context.Context, tx pgx.Tx, l login, signIn, tenant model.ID, account mail.Account, name string) (c model.Channel, err error) {
	wrong := map[string]string{}
	if strings.TrimSpace(name) == "" {
		name = string([]rune(account.Name)[:min(maxName, len([]rune(account.Name)))])
	}
	name = checkName(name, wrong)
	conf, bad := feed.ParseConfig(model.ChannelJMAP, map[string]any{"url": l.Config.URL, "username": account.Name,
		"certSha256": l.Config.CertSHA256, "allowLocal": l.Config.AllowLocal, "choose": true, "sinceDays": 0, "folder": feed.AllFolders})
	if len(bad) > 0 {
		return c, httpx.Invalid("accounts", "invalid")
	}
	if len(wrong) > 0 {
		return c, invalid(wrong)
	}
	conf.Auth, conf.AccountID = signin.MailServer, account.ID
	var kind model.TenantKind
	var policy model.AIPolicy
	if err := tx.QueryRow(ctx, `select kind, ai_policy_default from tenants where id = $1`, tenant).Scan(&kind, &policy); err != nil {
		return c, err
	}
	if kind == model.TenantVirtual {
		return c, httpx.Invalid("tenantId", "invalid")
	}
	var there bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from channels where connected_by = app_user() and kind = 'jmap' and config ->> 'url' = $1 and config ->> 'accountId' = $2)`, conf.URL, account.ID).Scan(&there); err != nil {
		return c, err
	}
	if there {
		return c, httpx.ErrConflict.With("You have connected this mailbox already: %s", account.Name)
	}
	id := model.NewID()
	if _, err := tx.Exec(ctx, `insert into channels (id, tenant_id, kind, name, enabled, ai_policy, auto_file, config, connected_by, signin_id)
		values ($1, $2, 'jmap', $3, true, $4, $5, $6::jsonb, app_user(), $7)`,
		id, tenant, name, string(policy), string(model.AutoFileOff), stored(conf), signIn); err != nil {
		return c, err
	}
	if c, err = m.load(ctx, tx, id); err != nil {
		return c, err
	}
	return c, publish(ctx, tx, c)
}

// againAtServer is again for a sign-in at the mail server. That it opens the
// mailbox of the channel was checked when it was made.
func (m *module) againAtServer(ctx context.Context, tx pgx.Tx, old feed.Channel, id model.ID, wrong map[string]string) (out settings, err error) {
	l, err := m.kept(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		wrong["login"] = "invalid"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if l.Config.Auth != signin.MailServer || !l.Config.SameServer(old.Config) || l.Config.AccountID != old.Config.AccountID {
		wrong["login"] = "other_mailbox"
		return out, nil
	}
	if len(wrong) > 0 {
		return out, nil
	}
	out.Config, out.login = old.Config, id
	out.signIn, err = signin.RenewSignIn(ctx, m.app, tx, old.SignIn, l.Token)
	return out, err
}

// client tells mail servers who we are. It is the same for everybody.
func (m *module) client(w http.ResponseWriter, _ *http.Request) error {
	return httpx.JSON(w, http.StatusOK, signin.ClientDocument(m.app.Config))
}
