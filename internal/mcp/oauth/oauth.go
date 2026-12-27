// Package oauth lets people connect an app with /mcp by signing in, instead of
// copying a token. aktenfuchs is the authorization server for this one address
// and for nothing else: OAuth 2.1 with PKCE, metadata (RFC 8414, RFC 9728),
// registration (RFC 7591) or client ID metadata documents, revocation
// (RFC 7009) and resource indicators (RFC 8707).
//
// A connection is a row of oauth_grants. Codes and tokens hang on it, and every
// request reads it anew, so whatever ends it ends the access at once.
package oauth

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/outbound"
	"aktenfuchs/internal/tenancy"
)

const (
	// The paths lie below /mcp, because service workers of installed apps leave
	// that to the server, and a proxy that passes /mcp passes them too.
	pathResource  = "/mcp"
	pathAuthorize = "/mcp/authorize"
	pathConnect   = "/mcp/connect" // a page of the web app
	pathToken     = "/mcp/token"
	pathRegister  = "/mcp/register"
	pathRevoke    = "/mcp/revoke"

	resourceMetadata = "/.well-known/oauth-protected-resource"
	serverMetadata   = "/.well-known/oauth-authorization-server"
	openIDMetadata   = "/.well-known/openid-configuration"

	scopeRead = "read"
	// scopeOffline changes nothing, there is always a refresh token. Clients ask
	// for it because they need one.
	scopeOffline = "offline_access"

	fetchTimeout = 5 * time.Second
	housekeeping = time.Hour
)

// Server is the authorization server.
type Server struct {
	app     *app.App
	fetch   *http.Client   // for descriptions of apps
	fetches *httpx.Limiter // of one person
}

type object = map[string]any

// New returns the server for a.
func New(a *app.App) *Server {
	return &Server{app: a, fetch: outbound.Client(a.Config, fetchTimeout), fetches: httpx.NewLimiter(1, 20)}
}

// Register adds the routes. Without MCP_OAUTH only the list of connections
// stays, so that people can still end them.
func (s *Server) Register() {
	s.app.Handle("GET /connected-apps", s.list)
	s.app.Handle("DELETE /connected-apps/{id}", s.disconnect)
	s.app.Jobs.Every("oauth.cleanup", housekeeping, s.cleanup)
	if !s.app.Config.MCPOAuth {
		return
	}
	s.app.Handle("GET /oauth/request", s.request)
	s.app.Handle("POST /oauth/consent", s.consent)
	s.app.Handle("GET "+pathAuthorize, s.authorize, app.Absolute(), app.Public())
	// Clients ask in several places. The one with /mcp is the right one for the
	// resource, the others are guesses.
	s.open("GET", resourceMetadata, s.describeResource)
	s.open("GET", resourceMetadata+pathResource, s.describeResource)
	for _, path := range []string{serverMetadata, serverMetadata + pathResource, openIDMetadata, openIDMetadata + pathResource} {
		s.open("GET", path, s.describeServer)
	}
	s.open("POST", pathToken, s.token)
	s.open("POST", pathRegister, s.register)
	s.open("POST", pathRevoke, s.revoke)
}

// open adds a route that programs and pages of every origin may call. None of
// them looks at the session.
func (s *Server) open(method, path string, h httpx.HandlerFunc) {
	s.app.Handle(method+" "+path, func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		return h(w, r)
	}, app.Absolute(), app.Public(), app.CrossOrigin(), app.BodyLimit(maxBody))
	s.app.Handle("OPTIONS "+path, func(w http.ResponseWriter, _ *http.Request) error {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", method)
		h.Set("Access-Control-Allow-Headers", "Content-Type, MCP-Protocol-Version")
		h.Set("Access-Control-Max-Age", "86400")
		return httpx.NoContent(w)
	}, app.Absolute(), app.Public())
}

func (s *Server) address(path string) string { return s.app.Config.BaseURL + path }

// resource is the address of /mcp in the form that RFC 8707 compares.
func (s *Server) resource() string { return canonical(s.address(pathResource)) }

// canonical writes an address the way clients may write it differently.
func canonical(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if p := u.Port(); u.Scheme == "https" && p == "443" || u.Scheme == "http" && p == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	return strings.TrimRight(u.String(), "/")
}

func (s *Server) describeResource(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("Cache-Control", "public, max-age=300")
	return httpx.JSON(w, http.StatusOK, object{
		"resource":                 s.address(pathResource),
		"resource_name":            "aktenfuchs",
		"authorization_servers":    []string{s.app.Config.BaseURL},
		"scopes_supported":         []string{scopeRead},
		"bearer_methods_supported": []string{"header"},
	})
}

func (s *Server) describeServer(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("Cache-Control", "public, max-age=300")
	public := []string{"none"}
	return httpx.JSON(w, http.StatusOK, object{
		"issuer":                                         s.app.Config.BaseURL,
		"authorization_endpoint":                         s.address(pathAuthorize),
		"token_endpoint":                                 s.address(pathToken),
		"registration_endpoint":                          s.address(pathRegister),
		"revocation_endpoint":                            s.address(pathRevoke),
		"scopes_supported":                               []string{scopeRead, scopeOffline},
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          public,
		"revocation_endpoint_auth_methods_supported":     public,
		"code_challenge_methods_supported":               []string{"S256"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// failure is an error for a program, in the form of RFC 6749.
type failure struct {
	Code        string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

func fail(w http.ResponseWriter, status int, code, description string) error {
	return httpx.JSON(w, status, failure{code, description})
}

func (s *Server) tx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return s.app.DB.System(ctx, db.Auth, fn)
}

func (s *Server) cleanup(ctx context.Context) error {
	return s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, sql := range []string{
			// A moment later, see revoke.
			`delete from oauth_tokens where expires_at < now() - interval '10 minutes'`,
			// The rest of a consent whose code never came back, and connections that
			// have not been used for the life of a refresh token.
			`delete from oauth_grants g where case when connected_at is null then code_expires_at < now() - interval '1 hour'
				else not exists (select 1 from oauth_tokens t where t.grant_id = g.id and t.kind = 'refresh') end`,
			`delete from oauth_clients where coalesce(used_at + interval '180 days', created_at + interval '1 day') < now()`,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Server) metrics() *metrics.Metrics { return s.app.Metrics }

// person is who is signed in. Handle has made sure that there is somebody.
func person(ctx context.Context) tenancy.Actor {
	a, _ := tenancy.For(ctx)
	return a
}
