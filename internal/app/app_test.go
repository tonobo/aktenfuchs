package app_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

func read(t *testing.T, r *http.Response) string {
	t.Helper()
	defer func() { _ = r.Body.Close() }()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func serve(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestMe(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna := s.User("Anna")
	group := s.Tenant("virtual", "Eltern")
	s.Member(group, anna.ID, "viewer", "pending")
	doc := s.Document(anna.Tenant, "Brief")
	s.Exec(`update documents set status = 'inbox' where id = $1`, doc)
	c := s.As(anna)

	me := apptest.Get[model.Me](c, "/me")
	if me.InboxCount != 1 || len(me.Tenants) != 1 || len(me.Invitations) != 1 || me.Invitations[0].ID != group || me.Invitations[0].Role != nil ||
		!me.Features.Push || me.Features.VAPIDPublicKey == "" || me.Features.AI {
		t.Errorf("me = %+v", me)
	}
	if st, _ := c.JSON("PATCH", "/me", map[string]string{"theme": "dark", "locale": "en"}, &me); st != 200 || me.User.Theme != "dark" || me.User.Name != "Anna" {
		t.Errorf("patch: %d %+v", st, me.User)
	}
	if st, code := c.JSON("PATCH", "/me", map[string]string{"theme": "pink"}, nil); st != 422 || code != "unprocessable" {
		t.Errorf("bad theme: %d %s", st, code)
	}
	if st, _ := c.JSON("PATCH", "/me", map[string]any{"isAdmin": true}, nil); st != 400 {
		t.Errorf("unknown field: %d", st)
	}
	if st, _ := s.Anonymous().JSON("GET", "/me", nil, nil); st != 401 {
		t.Errorf("anonymous: %d", st)
	}
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		a.Handle("GET /empty", func(w http.ResponseWriter, _ *http.Request) error {
			return httpx.JSON(w, 200, model.Page[model.Tag]{})
		}, app.Public())
		a.Handle("GET /missing", func(http.ResponseWriter, *http.Request) error { return pgx.ErrNoRows }, app.Public())
		a.Handle("GET /broken", func(http.ResponseWriter, *http.Request) error { return errors.New("secret detail") }, app.Public())
		a.Handle("GET /panic", func(http.ResponseWriter, *http.Request) error { panic("secret detail") }, app.Public())
		a.Handle("POST /small", func(w http.ResponseWriter, r *http.Request) error {
			if _, err := httpx.Decode[string](r); err != nil {
				return err
			}
			return httpx.NoContent(w)
		}, app.Public(), app.BodyLimit(10))
		a.Handle("POST /mcp", func(w http.ResponseWriter, _ *http.Request) error { return httpx.NoContent(w) }, app.Absolute(), app.BearerToken(func(_ http.ResponseWriter, r *http.Request) (tenancy.Actor, error) { return a.Auth.TokenActor(r) }))
		a.Handle("GET /service", func(_ http.ResponseWriter, r *http.Request) error {
			_, err := a.Services.Searcher().Search(r.Context(), model.SearchRequest{})
			return err
		}, app.Public())
		return nil
	}}})
	c := s.Anonymous()
	if body := read(t, c.Request("GET", "/empty", nil, nil)); body != `{"items":[],"nextCursor":null,"total":0}`+"\n" {
		t.Errorf("empty list: %s", body)
	}
	for path, want := range map[string]string{"/missing": "404 not_found", "/broken": "500 internal", "/panic": "500 internal",
		"/nowhere": "404 not_found", "/service": "503 unavailable", "/admin/users": "401 unauthorized"} {
		r := c.Request("GET", path, nil, nil)
		body := read(t, r)
		if status, code, _ := strings.Cut(want, " "); !strings.HasPrefix(r.Status, status) || !strings.Contains(body, `"`+code+`"`) || strings.Contains(body, "secret") {
			t.Errorf("%s: %s %s", path, r.Status, body)
		}
	}
	if st, _ := s.As(s.User("Anna")).JSON("GET", "/admin/users", nil, nil); st != 403 {
		t.Errorf("admin route as user: %d", st)
	}
	if st, _ := c.JSON("POST", "/small", strings.Repeat("x", 20), nil); st != 413 {
		t.Errorf("large body: %d", st)
	}
	r := c.Raw("POST", "/mcp", nil, nil)
	_ = read(t, r)
	if r.StatusCode != 401 {
		t.Errorf("token route: %d", r.StatusCode)
	}
	foreign := http.Header{"Origin": {"https://evil.example.com"}, "Sec-Fetch-Site": {"cross-site"}}
	r = c.Request("POST", "/auth/logout", nil, foreign)
	if body := read(t, r); r.StatusCode != 403 || !strings.Contains(body, "forbidden") {
		t.Errorf("cross-site: %d %s", r.StatusCode, body)
	}
	r = c.Raw("POST", "/share-target", strings.NewReader("x"), foreign)
	_ = read(t, r)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/upload?incoming=failed" {
		t.Errorf("share target: %d %v", r.StatusCode, r.Header)
	}
	r = c.Raw("GET", "/healthz", nil, nil)
	_ = read(t, r)
	csp := r.Header.Get("Content-Security-Policy")
	if r.StatusCode != 200 || r.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(csp, "script-src 'self' 'wasm-unsafe-eval';") {
		t.Errorf("health: %d %v", r.StatusCode, r.Header)
	}
	if r = c.Raw("GET", "/readyz", nil, nil); read(t, r) != "ok\n" {
		t.Errorf("ready: %d", r.StatusCode)
	}
}

