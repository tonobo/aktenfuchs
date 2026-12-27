// Package auth knows who is calling: sessions, local passwords, OIDC and API
// tokens. It finds users with the database role Auth; everything after that
// runs as the user's tenancy.Actor, loaded anew for each request.
package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	// SessionCookie is the name of the session cookie.
	SessionCookie = "af_session"
	// MinPassword is the shortest password that is accepted.
	MinPassword = 10

	maxPassword       = 1024
	defaultIterations = 600_000
	saltLen, keyLen   = 16, 32
	renewAfter        = time.Hour // sessions are extended at most this often

	attemptWindow   = 15 * time.Minute
	attemptsPerPair = 5   // address and email together
	attemptsPerIP   = 30  // guards against trying many emails
	attemptsPerMail = 100 // guards against many addresses; does not count in a browser that is known

	knownCookie = "af_known_"
	knownTTL    = 365 * 24 * time.Hour
	knownPath   = "/api/v1/auth"
)

// Auth handles logins.
type Auth struct {
	db         *db.DB
	cfg        *config.Config
	log        *slog.Logger
	metrics    *metrics.Metrics
	proxyWarn  sync.Once
	oidc       oidcProvider
	iterations int
}

// Option changes the defaults.
type Option func(*Auth)

// WithIterations sets the cost of new password hashes. Tests lower it.
func WithIterations(n int) Option { return func(a *Auth) { a.iterations = n } }

// New returns the login service. It does not connect to anything yet.
func New(d *db.DB, cfg *config.Config, log *slog.Logger, m *metrics.Metrics, opts ...Option) *Auth {
	a := &Auth{db: d, cfg: cfg, log: log, metrics: m, iterations: defaultIterations}
	for _, o := range opts {
		o(a)
	}
	return a
}

// NewToken returns a random secret for a client and the hash to store.
func NewToken() (token, hash string) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	token = base64.RawURLEncoding.EncodeToString(b[:])
	return token, HashToken(token)
}

