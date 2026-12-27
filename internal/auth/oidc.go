package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	callbackPath  = "/api/v1/auth/callback"
	flowCookie    = "af_oidc"
	flowPath      = "/api/v1/auth"
	flowTTL       = 10 * time.Minute
	flowContext   = "oidc-flow"
	issuerTimeout = 15 * time.Second
	issuerPause   = 5 * time.Second // between attempts to reach an issuer that is down
)

// Reasons for a refused login. The login page shows them by code.
var (
	errNotAllowed  = errors.New("not_allowed")      // not in the required group, or disabled
	errEmailTaken  = errors.New("email_taken")      // a user has this email, and it is not certain that this is the same person
	errNoEmail     = errors.New("no_email")         // the issuer sent none
	errUnverified  = errors.New("email_unverified") // a new address that the issuer has not verified
	errLoginFailed = errors.New("login_failed")     // everything else, details are in the log
)

// oidcProvider fetches the issuer's metadata at the first login, so that the
// application starts while the issuer is down.
type oidcProvider struct {
	mu       sync.Mutex
	provider *oidc.Provider
	failed   time.Time
	err      error
}

// flow is kept in a sealed cookie between the redirect and the callback.
type flow struct {
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v"`
	Next     string    `json:"r"`
	Expires  time.Time `json:"e"`
}

type claims struct {
	Subject  string
	Email    string
	Verified bool
	Name     string
	Locale   string
	Groups   []string
}

// OIDC reports whether login through an issuer is configured.
func (a *Auth) OIDC() bool { return a.cfg.OIDCIssuer != "" }

// BeginOIDC sends the browser to the issuer.
func (a *Auth) BeginOIDC(w http.ResponseWriter, r *http.Request) error {
	conf, _, err := a.client(r.Context())
	if err != nil {
		a.refuse(w, r, err)
		return nil
	}
	f := flow{State: random(), Nonce: random(), Verifier: oauth2.GenerateVerifier(), Next: localPath(r.URL.Query().Get("next")),
		Expires: time.Now().Add(flowTTL)}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	sealed, err := a.cfg.Seal(flowContext, b)
	if err != nil {
		return err
	}
	a.setFlowCookie(w, base64.RawURLEncoding.EncodeToString(sealed), int(flowTTL.Seconds()))
	http.Redirect(w, r, conf.AuthCodeURL(f.State, oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)), http.StatusFound)
	return nil
}

// FinishOIDC handles the return from the issuer and starts the session.
func (a *Auth) FinishOIDC(w http.ResponseWriter, r *http.Request) error {
	f, err := a.readFlow(r)
	a.setFlowCookie(w, "", -1)
	if err != nil {
		a.refuse(w, r, err)
		return nil
	}
	c, err := a.exchange(r, f)
	if err != nil {
		a.refuse(w, r, err)
		return nil
	}
	user, err := a.userForClaims(r.Context(), c)
	if err != nil {
		a.refuse(w, r, err)
		return nil
	}
	if err := a.StartSession(r.Context(), w, user); err != nil {
		return err
	}
	a.metrics.Logins.WithLabelValues("oidc", metrics.OK).Inc()
	http.Redirect(w, r, f.Next, http.StatusFound)
	return nil
}

func (a *Auth) readFlow(r *http.Request) (f flow, err error) {
	c, err := r.Cookie(flowCookie)
	if err != nil {
		return f, fmt.Errorf("no login in progress: %w", err)
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return f, err
	}
	b, err := a.cfg.Open(flowContext, sealed)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, err
	}
	q := r.URL.Query()
	if time.Now().After(f.Expires) || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		return f, errors.New("login expired or state does not match")
	}
	if e := q.Get("error"); e != "" {
		return f, fmt.Errorf("issuer refused: %q %q", e, q.Get("error_description"))
	}
	return f, nil
}

