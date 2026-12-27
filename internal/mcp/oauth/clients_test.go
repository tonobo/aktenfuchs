package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
)

func TestDescriptionsOfApps(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		redirects := `["http://localhost/callback","http://127.0.0.1/callback"]`
		id := srv.URL + r.URL.Path
		switch r.URL.Path {
		case "/other":
			id = "https://claude.example/client"
		case "/script":
			redirects = `["javascript:alert(1)"]`
		case "/html":
			w.Header().Set("Content-Type", "text/html")
		case "/moved":
			http.Redirect(w, r, "/app/client", http.StatusFound)
			return
		case "/large":
			redirects = `["https://x.example/` + strings.Repeat("x", 20<<10) + `"]`
		}
		w.Header().Set("Cache-Control", "public, max-age=600")
		_, _ = w.Write([]byte(`{"client_id":"` + id + `","client_name":"Claude Code","redirect_uris":` + redirects +
			`,"grant_types":["authorization_code","refresh_token","urn:ietf:params:oauth:grant-type:jwt-bearer"],"token_endpoint_auth_method":"none"}`))
	}))
	t.Cleanup(srv.Close)
	local := &config.Config{AllowPrivateHooks: true}
	s := &Server{app: &app.App{Config: local}, fetch: srv.Client()}
	s.fetch.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c, fresh, err := s.read(context.Background(), srv.URL+"/app/client")
	if err != nil || !c.document || c.name != "Claude Code" || fresh != 10*time.Minute || !c.allows("http://localhost:4711/callback") || c.allows("http://localhost:4711/x") {
		t.Errorf("%+v %v %v", c, fresh, err)
	}
	for _, path := range []string{"/other", "/script", "/html", "/moved", "/large", "", "/", "/a/../app/client", "/app/client#x"} {
		if c, _, err := s.read(context.Background(), srv.URL+path); err == nil {
			t.Errorf("%s: %+v", path, c)
		}
	}
	if _, _, err := s.read(context.Background(), strings.Replace(srv.URL, "https", "http", 1)+"/app/client"); err == nil {
		t.Error("http is accepted")
	}
	// As in production: nothing on this machine or in its network.
	guarded := New(&app.App{Config: &config.Config{}})
	for _, id := range []string{srv.URL + "/app/client", "https://localhost/app", "https://10.0.0.1/app", "https://169.254.169.254/latest/meta-data", "https://[::1]/app"} {
		if _, _, err := guarded.read(context.Background(), id); err == nil {
			t.Errorf("%s is fetched", id)
		}
	}
}

func TestLifetime(t *testing.T) {
	t.Parallel()
	for control, want := range map[string]time.Duration{"": usualFresh, "no-store": minFresh, "max-age=1": minFresh, "public, max-age=7200": 2 * time.Hour,
		"max-age=99999999": maxFresh, "max-age=-5": minFresh, "max-age=x": usualFresh} {
		if got := lifetime(control); got != want {
			t.Errorf("%q: %v", control, got)
		}
	}
}