// HashToken returns what is stored for a token. The token has enough entropy,
// so a plain hash is fine.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// StartSession logs the user in on this browser.
func (a *Auth) StartSession(ctx context.Context, w http.ResponseWriter, user model.ID) error {
	token, hash := NewToken()
	ttl := a.cfg.SessionTTL
	if a.cfg.SessionMax > 0 {
		ttl = min(ttl, a.cfg.SessionMax)
	}
	err := a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into sessions (token_hash, user_id, expires_at) values ($1, $2, now() + make_interval(secs => $3))`,
			hash, user, ttl.Seconds())
		return err
	})
	if err != nil {
		return fmt.Errorf("start session: %w", err)
	}
	a.setSessionCookie(w, token, ttl)
	return nil
}

// Authenticate finds the actor for the session cookie. No, unknown and expired
// sessions give httpx.ErrUnauthorized, somebody who has not been let in yet
// httpx.ErrApprovalPending.
func (a *Auth) Authenticate(w http.ResponseWriter, r *http.Request) (tenancy.Actor, error) {
	return a.authenticate(w, r)
}

// Recheck is Authenticate for a request that is already running, such as an
// event stream. It does not extend the session: an open page is not use.
func (a *Auth) Recheck(r *http.Request) (tenancy.Actor, error) { return a.authenticate(nil, r) }

func (a *Auth) authenticate(w http.ResponseWriter, r *http.Request) (tenancy.Actor, error) {
	var actor tenancy.Actor
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return actor, httpx.ErrUnauthorized
	}
	hash := HashToken(c.Value)
	var renewed time.Duration
	err = a.db.System(r.Context(), db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		var seen time.Time
		if err := tx.QueryRow(ctx, `select user_id, last_seen_at from sessions where token_hash = $1 and expires_at > now()`, hash).
			Scan(&actor.UserID, &seen); err != nil {
			return err
		}
		if w != nil && time.Since(seen) > renewAfter {
			var left float64
			if err := tx.QueryRow(ctx, `update sessions set last_seen_at = now(),
				expires_at = least(now() + make_interval(secs => $2), created_at + make_interval(secs => nullif($3::float8, 0)))
				where token_hash = $1 returning extract(epoch from expires_at - now())::float8`,
				hash, a.cfg.SessionTTL.Seconds(), a.cfg.SessionMax.Seconds()).Scan(&left); err != nil {
				return err
			}
			renewed = time.Duration(left * float64(time.Second))
		}
		err := db.LoadActor(ctx, tx, &actor)
		if errors.Is(err, pgx.ErrNoRows) {
			var waits bool
			if err := tx.QueryRow(ctx, `select waiting_since is not null from users where id = $1`, actor.UserID).Scan(&waits); err != nil {
				return err
			}
			if waits {
				return httpx.ErrApprovalPending
			}
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return tenancy.Actor{}, httpx.ErrUnauthorized
	}
	if errors.Is(err, httpx.ErrApprovalPending) {
		return tenancy.Actor{}, err
	}
	if err != nil {
		return tenancy.Actor{}, fmt.Errorf("check session: %w", err)
	}
	if renewed > 0 {
		a.setSessionCookie(w, c.Value, renewed)
	}
	return actor, nil
}

// Logout ends the session of the request.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(SessionCookie); err == nil {
		if err := a.db.System(r.Context(), db.Auth, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `delete from sessions where token_hash = $1`, HashToken(c.Value))
			return err
		}); err != nil {
			return err
		}
	}
	a.setSessionCookie(w, "", -1)
	return httpx.NoContent(w)
}

func (a *Auth) setSessionCookie(w http.ResponseWriter, value string, ttl time.Duration) {
	maxAge := int(ttl.Seconds())
	if ttl < 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.cfg.Secure(), SameSite: http.SameSiteLaxMode})
}

// TokenActor finds the actor for "Authorization: Bearer <api token>".
func (a *Auth) TokenActor(r *http.Request) (tenancy.Actor, error) {
	var actor tenancy.Actor
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return actor, httpx.ErrUnauthorized
	}
	err := a.db.System(r.Context(), db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `update api_tokens set last_used_at = now()
			where token_hash = $1 and not off and (expires_at is null or expires_at > now()) returning user_id`, HashToken(token)).
			Scan(&actor.UserID); err != nil {
			return err
		}
		return db.LoadActor(ctx, tx, &actor)
	})
	if errors.Is(err, db.ErrSignInAgain) {
		return tenancy.Actor{}, httpx.ErrSignInAgain
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return actor, httpx.ErrUnauthorized
	}
	return actor, err
}

// CalendarActor finds the actor for the secret in a calendar URL.
func (a *Auth) CalendarActor(ctx context.Context, token string) (tenancy.Actor, error) {
	var actor tenancy.Actor
	err := a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select user_id from calendar_tokens where token_hash = $1 and not off`, HashToken(token)).
			Scan(&actor.UserID); err != nil {
			return err
		}
		return db.LoadActor(ctx, tx, &actor)
	})
	return actor, err
}