func TestMistakesInRegisterAreReported(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	h := func(http.ResponseWriter, *http.Request) error { return nil }
	s.App.Handle("GET /me", h)
	s.App.Handle("/no-method", h)
	if err := s.App.Err(); err == nil || !strings.Contains(err.Error(), "GET /api/v1/me") || !strings.Contains(err.Error(), "/no-method") {
		t.Errorf("err = %v", err)
	}
}

func TestUserInterface(t *testing.T) {
	t.Parallel()
	h := app.SPA(fstest.MapFS{"index.html": {Data: []byte("<app>")}, "assets/a-1.js": {Data: []byte("js")}, "sw.js": {Data: []byte("sw")},
		"theme.js": {Data: []byte("theme")}, "manifest.webmanifest": {Data: []byte("{}")}, ".gitkeep": {}})
	for _, tc := range []struct {
		path, body, cache, mime string
		status                  int
	}{
		{"/", "<app>", "no-cache", "text/html", 200},
		{"/documents/1", "<app>", "no-cache", "text/html", 200},
		{"/index.html", "<app>", "no-cache", "text/html", 200},
		{"/mcp/connect", "<app>", "no-cache", "text/html", 200},
		{"/.well-known/oauth-protected-resource", "404 page not found\n", "", "text/plain", 404},
		{"/.well-known", "404 page not found\n", "", "text/plain", 404},
		{"/sw.js", "sw", "no-cache", "text/javascript", 200},
		{"/theme.js", "theme", "no-cache", "text/javascript", 200},
		{"/manifest.webmanifest", "{}", "no-cache", "application/manifest+json", 200},
		{"/assets/a-1.js", "js", "immutable", "text/javascript", 200},
		{"/assets/old.js", "", "", "", 404},
		{"/../../etc/passwd", "<app>", "no-cache", "text/html", 200},
	} {
		w := serve(h, tc.path)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) || !strings.Contains(w.Header().Get("Cache-Control"), tc.cache) ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), tc.mime) {
			t.Errorf("%s: %d %q %v", tc.path, w.Code, w.Body, w.Header())
		}
	}
	if w := serve(app.SPA(fstest.MapFS{".gitkeep": {}}), "/"); w.Code != 404 || !strings.Contains(w.Body.String(), "npm") {
		t.Errorf("without a build: %d %s", w.Code, w.Body)
	}
}

