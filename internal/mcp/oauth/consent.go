package oauth

import (
	"context"
	"encoding/base64"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	codeTTL = time.Minute
	// maxQuery keeps the address short enough for the cookie that carries it
	// through the single sign-on.
	maxQuery  = 1800
	maxGrants = 50 // of one person; the ones not used for the longest time go

	codePrefix = "afx_"
	wordPrefix = "q"
)

var errBadRequest = &httpx.Error{Status: http.StatusBadRequest, Code: "bad_app_request", Message: "The request of the app is not valid."}

// parameters may each come once.
var parameters = []string{"client_id", "redirect_uri", "response_type", "state", "code_challenge", "code_challenge_method", "resource", "scope"}

// request is a checked request for access.
type request struct {
	client    client
	redirect  string
	target    target
	state     string
	challenge string
	bad       *failure // for the app; the redirect address is fine
}

// authorize is where an app sends the browser. The page behind it is a part of
// the web app, so whoever is not signed in goes through the usual login. What
// the app asks for travels as one word, because pages and logins on the way
// would write a query in their own manner, and "state" has to come back as it
// was. Nothing is decided here.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) error {
	to := pathConnect
	if q := r.URL.RawQuery; len(q) <= maxQuery {
		to += "?request=" + wordPrefix + base64.RawURLEncoding.EncodeToString([]byte(q))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, to, http.StatusFound)
	return nil
}

// check reads a request. An error means that nobody can be told but the
// person: we never send a browser to an address that is not proven to belong to
// the app.
func (s *Server) check(ctx context.Context, word string) (q request, err error) {
	word, ok := strings.CutPrefix(word, wordPrefix)
	query, err := base64.RawURLEncoding.DecodeString(word)
	if !ok || err != nil {
		return q, errBadRequest
	}
	v, err := url.ParseQuery(string(query))
	if err != nil || len(query) > maxQuery {
		return q, errBadRequest
	}
	for _, name := range parameters {
		if len(v[name]) > 1 {
			return q, errBadRequest
		}
	}
	if q.client, err = s.client(ctx, v.Get("client_id")); err != nil {
		return q, err
	}
	q.redirect = v.Get("redirect_uri")
	if !q.client.allows(q.redirect) {
		return q, errBadRedirect
	}
	q.target, _ = readTarget(q.redirect)
	q.state, q.challenge = v.Get("state"), v.Get("code_challenge")
	hash, err := base64.RawURLEncoding.DecodeString(q.challenge)
	switch {
	case v.Get("response_type") != "code":
		q.bad = &failure{"unsupported_response_type", "Only code is supported."}
	case err != nil || len(hash) != 32 || v.Get("code_challenge_method") != "S256":
		q.bad = &failure{"invalid_request", "PKCE with S256 is required."}
	case v.Has("resource") && canonical(v.Get("resource")) != s.resource():
		q.bad = &failure{"invalid_target", "This server gives access to " + s.resource() + " only."}
	}
	return q, nil
}

// back returns the address of the app with the answer in it.
func (s *Server) back(q request, answer url.Values) string {
	if q.state != "" {
		answer.Set("state", q.state)
	}
	answer.Set("iss", s.app.Config.BaseURL)
	sep := "?"
	if strings.Contains(q.redirect, "?") {
		sep = "&"
	}
	return q.redirect + sep + answer.Encode()
}

func (s *Server) refuse(q request, f failure) string {
	return s.back(q, url.Values{"error": {f.Code}, "error_description": {f.Description}})
}

func (s *Server) count(result string) { s.metrics().OAuthAuthorizations.WithLabelValues(result).Inc() }

// request tells the consent page who asks.
func (s *Server) request(w http.ResponseWriter, r *http.Request) error {
	q, err := s.check(r.Context(), r.URL.Query().Get("request"))
	if err != nil {
		s.count("invalid")
		return err
	}
	if q.bad != nil {
		s.count("invalid")
		return httpx.JSON(w, http.StatusOK, model.ConnectRequest{Redirect: s.refuse(q, *q.bad)})
	}
	return httpx.JSON(w, http.StatusOK, model.ConnectRequest{App: q.app()})
}

func (q request) app() *model.ConnectingApp {
	a := &model.ConnectingApp{Name: q.client.name, Host: q.target.shown, Device: q.target.device}
	if q.client.document {
		u, _ := url.Parse(q.client.id)
		a.DescribedAt = strings.ToLower(u.Hostname())
	}
	return a
}

// consent stores what the person has decided. Everything is checked again: the
// page only passes on what stood in its address.
func (s *Server) consent(w http.ResponseWriter, r *http.Request) error {
	// Pages of other sites cannot send this type without asking first.
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		return &httpx.Error{Status: http.StatusUnsupportedMediaType, Code: "bad_request", Message: "Only application/json is accepted."}
	}
	in, err := httpx.Decode[struct {
		Request string     `json:"request"`
		Allow   bool       `json:"allow"`
		Tenants []model.ID `json:"tenants"` // null: all, later ones too
	}](r)
	if err != nil {
		return err
	}
	q, err := s.check(r.Context(), in.Request)
	if err != nil {
		s.count("invalid")
		return err
	}
	if q.bad != nil {
		s.count("invalid")
		return httpx.JSON(w, http.StatusOK, model.ConnectRequest{Redirect: s.refuse(q, *q.bad)})
	}
	if !in.Allow {
		s.count(metrics.Refused)
		return httpx.JSON(w, http.StatusOK, model.ConnectRequest{Redirect: s.refuse(q, failure{"access_denied", "The person has refused."})})
	}
	actor := person(r.Context())
	if in.Tenants != nil {
		if len(in.Tenants) == 0 {
			return httpx.Invalid("tenants", "required")
		}
		for _, t := range in.Tenants {
			if !actor.CanRead(t) {
				return httpx.Invalid("tenants", "invalid")
			}
		}
	}
	secret, _ := auth.NewToken()
	code := codePrefix + secret
	if err := s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from oauth_grants where id in (select id from oauth_grants where user_id = $1
			order by coalesce(last_used_at, created_at) desc offset $2)`, actor.UserID, maxGrants-1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update oauth_clients set used_at = now(), network = null where client_id = $1`, q.client.id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into oauth_grants (user_id, client_id, app_name, app_host, resource, tenants, redirect_uri, code_hash, code_challenge, code_expires_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, now() + make_interval(secs => $10))`,
			actor.UserID, q.client.id, q.client.name, q.target.shown, s.resource(), in.Tenants, q.redirect, auth.HashToken(code), q.challenge, codeTTL.Seconds())
		return err
	}); err != nil {
		return err
	}
	s.count("allowed")
	return httpx.JSON(w, http.StatusOK, model.ConnectRequest{Redirect: s.back(q, url.Values{"code": {code}})})
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) error {
	var out model.Page[model.ConnectedApp]
	err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, app_name, app_host, tenants, connected_at, last_used_at from oauth_grants
			where user_id = app_user() and connected_at is not null order by connected_at desc, id desc`)
		if err != nil {
			return err
		}
		out.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (a model.ConnectedApp, err error) {
			err = r.Scan(&a.ID, &a.Name, &a.Host, &a.Tenants, &a.ConnectedAt, &a.LastUsedAt)
			return a, err
		})
		out.Total = len(out.Items)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from oauth_grants where id = $1 and user_id = app_user()`, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = httpx.ErrNotFound
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}
