package signin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/idna"
	"golang.org/x/oauth2"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	mailScope    = "urn:ietf:params:oauth:scope:mail"
	offlineScope = "offline_access"
	metadataPath = "/.well-known/oauth-authorization-server"

	maxAnswer = 64 << 10
	// Asking for the metadata and for new tokens, together.
	renewTimeout = 25 * time.Second
	renewLease   = 40 * time.Second
	renewWait    = 200 * time.Millisecond
	// Somebody who needs longer to sign in has given up, or the server no longer
	// knows us and shows an error that we never hear of.
	openTime = 10 * time.Minute
	// Servers need not say how long an access token lives.
	usualLife = time.Hour
)

// ErrNoSignIn means that a server does not let people sign in the way we need.
var ErrNoSignIn = errors.New("the mail server offers no sign-in that aktenfuchs can use")

// MailHost is a mail server that lets people sign in (RFC 8414). Everything it
// names is on the same origin.
type MailHost struct {
	config feed.Config
	meta   metadata
}

type metadata struct {
	Issuer        string   `json:"issuer"`
	Authorization string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	Registration  string   `json:"registration_endpoint"`
	Scopes        []string `json:"scopes_supported"`
	Challenges    []string `json:"code_challenge_methods_supported"`
	SendsIssuer   bool     `json:"authorization_response_iss_parameter_supported"`
	ReadsClient   bool     `json:"client_id_metadata_document_supported"`
}

// Origin turns what a person calls the server, a name with or without a port,
// into its address.
func Origin(host string) (string, bool) {
	host = strings.TrimSpace(host)
	u, err := url.Parse("https://" + host)
	if err != nil || host == "" || u.Host != host || u.Hostname() == "" {
		return "", false
	}
	name, err := idna.Lookup.ToASCII(strings.TrimSuffix(u.Hostname(), "."))
	if err != nil || strings.ContainsAny(name, ":%") {
		return "", false
	}
	if p := u.Port(); p != "" && p != "443" {
		name += ":" + p
	}
	return "https://" + strings.ToLower(name), true
}

// SameOrigin accepts only encrypted addresses at the server itself.
func SameOrigin(origin, address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return false
	}
	at, ok := Origin(u.Host)
	return ok && at == origin
}

// Discover asks the server at c.URL, an Origin, what it offers.
func Discover(ctx context.Context, c feed.Config) (*MailHost, error) {
	h := &MailHost{config: c}
	client := h.http()
	defer client.CloseIdleConnections()
	if err := ask(ctx, client, http.MethodGet, c.URL+metadataPath, nil, &h.meta); err != nil {
		return nil, err
	}
	m := h.meta
	addresses := []string{m.Issuer, m.Authorization, m.Token}
	if m.Registration != "" || !m.ReadsClient {
		addresses = append(addresses, m.Registration)
	}
	for _, address := range addresses {
		if !SameOrigin(c.URL, address) {
			return nil, fmt.Errorf("%w: it names an address elsewhere, or none", ErrNoSignIn)
		}
	}
	if u, err := url.Parse(m.Issuer); err != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || !slices.Contains(m.Scopes, mailScope) || !slices.Contains(m.Challenges, "S256") {
		return nil, ErrNoSignIn
	}
	return h, nil
}

func (h *MailHost) http() *http.Client {
	client := h.config.HTTP()
	client.Timeout = timeout
	return client
}

func ask(ctx context.Context, client *http.Client, method, address string, body []byte, into any) error {
	r, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Accept", "application/json")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("%w: status %d", ErrNoSignIn, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(into); err != nil {
		return fmt.Errorf("%w: %w", ErrNoSignIn, err)
	}
	return nil
}

func (h *MailHost) oauth(a *app.App, c feed.Client) *oauth2.Config {
	style := oauth2.AuthStyleInParams
	if c.Basic {
		style = oauth2.AuthStyleInHeader
	}
	return &oauth2.Config{ClientID: c.ID, ClientSecret: c.Secret, RedirectURL: a.Config.BaseURL + CallbackPath, Scopes: []string{mailScope, offlineScope},
		Endpoint: oauth2.Endpoint{AuthURL: h.meta.Authorization, TokenURL: h.meta.Token, AuthStyle: style}}
}