func TestEventStream(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Events: true})
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := s.Document(anna.Tenant, "Brief")
	open := func(p dbtest.Person) (*bufio.Reader, func()) {
		r := s.As(p).Request("GET", "/events", nil, nil)
		if r.StatusCode != 200 || r.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("stream: %d %v", r.StatusCode, r.Header)
		}
		closeBody := func() { _ = r.Body.Close() }
		late := time.AfterFunc(20*time.Second, closeBody) // a missing event fails the test instead of hanging
		return bufio.NewReader(r.Body), func() { late.Stop(); closeBody() }
	}
	next := func(r *bufio.Reader) string {
		var lines []string
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if l = strings.TrimSpace(l); l == "" {
				return strings.Join(lines, " ")
			}
			lines = append(lines, l)
		}
	}
	a, closeA := open(anna)
	defer closeA()
	b, closeB := open(ben)
	defer closeB()
	if e := next(a) + next(b); e != strings.Repeat(`event: inbox data: {"count":0}`, 2) {
		t.Errorf("first events: %s", e)
	}
	time.Sleep(1200 * time.Millisecond) // the hub skips what was there before its first poll
	publish := func(as dbtest.Person, d model.ID) {
		if err := s.DB.Tx(s.Context(as), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update documents set status = 'inbox' where id = $1`, d); err != nil {
				return err
			}
			return events.PublishDocument(ctx, tx, d)
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish(anna, doc)
	if e := next(a); !strings.HasPrefix(e, "event: document ") || !strings.Contains(e, string(doc)) || !strings.Contains(e, `"inbox"`) {
		t.Errorf("event: %s", e)
	}
	if e := next(a); e != `event: inbox data: {"count":1}` {
		t.Errorf("event: %s", e)
	}
	// Ben's first event is his own document, not Anna's.
	own := s.Document(ben.Tenant, "Bens Brief")
	publish(ben, own)
	if e := next(b); !strings.Contains(e, string(own)) {
		t.Errorf("Ben got %s", e)
	}
}

func TestJobsAPI(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna, ben := s.User("Anna"), s.User("Ben")
	for range 3 {
		s.Exec(`insert into jobs (kind, tenant_id, state, attempts, last_error) values ('process', $1, 'dead', 8, 'boom')`, anna.Tenant)
	}
	c := s.As(anna)
	first := apptest.Get[model.Page[model.Job]](c, "/jobs?state=dead&limit=2")
	if len(first.Items) != 2 || first.Total != 3 || first.NextCursor == nil || first.Items[0].Error != "boom" {
		t.Fatalf("page = %+v", first)
	}
	second := apptest.Get[model.Page[model.Job]](c, "/jobs?state=dead&limit=2&cursor="+*first.NextCursor)
	if len(second.Items) != 1 || second.NextCursor != nil || second.Items[0].ID == first.Items[0].ID || second.Items[0].ID == first.Items[1].ID {
		t.Errorf("second page = %+v", second)
	}
	path := "/jobs/" + string(first.Items[0].ID) + "/retry"
	if st, _ := s.As(ben).JSON("POST", path, nil, nil); st != 404 {
		t.Errorf("foreign job: %d", st)
	}
	var job model.Job
	if st, _ := c.JSON("POST", path, nil, &job); st != 200 || job.State != model.JobQueued || job.Attempts != 0 {
		t.Errorf("retry: %d %+v", st, job)
	}
	if st, _ := c.JSON("GET", "/jobs?cursor=x", nil, nil); st != 400 {
		t.Errorf("bad cursor: %d", st)
	}
}

func TestPDFPasswords(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna, ben := s.User("Anna"), s.User("Ben")
	c := s.As(anna)
	in := map[string]string{"tenantId": string(anna.Tenant), "label": "Gehalt", "password": "geheim"}
	var p model.PDFPassword
	if st, _ := c.JSON("POST", "/pdf-passwords", in, &p); st != 201 || p.Label != "Gehalt" || p.CreatedAt.IsZero() {
		t.Fatalf("add: %d %+v", st, p)
	}
	if st, _ := s.As(ben).JSON("POST", "/pdf-passwords", in, nil); st != 403 {
		t.Errorf("foreign tenant: %d", st)
	}
	if body := read(t, c.Request("GET", "/pdf-passwords", nil, nil)); strings.Contains(body, "geheim") || !strings.Contains(body, "Gehalt") {
		t.Errorf("list: %s", body)
	}
	if raw := dbtest.Get[[]byte](s.Env, `select secret from pdf_passwords`); strings.Contains(string(raw), "geheim") {
		t.Error("stored in the clear")
	}
	if got, err := s.App.PDFPasswords(s.AsTenant(anna.Tenant), anna.Tenant, ""); err != nil || len(got) != 1 || got[0] != "geheim" {
		t.Errorf("for the worker: %v %v", got, err)
	}
	if st, _ := s.As(ben).JSON("DELETE", "/pdf-passwords/"+string(p.ID), nil, nil); st != 404 {
		t.Errorf("foreign delete: %d", st)
	}
	if st, _ := c.JSON("DELETE", "/pdf-passwords/"+string(p.ID), nil, nil); st != 204 {
		t.Errorf("delete: %d", st)
	}
}

func TestAdmin(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	root := s.User("Root")
	s.Exec(`update users set is_admin = true where id = $1`, root.ID)
	s.Document(s.User("Anna").Tenant, "Geheim")
	c := s.As(root)
	var u model.AdminUser
	if st, _ := c.JSON("POST", "/admin/users", map[string]any{"name": "Ben", "email": "ben@example.org", "password": "long enough"}, &u); st != 201 || !u.HasLocal || u.TenantID == "" {
		t.Fatalf("add: %d %+v", st, u)
	}
	if st, _ := c.JSON("PATCH", "/admin/users/"+string(u.ID), map[string]any{"disabled": true}, &u); st != 200 || !u.Disabled || u.Name != "Ben" {
		t.Errorf("disable: %d %+v", st, u)
	}
	if st, _ := c.JSON("PATCH", "/admin/users/"+string(model.NewID()), map[string]any{"disabled": true}, nil); st != 404 {
		t.Errorf("unknown user: %d", st)
	}
	if n := apptest.Get[model.Page[model.AdminUser]](c, "/admin/users").Total; n != 3 {
		t.Errorf("%d users", n)
	}
	status := apptest.Get[model.AdminStatus](c, "/admin/status")
	if status.Documents["filed"] != 1 || status.OCRProvider != "tesseract" {
		t.Errorf("status = %+v", status)
	}
	// The admin manages the instance, not Anna's documents.
	var n int
	if err := s.DB.Tx(s.Context(root), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) from documents`).Scan(&n)
	}); err != nil || n != 0 {
		t.Errorf("the admin sees %d documents, err %v", n, err)
	}
}

