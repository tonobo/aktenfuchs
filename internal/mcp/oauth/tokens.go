package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	accessTTL  = time.Hour
	refreshTTL = 60 * 24 * time.Hour // since the last use
	// retryWindow is how long a spent refresh token gives the same answer
	// again. An app whose connection broke, or that asks twice at once, would
	// otherwise be thrown out.
	retryWindow = time.Minute
	// usedEvery is how exact the last use is.
	usedEvery = time.Minute

	accessPrefix  = "afo_"
	refreshPrefix = "afr_"

	kindAccess, kindRefresh = "access", "refresh"
	resultReused            = "reused"
	resultStale             = "stale" // the person has to sign in again
)

// issued is the answer of the token endpoint.
type issued struct {
	Access    string `json:"access_token"`
	Type      string `json:"token_type"`
	ExpiresIn int    `json:"expires_in"`
	Refresh   string `json:"refresh_token"`
	Scope     string `json:"scope"`
}

// form reads a body with parameters. Each may come once.
func form(r *http.Request) (url.Values, bool) {
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		return nil, false
	}
	for _, v := range r.PostForm {
		if len(v) > 1 {
			return nil, false
		}
	}
	return r.PostForm, true
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) error {
	v, ok := form(r)
	if !ok || v.Get("client_id") == "" {
		return fail(w, http.StatusBadRequest, "invalid_request", "A form with client_id is needed, each field once.")
	}
	if v.Has("resource") && canonical(v.Get("resource")) != s.resource() {
		return fail(w, http.StatusBadRequest, "invalid_target", "This server gives access to "+s.resource()+" only.")
	}
	var out *issued
	var result, kind string
	err := s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		switch v.Get("grant_type") {
		case "authorization_code":
			kind = "code"
			out, result, err = s.exchange(ctx, tx, v)
		case "refresh_token":
			kind = "refresh"
			out, result, err = s.refresh(ctx, tx, v)
		}
		return err
	})
	switch {
	case err != nil:
		return err
	case kind == "":
		return fail(w, http.StatusBadRequest, "unsupported_grant_type", "Only authorization_code and refresh_token are supported.")
	}
	s.metrics().OAuthTokens.WithLabelValues(kind, result).Inc()
	if result == resultReused {
		s.app.Log.WarnContext(r.Context(), "a secret of a connected app was used twice, so the connection was ended", "grant", kind, "ip", s.app.Auth.ClientIP(r))
	}
	if result == resultStale {
		return fail(w, http.StatusBadRequest, "invalid_grant", s.signInAgain())
	}
	if out == nil {
		return fail(w, http.StatusBadRequest, "invalid_grant", "This is not valid any more. Please connect again.")
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// exchange gives tokens for a code. A code has one try: whatever is wrong ends
// the grant, also a second use of a code that was fine.
func (s *Server) exchange(ctx context.Context, tx pgx.Tx, v url.Values) (*issued, string, error) {
	var g struct {
		id, user                              model.ID
		client, redirect, challenge, resource string
		used, valid                           bool
	}
	err := tx.QueryRow(ctx, `select id, user_id, client_id, redirect_uri, code_challenge, resource, connected_at is not null, code_expires_at > now()
		from oauth_grants where code_hash = $1 for update`, auth.HashToken(v.Get("code"))).
		Scan(&g.id, &g.user, &g.client, &g.redirect, &g.challenge, &g.resource, &g.used, &g.valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, metrics.Refused, nil
	}
	if err != nil {
		return nil, "", err
	}
	result := metrics.OK
	sum := sha256.Sum256([]byte(v.Get("code_verifier")))
	switch {
	case g.used:
		result = resultReused
	case !g.valid, g.client != v.Get("client_id"), g.resource != s.resource(),
		v.Has("redirect_uri") && v.Get("redirect_uri") != g.redirect,
		len(v.Get("code_verifier")) < 43 || len(v.Get("code_verifier")) > 128,
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(g.challenge)) != 1:
		result = metrics.Refused
	default:
		if err := db.LoadActor(ctx, tx, &tenancy.Actor{UserID: g.user}); errors.Is(err, pgx.ErrNoRows) {
			result = metrics.Refused
		} else if err != nil {
			return nil, "", err
		}
	}
	if result != metrics.OK {
		_, err := tx.Exec(ctx, `delete from oauth_grants where id = $1`, g.id)
		return nil, result, err
	}
	if _, err := tx.Exec(ctx, `update oauth_grants set connected_at = now() where id = $1`, g.id); err != nil {
		return nil, "", err
	}
	access, _ := auth.NewToken()
	refresh, _ := auth.NewToken()
	out, err := store(ctx, tx, g.id, accessPrefix+access, refreshPrefix+refresh)
	return out, result, err
}