// URL is where the browser goes to sign in, and the client that asks. address is
// a hint and may be empty.
func (h *MailHost) URL(ctx context.Context, a *app.App, state, verifier, address string) (string, feed.Client, error) {
	c, err := h.client(ctx, a)
	if err != nil {
		return "", c, err
	}
	options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}
	if address != "" {
		options = append(options, oauth2.SetAuthURLParam("login_hint", address))
	}
	return h.oauth(a, c).AuthCodeURL(state, options...), c, nil
}

func clientContext(issuer string) string { return "mail-client:" + issuer }

// ClientPath is where this instance describes itself to mail servers that read
// that instead of a registration (OAuth Client ID Metadata Document). Its
// address is the client_id.
const ClientPath = "/api/v1/mailboxes/client"

// ClientDocument is what they read there.
func ClientDocument(cfg *config.Config) map[string]any {
	d := introduction(cfg.BaseURL + CallbackPath)
	d["client_id"], d["client_uri"] = cfg.BaseURL+ClientPath, cfg.BaseURL
	return d
}

func introduction(redirect string) map[string]any {
	return map[string]any{
		"client_name": "aktenfuchs", "redirect_uris": []string{redirect}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none", "scope": mailScope + " " + offlineScope,
	}
}

// describes reports whether a mail server can read our ClientDocument: it wants
// https and a name.
func describes(cfg *config.Config) bool {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Scheme != "https" {
		return false
	}
	_, err = netip.ParseAddr(u.Hostname())
	return err != nil
}

// client returns who we are for the server: our own document if it reads that,
// otherwise our registration, a new one if need be.
func (h *MailHost) client(ctx context.Context, a *app.App) (c feed.Client, err error) {
	if h.meta.ReadsClient && describes(a.Config) {
		return feed.Client{Issuer: h.config.URL, ID: a.Config.BaseURL + ClientPath}, nil
	}
	if h.meta.Registration == "" {
		return c, fmt.Errorf("%w: it takes no registration", ErrNoSignIn)
	}
	redirect := a.Config.BaseURL + CallbackPath
	var sealed []byte
	err = a.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `update mail_clients set open_since = coalesce(open_since, now())
			where issuer = $1 and redirect_uri = $2 and (open_since is null or open_since > now() - make_interval(secs => $3)) returning client`,
			h.config.URL, redirect, openTime.Seconds()).Scan(&sealed)
	})
	if err == nil {
		var plain []byte
		if plain, err = a.Config.Open(clientContext(h.config.URL), sealed); err == nil && json.Unmarshal(plain, &c) == nil {
			return c, nil
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return c, err
	}
	if c, err = h.register(ctx, redirect); err != nil {
		return c, err
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	if sealed, err = a.Config.Seal(clientContext(h.config.URL), plain); err != nil {
		return c, err
	}
	return c, a.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into mail_clients (issuer, redirect_uri, client, open_since) values ($1, $2, $3, now())
			on conflict (issuer) do update set redirect_uri = excluded.redirect_uri, client = excluded.client, open_since = now(), created_at = now()`,
			h.config.URL, redirect, sealed)
		return err
	})
}

// register introduces this instance (RFC 7591).
func (h *MailHost) register(ctx context.Context, redirect string) (c feed.Client, err error) {
	body, err := json.Marshal(introduction(redirect))
	if err != nil {
		return c, err
	}
	var out struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"` // some servers insist on one
		Method string `json:"token_endpoint_auth_method"`
	}
	client := h.http()
	defer client.CloseIdleConnections()
	if err := ask(ctx, client, http.MethodPost, h.meta.Registration, body, &out); err != nil {
		return c, err
	}
	if out.ID == "" {
		return c, fmt.Errorf("%w: no client_id", ErrNoSignIn)
	}
	c = feed.Client{Issuer: h.config.URL, ID: out.ID}
	if out.Method != "none" && out.Secret != "" {
		c.Secret, c.Basic = out.Secret, out.Method != "client_secret_post"
	}
	return c, nil
}

// settle notes that the server knows our registration, or forgets it.
func settle(ctx context.Context, a *app.App, issuer string, known bool) error {
	return a.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		sql := `delete from mail_clients where issuer = $1`
		if known {
			sql = `update mail_clients set open_since = null where issuer = $1`
		}
		_, err := tx.Exec(ctx, sql, issuer)
		return err
	})
}

