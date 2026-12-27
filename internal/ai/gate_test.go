package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

func (w *world) caps(user, total any) {
	w.Exec(`update ai_settings set user_cap = $1::text::numeric, total_cap = $2::text::numeric`, user, total)
}

func (w *world) ownCap(p dbtest.Person, limit any) {
	w.Exec(`insert into ai_user_caps values ($1, $2::text::numeric) on conflict (user_id) do update set cap = excluded.cap`, p.ID, limit)
}

// spent books cost of this month, or of another time.
func (w *world) spent(p dbtest.Person, eur string, at string) {
	w.Exec(`insert into ai_usage (tenant_id, provider, model, operation, purpose, payer_id, cost, cost_eur, at)
		values ($1, 'hetzner', 'm', 'chat', 'chat', $2, $3::text::numeric, $3::text::numeric, `+at+`)`, p.Tenant, p.ID, eur)
}

func (w *world) held() int {
	return dbtest.Get[int](w.Env, `select count(*) from ai_reservations where eur > 0`)
}

func none() model.AIScope { return model.AIScope{NoDocuments: true} }

func TestWhoPays(t *testing.T) {
	t.Parallel()
	w := setup(t)
	child, firm := w.Tenant("person", "Carl"), w.Tenant("business", "Firma")
	w.Member(child, w.ben.ID, "admin", "active")
	w.Member(child, w.anna.ID, "admin", "active")
	w.Exec(`update memberships set created_at = now() - interval '1 day' where tenant_id = $1 and user_id = $2`, child, w.anna.ID)
	mine, theirs, business := w.Document(w.anna.Tenant, "Eins"), w.Document(child, "Zwei"), w.Document(firm, "Drei")

	pays := func(name string, want model.ID, purpose string, fn func() error) {
		t.Helper()
		w.Exec(`delete from ai_usage`)
		if err := fn(); err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		got := dbtest.Get[string](w.Env, `select string_agg(distinct coalesce(payer_id::text, 'nobody') || ' ' || purpose, ', ') from ai_usage where cost_eur > 0`)
		if want == "" {
			want = "nobody"
		}
		if got != string(want)+" "+purpose {
			t.Errorf("%s: %s, want %s %s", name, got, want, purpose)
		}
	}
	embed := func(ctx context.Context, s model.AIScope) error {
		_, err := w.ai.Embed(ctx, model.EmbedRequest{Scope: s, Texts: []string{secret}})
		return err
	}
	job := func(tenant, doc model.ID) func() error {
		return func() error {
			_, err := w.extract(w.AsTenant(tenant), model.AIScope{Docs: []model.ID{doc}, Tenant: tenant})
			return errors.Join(err, embed(w.AsTenant(tenant), docs(doc)))
		}
	}
	pays("a question about a document of somebody else", w.ben.ID, "chat", func() error { return w.chat(w.Context(w.ben), docs(theirs)) })
	pays("a search", w.ben.ID, "search", func() error { return embed(w.Context(w.ben), none()) })
	pays("an own document", w.anna.ID, "document", job(w.anna.Tenant, mine))
	pays("a child: the first admin", w.anna.ID, "document", job(child, theirs))
	pays("a business without an admin", "", "document", job(firm, business))
	w.Exec(`update users set ai_allowed = false where id = $1`, w.anna.ID)
	pays("a child: the admin who may", w.ben.ID, "document", job(child, theirs))
	w.Exec(`update users set ai_allowed = true, access_until = now() where id = $1`, w.anna.ID)
	pays("a child: not somebody whose login is too old", w.ben.ID, "document", job(child, theirs))
	w.Exec(`update users set disabled_at = now(), access_until = null where id = $1`, w.anna.ID)
	pays("a child: not somebody who was disabled", w.ben.ID, "document", job(child, theirs))
	if n := w.held(); n != 0 {
		t.Errorf("%d reservations are left", n)
	}
}