// refresh gives the next pair of tokens for a refresh token. The next pair is
// computed from the token and our key. So the same token gives the same answer
// for a moment, without a secret in the database. Later it gives the whole
// connection away as copied, and that ends.
func (s *Server) refresh(ctx context.Context, tx pgx.Tx, v url.Values) (*issued, string, error) {
	token := v.Get("refresh_token")
	hash := auth.HashToken(token)
	var id, user model.ID
	var client, resource string
	// First the lock, then the state of the token: another request may just
	// have spent it.
	err := tx.QueryRow(ctx, `select id, user_id, client_id, resource from oauth_grants
		where id = (select grant_id from oauth_tokens where token_hash = $1 and kind = 'refresh') for update`, hash).Scan(&id, &user, &client, &resource)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (client != v.Get("client_id") || resource != s.resource()) {
		return nil, metrics.Refused, nil
	}
	if err != nil {
		return nil, "", err
	}
	var spent, retry, valid bool
	err = tx.QueryRow(ctx, `select spent_at is not null, coalesce(spent_at > now() - make_interval(secs => $2), false), expires_at > now()
		from oauth_tokens where token_hash = $1`, hash, retryWindow.Seconds()).Scan(&spent, &retry, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, metrics.Refused, nil
	}
	if err != nil {
		return nil, "", err
	}
	if spent && !retry {
		_, err := tx.Exec(ctx, `delete from oauth_grants where id = $1`, id)
		return nil, resultReused, err
	}
	if err := db.LoadActor(ctx, tx, &tenancy.Actor{UserID: user}); errors.Is(err, db.ErrSignInAgain) && valid {
		return nil, resultStale, nil // the token stays as it is, for after the login
	} else if errors.Is(err, pgx.ErrNoRows) || !valid {
		return nil, metrics.Refused, nil
	} else if err != nil {
		return nil, "", err
	}
	access, err := s.app.Config.MAC("oauth access", token)
	if err != nil {
		return nil, "", err
	}
	next, err := s.app.Config.MAC("oauth refresh", token)
	if err != nil {
		return nil, "", err
	}
	if _, err := tx.Exec(ctx, `update oauth_tokens set spent_at = now() where token_hash = $1 and spent_at is null`, hash); err != nil {
		return nil, "", err
	}
	out, err := store(ctx, tx, id, accessPrefix+access, refreshPrefix+next)
	return out, metrics.OK, err
}

// store writes a pair of tokens. On a retry it is there already.
func store(ctx context.Context, tx pgx.Tx, grant model.ID, access, refresh string) (*issued, error) {
	_, err := tx.Exec(ctx, `insert into oauth_tokens (token_hash, grant_id, kind, expires_at)
		values ($1, $3, 'access', now() + make_interval(secs => $4)), ($2, $3, 'refresh', now() + make_interval(secs => $5))
		on conflict (token_hash) do nothing`,
		auth.HashToken(access), auth.HashToken(refresh), grant, accessTTL.Seconds(), refreshTTL.Seconds())
	return &issued{Access: access, Type: "Bearer", ExpiresIn: int((accessTTL - retryWindow).Seconds()), Refresh: refresh, Scope: scopeRead}, err
}

