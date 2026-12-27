package firefly_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/firefly"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/push"
)

const token = "secret-token"

type booking struct{ id, kind, date, amount, name string }

// fake is a Firefly III that must not be written to.
type fake struct {
	*httptest.Server
	mu       sync.Mutex
	bookings []booking
	status   int
	requests int
}

func newFake(t *testing.T) *fake {
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		if r.Method != http.MethodGet || r.URL.Path != "/ff/api/v1/transactions" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if f.status != 0 {
			w.WriteHeader(f.status)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		var fit []booking
		for _, b := range f.bookings {
			if b.kind == q.Get("type") && b.date >= q.Get("start") && b.date <= q.Get("end") {
				fit = append(fit, b)
			}
		}
		const perPage = 2 // smaller than asked for, as an instance may be configured
		n, err := strconv.Atoi(q.Get("page"))
		if err != nil {
			t.Error(err)
		}
		data := []any{}
		for _, b := range fit[min(len(fit), (n-1)*perPage):min(len(fit), n*perPage)] {
			other, own := "destination_name", "source_name"
			if b.kind == "deposit" {
				other, own = own, other
			}
			data = append(data, map[string]any{"type": "transactions", "id": b.id, "attributes": map[string]any{"group_title": nil,
				"transactions": []any{map[string]any{"type": b.kind, "date": b.date + "T00:00:00+01:00", "amount": b.amount + "0000000000",
					"currency_code": "EUR", "foreign_amount": nil, "description": "Kontotext " + b.id, own: "Girokonto", other: b.name, "destination_iban": nil}}}})
		}
		w.Header().Set("Content-Type", "application/vnd.api+json")
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data, "meta": map[string]any{"pagination": map[string]any{"total_pages": (len(fit) + 1) / perPage}}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// documents stands in for the module of that name.
type documents struct{ app.Documents }

func (documents) AddLink(ctx context.Context, tx pgx.Tx, id model.ID, l model.Link) error {
	_, err := tx.Exec(ctx, `insert into links (document_id, kind, target_id, title, url) values ($1, $2, $3, $4, $5)`, id, string(l.Kind), l.TargetID, l.Title, l.URL)
	return err
}

type env struct {
	*apptest.Server
	t    *testing.T
	scan func(context.Context) error
}

var now = time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

func setup(t *testing.T, private bool) *env {
	e := &env{t: t}
	return e.start(private, firefly.RegisterAt(now, &e.scan))
}

func (e *env) start(private bool, register func(*app.App) error) *env {
	e.Server = apptest.New(e.t, apptest.Options{Jobs: true, Config: func(c *config.Config) { c.AllowPrivateHooks, c.OIDCApprovedGroup = private, "friends" }, Modules: []func(*app.App) error{
		push.Register, register, func(a *app.App) error { a.Services.SetDocuments(documents{}); return nil }}})
	return e
}

func (e *env) connect(p dbtest.Person, f *fake) {
	e.t.Helper()
	in := map[string]any{"enabled": true, "baseUrl": f.URL + "/ff/", "token": token}
	if status, code := e.As(p).JSON("PUT", "/integrations/firefly?tenant="+string(p.Tenant), in, nil); status != http.StatusOK {
		e.t.Fatal(status, code)
	}
}

func (e *env) bill(p dbtest.Person, title, date, gross, correspondent string) model.ID {
	e.t.Helper()
	id := e.Document(p.Tenant, title)
	e.Exec(`update documents set doc_date = $2, correspondent_name = $3 where id = $1`, id, date, correspondent)
	e.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', $2, 'EUR', 'ai')`, id, gross)
	return id
}

func (e *env) file(p dbtest.Person, doc model.ID) {
	e.t.Helper()
	if err := e.App.DB.Tx(e.Context(p), func(ctx context.Context, tx pgx.Tx) error {
		return e.App.Services.Notifier().DocumentFiled(ctx, tx, doc)
	}); err != nil {
		e.t.Fatal(err)
	}
	e.WaitForJobs()
}

func (e *env) links() string {
	e.t.Helper()
	return dbtest.Get[string](e.Env, `select coalesce(string_agg(d.title || '=' || l.target_id, ' ' order by d.title), '') from links l join documents d on d.id = l.document_id`)
}

func (e *env) suggested(p dbtest.Person) []firefly.Suggestion {
	e.t.Helper()
	return apptest.Get[model.Page[firefly.Suggestion]](e.As(p), "/integrations/firefly/suggestions").Items
}

func TestMatching(t *testing.T) {
	t.Parallel()
	e, f := setup(t, true), newFake(t)
	f.bookings = []booking{
		{"1", "withdrawal", "2026-03-02", "10.00", "Bäckerei"}, {"2", "withdrawal", "2026-03-03", "11.00", "Bäckerei"},
		{"3", "withdrawal", "2026-03-10", "89.90", "STADTWERKE MUSTERSTADT"},
		{"4", "withdrawal", "2026-03-05", "700.00", "Hausverwaltung Beispiel"}, {"5", "withdrawal", "2026-04-05", "700.00", "Hausverwaltung Beispiel"},
		{"6", "deposit", "2026-03-20", "25.00", "Muster Versand"}, {"7", "withdrawal", "2026-03-20", "25.00", "Muster Versand"},
	}
	anna, ben := e.User("Anna"), e.User("Ben")
	e.connect(anna, f)
	power := e.bill(anna, "Strom", "2026-03-01", "89.90", "Stadtwerke Musterstadt GmbH")
	e.ShareDocument(anna.Tenant, power, ben.Tenant, "edit")
	rent := e.bill(anna, "Miete", "2026-03-01", "700", "Hausverwaltung Beispiel")
	credit := e.bill(anna, "Gutschrift", "2026-03-15", "-25.00", "Muster Versand GmbH")
	bens := e.bill(ben, "Bens Strom", "2026-03-01", "89.90", "Stadtwerke Musterstadt")
	for _, d := range []model.ID{power, rent, credit} {
		e.file(anna, d)
	}
	e.file(ben, bens)
	if got := e.links(); got != "Gutschrift=6 Strom=3" {
		t.Errorf("links: %s", got)
	}
	// It says no more than the document does, not what the account says.
	if got := dbtest.Get[string](e.Env, `select title || ' ' || url from links where target_id = '3'`); got != "Firefly III · 2026-03-10 · 89.90 EUR "+f.URL+"/ff/transactions/show/3" {
		t.Errorf("link: %s", got)
	}

	list := e.suggested(anna)
	if len(list) != 2 || list[0].TransactionID != "4" || list[1].TransactionID != "5" || list[0].DocumentID != rent || list[0].Amount != "700.00" ||
		list[0].Counterparty != "Hausverwaltung Beispiel" || list[0].Confidence <= list[1].Confidence || list[0].URL != f.URL+"/ff/transactions/show/4" {
		t.Fatalf("suggestions: %+v", list)
	}
	path := "/integrations/firefly/suggestions/"
	if got := e.suggested(ben); len(got) != 0 {
		t.Errorf("Ben sees %+v", got)
	}
	if status, _ := e.As(ben).JSON("POST", path+string(list[0].ID)+"/accept", nil, nil); status != http.StatusNotFound {
		t.Errorf("Ben accepts: %d", status)
	}

	// Dismissed ones do not come back; with one left, the next look is certain.
	if status, _ := e.As(anna).JSON("POST", path+string(list[1].ID)+"/dismiss", nil, nil); status != http.StatusNoContent {
		t.Errorf("dismiss: %d", status)
	}
	if status, _ := e.As(anna).JSON("POST", path+string(list[0].ID)+"/accept", nil, nil); status != http.StatusNoContent {
		t.Errorf("accept: %d", status)
	}
	if status, _ := e.As(anna).JSON("POST", path+string(list[0].ID)+"/accept", nil, nil); status != http.StatusNotFound {
		t.Errorf("accept twice: %d", status)
	}
	if got := e.links(); got != "Gutschrift=6 Miete=4 Strom=3" || len(e.suggested(anna)) != 0 {
		t.Errorf("after deciding: %s, %+v", got, e.suggested(anna))
	}
	e.file(anna, rent)
	if got := e.links(); got != "Gutschrift=6 Miete=4 Strom=3" {
		t.Errorf("filed again: %s", got)
	}
}

func TestScan(t *testing.T) {
	t.Parallel()
	e, f := setup(t, true), newFake(t)
	anna := e.User("Anna")
	e.connect(anna, f)
	bill := e.bill(anna, "Strom", "2026-03-20", "89.90", "Stadtwerke")
	twin := e.bill(anna, "Zweite", "2026-03-20", "89.90", "Stadtwerke")
	e.Exec(`update documents set status = 'inbox' where id = $1`, twin)
	imported := e.bill(anna, "Import", "2026-03-20", "12.00", "Muster")
	e.Exec(`update documents set source_kind = 'import' where id = $1`, imported)
	e.bill(anna, "Alt", "2024-03-20", "13.00", "Muster")
	e.file(anna, bill)
	if got := e.links(); got != "" {
		t.Fatalf("not paid yet: %s", got)
	}
	f.mu.Lock()
	f.bookings = []booking{{"1", "withdrawal", "2026-04-02", "89.90", "Stadtwerke"}, {"2", "withdrawal", "2026-03-21", "12.00", "Muster"}, {"3", "withdrawal", "2024-03-21", "13.00", "Muster"}}
	f.mu.Unlock()
	if err := e.scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.links(); got != "Strom=1" {
		t.Errorf("after the payment: %s", got)
	}
	// One payment belongs to one document.
	e.Exec(`update documents set status = 'filed' where id = $1`, twin)
	e.file(anna, twin)
	if got := e.links(); got != "Strom=1" {
		t.Errorf("used twice: %s", got)
	}

	e.bill(anna, "Offen", "2026-04-01", "1.00", "Muster")
	for _, status := range []int{401, 500, 302} {
		f.mu.Lock()
		f.status = status
		f.mu.Unlock()
		if err := e.scan(context.Background()); err != nil {
			t.Errorf("%d: %v", status, err)
		}
		if got := dbtest.Get[string](e.Env, `select coalesce(last_error, '') from integrations`); !strings.Contains(got, strconv.Itoa(status)) || strings.Contains(got, token) {
			t.Errorf("%d: last error %q", status, got)
		}
	}
}

// The connection rests until its owner signs in again, and is not cut.
func TestStaleLogin(t *testing.T) {
	t.Parallel()
	e, f := setup(t, true), newFake(t)
	anna := e.User("Anna")
	e.connect(anna, f)
	e.WaitForJobs() // connecting starts a scan, which must not find the bill below
	f.mu.Lock()
	f.bookings = []booking{{"1", "withdrawal", "2026-04-02", "89.90", "Stadtwerke"}}
	f.mu.Unlock()
	bill := e.bill(anna, "Strom", "2026-03-20", "89.90", "Stadtwerke")
	e.ByGroup(anna, true)
	for range 2 {
		if err := e.scan(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.links(); got != "" {
		t.Errorf("while it rests: %s", got)
	}
	e.ByGroup(anna, false)
	e.file(anna, bill)
	if got := e.links(); got != "Strom=1" {
		t.Errorf("after the login: %s", got)
	}
}

func TestSuggestionsStayWithTheOwner(t *testing.T) {
	t.Parallel()
	e, f := setup(t, true), newFake(t)
	f.bookings = []booking{{"1", "withdrawal", "2026-03-05", "7.00", "Unbekannt"}}
	anna, ben := e.User("Anna"), e.User("Ben")
	e.connect(anna, f)
	e.connect(ben, f)
	doc := e.bill(anna, "Quittung", "2026-03-04", "7.00", "Eisdiele")
	e.file(anna, doc)
	if len(e.suggested(anna)) != 1 {
		t.Fatal("no suggestion")
	}
	dbtest.CheckIsolation(e.Env)
	e.Exec(`update documents set tenant_id = $2 where id = $1`, doc, ben.Tenant)
	if a, b := e.suggested(anna), e.suggested(ben); len(a)+len(b) != 0 {
		t.Errorf("after a move: Anna %+v, Ben %+v", a, b)
	}
}

// Two people, or one with two clicks, and the job decide at the same time.
func TestDecideAtTheSameTime(t *testing.T) {
	t.Parallel()
	e, f := setup(t, true), newFake(t)
	anna := e.User("Anna")
	e.connect(anna, f)
	const rounds = 8
	amount := func(round int) string { return fmt.Sprintf("%d.00", round+7) }
	for r := range rounds {
		for i, name := range []string{"Unbekannt", "Fremd", "Anders"} {
			f.bookings = append(f.bookings, booking{fmt.Sprint(r*3 + i), "withdrawal", fmt.Sprint("2026-04-0", i+5), amount(r), name})
		}
	}
	for round := range rounds {
		doc := e.bill(anna, fmt.Sprint("Quittung ", round), "2026-04-04", amount(round), "Eisdiele")
		e.file(anna, doc)
		list := e.suggested(anna)
		if len(list) != 3 {
			t.Fatalf("suggestions: %+v", list)
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := e.scan(context.Background()); err != nil {
				t.Error(err)
			}
		})
		answers := make([]int, 2)
		for i := range answers {
			wg.Go(func() {
				answers[i], _ = e.As(anna).JSON("POST", "/integrations/firefly/suggestions/"+string(list[i].ID)+"/accept", nil, nil)
			})
		}
		wg.Wait()
		if slices.Sort(answers); !slices.Equal(answers, []int{http.StatusNoContent, http.StatusNotFound}) {
			t.Errorf("round %d: answers %v", round, answers)
		}
		if n := dbtest.Get[int](e.Env, `select count(*) from links where document_id = $1`, doc); n != 1 {
			t.Errorf("round %d: %d links", round, n)
		}
		if left := e.suggested(anna); len(left) != 0 {
			t.Errorf("round %d: left %+v", round, left)
		}
	}
	if got := dbtest.Get[string](e.Env, `select coalesce(last_error, '') from integrations`); got != "" {
		t.Error(got)
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	e := setup(t, false)
	anna, ben := e.User("Anna"), e.User("Ben")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "editor", "active")
	path := "/integrations/firefly?tenant=" + string(firm)
	if got := apptest.Get[model.Firefly](e.As(anna), path); got != (model.Firefly{}) {
		t.Errorf("at first: %+v", got)
	}
	put := func(p dbtest.Person, enabled bool, url, token string) (int, model.Firefly) {
		var out model.Firefly
		status, _ := e.As(p).JSON("PUT", path, map[string]any{"enabled": enabled, "baseUrl": url, "token": token}, &out)
		return status, out
	}
	const url = "https://money.example.org"
	check := func(name string, status int, got model.Firefly, wantStatus int, want string) {
		t.Helper()
		if s := fmt.Sprintf("%v %s %v", got.Enabled, got.BaseURL, got.HasToken); status != wantStatus || (status == 200 && s != want) || got.Token != "" {
			t.Errorf("%s: %d %s", name, status, s)
		}
	}
	status, got := put(anna, true, url, "")
	check("no token", status, got, 422, "")
	status, got = put(anna, true, url+"/", "abc")
	check("on", status, got, 200, "true "+url+" true")
	status, got = put(anna, true, url, "")
	check("token stays", status, got, 200, "true "+url+" true")
	status, got = put(anna, true, "https://evil.example.org", "")
	check("the token goes nowhere else", status, got, 422, "")
	status, got = put(anna, false, "https://evil.example.org", "")
	check("nor by a detour", status, got, 200, "false https://evil.example.org false")
	for _, bad := range []string{"", "http://money.example.org", "https://192.168.1.2", "https://localhost:8080", "nonsense", url + "?x=1"} {
		status, got = put(anna, true, bad, "abc")
		check(bad, status, got, 422, "")
	}
	status, got = put(ben, true, url, "abc")
	check("editor", status, got, 403, "")
	if status, _ := e.As(ben).JSON("GET", "/integrations/firefly?tenant="+string(anna.Tenant), nil, nil); status != http.StatusNotFound {
		t.Errorf("foreign: %d", status)
	}
	if status, _ := e.As(anna).JSON("GET", "/integrations/firefly", nil, nil); status != http.StatusBadRequest {
		t.Errorf("without tenant: %d", status)
	}
}

// The one who entered the token answers for it.
func TestCreatorLeaves(t *testing.T) {
	t.Parallel()
	e, f := setup(t, true), newFake(t)
	f.bookings = []booking{{"1", "withdrawal", "2026-03-21", "12.00", "Muster"}}
	anna, ben := e.User("Anna"), e.User("Ben")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "admin", "active")
	path := "/integrations/firefly?tenant=" + string(firm)
	put := func(p dbtest.Person, token string) (int, model.Firefly) {
		var out model.Firefly
		status, _ := e.As(p).JSON("PUT", path, map[string]any{"enabled": true, "baseUrl": f.URL + "/ff", "token": token}, &out)
		return status, out
	}
	if status, got := put(anna, token); status != 200 || got.CreatedBy == nil || got.CreatedBy.Name != "Anna" {
		t.Fatalf("%d %+v", status, got)
	}
	if status, got := put(ben, ""); status != 200 || got.CreatedBy == nil || got.CreatedBy.Name != "Anna" {
		t.Errorf("Ben changes something: %d %+v", status, got.CreatedBy)
	}
	e.Exec(`update memberships set role = 'editor' where tenant_id = $1 and user_id = $2`, firm, anna.ID)
	if got := apptest.Get[model.Firefly](e.As(ben), path); got.Enabled || got.HasToken || got.CreatedBy == nil || got.CreatedBy.Name != "Anna" {
		t.Errorf("after the end: %+v", got)
	}
	if status, _ := put(ben, ""); status != http.StatusUnprocessableEntity {
		t.Errorf("Anna's token is used on: %d", status)
	}
	if got := dbtest.Get[string](e.Env, `select string_agg(action || ' ' || actor_name || ' ' || coalesce(detail->>'newToken', ''), ', ' order by at, id) from audit_log where action like 'integration%'`); got != "integration_changed Anna true, integration_changed Ben false, integration_disabled  " {
		t.Errorf("audit: %q", got)
	}
	if got := dbtest.Get[string](e.Env, `select string_agg((payload->>'user') || (payload->>'text'), ' ') from jobs where kind = 'push.send'`); got != string(ben.ID)+"integration_off" {
		t.Errorf("told: %s", got)
	}

	if status, got := put(ben, token); status != 200 || got.CreatedBy == nil || got.CreatedBy.Name != "Ben" {
		t.Errorf("Ben takes over: %d %+v", status, got)
	}
	// Without a trigger: settings that were made while the right was lost.
	doc := e.bill(dbtest.Person{Tenant: firm}, "Rechnung", "2026-03-20", "12.00", "Muster")
	e.Exec(`update integrations set created_by = $1`, anna.ID)
	before := f.requests
	e.file(ben, doc)
	if err := e.scan(context.Background()); err != nil || f.requests != before || e.links() != "" {
		t.Errorf("used on: %v, %d requests, links %s", err, f.requests-before, e.links())
	}
}

// One Firefly III without end or without answer must not harm the others.
func TestBudget(t *testing.T) {
	t.Parallel()
	entry := `{"id":"%d","attributes":{"transactions":[{"type":"withdrawal","date":"2026-03-21T00:00:00Z","amount":"%s","currency_code":"EUR","description":"%s","destination_name":"Muster"}]}}`
	for name, x := range map[string]struct {
		answer func(w http.ResponseWriter, r *http.Request, n int)
		reason string
	}{
		"endless pages": {func(w http.ResponseWriter, _ *http.Request, n int) {
			amount := "1.00"
			if n == 1 {
				amount = "12.00" // clear, as far as one can see
			}
			_, _ = fmt.Fprintf(w, `{"data":[`+entry+`],"meta":{"pagination":{"total_pages":1000000}}}`, n, amount, "x")
		}, "more than"},
		"large pages": {func(w http.ResponseWriter, _ *http.Request, n int) {
			_, _ = fmt.Fprintf(w, `{"data":[`+entry+`],"meta":{"pagination":{"total_pages":1000000}}}`, n, "12.00", strings.Repeat("x", 100_000))
		}, "more than"},
		"many small values": {func(w http.ResponseWriter, _ *http.Request, _ int) {
			_, _ = fmt.Fprint(w, `{"data":[{}`+strings.Repeat(",{}", 250_000)+`]}`)
		}, "more than"},
		"no answer": {func(_ http.ResponseWriter, r *http.Request, _ int) {
			<-r.Context().Done()
		}, "in time"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &env{t: t}
			e.start(true, firefly.RegisterWith(now, &e.scan, 3*time.Second, 20, 1<<20))
			var requests atomic.Int64
			bad := &fake{Server: httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				x.answer(w, r, int(requests.Add(1)))
			}))}
			t.Cleanup(bad.Close)
			good := newFake(t)
			good.bookings = []booking{{"1", "withdrawal", "2026-03-21", "12.00", "Muster"}}
			anna, ben := e.User("Anna"), e.User("Ben") // Anna's tenant comes first
			e.connect(anna, bad)
			e.connect(ben, good)
			e.bill(anna, "Annas", "2026-03-20", "12.00", "Muster")
			e.bill(ben, "Bens", "2026-03-20", "12.00", "Muster")
			start := time.Now()
			if err := e.scan(context.Background()); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took > 15*time.Second {
				t.Errorf("it took %v", took)
			}
			if got := e.links(); got != "Bens=1" {
				t.Errorf("links: %s", got)
			}
			if got := dbtest.Get[string](e.Env, `select coalesce(last_error, '') from integrations where tenant_id = $1`, anna.Tenant); !strings.Contains(got, x.reason) {
				t.Errorf("last error %q", got)
			}
			if n := requests.Load(); n > 50 { // the periodic look at the start may double them
				t.Errorf("%d requests", n)
			}
		})
	}
}