func (a *Auth) exchange(r *http.Request, f flow) (c claims, err error) {
	ctx, cancel := context.WithTimeout(r.Context(), issuerTimeout)
	defer cancel()
	conf, provider, err := a.client(ctx)
	if err != nil {
		return c, err
	}
	tok, err := conf.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		return c, fmt.Errorf("exchange code: %w", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return c, errors.New("the issuer sent no id_token")
	}
	id, err := provider.VerifierContext(ctx, &oidc.Config{ClientID: a.cfg.OIDCClientID}).Verify(ctx, raw)
	if err != nil {
		return c, fmt.Errorf("verify id_token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(f.Nonce)) != 1 {
		return c, errors.New("nonce does not match")
	}
	all := map[string]any{}
	if err := id.Claims(&all); err != nil {
		return c, err
	}
	text := func(k string) string { s, _ := all[k].(string); return strings.TrimSpace(s) }
	c = claims{Subject: id.Subject, Email: strings.ToLower(text("email")), Name: text("name"), Locale: text("locale")}
	c.Verified = a.cfg.OIDCTrustEmail || all["email_verified"] == true || all["email_verified"] == "true"
	if c.Name == "" {
		c.Name = text("preferred_username")
	}
	if c.Name == "" {
		c.Name, _, _ = strings.Cut(c.Email, "@")
	}
	switch g := all[a.cfg.OIDCGroupsClaim].(type) {
	case string:
		c.Groups = []string{g}
	case []any:
		for _, v := range g {
			if s, ok := v.(string); ok {
				c.Groups = append(c.Groups, s)
			}
		}
	}
	return c, nil
}

// userForClaims finds or creates the user, then applies the groups.
func (a *Auth) userForClaims(ctx context.Context, c claims) (user model.ID, err error) {
	if g := a.cfg.OIDCAllowedGroup; g != "" && !slices.Contains(c.Groups, g) {
		return "", errors.Join(errNotAllowed, a.shutOut(ctx, c))
	}
	for range 2 { // two first logins at once: the second one finds the user
		err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
			user, err = a.linkUser(ctx, tx, c)
			if err != nil {
				return err
			}
			if err := a.applyFirstAdmin(ctx, tx, user, c); err != nil {
				return err
			}
			if err := a.applyGroups(ctx, tx, user, c.Groups); err != nil {
				return err
			}
			return a.followEmail(ctx, tx, user, c)
		})
		if !db.IsCode(err, "23505") {
			break
		}
	}
	return user, err
}

// shutOut ends what somebody has who is no longer in the group that may log in.
// Nothing is forgotten: the next login that succeeds brings the access back.
func (a *Auth) shutOut(ctx context.Context, c claims) error {
	return a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		var user model.ID
		err := tx.QueryRow(ctx, `select user_id from user_identities where issuer = $1 and subject = $2`, a.cfg.OIDCIssuer, c.Subject).Scan(&user)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := a.applyAdminGroup(ctx, tx, user, c.Groups); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update users set access_until = now() where id = $1 and not is_admin and coalesce(access_until > now(), true)`, user); err != nil {
			return err
		}
		return endSessions(ctx, tx, user)
	})
}

// followEmail keeps the address that of the sign-on service, or whoever gets a
// given up address there would be taken for its old owner. An address that
// somebody else has here already stays theirs. That of the configured first
// admin does not change: EnsureAdmin would make another one.
func (a *Auth) followEmail(ctx context.Context, tx pgx.Tx, user model.ID, c claims) error {
	if c.Email == "" || !c.Verified {
		return nil
	}
	_, err := tx.Exec(ctx, `update users set email = $2 where id = $1 and email not in ($2, $3) and not exists (select 1 from users where email = $2)`,
		user, c.Email, a.cfg.AdminEmail)
	return err
}

// Relink lets the next login with a verified address have the account of this
// address, or all accounts if it is empty, although another login of the sign-on
// service has it already. That is needed when the service was set up anew or a
// person was made there again, because it calls the same people something else then.
func (a *Auth) Relink(ctx context.Context, email string) (accounts int64, err error) {
	err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update user_identities i set further = true from users u
			where u.id = i.user_id and not i.further and i.issuer = $1 and ($2::text = '' or u.email = $2::text)`, a.cfg.OIDCIssuer, strings.ToLower(strings.TrimSpace(email)))
		accounts = tag.RowsAffected()
		return err
	})
	return accounts, err
}

func (a *Auth) linkUser(ctx context.Context, tx pgx.Tx, c claims) (user model.ID, err error) {
	var disabled bool
	err = tx.QueryRow(ctx, `select u.id, u.disabled_at is not null and u.waiting_since is null from user_identities i join users u on u.id = i.user_id
		where i.issuer = $1 and i.subject = $2`, a.cfg.OIDCIssuer, c.Subject).Scan(&user, &disabled)
	if err == nil && disabled {
		return "", errNotAllowed
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return user, err
	}
	if c.Email == "" {
		return "", errNoEmail
	}
	var linked bool // to another subject of this issuer
	err = tx.QueryRow(ctx, `select id, disabled_at is not null and waiting_since is null,
		exists (select 1 from user_identities i where i.user_id = u.id and i.issuer = $2 and not i.further) from users u where email = $1`,
		c.Email, a.cfg.OIDCIssuer).Scan(&user, &disabled, &linked)
	switch {
	case err == nil && disabled:
		return "", errNotAllowed
	case err == nil && !c.Verified:
		// Anybody could enter this address at the issuer and take the account.
		return "", errEmailTaken
	case err == nil && linked:
		// Another person, who has got this address at the issuer.
		return "", fmt.Errorf("%w: user %s has another login of this issuer. If it is the same person, run \"aktenfuchs relink\"", errEmailTaken, user)
	case errors.Is(err, pgx.ErrNoRows) && !c.Verified:
		// The real owner of the address would later get this account, together
		// with whoever made it.
		return "", errUnverified
	case errors.Is(err, pgx.ErrNoRows):
		locale := "de"
		if strings.HasPrefix(strings.ToLower(c.Locale), "en") {
			locale = "en"
		}
		n := NewUser{Name: c.Name, Email: c.Email, Locale: locale, IsAdmin: a.cfg.OIDCAdminGroup != "" && slices.Contains(c.Groups, a.cfg.OIDCAdminGroup)}
		start, err := a.startsAtOnce(ctx, tx, c.Groups)
		if err != nil {
			return "", err
		}
		n.waits = !start && !n.IsAdmin
		if user, _, err = createUser(ctx, tx, n); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	}
	_, err = tx.Exec(ctx, `insert into user_identities (issuer, subject, user_id) values ($1, $2, $3)`, a.cfg.OIDCIssuer, c.Subject, user)
	return user, err
}

