package webhooks_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/webhooks"
)

type call struct {
	header http.Header
	body   []byte
}

// receiver answers with the given statuses, then with 204.
type receiver struct {
	*httptest.Server
	mu     sync.Mutex
	status []int
	calls  []call
}

func newReceiver(t *testing.T, status ...int) *receiver {
	r := &receiver{status: status}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, err := io.ReadAll(q.Body)
		if err != nil {
			t.Error(err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, call{q.Header, b})
		code := http.StatusNoContent
		if len(r.status) > 0 {
			code, r.status = r.status[0], r.status[1:]
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(code)
	}))
	t.Cleanup(r.Close)
	return r
}

func setup(t *testing.T, private bool) *apptest.Server {
	return apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{push.Register, webhooks.Register},
		Config: func(c *config.Config) { c.AllowPrivateHooks, c.OIDCApprovedGroup = private, "friends" }})
}

func file(t *testing.T, e *apptest.Server, ctx context.Context, doc model.ID) {
	t.Helper()
	if err := e.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return e.App.Services.Notifier().DocumentFiled(ctx, tx, doc)
	}); err != nil {
		t.Fatal(err)
	}
	e.WaitForJobs()
}

// signed checks the signature as a receiver should.
func signed(c call, secret string) bool {
	t, v, ok := strings.Cut(strings.TrimPrefix(c.header.Get("Aktenfuchs-Signature"), "t="), ",v1=")
	at, err := strconv.ParseInt(t, 10, 64)
	if !ok || err != nil || time.Since(time.Unix(at, 0)).Abs() > time.Minute {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(t + "." + string(c.body)))
	return hex.EncodeToString(m.Sum(nil)) == v
}