func TestPermission(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Brief")
	w.Exec(`update users set ai_allowed = false where id = $1`, w.anna.ID)
	for op, err := range w.all(w.Context(w.anna), docs(doc)) {
		if !errors.Is(err, app.ErrAINotAllowed) {
			t.Errorf("%s: %v", op, err)
		}
	}
	if _, err := w.extract(w.AsTenant(w.anna.Tenant), docs(doc)); app.AIWaits(err) != app.WaitsNotAllowed {
		t.Errorf("job: %v", err)
	}
	if len(w.fake.Requests("")) != 0 {
		t.Error("something went out")
	}
	if err := w.chat(w.Context(w.ben), none()); err != nil {
		t.Errorf("Ben: %v", err)
	}
	w.Exec(`update users set ai_allowed = true where id = $1`, w.anna.ID)
	if err := w.chat(w.Context(w.anna), docs(doc)); err != nil {
		t.Errorf("after the permission: %v", err)
	}
	for _, column := range []string{"ai_until", "access_until"} {
		ctx := w.Context(w.anna)
		w.Exec(`update users set `+column+` = now() where id = $1`, w.anna.ID)
		if err := w.chat(ctx, docs(doc)); !errors.Is(err, app.ErrAINotAllowed) {
			t.Errorf("%s has passed: %v", column, err)
		}
		w.Exec(`update users set is_admin = true where id = $1`, w.anna.ID)
		if err := w.chat(ctx, docs(doc)); err != nil {
			t.Errorf("%s of an admin: %v", column, err)
		}
		w.Exec(`update users set is_admin = false, `+column+` = null where id = $1`, w.anna.ID)
	}
}

func TestNewPeopleStartAsTheInstanceSays(t *testing.T) {
	t.Parallel()
	w := setup(t)
	allowed := func(name string, admin bool) bool {
		w.Exec(`insert into users (name, email, is_admin) values ($1, lower($1) || '@example.org', $2)`, name, admin)
		return dbtest.Get[bool](w.Env, `select ai_allowed from users where name = $1`, name)
	}
	if allowed("Dora", false) || !allowed("Emil", true) {
		t.Error("new people may not use AI unless they are admins")
	}
	w.Exec(`update ai_settings set new_users_allowed = true`)
	if !allowed("Frida", false) {
		t.Error("the setting has no effect")
	}
}

