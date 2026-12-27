package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

const (
	ownKey  = "own-key"
	scanKey = "own-scan-key"
)

// other is another provider that somebody has chosen.
func other(t *testing.T, o fakeai.Options) *fakeai.Server {
	t.Helper()
	o.Key = ownKey
	f, err := fakeai.Start("127.0.0.1:0", o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func private(c *config.Config) { c.AllowPrivateHooks = true }

func (w *world) save(p dbtest.Person, f *fakeai.Server) (out model.MyAI) {
	w.t.Helper()
	if status, code := w.As(p).JSON("PUT", "/me/ai/own", map[string]any{"kind": "other", "baseUrl": f.URL + "/v1", "key": ownKey, "modelChat": "chat"}, &out); status != http.StatusOK {
		w.t.Fatalf("save: %d %s", status, code)
	}
	f.Reset()
	w.fake.Reset()
	return out
}

func (w *world) allDone(name string, ctx context.Context, s model.AIScope) {
	w.t.Helper()
	for op, err := range w.all(ctx, s) {
		if err != nil {
			w.t.Errorf("%s, %s: %v", name, op, err)
		}
	}
}

// refuses expects that nothing at all goes out.
func (w *world) refuses(name string, ctx context.Context, s model.AIScope, want error, fakes ...*fakeai.Server) {
	w.t.Helper()
	for op, err := range w.all(ctx, s) {
		if !errors.Is(err, want) {
			w.t.Errorf("%s, %s: %v, want %v", name, op, err, want)
		}
	}
	for _, f := range append(fakes, w.fake) {
		if n := len(f.Requests("")); n > 0 {
			w.t.Errorf("%s: %d requests went out", name, n)
		}
		f.Reset()
	}
}

func TestOwnAccountTakesEverything(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	f := other(t, fakeai.Options{})
	doc, bens := w.Document(w.anna.Tenant, "Brief"), w.Document(w.ben.Tenant, "Bens")
	w.Exec(`update users set ai_allowed = false where id = $1`, w.anna.ID) // does not matter with an own account
	w.caps("0", "0")
	mine := w.save(w.anna, f)
	if mine.Own == nil || !mine.Own.Meaning || mine.Own.ModelExtract != "chat" || !mine.OwnAllowed || !mine.Enabled {
		t.Fatalf("%+v", mine.Own)
	}
	if i := slices.IndexFunc(mine.Tenants, func(x model.AITenant) bool { return x.ID == w.anna.Tenant }); i < 0 || mine.Tenants[i].Goes != "mine" {
		t.Errorf("tenants: %+v", mine.Tenants)
	}

	w.allDone("Anna", w.Context(w.anna), docs(doc))
	w.allDone("a job", w.AsTenant(w.anna.Tenant), model.AIScope{Docs: []model.ID{doc}, Tenant: w.anna.Tenant})
	f.Fail(fakeai.Failure{Path: "chat", Garbage: true}) // and a repair
	if _, err := w.extract(w.AsTenant(w.anna.Tenant), docs(doc)); err != nil {
		t.Error(err)
	}
	f.Fail(fakeai.Failure{Path: "embeddings", Status: 429, RetryAfter: 1}) // and another try
	if _, err := w.ai.Embed(w.AsTenant(w.anna.Tenant), model.EmbedRequest{Scope: docs(doc), Texts: []string{secret}}); err != nil {
		t.Error(err)
	}
	if n := len(w.fake.Requests("")); n != 0 {
		t.Errorf("%d requests went to the installation", n)
	}
	if n := len(f.Requests("")); n != 10 {
		t.Errorf("%d requests went to the own provider", n)
	}
	for _, r := range f.Requests("") {
		if r.Key != ownKey {
			t.Errorf("wrong key %q", r.Key)
		}
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where account_id is null`); n != 0 {
		t.Errorf("%d rows count for the installation", n)
	}
	w.refuses("Ben has a cap", w.Context(w.ben), docs(bens), app.ErrAICap)

	// The sums: own use, and none for the installation.
	var after model.MyAI
	w.As(w.anna).JSON("GET", "/me/ai", nil, &after)
	if after.Own == nil || after.Own.Spent.Total <= 0 || after.Spent.Total != 0 || after.Own.Priced {
		t.Errorf("%+v %+v", after.Own, after.Spent)
	}
	w.Exec(`update users set is_admin = true where id = $1`, w.ben.ID)
	var costs model.AICosts
	w.As(w.ben).JSON("GET", "/admin/ai", nil, &costs)
	if costs.Spent.Total != 0 || len(costs.Unpriced) != 0 {
		t.Errorf("the installation: %+v", costs)
	}
	// Sealed, and never told.
	if dbtest.Get[bool](w.Env, `select position($1::bytea in secret) > 0 from ai_accounts`, []byte(ownKey)) {
		t.Error("the key is not sealed")
	}
}

func TestOwnAccountNeverFallsBack(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	f := other(t, fakeai.Options{})
	doc := w.Document(w.anna.Tenant, "Brief")
	anna, job := w.Context(w.anna), w.AsTenant(w.anna.Tenant)
	w.save(w.anna, f)

	problem := func() string {
		return dbtest.Get[string](w.Env, `select coalesce(max(problem), '') from ai_accounts`)
	}
	for status, want := range map[int]string{401: "key", 404: "model"} {
		f.Fail(fakeai.Failure{Status: status, Times: 6})
		for name, ctx := range map[string]context.Context{"Anna": anna, "job": job} {
			for op, err := range w.all(ctx, docs(doc)) {
				if !errors.Is(err, app.ErrAIOwnFailed) {
					t.Errorf("%d %s %s: %v", status, name, op, err)
				}
				if errors.Is(err, app.ErrPolicyNone) || strings.Contains(err.Error(), secret) {
					t.Errorf("%d %s %s: %v", status, name, op, err)
				}
			}
		}
		if problem() != want {
			t.Errorf("%d: %q", status, problem())
		}
		w.allDone("works again", anna, docs(doc))
		if problem() != "" {
			t.Errorf("still %q", problem())
		}
	}
	f.Close() // nobody there
	for op, err := range w.all(job, docs(doc)) {
		if !errors.Is(err, app.ErrAIOwnFailed) {
			t.Errorf("gone, %s: %v", op, err)
		}
	}
	if problem() != "unreachable" {
		t.Errorf("gone: %q", problem())
	}
	if n := len(w.fake.Requests("")); n != 0 {
		t.Errorf("%d requests went to the installation", n)
	}
}

func TestOwnAccountStops(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	f := other(t, fakeai.Options{})
	child := w.Tenant("person", "Carl")
	w.Member(child, w.anna.ID, "admin", "active")
	w.Member(child, w.ben.ID, "admin", "active")
	doc, mine := w.Document(child, "Zeugnis"), w.Document(w.anna.Tenant, "Brief")
	job := w.AsTenant(child)

	if status, _ := w.As(w.anna).JSON("PATCH", "/me/ai/tenants/"+string(child), map[string]any{"goes": "mine"}, nil); status != http.StatusNotFound {
		t.Errorf("without an account: %d", status)
	}
	w.save(w.anna, f)
	w.allDone("still the installation", job, docs(doc))
	if len(f.Requests("")) != 0 {
		t.Error("the child was not asked for")
	}
	w.fake.Reset()
	if status, _ := w.As(w.ben).JSON("PATCH", "/me/ai/tenants/"+string(w.anna.Tenant), map[string]any{"goes": "installation"}, nil); status != http.StatusNotFound {
		t.Errorf("somebody else's: %d", status)
	}
	var out model.MyAI
	if status, _ := w.As(w.anna).JSON("PATCH", "/me/ai/tenants/"+string(child), map[string]any{"goes": "mine"}, &out); status != http.StatusOK || len(out.Tenants) != 2 {
		t.Fatalf("%d %+v", status, out.Tenants)
	}
	w.allDone("the child", job, docs(doc))
	if len(w.fake.Requests("")) != 0 {
		t.Error("the child went to the installation")
	}
	f.Reset()
	w.As(w.ben).JSON("GET", "/me/ai", nil, &out)
	if i := slices.IndexFunc(out.Tenants, func(x model.AITenant) bool { return x.ID == child }); i < 0 || out.Tenants[i].Goes != "other" || out.Tenants[i].Owner != "Anna" {
		t.Errorf("for Ben: %+v", out.Tenants)
	}

	// A cap of their own.
	if status, _ := w.As(w.anna).JSON("PATCH", "/me/ai/own", map[string]any{"cap": 0}, &out); status != http.StatusOK || out.Own.Refusal == nil || *out.Own.Refusal != app.WaitsOwnCap {
		t.Errorf("cap: %d %+v", status, out.Own)
	}
	w.refuses("own cap", job, docs(doc), app.ErrAIOwnCap, f)
	w.As(w.anna).JSON("PATCH", "/me/ai/own", map[string]any{"cap": nil}, nil)

	// The operator's switch.
	w.Exec(`update ai_settings set own_allowed = false`)
	w.refuses("switched off", job, docs(doc), app.ErrAIOwnOff, f)
	if status, code := w.As(w.ben).JSON("PUT", "/me/ai/own", map[string]any{"kind": "hetzner", "key": ownKey}, nil); status != http.StatusForbidden || code != "ai_own_off" {
		t.Errorf("save: %d %s", status, code)
	}
	w.Exec(`update ai_settings set own_allowed = true`)

	// Anna no longer manages the child.
	w.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, child, w.anna.ID)
	w.refuses("not her child any more", job, docs(doc), app.ErrAIOwnStopped, f)
	w.Member(child, w.anna.ID, "admin", "active")
	w.Exec(`update users set disabled_at = now() where id = $1`, w.anna.ID)
	w.refuses("disabled", job, docs(doc), app.ErrAIOwnStopped, f)
	w.Exec(`update users set disabled_at = null where id = $1`, w.anna.ID)
	w.Exec(`update ai_tenants set account_id = null where tenant_id = $1`, child)
	w.refuses("the account is gone", job, docs(doc), app.ErrAIOwnStopped, f)

	// Taken back on purpose.
	if status, _ := w.As(w.ben).JSON("PATCH", "/me/ai/tenants/"+string(child), map[string]any{"goes": "installation"}, nil); status != http.StatusOK {
		t.Errorf("back: %d", status)
	}
	w.allDone("back", job, docs(doc))
	if status, _ := w.As(w.anna).JSON("DELETE", "/me/ai/own", nil, &out); status != http.StatusOK || out.Own != nil {
		t.Errorf("remove: %d", status)
	}
	w.allDone("removed", w.Context(w.anna), docs(mine))
	if len(f.Requests("")) != 0 {
		t.Error("the removed account was used")
	}
}

// Whose documents may go to whose AI.
func TestDocumentsOfOthersAndOwnAccounts(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	f := other(t, fakeai.Options{})
	firm := w.Tenant("business", "Firma")
	w.Member(firm, w.anna.ID, "admin", "active")
	w.Member(firm, w.ben.ID, "viewer", "active")
	shared, business, annas := w.Document(w.ben.Tenant, "Bens"), w.Document(firm, "Firma"), w.Document(w.anna.Tenant, "Annas")
	w.ShareDocument(w.ben.Tenant, shared, w.anna.Tenant, "read")
	w.ShareDocument(w.anna.Tenant, annas, w.ben.Tenant, "read")
	anna, ben := w.Context(w.anna), w.Context(w.ben)
	w.allDone("before", anna, docs(shared, business, annas))
	w.save(w.anna, f)

	w.allDone("her own and one she manages", anna, docs(annas, business))
	if len(w.fake.Requests("")) != 0 {
		t.Error("went to the installation")
	}
	f.Reset()
	w.refuses("Ben's to Anna's provider", anna, docs(shared), app.ErrPolicyNone, f)
	w.refuses("Anna's to the installation", ben, docs(annas), app.ErrPolicyNone, f)
	if status, _ := w.As(w.ben).JSON("PATCH", "/me/ai/tenants/"+string(w.ben.Tenant), map[string]any{"others": true}, nil); status != http.StatusOK {
		t.Errorf("%d", status)
	}
	w.allDone("Ben allows it", anna, docs(shared))
	w.none(shared)
	w.refuses("without AI wins", anna, docs(shared), app.ErrPolicyNone)
}

func TestSettingUpAnOwnAccount(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	strict := other(t, fakeai.Options{Strict: true})
	in := func(change map[string]any) map[string]any {
		m := map[string]any{"kind": "other", "baseUrl": strict.URL + "/v1/", "key": ownKey, "modelChat": "chat", "modelExtract": "extract"}
		for k, v := range change {
			m[k] = v
		}
		return m
	}
	as := w.As(w.anna)
	var list struct {
		Items   []string
		Problem string
	}
	if status, _ := as.JSON("POST", "/me/ai/own/models", in(nil), &list); status != http.StatusOK || !slices.Contains(list.Items, "chat") {
		t.Errorf("models: %d %+v", status, list)
	}
	as.JSON("POST", "/me/ai/own/models", in(map[string]any{"key": "wrong"}), &list)
	if list.Problem != "key" {
		t.Errorf("wrong key: %+v", list)
	}
	var res model.AITest
	of := func(what string) model.AITested {
		if i := slices.IndexFunc(res.Items, func(i model.AITested) bool { return i.What == what }); i >= 0 {
			return res.Items[i]
		}
		return model.AITested{}
	}
	if status, code := as.JSON("POST", "/me/ai/own/test", in(nil), &res); status != http.StatusOK || !res.Usable ||
		!of("chat").OK || !of("tools").OK || !of("structured").OK || of("meaning").OK || of("meaning").Problem != "missing" {
		t.Fatalf("%d %s %+v", status, code, res)
	}
	for name, c := range map[string]struct {
		change map[string]any
		status int
		code   string
	}{
		"no key":         {map[string]any{"key": ""}, 422, "unprocessable"},
		"line in key":    {map[string]any{"key": "a\nb"}, 422, "unprocessable"},
		"no model":       {map[string]any{"modelChat": ""}, 422, "unprocessable"},
		"no kind":        {map[string]any{"kind": "x"}, 422, "unprocessable"},
		"no address":     {map[string]any{"baseUrl": "ftp://example.org"}, 422, "unprocessable"},
		"query":          {map[string]any{"baseUrl": strict.URL + "/v1?x=1"}, 422, "unprocessable"},
		"wrong key":      {map[string]any{"key": "wrong"}, 422, "ai_not_usable"},
		"no such model":  {map[string]any{"modelChat": "nope"}, 422, "ai_not_usable"},
		"wrong scan key": {map[string]any{"scanKey": "nope"}, 422, "ai_not_usable"},
	} {
		if status, code := as.JSON("PUT", "/me/ai/own", in(c.change), nil); status != c.status || !strings.HasPrefix(code, c.code) {
			t.Errorf("%s: %d %s", name, status, code)
		}
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_accounts`); n != 0 {
		t.Fatal("something was stored")
	}
	mine := w.saveAs(w.anna, in(nil))
	if mine.Own.Meaning {
		t.Error("there is no model for vectors")
	}
	doc := w.Document(w.anna.Tenant, "Brief")
	strict.Reset()
	if err := w.chat(w.Context(w.anna), docs(doc)); err != nil {
		t.Error(err)
	}
	if _, err := w.extract(w.AsTenant(w.anna.Tenant), docs(doc)); err != nil {
		t.Error(err)
	}
	var a answer
	if _, err := w.ai.Extract(w.AsTenant(w.anna.Tenant), model.ExtractRequest{Scope: docs(doc), Use: model.UseSort, Prompt: secret, Schema: json.RawMessage(schema)}, &a); err != nil {
		t.Error("sorting with an own account:", err)
	}
	if _, err := w.ai.Embed(w.AsTenant(w.anna.Tenant), model.EmbedRequest{Scope: docs(doc), Texts: []string{secret}}); !errors.Is(err, app.ErrAINoMeaning) {
		t.Errorf("vectors: %v", err)
	}
	if n := len(w.fake.Requests("")); n != 0 {
		t.Errorf("%d requests went to the installation", n)
	}
	// The key goes with its address.
	list.Problem = ""
	if status, _ := w.As(w.anna).JSON("POST", "/me/ai/own/models", in(map[string]any{"key": ""}), &list); status != http.StatusOK || list.Problem != "" {
		t.Errorf("stored key: %d %+v", status, list)
	}
	evil := other(t, fakeai.Options{})
	if status, _ := w.As(w.anna).JSON("POST", "/me/ai/own/models", in(map[string]any{"key": "", "baseUrl": evil.URL + "/v1"}), nil); status != http.StatusUnprocessableEntity {
		t.Errorf("another address with the stored key: %d", status)
	}
}

func (w *world) saveAs(p dbtest.Person, in map[string]any) (out model.MyAI) {
	w.t.Helper()
	if status, code := w.As(p).JSON("PUT", "/me/ai/own", in, &out); status != http.StatusOK || out.Own == nil {
		w.t.Fatalf("save: %d %s", status, code)
	}
	return out
}

func TestOwnAddressesStayOutside(t *testing.T) {
	t.Parallel()
	w := setup(t) // private addresses are closed
	f := other(t, fakeai.Options{})
	for _, url := range []string{f.URL + "/v1", "https://127.0.0.1/v1", "https://localhost/v1", "http://example.org/v1", "https://10.0.0.1/v1"} {
		if status, _ := w.As(w.anna).JSON("POST", "/me/ai/own/test", map[string]any{"kind": "other", "baseUrl": url, "key": ownKey, "modelChat": "chat"}, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", url, status)
		}
	}
	if len(f.Requests("")) != 0 {
		t.Error("somebody was asked")
	}
}

func TestOwnHetznerAndScans(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.HetznerAPIKey = "" }) // nothing but own accounts
	var me struct{ Features model.Features }
	w.As(w.anna).JSON("GET", "/me", nil, &me)
	if me.Features.AI {
		t.Error("there is no AI yet")
	}
	// The fake takes the same key for both.
	mine := w.saveAs(w.anna, map[string]any{"kind": "hetzner", "key": "fake-key", "scanKey": "fake-key"})
	if !mine.Own.HasScanKey || !mine.Own.Meaning {
		t.Errorf("%+v", mine.Own)
	}
	w.As(w.anna).JSON("GET", "/me", nil, &me)
	if !me.Features.AI {
		t.Error("the own AI is not offered")
	}
	w.fake.Reset()
	scan, err := fakeai.ScanPDF("Rechnung der Stadtwerke")
	if err != nil {
		t.Fatal(err)
	}
	doc := w.Document(w.anna.Tenant, "Scan")
	read := func(tenant, doc model.ID) string {
		r, err := w.ai.OCR(w.AsTenant(tenant), model.OCRRequest{Scope: docs(doc), Data: scan, MIME: "application/pdf", Lang: "de"})
		if err != nil {
			t.Error(err)
		}
		return r.Usage.Provider
	}
	if p := read(w.anna.Tenant, doc); p != "mistral" || len(w.fake.Requests("ocr")) != 1 {
		t.Errorf("with a key for scans: %s", p)
	}
	mine = w.saveAs(w.anna, map[string]any{"kind": "hetzner", "scanKey": ""})
	w.fake.Reset()
	if p := read(w.anna.Tenant, doc); mine.Own.HasScanKey || p == "mistral" || len(w.fake.Requests("ocr")) != 0 {
		t.Errorf("without one: %s", p)
	}
}