// Answered checks that an answer is from this server (RFC 9207), before anything
// else in it counts.
func (h *MailHost) Answered(q url.Values) error {
	if iss := q.Get("iss"); iss != h.meta.Issuer && (iss != "" || q.Has("iss") || h.meta.SendsIssuer) {
		return errors.New("the answer is from another server")
	}
	return nil
}

// Refused notes an error that the server has sent the browser back with.
func (h *MailHost) Refused(ctx context.Context, a *app.App, code string) error {
	return settle(ctx, a, h.config.URL, !slices.Contains(strangers, code))
}

// strangers are the errors after which we have to register anew.
var strangers = []string{"invalid_client", "unauthorized_client", "redirect_uri_mismatch", "invalid_redirect_uri"}

// Exchange turns the code from the redirect into tokens.
func (h *MailHost) Exchange(ctx context.Context, a *app.App, c feed.Client, code, verifier string) (t feed.Token, err error) {
	if c.Issuer != h.config.URL {
		return t, errors.New("this client is for another server")
	}
	client := h.http()
	defer client.CloseIdleConnections()
	got, err := h.oauth(a, c).Exchange(context.WithValue(ctx, oauth2.HTTPClient, client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) {
			if serr := h.Refused(ctx, a, refused.ErrorCode); serr != nil {
				return t, serr
			}
		}
		return t, reason(err)
	}
	if granted, _ := got.Extra("scope").(string); granted != "" && !slices.Contains(strings.Fields(granted), mailScope) {
		return t, ErrScope
	}
	if got.RefreshToken == "" {
		return t, errors.New("the mail server sent no refresh token")
	}
	return feed.Token{Access: got.AccessToken, Refresh: got.RefreshToken, Expires: expiry(got), Client: c}, settle(ctx, a, h.config.URL, true)
}

func expiry(t *oauth2.Token) time.Time {
	if t.Expiry.IsZero() {
		return time.Now().Add(usualLife)
	}
	return t.Expiry
}

// SignInContext binds sealed tokens to their row in mail_signins.
func SignInContext(id model.ID) string { return "mail-signin:" + string(id) }

func endedAtServer() error {
	return feed.Coded{Code: feed.CodeLoginExpired, Text: "The sign-in at the mail server has ended. Sign in again."}
}

// serverAccess is Access for a sign-in that several channels may share. Only one
// of them renews it, the others wait. With renew, c.Token.Access is the token
// that the server did not take; if there is a newer one, that will do.
func serverAccess(ctx context.Context, a *app.App, c feed.Channel, renew bool) (token string, fresh bool, err error) {
	if c.Trial {
		if c.Token.Client.Issuer != c.Config.URL {
			return "", false, feed.Problem("This sign-in is not for this mail server.")
		}
		return c.Token.Access, false, nil
	}
	if c.SignIn == "" {
		return "", false, endedAtServer()
	}
	for {
		t, sealed, mine, err := claim(ctx, a, c, renew)
		if err != nil {
			return "", false, err
		}
		if mine {
			next, err := renewAtServer(ctx, a, c, t, sealed)
			return next, err == nil, err
		}
		if sealed == nil {
			return t.Access, renew, nil
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(renewWait):
		}
	}
}

// claim reads the tokens. mine: they are to be renewed, and by us. Without that,
// sealed is nil if they are good, and set if another process renews them.
func claim(ctx context.Context, a *app.App, c feed.Channel, renew bool) (t feed.Token, sealed []byte, mine bool, err error) {
	err = a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var busy bool
		if err := tx.QueryRow(ctx, `select token, coalesce(renewing_until > now(), false) from mail_signins where id = $1 for update`, c.SignIn).Scan(&sealed, &busy); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return endedAtServer()
			}
			return err
		}
		var err error
		if t, err = feed.OpenToken(a, SignInContext(c.SignIn), sealed); err != nil {
			return feed.Coded{Code: feed.CodeLoginExpired, Text: "The stored sign-in cannot be read, probably because AKTENFUCHS_SECRET_KEY was changed. Sign in again."}
		}
		if t.Ended {
			return endedAtServer()
		}
		if t.Client.Issuer != c.Config.URL {
			return feed.Problem("This sign-in is not for this mail server.")
		}
		if time.Until(t.Expires) > early && (!renew || t.Access != c.Token.Access) {
			sealed = nil
			return nil
		}
		if busy {
			return nil
		}
		mine = true
		_, err = tx.Exec(ctx, `update mail_signins set renewing_until = now() + make_interval(secs => $2) where id = $1`, c.SignIn, renewLease.Seconds())
		return err
	})
	return t, sealed, mine, err
}