func TestServeStopsCleanly(t *testing.T) {
	t.Parallel()
	started, finished := make(chan struct{}), make(chan struct{})
	again := make(chan struct{})
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		a.Jobs.Handle("slow", jobs.HandlerOpts{}, func(ctx context.Context, _ jobs.Job) error {
			close(started)
			time.Sleep(300 * time.Millisecond)
			close(finished)
			return ctx.Err()
		})
		runs := 0
		a.Background(app.RoleIngest, "flaky", func(ctx context.Context) error {
			if runs++; runs == 1 {
				return errors.New("starts again")
			}
			close(again)
			<-ctx.Done()
			return nil
		})
		return nil
	}}})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	addr, done := make(chan net.Addr, 1), make(chan error, 1)
	go func() {
		done <- s.App.Serve(ctx, []app.Role{app.RoleWeb, app.RoleWorker, app.RoleIngest}, func(a net.Addr) { addr <- a })
	}()
	r, err := http.Get("http://" + (<-addr).String() + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	if body := read(t, r); body != "ok\n" {
		t.Errorf("ready: %s", body)
	}
	<-again
	anna := s.User("Anna")
	if err := s.DB.Tx(s.Context(anna), func(ctx context.Context, tx pgx.Tx) error {
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: "slow", Tenant: anna.Tenant})
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	stop()
	if err := <-done; err != nil {
		t.Errorf("serve: %v", err)
	}
	select {
	case <-finished:
	default:
		t.Error("the running job was cut off")
	}
	if st := dbtest.Get[string](s.Env, `select state from jobs`); st != "done" {
		t.Errorf("job is %s", st)
	}
}

// During an update the new version starts before the migration has ended.
func TestServeWaitsForTheSchema(t *testing.T) {
	t.Parallel()
	works := make(chan struct{})
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		a.Background(app.RoleIngest, "work", func(ctx context.Context) error { close(works); <-ctx.Done(); return nil })
		return nil
	}}})
	s.Exec(`create table late as select * from schema_migrations order by name desc limit 1`)
	s.Exec(`delete from schema_migrations where name in (select name from late)`)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	addr, done := make(chan net.Addr, 1), make(chan error, 1)
	go func() {
		done <- s.App.Serve(ctx, []app.Role{app.RoleWeb, app.RoleIngest}, func(a net.Addr) { addr <- a })
	}()
	url := "http://" + (<-addr).String()
	ready := func(path string) int {
		r, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = read(t, r)
		return r.StatusCode
	}
	if live, ok := ready("/healthz"), ready("/readyz"); live != http.StatusOK || ok != http.StatusServiceUnavailable {
		t.Errorf("before the migration: healthz %d, readyz %d", live, ok)
	}
	select {
	case <-works:
		t.Error("it works on the old schema")
	case <-time.After(300 * time.Millisecond):
	}
	s.Exec(`insert into schema_migrations select * from late`)
	<-works
	if n := ready("/readyz"); n != http.StatusOK {
		t.Errorf("after the migration: %d", n)
	}
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestParseRoles(t *testing.T) {
	t.Parallel()
	if r, err := app.ParseRoles("web, worker,web"); err != nil || len(r) != 2 {
		t.Errorf("%v %v", r, err)
	}
	if _, err := app.ParseRoles("web,cook"); err == nil {
		t.Error("unknown role accepted")
	}
}