// LoginLocal checks email and password and returns the user, who may still have
// to wait for approval. Wrong passwords from elsewhere can use up the attempts
// for an email, so they do not count in a browser where the person has logged in
// before; guessing there is still limited by its address.
func (a *Auth) LoginLocal(r *http.Request, email, password string) (model.ID, error) {
	if !a.cfg.LocalLogin {
		return "", httpx.ErrNotFound
	}
	email = strings.ToLower(strings.TrimSpace(email))
	ctx, ip := r.Context(), httpx.Network(a.ClientIP(r), 64)
	if len(password) > maxPassword { // for everybody alike, or the time would tell who has an account
		return "", a.wrongPassword(ctx, ip)
	}
	known := a.knownBrowser(r, email)
	pair, byIP, byMail := "pair:"+ip+" "+email, "ip:"+ip, "mail:"+email

	var user model.ID
	var hash string
	limited := false
	err := a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		// Count first and under a lock, so that parallel guesses count too.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 1))`, byIP); err != nil {
			return err
		}
		var p, i, m int
		if err := tx.QueryRow(ctx, `select count(*) filter (where key = $1), count(*) filter (where key = $2), count(*) filter (where key = $3)
			from login_attempts where key in ($1, $2, $3) and attempted_at > now() - make_interval(secs => $4)`,
			pair, byIP, byMail, attemptWindow.Seconds()).Scan(&p, &i, &m); err != nil {
			return err
		}
		if limited = p >= attemptsPerPair || i >= attemptsPerIP || m >= attemptsPerMail && !known; limited {
			return nil
		}
		if _, err := tx.Exec(ctx, `insert into login_attempts (key) values ($1), ($2), ($3)`, pair, byIP, byMail); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `select u.id, p.hash from users u join user_passwords p on p.user_id = u.id
			where u.email = $1 and (u.disabled_at is null or u.waiting_since is not null)`, email).Scan(&user, &hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("local login: %w", err)
	}
	if limited {
		a.metrics.LoginFailures.Inc()
		a.metrics.Logins.WithLabelValues("password", metrics.Limited).Inc()
		a.metrics.RateLimited.WithLabelValues("login").Inc()
		return "", httpx.ErrRateLimited.With("Too many attempts. Please wait %d minutes.", int(attemptWindow.Minutes()))
	}
	if user == "" {
		// Take as long as for a known user.
		_, _ = pbkdf2.Key(sha256.New, password, make([]byte, saltLen), a.iterations, keyLen)
	}
	if user == "" || !checkPassword(hash, password) {
		return "", a.wrongPassword(ctx, ip)
	}
	a.metrics.Logins.WithLabelValues("password", metrics.OK).Inc()
	return user, a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		// Of the address only this attempt: others may have failed there.
		_, err := tx.Exec(ctx, `delete from login_attempts where key in ($1, $2) or ctid = (select ctid from login_attempts
			where key = $3 order by attempted_at desc limit 1)`, pair, byMail, byIP)
		return err
	})
}

func (a *Auth) wrongPassword(ctx context.Context, ip string) error {
	a.metrics.LoginFailures.Inc()
	a.metrics.Logins.WithLabelValues("password", metrics.Refused).Inc()
	a.log.WarnContext(ctx, "failed login", "ip", ip)
	return httpx.ErrUnauthorized.With("Email or password is wrong.")
}

// RememberBrowser notes in the browser that somebody has logged in there with
// the right password. It is no login, see LoginLocal.
func (a *Auth) RememberBrowser(w http.ResponseWriter, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	sealed, err := a.cfg.Seal(knownCookie, []byte(email))
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: knownName(email), Value: base64.RawURLEncoding.EncodeToString(sealed), Path: knownPath,
		MaxAge: int(knownTTL.Seconds()), HttpOnly: true, Secure: a.cfg.Secure(), SameSite: http.SameSiteLaxMode})
	return nil
}

func (a *Auth) knownBrowser(r *http.Request, email string) bool {
	c, err := r.Cookie(knownName(email))
	if err != nil {
		return false
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return false
	}
	of, err := a.cfg.Open(knownCookie, sealed)
	return err == nil && string(of) == email
}

// knownName differs for each email: a family shares browsers.
func knownName(email string) string { return knownCookie + HashToken(email)[:12] }

// ClientIP returns the address of the caller, looking behind as many proxies as
// configured.
func (a *Auth) ClientIP(r *http.Request) string {
	if n := a.cfg.TrustedProxies; n > 0 {
		hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if len(hops) >= n {
			if ip := net.ParseIP(strings.TrimSpace(hops[len(hops)-n])); ip != nil {
				return ip.String()
			}
		}
	}
	if a.cfg.TrustedProxies == 0 && r.Header.Get("X-Forwarded-For") != "" {
		a.proxyWarn.Do(func() {
			a.log.Warn("requests come through a proxy, but AKTENFUCHS_TRUSTED_PROXIES is 0: all people share one address and its limits")
		})
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Cleanup deletes expired sessions and old login attempts.
func (a *Auth) Cleanup(ctx context.Context) error {
	return a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from sessions where expires_at < now()`); err != nil {
			return err
		}
		if err := a.limitAccess(ctx, tx, ""); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from login_attempts where attempted_at < now() - make_interval(secs => $1)`, attemptWindow.Seconds())
		return err
	})
}

func (a *Auth) hashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, a.iterations, keyLen)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", a.iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

func checkPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || len(password) > maxPassword {
		return false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 1 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[3])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, n, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