func TestCaps(t *testing.T) {
	t.Parallel()
	w := setup(t)
	anna, ben := w.Context(w.anna), w.Context(w.ben)
	want := func(name string, ctx context.Context, want error) {
		t.Helper()
		if err := w.chat(ctx, none()); !errors.Is(err, want) || (want == nil) != (err == nil) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	want("no cap", anna, nil)
	w.caps("1", nil)
	w.spent(w.anna, "0.99", "now()")
	want("below", anna, nil)
	w.spent(w.anna, "0.01", "now()")
	want("reached", anna, app.ErrAICap)
	want("somebody else", ben, nil)
	if _, err := w.ai.Embed(anna, model.EmbedRequest{Scope: none(), Texts: []string{"x"}}); !errors.Is(err, app.ErrAICap) {
		t.Errorf("search: %v", err)
	}
	w.ownCap(w.anna, "2")
	want("a higher one of her own", anna, nil)
	w.ownCap(w.anna, "0")
	want("nothing at all", anna, app.ErrAICap)
	w.ownCap(w.anna, nil)
	want("without a cap", anna, nil)
	w.caps("1", "1")
	want("the installation", anna, app.ErrAICapTotal)
	want("the installation for all", ben, app.ErrAICapTotal)
	w.Exec(`update ai_usage set at = date_trunc('month', now()) - interval '2 days'`)
	want("a new month", anna, nil)
	w.Exec(`delete from ai_usage`)
	// Cost of nobody counts for the installation.
	w.Exec(`insert into ai_usage (tenant_id, provider, model, operation, cost_eur) values ($1, 'p', 'm', 'ocr', 1)`, w.anna.Tenant)
	want("cost of nobody", ben, app.ErrAICapTotal)
}

func TestTheMonthIsThatOfTheServer(t *testing.T) {
	t.Parallel()
	w := setup(t)
	w.caps("1", nil)
	// It is already the next month in Kiribati while it is not in Samoa.
	w.spent(w.anna, "5", `(date_trunc('month', now() at time zone 'Pacific/Kiritimati')) at time zone 'Pacific/Kiritimati' + interval '1 minute'`)
	spent := func(zone string) (s string) {
		if err := w.DB.InZone(zone).Tx(w.Context(w.anna), func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select chat::text from app_ai_mine()`).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := spent("Pacific/Kiritimati"); got != "5" {
		t.Errorf("Kiritimati: %s", got)
	}
	if got := spent("Pacific/Pago_Pago"); got != "0" && time.Now().UTC().Day() != 1 {
		t.Errorf("Pago Pago: %s", got)
	}
}

// Many requests at once pass the cap by one of them at most.
func TestRequestsAtTheSameTime(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) {
		c.AIPrices = map[string]config.AIPrice{"chat": {In: 1000, Out: 1000}} // expensive, 0.001 for each token
	})
	w.caps("0.05", nil)
	var running, most atomic.Int32
	w.fake.OnRequest(func(fakeai.Request) {
		most.Store(max(most.Load(), running.Add(1)))
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
	})
	var wg sync.WaitGroup
	var fine, refused atomic.Int32
	for range 12 {
		wg.Go(func() {
			switch err := w.chat(w.Context(w.anna), none()); {
			case err == nil:
				fine.Add(1)
			case errors.Is(err, app.ErrAICap):
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	last := dbtest.Get[string](w.Env, `select (sum(cost_eur) - max(cost_eur) < 0.05)::text || ' ' || (sum(cost_eur) >= 0.05)::text from ai_usage`)
	if last != "true true" || fine.Load() == 0 || refused.Load() == 0 {
		t.Errorf("%s, %d fine, %d refused", last, fine.Load(), refused.Load())
	}
	if most.Load() != 1 {
		t.Errorf("%d expensive requests at once", most.Load())
	}
	if w.held() != 0 {
		t.Error("a reservation is left")
	}
}

func TestJobsComeBackWhenOthersAreOnTheirWay(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Brief")
	w.caps("1", nil)
	w.Exec(`insert into ai_reservations (payer_id, purpose, eur, expires_at) values ($1, 'chat', 1, now() + interval '1 hour')`, w.anna.ID)
	job := w.AsTenant(w.anna.Tenant)
	if _, err := w.extract(job, docs(doc)); !errors.Is(err, app.ErrAIBusy) {
		t.Errorf("busy: %v", err)
	}
	if _, err := w.ai.Embed(w.Context(w.anna), model.EmbedRequest{Scope: none(), Texts: []string{"x"}}); err != nil {
		t.Errorf("a search waits: %v", err)
	}
	// The server stopped before it could give it back.
	w.Exec(`update ai_reservations set expires_at = now() - interval '1 second'`)
	if _, err := w.extract(job, docs(doc)); err != nil {
		t.Errorf("after the end of the reservation: %v", err)
	}
	if w.held() != 0 {
		t.Error("the old reservation is still there")
	}
}

// The answer that reaches the cap may end, others may not begin.
func TestAnAnswerMayEnd(t *testing.T) {
	t.Parallel()
	w := setup(t)
	w.caps("0.01", nil)
	ask := func(answer model.ID) error {
		_, err := w.ai.Chat(w.Context(w.anna), model.ChatRequest{Scope: none(), Answer: answer, Messages: []model.ChatTurn{{Role: model.TurnUser, Content: "?"}}}, nil)
		return err
	}
	w.spent(w.anna, "0.009999999", "now()")
	first := model.NewID()
	for i := range 3 {
		if err := ask(first); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if err := ask(model.NewID()); !errors.Is(err, app.ErrAICap) {
		t.Errorf("another answer: %v", err)
	}
	if err := w.chat(w.Context(w.anna), none()); !errors.Is(err, app.ErrAICap) {
		t.Errorf("without an answer: %v", err)
	}
	// It does not help against a cap that was lowered to nothing by hand.
	w.Exec(`update users set ai_allowed = false where id = $1`, w.anna.ID)
	if err := ask(first); !errors.Is(err, app.ErrAINotAllowed) {
		t.Errorf("after the permission has ended: %v", err)
	}
}

func TestFailuresLeaveNoReservation(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]fakeai.Failure{"status": {Status: 500, Times: -1}, "refused": {Status: 400, Times: -1}, "cut": {Cut: true, Times: -1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := setup(t)
			w.fake.Fail(f)
			if err := w.chat(w.Context(w.anna), none()); err == nil {
				t.Error("no error")
			}
			if w.held() != 0 {
				t.Error("a reservation is left")
			}
		})
	}
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Zu")
	w.none(doc)
	_ = w.chat(w.Context(w.anna), docs(doc))
	ctx, stop := context.WithCancel(w.Context(w.anna))
	w.fake.OnRequest(func(fakeai.Request) { stop() })
	_ = w.chat(ctx, none())
	if w.held() != 0 {
		t.Error("a reservation is left after the guard or a person who left")
	}
}

func TestUnknownPricesAndDollars(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) {
		c.ModelOCR, c.OCRProvider, c.EURPerUSD = "mistral-ocr-latest", config.OCRMistral, 0.5
	})
	doc := w.Document(w.anna.Tenant, "Brief")
	if err := w.chat(w.Context(w.anna), none()); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where not priced and cost_eur = (tokens_in * 1260 + tokens_out * 5040) / 1e9 and cost_eur > 0`); n != 1 {
		t.Error("an unknown model must cost twice the dearest one")
	}
	scan, err := fakeai.ScanPDF("Brief")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ai.OCR(w.AsTenant(w.anna.Tenant), model.OCRRequest{Scope: docs(doc), Data: scan, MIME: "application/pdf"}); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where priced and currency = 'USD' and cost = 0.004 and cost_eur = 0.002`); n != 1 {
		t.Error("dollars are not converted")
	}
}

func TestCapsOverHTTP(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.OIDCAIGroup = "ai" })
	admin := w.User("Chef")
	w.Exec(`update users set is_admin = true where id = $1`, admin.ID)
	w.spent(w.anna, "0.5", "now()")
	w.spent(w.ben, "0.25", "now()")
	w.Exec(`insert into ai_usage (tenant_id, provider, model, operation, cost_eur, priced) values ($1, 'p', 'neu', 'ocr', 0.25, false)`, w.ben.Tenant)

	var costs model.AICosts
	as := func(p dbtest.Person, method, path string, in any, status int) string {
		t.Helper()
		costs = model.AICosts{}
		got, code := w.As(p).JSON(method, path, in, &costs)
		if got != status {
			t.Errorf("%s %s %v: %d %s, want %d", method, path, in, got, code, status)
		}
		return code
	}
	person := func(p dbtest.Person) model.AIPerson {
		for _, i := range costs.Items {
			if i.UserID != nil && *i.UserID == p.ID {
				return i
			}
		}
		t.Fatalf("%s is missing in %+v", p.Email, costs.Items)
		return model.AIPerson{}
	}
	of := func(p dbtest.Person) string { return "/admin/ai/users/" + string(p.ID) }

	for _, r := range [][2]string{{"GET", "/admin/ai"}, {"PATCH", "/admin/ai"}, {"PUT", of(w.anna)}} {
		as(w.anna, r[0], r[1], map[string]any{"capMode": "none", "userCap": 5}, http.StatusForbidden)
	}
	// Nor in the database.
	for _, sql := range []string{`select * from ai_settings`, `update ai_settings set user_cap = 9`, `select * from ai_user_caps`, `delete from ai_reservations`,
		`update users set ai_allowed = true`, `select app_ai_set_limits('{"userCap":9}')`, `select app_ai_set_user(app_user(), '{"capMode":"none"}')`} {
		if err := w.DB.Tx(w.Context(w.anna), func(ctx context.Context, tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }); err == nil {
			t.Errorf("Anna can: %s", sql)
		}
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_user_caps`); n != 0 {
		t.Error("a cap was set")
	}
	if err := w.DB.Tx(w.Context(w.anna), func(ctx context.Context, tx pgx.Tx) error {
		var n int
		err := tx.QueryRow(ctx, `select (select count(*) from app_ai_costs()) + (select count(*) from app_ai_limits()) + (select count(*) from app_ai_unpriced())`).Scan(&n)
		if n != 0 {
			t.Errorf("Anna sees %d rows of others", n)
		}
		return err
	}); err != nil {
		t.Error(err)
	}

	as(admin, "GET", "/admin/ai", nil, http.StatusOK)
	if costs.Spent.Total != 1 || costs.UserCap != nil || len(costs.Items) != 4 || costs.Items[3].UserID != nil || costs.Items[3].Spent.Documents != 0.25 ||
		len(costs.Unpriced) != 1 || costs.Unpriced[0].Model != "neu" {
		t.Errorf("%+v", costs)
	}
	as(admin, "PATCH", "/admin/ai", map[string]any{"userCap": 0.5, "totalCap": 20}, http.StatusOK)
	as(admin, "PATCH", "/admin/ai", map[string]any{"newUsersAllowed": true}, http.StatusOK)
	if !costs.NewUsersAllowed || costs.UserCap == nil || *costs.UserCap != 0.5 || *costs.TotalCap != 20 || *person(w.ben).Cap != 0.5 {
		t.Errorf("%+v", costs)
	}
	as(admin, "PUT", of(w.ben), map[string]any{"capMode": "own", "cap": 3.25, "allowed": false}, http.StatusOK)
	if b := person(w.ben); b.CapMode != "own" || *b.Cap != 3.25 || b.Allowed {
		t.Errorf("%+v", b)
	}
	as(admin, "PUT", of(w.ben), map[string]any{"capMode": "none"}, http.StatusOK)
	if b := person(w.ben); b.CapMode != "none" || b.Cap != nil || b.Allowed {
		t.Errorf("%+v", b)
	}
	as(admin, "PUT", of(w.ben), map[string]any{"capMode": "default"}, http.StatusOK)
	as(admin, "PATCH", "/admin/ai", map[string]any{"userCap": nil}, http.StatusOK)
	if b := person(w.ben); b.CapMode != "default" || b.Cap != nil {
		t.Errorf("%+v", b)
	}
	for _, bad := range []any{-1, 0.005, 1e9, "5"} {
		as(admin, "PATCH", "/admin/ai", map[string]any{"userCap": bad}, http.StatusUnprocessableEntity)
	}
	as(admin, "PUT", of(w.ben), map[string]any{"capMode": "own"}, http.StatusUnprocessableEntity)
	as(admin, "PUT", of(w.ben), map[string]any{"capMode": "viel"}, http.StatusUnprocessableEntity)
	as(admin, "PUT", "/admin/ai/users/"+string(model.NewID()), map[string]any{"capMode": "none"}, http.StatusNotFound)
	w.Exec(`insert into user_identities (issuer, subject, user_id) values ('i', 's', $1)`, w.anna.ID)
	as(admin, "PUT", of(w.anna), map[string]any{"allowed": false}, http.StatusConflict)
	as(admin, "PUT", of(w.anna), map[string]any{"capMode": "own", "cap": 0.5}, http.StatusOK)
	if a := person(w.anna); !a.Managed || !a.Allowed {
		t.Errorf("%+v", a)
	}

	var mine map[string]json.RawMessage
	if status, _ := w.As(w.anna).JSON("GET", "/me/ai", nil, &mine); status != http.StatusOK {
		t.Errorf("own use: %d", status)
	}
	b, _ := json.Marshal(mine)
	for _, part := range []string{`"cap":0.5`, `"refusal":"cap"`, `"admins":["Chef"]`, `"paysFor":["Anna"]`, `"total":0.5`} {
		if !strings.Contains(string(b), part) {
			t.Errorf("%s is missing in %s", part, b)
		}
	}
	if strings.Contains(string(b), "Ben") {
		t.Errorf("Anna sees others: %s", b)
	}
}