func renewAtServer(ctx context.Context, a *app.App, c feed.Channel, t feed.Token, sealed []byte) (string, error) {
	// Once the server has sent a new token, the old one may be void. So nobody
	// interrupts this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTimeout)
	defer cancel()
	got, err := refresh(ctx, a, c.Config, t)
	count := func(result string) { a.Metrics.TokenRefreshes.WithLabelValues(MailServer, result).Inc() }
	next, answer := t, error(nil)
	var refused *oauth2.RetrieveError
	stranger := errors.As(err, &refused) && slices.Contains(strangers, refused.ErrorCode)
	switch {
	case err == nil:
		count(metrics.OK)
		next.Access, next.Refresh, next.Expires = got.AccessToken, got.RefreshToken, expiry(got)
	case stranger || refused != nil && slices.Contains(over, refused.ErrorCode):
		count("ended")
		a.Log.Warn("a sign-in has ended", "channel", c.ID, "provider", MailServer, "err", reason(err))
		next.Access, next.Ended, answer = "", true, endedAtServer()
		if stranger {
			if err := settle(ctx, a, c.Config.URL, false); err != nil {
				a.Log.Error("forget a registration at a mail server", "err", err)
			}
		}
	default:
		count(metrics.Error)
		a.Log.Warn("refresh sign-in", "channel", c.ID, "provider", MailServer, "err", reason(err))
		answer = feed.Problem("The mail server does not renew the sign-in right now. We try again.")
	}
	save, done := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer done()
	out, err := next.Seal(a, SignInContext(c.SignIn))
	if err != nil {
		return "", err
	}
	err = a.DB.Tx(c.Acting(save), func(ctx context.Context, tx pgx.Tx) error {
		// A sign-in that happened meanwhile wins.
		var kept bool
		err := tx.QueryRow(ctx, `select app_signin_renewed($1, $2, $3)`, c.SignIn, sealed, out).Scan(&kept)
		if err == nil && !kept {
			a.Log.Info("a renewed sign-in was replaced or is gone", "channel", c.ID)
		}
		return err
	})
	return next.Access, errors.Join(answer, err)
}

func refresh(ctx context.Context, a *app.App, c feed.Config, t feed.Token) (*oauth2.Token, error) {
	h, err := Discover(ctx, c)
	if err != nil {
		return nil, err
	}
	client := h.http()
	defer client.CloseIdleConnections()
	return h.oauth(a, t.Client).TokenSource(context.WithValue(ctx, oauth2.HTTPClient, client), &oauth2.Token{RefreshToken: t.Refresh}).Token()
}

// KeepSignIn stores the tokens of a new sign-in for channels of the caller.
func KeepSignIn(ctx context.Context, a *app.App, tx pgx.Tx, t feed.Token) (id model.ID, err error) {
	id = model.NewID()
	sealed, err := t.Seal(a, SignInContext(id))
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `insert into mail_signins (id, user_id, token) values ($1, app_user(), $2)`, id, sealed)
	return id, err
}

// RenewSignIn puts the tokens into the sign-in that a channel has, so that the
// other channels of it work again too. If that is of another person or of
// another user of the mail server, the channel gets one of its own.
func RenewSignIn(ctx context.Context, a *app.App, tx pgx.Tx, old model.ID, t feed.Token) (model.ID, error) {
	if old == "" {
		return KeepSignIn(ctx, a, tx, t)
	}
	var sealed []byte
	err := tx.QueryRow(ctx, `select token from mail_signins where id = $1 for update`, old).Scan(&sealed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	was, openErr := feed.OpenToken(a, SignInContext(old), sealed)
	if err != nil || openErr != nil || was.Login != t.Login || was.Client.Issuer != t.Client.Issuer {
		return KeepSignIn(ctx, a, tx, t)
	}
	if sealed, err = t.Seal(a, SignInContext(old)); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `update mail_signins set token = $2, renewing_until = null where id = $1`, old, sealed); err != nil {
		return "", err
	}
	// One that is signed in again at the same moment does this itself.
	_, err = tx.Exec(ctx, `update channels set last_error = null, last_problem = null where id in (
		select id from channels where signin_id = $1 and last_problem = 'login_expired' for update skip locked)`, old)
	return old, err
}