func TestDelivery(t *testing.T) {
	t.Parallel()
	e, hook, other := setup(t, true), newReceiver(t, 500, 429), newReceiver(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	var h, bens model.Webhook
	if status, code := e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": anna.Tenant, "url": hook.URL + "/x"}, &h); status != http.StatusCreated || h.Secret == "" {
		t.Fatal(status, code)
	}
	if status, _ := e.As(ben).JSON("POST", "/webhooks", map[string]any{"tenantId": ben.Tenant, "url": other.URL}, &bens); status != http.StatusCreated {
		t.Fatal(status)
	}
	if strings.Contains(dbtest.Get[string](e.Env, `select encode(secret, 'escape') from webhooks where id = $1`, h.ID), h.Secret) {
		t.Error("the secret is stored as it is")
	}

	doc := e.Document(anna.Tenant, "Strom März")
	e.Exec(`update documents set doc_date = '2026-03-01', correspondent_name = 'Stadtwerke', ai_policy = 'none' where id = $1`, doc)
	e.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', '89.90', 'EUR', 'ai')`, doc)
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) values ($1, $2, $3, 'confirmed'), ($1, $2, $4, 'suggested')`,
		anna.Tenant, doc, e.Tag(anna.Tenant, "Haus"), e.Tag(anna.Tenant, "vielleicht"))
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, ben.Tenant, doc, e.Tag(ben.Tenant, "Bens Notiz"))
	file(t, e, e.Context(anna), doc)

	if len(hook.calls) != 3 || len(other.calls) != 0 {
		t.Fatalf("%d calls, %d at Ben's", len(hook.calls), len(other.calls))
	}
	for i, c := range hook.calls {
		if !signed(c, h.Secret) || signed(c, bens.Secret) {
			t.Errorf("call %d: signature %q", i, c.header.Get("Aktenfuchs-Signature"))
		}
		if c.header.Get("Aktenfuchs-Delivery") != hook.calls[0].header.Get("Aktenfuchs-Delivery") || c.header.Get("Aktenfuchs-Event") != "document.filed" {
			t.Errorf("call %d: %v", i, c.header)
		}
	}
	var got struct {
		Event    string
		Document struct {
			ID                                           model.ID
			Title, DocDate, Correspondent, AIPolicy, URL string
			Tags                                         []string
			Facts                                        []struct{ Key, Value, Currency string }
		}
	}
	if err := json.Unmarshal(hook.calls[2].body, &got); err != nil {
		t.Fatal(err)
	}
	d := got.Document
	if d.ID != doc || d.Title != "Strom März" || d.DocDate != "2026-03-01" || d.Correspondent != "Stadtwerke" || d.AIPolicy != "none" ||
		!slices.Equal(d.Tags, []string{"Haus"}) || len(d.Facts) != 1 || d.Facts[0].Value != "89.90" || d.URL != "http://localhost/documents/"+string(doc) {
		t.Errorf("%+v", got)
	}

	list := apptest.Get[model.Page[model.Webhook]](e.As(anna), "/webhooks")
	if list.Total != 1 || list.Items[0].Secret != "" || list.Items[0].LastStatus == nil || *list.Items[0].LastStatus != 204 || list.Items[0].LastAt == nil {
		t.Errorf("list: %+v", list)
	}
	if status, _ := e.As(ben).JSON("DELETE", "/webhooks/"+string(h.ID), nil, nil); status != http.StatusNotFound {
		t.Errorf("Ben deletes Anna's: %d", status)
	}
	if status, _ := e.As(anna).JSON("DELETE", "/webhooks/"+string(h.ID), nil, nil); status != http.StatusNoContent {
		t.Errorf("delete: %d", status)
	}
	file(t, e, e.Context(anna), doc)
	if len(hook.calls) != 3 {
		t.Error("called after it was removed")
	}
}

func TestRefusedAndRedirected(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusTemporaryRedirect} {
		e, hook := setup(t, true), newReceiver(t, status)
		anna := e.User("Anna")
		if status, _ := e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": anna.Tenant, "url": hook.URL}, nil); status != http.StatusCreated {
			t.Fatal(status)
		}
		file(t, e, e.Context(anna), e.Document(anna.Tenant, "a"))
		if len(hook.calls) != 1 || dbtest.Get[int](e.Env, `select count(*) from jobs where state = 'dead'`) != 1 ||
			dbtest.Get[int](e.Env, `select last_status from webhooks`) != status {
			t.Errorf("%d: %d calls", status, len(hook.calls))
		}
	}
}

func TestPrivateAddresses(t *testing.T) {
	t.Parallel()
	e, hook := setup(t, false), newReceiver(t)
	anna := e.User("Anna")
	for _, url := range []string{hook.URL, "https://127.0.0.1/", "https://localhost/", "https://169.254.169.254/latest", "http://example.org", "ftp://example.org", ""} {
		if status, _ := e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": anna.Tenant, "url": url}, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("%q: %d", url, status)
		}
	}
	// A name that looks fine and leads inside, or a setting that was changed.
	var h model.Webhook
	if status, _ := e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": anna.Tenant, "url": "https://hooks.example.org/"}, &h); status != http.StatusCreated {
		t.Fatal(status)
	}
	e.Exec(`update webhooks set url = $1`, strings.Replace(hook.URL, "127.0.0.1", "localhost", 1))
	file(t, e, e.Context(anna), e.Document(anna.Tenant, "a"))
	if len(hook.calls) != 0 {
		t.Error("reached the private address")
	}
	if got := dbtest.Get[string](e.Env, `select last_error || ' ' || last_status from webhooks`); !strings.Contains(got, "private") || strings.Contains(got, "127.0.0.1") {
		t.Errorf("last error: %s", got)
	}
}

// A webhook lives as long as its creator manages the tenant, however that ends.
// Until the owner signs in again nothing goes out, but nothing is lost either.
func TestStaleLogin(t *testing.T) {
	t.Parallel()
	e, hook := setup(t, true), newReceiver(t)
	anna := e.User("Anna")
	if status, _ := e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": anna.Tenant, "url": hook.URL}, nil); status != http.StatusCreated {
		t.Fatal(status)
	}
	doc, ctx := e.Document(anna.Tenant, "a"), e.Context(anna)
	e.ByGroup(anna, true)
	if err := e.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return e.App.Services.Notifier().DocumentFiled(ctx, tx, doc)
	}); err != nil {
		t.Fatal(err)
	}
	const waiting = `select count(*) from jobs where state = 'queued' and attempts = 0 and last_error like '%sign in again%' and run_at > now() + interval '50 minutes'`
	e.Eventually("the delivery waits", func() bool { return dbtest.Get[int](e.Env, waiting) == 1 })
	if len(hook.calls) != 0 || !dbtest.Get[bool](e.Env, `select enabled from webhooks`) {
		t.Error("it went out, or the webhook is off")
	}
	e.ByGroup(anna, false)
	e.Exec(`update jobs set run_at = now() where state = 'queued'`)
	e.WaitForJobs()
	if len(hook.calls) != 1 {
		t.Errorf("%d calls after the login", len(hook.calls))
	}
}

func TestCreatorLeaves(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]string{
		"demoted":  `update memberships set role = 'editor' where tenant_id = $1 and user_id = $2`,
		"removed":  `delete from memberships where tenant_id = $1 and user_id = $2`,
		"leaves":   `delete from memberships where tenant_id = $1 and user_id = $2 and user_id = app_user()`,
		"deleted":  `delete from users where id = $2 and $1::uuid is not null`,
		"disabled": `update users set disabled_at = now() where id = $2 and $1::uuid is not null`,
		// Without a trigger: a webhook that was made while the right was lost.
		"unnoticed": `update webhooks set created_by = null where tenant_id = $1 and created_by = $2`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, annas, bens := setup(t, true), newReceiver(t), newReceiver(t)
			anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
			firm := e.Tenant("business", "Firma")
			e.Member(firm, anna.ID, "admin", "active")
			e.Member(firm, ben.ID, "admin", "active")
			e.Member(firm, eve.ID, "editor", "active")
			for name, x := range map[string]struct {
				dbtest.Person
				url string
			}{"Anna": {anna, annas.URL + "/token"}, "Ben": {ben, bens.URL + "/token"}} {
				var h model.Webhook
				if status, _ := e.As(x.Person).JSON("POST", "/webhooks", map[string]any{"tenantId": firm, "url": x.url}, &h); status != http.StatusCreated || h.CreatedBy == nil || h.CreatedBy.Name != name {
					t.Fatalf("%d %+v", status, h)
				}
			}
			doc := e.Document(firm, "a")
			file(t, e, e.Context(ben), doc)
			if len(annas.calls) != 1 || len(bens.calls) != 1 {
				t.Fatalf("before: %d and %d calls", len(annas.calls), len(bens.calls))
			}
			if name == "deleted" {
				e.Exec(`delete from tenants where id = $1`, anna.Tenant)
			}
			if name == "leaves" { // with the rights of the application
				if err := e.App.DB.Tx(e.Context(anna), func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, end, firm, anna.ID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				e.Exec(end, firm, anna.ID)
			}
			file(t, e, e.Context(ben), doc)
			if len(annas.calls) != 1 || len(bens.calls) != 2 {
				t.Errorf("after: %d and %d calls", len(annas.calls), len(bens.calls))
			}
			for _, h := range apptest.Get[model.Page[model.Webhook]](e.As(ben), "/webhooks").Items {
				if h.Enabled != strings.HasPrefix(h.URL, bens.URL) {
					t.Errorf("%+v", h)
				}
			}
			if got := dbtest.Get[int](e.Env, `select count(*) from audit_log where tenant_id = $1 and action = 'webhook_disabled'`, firm); got != 1 {
				t.Errorf("%d entries about the end", got)
			}
			if got := dbtest.Get[string](e.Env, `select string_agg((payload->>'user') || (payload->>'text'), ' ') from jobs where kind = 'push.send'`); !strings.Contains(got, string(ben.ID)+"integration_off") ||
				strings.Contains(got, string(eve.ID)) || strings.Contains(got, string(anna.ID)) != (name == "unnoticed") { // there she is still an admin
				t.Errorf("told: %s", got)
			}
			if n := dbtest.Get[int](e.Env, `select count(*) from audit_log where detail::text like '%token%' or detail::text like '%127.0%'`); n != 0 {
				t.Error("the address is in the audit log, which all members see")
			}
			e.Exec(`delete from documents where id = $1`, doc)
			e.Exec(`delete from tenants where id = $1`, firm) // nothing holds it back
		})
	}
}

func TestAudit(t *testing.T) {
	t.Parallel()
	e := setup(t, false)
	anna := e.User("Anna")
	var h model.Webhook
	e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": anna.Tenant, "url": "https://hooks.example.org/token"}, &h)
	e.As(anna).JSON("DELETE", "/webhooks/"+string(h.ID), nil, nil)
	if got := dbtest.Get[string](e.Env, `select string_agg(action || ' ' || actor_name || ' ' || (detail->>'id' = $1), ', ' order by at, id) from audit_log where action like 'webhook%'`, string(h.ID)); got != "webhook_created Anna true, webhook_deleted Anna true" {
		t.Errorf("audit: %s", got)
	}
}

// One archive must not take all workers for itself.
func TestNotTooMany(t *testing.T) {
	t.Parallel()
	e := setup(t, false)
	anna, ben := e.User("Anna"), e.User("Ben")
	add := func(p dbtest.Person) int {
		status, _ := e.As(p).JSON("POST", "/webhooks", map[string]any{"tenantId": p.Tenant, "url": "https://hooks.example.org/token"}, nil)
		return status
	}
	for n := range 10 {
		if status := add(anna); status != http.StatusCreated {
			t.Fatalf("webhook %d: %d", n, status)
		}
	}
	if status := add(anna); status != http.StatusUnprocessableEntity {
		t.Errorf("one too many: %d", status)
	}
	if status := add(ben); status != http.StatusCreated {
		t.Errorf("Ben: %d", status)
	}
}

// A webhook that is off, for example since a restore, goes on when an admin of
// the tenant says so. They answer for it from then on.
func TestSwitchOn(t *testing.T) {
	t.Parallel()
	e, hook := setup(t, true), newReceiver(t)
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "admin", "active")
	e.Member(firm, eve.ID, "editor", "active")
	var h model.Webhook
	if status, _ := e.As(anna).JSON("POST", "/webhooks", map[string]any{"tenantId": firm, "url": hook.URL}, &h); status != http.StatusCreated {
		t.Fatal(status)
	}
	path := "/webhooks/" + string(h.ID) + "/enable"
	e.Exec(`update webhooks set enabled = false`)
	if status, _ := e.As(eve).JSON("POST", path, nil, nil); status != http.StatusNotFound && status != http.StatusForbidden {
		t.Errorf("an editor: %d", status)
	}
	if status, _ := e.As(ben).JSON("POST", path, nil, &h); status != http.StatusOK || !h.Enabled || h.CreatedBy == nil || h.CreatedBy.Name != "Ben" {
		t.Errorf("Ben: %d %+v", status, h)
	}
	file(t, e, e.Context(anna), e.Document(firm, "a"))
	if len(hook.calls) != 1 {
		t.Errorf("%d calls", len(hook.calls))
	}
}

func TestOnlyAdmins(t *testing.T) {
	t.Parallel()
	e := setup(t, false)
	anna, ben := e.User("Anna"), e.User("Ben")
	firm, group := e.Tenant("business", "Firma"), e.Tenant("virtual", "Eltern")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "editor", "active")
	e.Member(group, anna.ID, "admin", "active")
	in := map[string]any{"tenantId": firm, "url": "https://hooks.example.org/token"}
	if status, _ := e.As(ben).JSON("POST", "/webhooks", in, nil); status != http.StatusForbidden {
		t.Errorf("editor: %d", status)
	}
	if status, _ := e.As(anna).JSON("POST", "/webhooks", in, nil); status != http.StatusCreated {
		t.Errorf("admin: %d", status)
	}
	if l := apptest.Get[model.Page[model.Webhook]](e.As(ben), "/webhooks"); l.Total != 0 {
		t.Errorf("an editor sees the address: %+v", l)
	}
	in["tenantId"] = group
	if status, _ := e.As(anna).JSON("POST", "/webhooks", in, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("group: %d", status)
	}
}