// applyGroups sets the admin flag, the approval and the permission for AI, and
// invites to the tenants of the groups. It never makes or ends a membership;
// that is up to people.
func (a *Auth) applyGroups(ctx context.Context, tx pgx.Tx, user model.ID, groups []string) error {
	if err := a.applyAdminGroup(ctx, tx, user, groups); err != nil {
		return err
	}
	if err := a.applyApproval(ctx, tx, user, groups); err != nil {
		return err
	}
	if g := a.cfg.OIDCAIGroup; g != "" {
		if err := SetAIAllowed(ctx, tx, user, slices.Contains(groups, g)); err != nil {
			return err
		}
	}
	if err := a.limitAccess(ctx, tx, user); err != nil {
		return err
	}
	for _, g := range groups {
		target, ok := a.cfg.OIDCGroupMap[g]
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, `insert into memberships (tenant_id, user_id, role, state, source)
			select id, $2::uuid, $3::text, 'pending', 'oidc' from tenants where id::text = $1::text and kind <> 'person'
			on conflict do nothing`, target.Tenant, user, target.Role); err != nil {
			return fmt.Errorf("group %q: %w", g, err)
		}
	}
	return nil
}

// applyAdminGroup follows the admin group, but the last admin stays, or nobody
// could let people in any more.
func (a *Auth) applyAdminGroup(ctx context.Context, tx pgx.Tx, user model.ID, groups []string) error {
	g := a.cfg.OIDCAdminGroup
	if g == "" {
		return nil
	}
	if err := lockAdmins(ctx, tx); err != nil {
		return err
	}
	want, stays := slices.Contains(groups, g), false
	err := tx.QueryRow(ctx, `update users set is_admin = $2::boolean or not exists (select 1 from users where is_admin and disabled_at is null and id <> $1)
		where id = $1 and is_admin <> $2::boolean returning is_admin and not $2::boolean`, user, want).Scan(&stays)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if stays {
		a.log.WarnContext(ctx, "the last administrator is not in the admin group and keeps the right until there is another one", "user", user)
	}
	return nil
}

func (a *Auth) client(ctx context.Context) (*oauth2.Config, *oidc.Provider, error) {
	if !a.OIDC() {
		return nil, nil, errors.New("OIDC is not configured")
	}
	a.oidc.mu.Lock()
	defer a.oidc.mu.Unlock()
	if a.oidc.provider == nil {
		if time.Since(a.oidc.failed) < issuerPause { // do not queue up behind the lock
			return nil, nil, a.oidc.err
		}
		dctx, cancel := context.WithTimeout(ctx, issuerTimeout)
		defer cancel()
		p, err := oidc.NewProvider(dctx, a.cfg.OIDCIssuer)
		if err != nil {
			a.oidc.failed, a.oidc.err = time.Now(), fmt.Errorf("issuer: %w", err)
			return nil, nil, a.oidc.err
		}
		a.oidc.provider = p
	}
	p := a.oidc.provider
	return &oauth2.Config{ClientID: a.cfg.OIDCClientID, ClientSecret: a.cfg.OIDCClientSecret, Endpoint: p.Endpoint(),
		RedirectURL: a.cfg.BaseURL + callbackPath, Scopes: a.cfg.OIDCScopes}, p, nil
}

// refuse sends the browser back to the login page with a reason.
func (a *Auth) refuse(w http.ResponseWriter, r *http.Request, err error) {
	reason := errLoginFailed
	for _, e := range []error{errNotAllowed, errEmailTaken, errNoEmail, errUnverified} {
		if errors.Is(err, e) {
			reason = e
		}
	}
	a.metrics.LoginFailures.Inc()
	a.metrics.Logins.WithLabelValues("oidc", metrics.Refused).Inc()
	a.log.WarnContext(r.Context(), "OIDC login refused", "err", err)
	http.Redirect(w, r, "/login?error="+url.QueryEscape(reason.Error()), http.StatusFound)
}

func (a *Auth) setFlowCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Value: value, Path: flowPath, MaxAge: maxAge,
		HttpOnly: true, Secure: a.cfg.Secure(), SameSite: http.SameSiteLaxMode})
}

// localPath keeps redirects on this site.
func localPath(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n") {
		return "/"
	}
	return s
}

func random() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