// Jobs of a tenant with a slow server leave time for the others.
func TestSlowServerWaits(t *testing.T) {
	t.Parallel()
	e := &env{t: t}
	e.start(true, firefly.RegisterWith(now, &e.scan, 3*time.Second, 100, 1<<20))
	var requests atomic.Int64
	slow := &fake{Server: httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		time.Sleep(150 * time.Millisecond)
		_, _ = fmt.Fprint(w, `{"data":[]}`)
	}))}
	t.Cleanup(slow.Close)
	anna := e.User("Anna")
	e.connect(anna, slow)
	one, two := e.bill(anna, "Eins", "2026-03-20", "12.00", "Muster"), e.bill(anna, "Zwei", "2026-03-20", "13.00", "Muster")
	e.file(anna, one)
	if wait := dbtest.Get[float64](e.Env, `select extract(epoch from busy_until - updated_at)::float8 from integrations`); wait < 0.4 {
		t.Fatalf("pause of %v s", wait)
	}
	e.Exec(`update integrations set busy_until = now() + interval '1 hour'`)
	before := requests.Load() // the periodic look at the start may be among them
	e.file(anna, two)
	if n := requests.Load() - before; n != 0 {
		t.Errorf("%d requests", n)
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from jobs where kind = 'firefly.match' and state = 'queued' and attempts = 0 and run_at > now() + interval '50 minutes'`); n != 1 {
		t.Errorf("%d jobs wait", n)
	}
}