func TestTooManyRequests(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		a.Handle("GET /open", func(w http.ResponseWriter, _ *http.Request) error { return httpx.NoContent(w) }, app.Public())
		return nil
	}}})
	c, limited := s.Anonymous(), false
	for range 400 {
		if st, _ := c.JSON("GET", "/open", nil, nil); st == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Error("public routes have no limit")
	}
	if st, _ := s.As(s.User("Anna")).JSON("GET", "/me", nil, nil); st != 200 {
		t.Errorf("a person at the same address: %d", st)
	}
}

func TestSlowBodies(t *testing.T) {
	t.Parallel()
	const timeout = 300 * time.Millisecond
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		app.SetBodyTimeout(a, timeout)
		a.Handle("POST /small", func(w http.ResponseWriter, r *http.Request) error {
			if _, err := io.ReadAll(r.Body); err != nil {
				return err
			}
			// Work that takes longer than the body may is no reason to give up.
			select {
			case <-r.Context().Done():
				return r.Context().Err()
			case <-time.After(2 * timeout):
				return httpx.NoContent(w)
			}
		}, app.Public())
		return nil
	}}})
	if st, _ := s.Anonymous().JSON("POST", "/small", map[string]string{"a": "b"}, nil); st != http.StatusNoContent {
		t.Errorf("quick body, slow work: %d", st)
	}
	conn, err := net.Dial("tcp", strings.TrimPrefix(s.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "POST /api/v1/small HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nabc"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(conn); err != nil { // ends only when the server closes
		t.Errorf("the server waits for a body that never comes: %v", err)
	}
}

// The page that lets an app in must not be shown inside of another page.
func TestConsentPageIsAlone(t *testing.T) {
	t.Parallel()
	h := app.SPA(fstest.MapFS{"index.html": {Data: []byte("<app>")}})
	for path, alone := range map[string]bool{"/mcp/connect": true, "/inbox": false} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		got := strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") && w.Header().Get("X-Frame-Options") == "DENY"
		if got != alone {
			t.Errorf("%s: %v", path, w.Header())
		}
	}
}

// Wrong tokens are stopped before the database, but one who sends them does not
// shut out others from the same address.
func TestWrongTokens(t *testing.T) {
	t.Parallel()
	asked := 0
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		a.Handle("POST /programs", func(w http.ResponseWriter, _ *http.Request) error { return httpx.NoContent(w) }, app.BearerToken(func(_ http.ResponseWriter, r *http.Request) (tenancy.Actor, error) {
			asked++
			if r.Header.Get("Authorization") != "Bearer right" {
				return tenancy.Actor{}, httpx.ErrUnauthorized
			}
			return tenancy.Actor{UserID: "x"}, nil
		}))
		return nil
	}}})
	send := func(token string) int {
		h := http.Header{}
		if token != "" {
			h.Set("Authorization", "Bearer "+token)
		}
		resp := s.Anonymous().Request("POST", "/programs", nil, h)
		_ = read(t, resp)
		return resp.StatusCode
	}
	if status := send("right"); status != http.StatusNoContent {
		t.Fatal(status)
	}
	last := 0
	for range 200 {
		last = send("wrong")
	}
	if last != http.StatusTooManyRequests || asked > 100 {
		t.Errorf("%d, looked up %d", last, asked)
	}
	if a, b := send("right"), send(""); a != http.StatusNoContent || b != http.StatusUnauthorized {
		t.Errorf("the right one: %d, without: %d", a, b)
	}
}