// revoke ends a connection when the app gives its refresh token back, and only
// the token when it is an access token. As RFC 7009 wants, unknown tokens are
// fine.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) error {
	v, ok := form(r)
	if !ok || v.Get("token") == "" {
		return fail(w, http.StatusBadRequest, "invalid_request", "A form with token is needed.")
	}
	if err := s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var grant model.ID
		var kind string
		hash := auth.HashToken(v.Get("token"))
		err := tx.QueryRow(ctx, `select t.grant_id, t.kind from oauth_tokens t join oauth_grants g on g.id = t.grant_id
			where t.token_hash = $1 and ($2::text = '' or g.client_id = $2::text)`, hash, v.Get("client_id")).Scan(&grant, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if kind == kindAccess {
			// It stays for a moment, see cleanup: if the app repeats the request
			// that made this token, a missing one would be made again.
			_, err = tx.Exec(ctx, `update oauth_tokens set expires_at = least(expires_at, now()) where token_hash = $1`, hash)
		} else {
			_, err = tx.Exec(ctx, `delete from oauth_grants where id = $1`, grant)
		}
		return err
	}); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	return nil
}

// Actor finds the person behind the bearer token of a request to /mcp: one of
// a connected app, or one made by hand. For a connected app everything is
// read-only and limited to the chosen tenants, by the rules of the database.
func (s *Server) Actor(w http.ResponseWriter, r *http.Request) (tenancy.Actor, error) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var actor tenancy.Actor
	var err error
	if strings.HasPrefix(token, accessPrefix) {
		actor, err = s.appActor(r.Context(), token)
	} else {
		actor, err = s.app.Auth.TokenActor(r)
	}
	switch {
	case errors.Is(err, httpx.ErrSignInAgain):
		err = httpx.ErrSignInAgain.With("%s", s.signInAgain())
		w.Header().Set("WWW-Authenticate", s.challenge(true, `error_description="`+s.signInAgain()+`"`))
	case errors.Is(err, httpx.ErrUnauthorized):
		w.Header().Set("WWW-Authenticate", s.challenge(token != ""))
	}
	return actor, err
}

// ByApp reports whether the request comes from a connected app.
func ByApp(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+accessPrefix)
}

// signInAgain is for people whose last login is too long ago. It stands in a
// header, so it is ASCII without quotes.
func (s *Server) signInAgain() string {
	return "Sign in to aktenfuchs again at " + s.app.Config.BaseURL
}

// challenge tells a client where to begin.
func (s *Server) challenge(tried bool, more ...string) string {
	var parts []string
	if tried {
		parts = append(parts, `error="invalid_token"`)
	}
	parts = append(parts, more...)
	if s.app.Config.MCPOAuth {
		parts = append(parts, `resource_metadata="`+s.address(resourceMetadata+pathResource)+`"`, `scope="`+scopeRead+`"`)
	}
	return strings.TrimSpace("Bearer " + strings.Join(parts, ", "))
}

func (s *Server) appActor(ctx context.Context, token string) (actor tenancy.Actor, err error) {
	if !s.app.Config.MCPOAuth {
		return actor, httpx.ErrUnauthorized
	}
	var tenants []model.ID
	err = s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var grant model.ID
		var note bool
		if err := tx.QueryRow(ctx, `select g.id, g.user_id, g.tenants, coalesce(g.last_used_at < now() - make_interval(secs => $3), true)
			from oauth_tokens t join oauth_grants g on g.id = t.grant_id
			where t.token_hash = $1 and t.kind = 'access' and t.expires_at > now() and g.resource = $2`,
			auth.HashToken(token), s.resource(), usedEvery.Seconds()).Scan(&grant, &actor.UserID, &tenants, &note); err != nil {
			return err
		}
		if err := db.LoadActor(ctx, tx, &actor); err != nil || !note {
			return err
		}
		_, err := tx.Exec(ctx, `update oauth_grants set last_used_at = now() where id = $1`, grant)
		return err
	})
	if errors.Is(err, db.ErrSignInAgain) {
		return tenancy.Actor{}, httpx.ErrSignInAgain
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return tenancy.Actor{}, httpx.ErrUnauthorized
	}
	if err != nil {
		return tenancy.Actor{}, err
	}
	all := actor.Readable()
	if tenants != nil {
		all = slices.DeleteFunc(all, func(t model.ID) bool { return !slices.Contains(tenants, t) })
	}
	return tenancy.Actor{UserID: actor.UserID, Read: all}, nil
}
