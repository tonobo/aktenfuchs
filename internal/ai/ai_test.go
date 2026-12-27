package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const secret = "Kennwort Rotkehlchen"

type world struct {
	*apptest.Server
	t         *testing.T
	fake      *fakeai.Server
	ai        app.AI
	anna, ben dbtest.Person
}

func setup(t *testing.T, change ...func(*config.Config)) *world {
	t.Helper()
	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{ai.Register}, Config: func(c *config.Config) {
		fake.Configure(c)
		for _, f := range change {
			f(c)
		}
	}})
	ai.SetTimeouts(s.App, 20*time.Second, 20*time.Second)
	return &world{Server: s, t: t, fake: fake, ai: s.App.Services.AI(), anna: s.User("Anna"), ben: s.User("Ben")}
}

func (w *world) none(doc model.ID) {
	w.Exec(`update documents set ai_policy = 'none' where id = $1`, doc)
}

func docs(ids ...model.ID) model.AIScope { return model.AIScope{Docs: ids} }

type answer struct {
	Title string `json:"title"`
	Lang  string `json:"lang"`
}

const schema = `{"type":"object","required":["title","lang"],"additionalProperties":false,"properties":{"title":{"type":"string"},"lang":{"type":"string","enum":["de","en"]}}}`

func (w *world) chat(ctx context.Context, scope model.AIScope) error {
	_, err := w.ai.Chat(ctx, model.ChatRequest{Scope: scope, Messages: []model.ChatTurn{{Role: model.TurnUser, Content: secret}}}, nil)
	return err
}

func (w *world) extract(ctx context.Context, scope model.AIScope) (answer, error) {
	var a answer
	_, err := w.ai.Extract(ctx, model.ExtractRequest{Scope: scope, Prompt: secret, Schema: json.RawMessage(schema)}, &a)
	return a, err
}

// all sends the same thing in every way there is.
func (w *world) all(ctx context.Context, scope model.AIScope) map[string]error {
	_, extract := w.extract(ctx, scope)
	_, embed := w.ai.Embed(ctx, model.EmbedRequest{Scope: scope, Texts: []string{secret}})
	return map[string]error{"chat": w.chat(ctx, scope), "extract": extract, "embed": embed}
}

func TestGuard(t *testing.T) {
	t.Parallel()
	w := setup(t)
	open, closed, trashed, bens := w.Document(w.anna.Tenant, "Offen"), w.Document(w.anna.Tenant, "Zu"), w.Document(w.anna.Tenant, "Weg"), w.Document(w.ben.Tenant, "Bens")
	w.none(closed)
	w.Exec(`update documents set status = 'trashed', trashed_from = 'filed', trashed_at = now() where id = $1`, trashed)
	anna, ben := w.Context(w.anna), w.Context(w.ben)

	for name, c := range map[string]struct {
		ctx   context.Context
		scope model.AIScope
		want  error // nil: any error
	}{
		"none":              {anna, docs(closed), app.ErrPolicyNone},
		"one of two none":   {anna, docs(open, closed), app.ErrPolicyNone},
		"somebody else's":   {ben, docs(open), app.ErrPolicyNone},
		"one of two hidden": {ben, docs(bens, open), app.ErrPolicyNone},
		"in the trash":      {anna, docs(trashed), app.ErrPolicyNone},
		"unknown":           {anna, docs(model.NewID()), app.ErrPolicyNone},
		"job elsewhere":     {w.AsTenant(w.ben.Tenant), docs(open), app.ErrPolicyNone},
		"job with none":     {w.AsTenant(w.anna.Tenant), docs(closed), app.ErrPolicyNone},
		"nothing said":      {anna, model.AIScope{}, nil},
		"both said":         {anna, model.AIScope{Docs: []model.ID{open}, NoDocuments: true}, nil},
		"empty id":          {anna, docs(open, ""), nil},
		"no actor":          {t.Context(), docs(open), nil},
	} {
		for op, err := range w.all(c.ctx, c.scope) {
			if err == nil || c.want != nil && !errors.Is(err, c.want) || c.want == nil && errors.Is(err, app.ErrPolicyNone) {
				t.Errorf("%s, %s: %v", name, op, err)
			}
		}
	}
	inTrash := docs(trashed)
	inTrash.Trash = []model.ID{trashed}
	for op, err := range w.all(ben, inTrash) {
		if !errors.Is(err, app.ErrPolicyNone) {
			t.Errorf("somebody else's trash, %s: %v", op, err)
		}
	}
	if r := w.fake.Requests(""); len(r) != 0 {
		t.Fatalf("%d requests went out", len(r))
	}
	for op, err := range w.all(anna, docs(open, open)) { // twice is not two
		if err != nil {
			t.Errorf("allowed, %s: %v", op, err)
		}
	}
	for op, err := range w.all(w.AsTenant(w.anna.Tenant), docs(open)) {
		if err != nil {
			t.Errorf("job, %s: %v", op, err)
		}
	}
	if err := w.chat(anna, model.AIScope{NoDocuments: true}); err != nil {
		t.Errorf("without documents: %v", err)
	}
}

func TestGuardFollowsSharesAndMemberships(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Geteilt")
	group := w.Tenant("virtual", "Eltern")
	w.Member(group, w.ben.ID, "viewer", "active")
	share := w.ShareDocument(w.anna.Tenant, doc, group, "read")
	ben := w.Context(w.ben) // keeps the membership of now, like a long chat
	if err := w.chat(ben, docs(doc)); err != nil {
		t.Fatalf("shared: %v", err)
	}
	w.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, group, w.ben.ID)
	if err := w.chat(ben, docs(doc)); !errors.Is(err, app.ErrPolicyNone) {
		t.Errorf("after leaving the group: %v", err)
	}

	w.Member(group, w.ben.ID, "viewer", "active")
	ben = w.Context(w.ben)
	narrow, _ := tenancy.For(ben)
	narrow.Read = nil
	if err := w.chat(tenancy.With(t.Context(), narrow), docs(doc)); !errors.Is(err, app.ErrPolicyNone) {
		t.Errorf("a narrowed actor got more rights: %v", err)
	}
	w.none(doc)
	if err := w.chat(ben, docs(doc)); !errors.Is(err, app.ErrPolicyNone) {
		t.Errorf("none applies to the receiver too: %v", err)
	}
	w.Exec(`update documents set ai_policy = 'standard' where id = $1`, doc)
	w.Exec(`delete from shares where id = $1`, share)
	if err := w.chat(ben, docs(doc)); !errors.Is(err, app.ErrPolicyNone) {
		t.Errorf("after the share ended: %v", err)
	}
	if n := len(w.fake.Requests("")); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// Between two requests of one call the document becomes "none".
func TestGuardRunsBeforeEveryTry(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		failure fakeai.Failure
		run     func(w *world, ctx context.Context, doc model.ID) error
	}{
		"retry after 429": {fakeai.Failure{Status: 429, RetryAfter: 1}, func(w *world, ctx context.Context, doc model.ID) error { return w.chat(ctx, docs(doc)) }},
		"retry after 500": {fakeai.Failure{Status: 500}, func(w *world, ctx context.Context, doc model.ID) error {
			_, err := w.extract(ctx, docs(doc))
			return err
		}},
		"repair": {fakeai.Failure{Garbage: true}, func(w *world, ctx context.Context, doc model.ID) error {
			_, err := w.extract(ctx, docs(doc))
			return err
		}},
		"next batch": {fakeai.Failure{Path: "nothing"}, func(w *world, ctx context.Context, doc model.ID) error {
			_, err := w.ai.Embed(ctx, model.EmbedRequest{Scope: docs(doc), Texts: make([]string, 100)})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := setup(t)
			doc := w.Document(w.anna.Tenant, "Umgeschaltet")
			w.fake.Fail(c.failure)
			w.fake.OnRequest(func(fakeai.Request) { w.none(doc) })
			if err := c.run(w, w.Context(w.anna), doc); !errors.Is(err, app.ErrPolicyNone) {
				t.Errorf("error %v", err)
			}
			if n := len(w.fake.Requests("")); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
		})
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	t.Parallel()
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	first := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer first.Close()
	w := setup(t, func(c *config.Config) { c.HetznerURL = first.URL })
	if err := w.chat(w.Context(w.anna), model.AIScope{NoDocuments: true}); err == nil || elsewhere.Load() != 0 {
		t.Errorf("error %v, %d requests elsewhere", err, elsewhere.Load())
	}
}

func TestChat(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.ModelChat = "zai-org/GLM-5.3" })
	doc := w.Document(w.anna.Tenant, "Vertrag")
	tools := []model.ToolDef{{Name: "search_documents", Description: "Finds documents", Parameters: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string"}}}`)},
		{Name: "list_tags"}}
	turns := []model.ChatTurn{{Role: model.TurnSystem, Content: "Cite like [1]."}, {Role: model.TurnUser, Content: "Wo ist der Mietvertrag?"}}
	ctx := w.Context(w.anna)

	res, err := w.ai.Chat(ctx, model.ChatRequest{Scope: model.AIScope{NoDocuments: true}, Messages: turns, Tools: tools}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.FinishReason != "tool_calls" || len(res.Message.ToolCalls) != 1 || res.Message.ToolCalls[0].Name != "search_documents" ||
		string(res.Message.ToolCalls[0].Arguments) != `{"query":"Mietvertrag"}` || res.Message.ToolCalls[0].ID == "" {
		t.Fatalf("result %+v", res)
	}
	turns = append(turns, res.Message, model.ChatTurn{Role: model.TurnTool, ToolCallID: res.Message.ToolCalls[0].ID,
		Content: `[{"id":"` + string(doc) + `","title":"Mietvertrag","page":1,"text":"Mietvertrag über die Wohnung"}]`})
	var streamed strings.Builder
	pieces := 0
	res, err = w.ai.Chat(ctx, model.ChatRequest{Scope: docs(doc), Messages: turns, Tools: tools}, func(s string) error {
		pieces++
		streamed.WriteString(s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FinishReason != "stop" || !strings.Contains(res.Message.Content, "Mietvertrag** [1]") || streamed.String() != res.Message.Content || pieces < 3 {
		t.Errorf("%d pieces, %q: %+v", pieces, streamed.String(), res)
	}
	if strings.Contains(res.Message.Content, "Mal sehen") {
		t.Error("the model's thinking is in the answer")
	}

	if res.Usage.TokensIn == 0 || res.Usage.TokensOut == 0 || res.Usage.Cost == "0" || res.Usage.Currency != "EUR" {
		t.Errorf("usage %+v", res.Usage)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where tenant_id = $1 and user_id = $2 and operation = 'chat' and cost > 0`, w.anna.Tenant, w.anna.ID); n != 2 {
		t.Errorf("%d usage rows", n)
	}
	if got := dbtest.Get[string](w.Env, `select cost::text from ai_usage where document_id = $1`, doc); got != res.Usage.Cost {
		t.Errorf("cost %s in the books, %s returned", got, res.Usage.Cost)
	}

	stop := errors.New("the browser is gone")
	if _, err := w.ai.Chat(ctx, model.ChatRequest{Scope: docs(doc), Messages: turns, Tools: tools}, func(string) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("error of the receiver: %v", err)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where document_id = $1 and tokens_in > 0`, doc); n != 2 {
		t.Errorf("a stopped answer was not booked: %d rows", n)
	}
}

func TestBrokenArgumentsCanBeStoredAndSentAgain(t *testing.T) {
	t.Parallel()
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Calls []struct{ Function struct{ Arguments string } } `json:"tool_calls"`
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 1 {
			got.Store(body.Messages[1].Calls[0].Function.Arguments)
		}
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"x","arguments":"{\"a\": "}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	w := setup(t, func(c *config.Config) { c.HetznerURL = srv.URL })
	none := model.AIScope{NoDocuments: true}
	res, err := w.ai.Chat(w.Context(w.anna), model.ChatRequest{Scope: none, Messages: []model.ChatTurn{{Role: "user", Content: "a"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := res.Message.ToolCalls[0]
	if !json.Valid(c.Arguments) || c.ID == "" {
		t.Errorf("tool call %+v", c)
	}
	_, err = w.ai.Chat(w.Context(w.anna), model.ChatRequest{Scope: none, Messages: []model.ChatTurn{{Role: "user", Content: "a"}, res.Message, {Role: "tool", ToolCallID: c.ID}}}, nil)
	if err != nil || got.Load() != `{"a": ` {
		t.Errorf("sent back %q, %v", got.Load(), err)
	}
}

func TestExtract(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.ModelExtract = "zai-org/GLM-5.3-Flash" })
	doc := w.Document(w.anna.Tenant, "Brief")
	ctx := w.AsTenant(w.anna.Tenant)
	if a, err := w.extract(ctx, docs(doc)); err != nil || a.Lang != "de" || a.Title == "" {
		t.Errorf("%+v, %v", a, err)
	}

	w.fake.Reset()
	w.fake.Fail(fakeai.Failure{Garbage: true})
	if a, err := w.extract(ctx, docs(doc)); err != nil || a.Lang != "de" {
		t.Errorf("after a repair: %+v, %v", a, err)
	}
	log := w.fake.Requests("")
	if len(log) != 2 || !strings.Contains(log[1].Text, "does not follow the schema") || !strings.Contains(string(log[0].Body), `"reasoning_effort":"low"`) {
		t.Errorf("log %+v", log)
	} else if !strings.Contains(string(log[0].Body), `"temperature":0,`) || !strings.Contains(string(log[1].Body), `"temperature":0.5`) {
		t.Error("the same question again would go wrong in the same way")
	}

	w.fake.Reset()
	w.fake.Fail(fakeai.Failure{Garbage: true, Times: 5})
	a := answer{Title: "vorher"}
	_, err := w.ai.Extract(ctx, model.ExtractRequest{Scope: docs(doc), Prompt: secret, Schema: json.RawMessage(schema)}, &a)
	if err == nil || strings.Contains(err.Error(), "Ergebnis") || a.Title != "vorher" || len(w.fake.Requests("")) != 2 {
		t.Errorf("no valid answer: %v, %+v, %d requests", err, a, len(w.fake.Requests("")))
	}
	// 1 + 2 + 2 requests, all paid, all booked on the job's tenant.
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where tenant_id = $1 and document_id = $2 and user_id is null and operation = 'extract'`, w.anna.Tenant, doc); n != 5 {
		t.Errorf("%d usage rows, want 5", n)
	}
}

func TestExtractChecksTheSchema(t *testing.T) {
	t.Parallel()
	var content atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content.Load()}, "finish_reason": "stop"}}})
	}))
	defer srv.Close()
	w := setup(t, func(c *config.Config) { c.HetznerURL = srv.URL })
	for text, ok := range map[string]bool{
		`{"title":"A","lang":"de"}`:                       true,
		"```json\n{\"title\":\"A\",\"lang\":\"de\"}\n```": true,
		`{"title":"A","lang":"fr"}`:                       false,
		`{"title":7,"lang":"de"}`:                         false,
		`{"title":"A"}`:                                   false,
		`{"title":"A","lang":"de","x":1}`:                 false,
		`{"title":"A","lang":"de"} fertig`:                false,
		`[]`:                                              false,
		``:                                                false,
	} {
		content.Store(text)
		if _, err := w.extract(w.Context(w.anna), model.AIScope{NoDocuments: true}); (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestEmbed(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Viele Stücke")
	texts := make([]string, 150)
	for i := range texts {
		texts[i] = strings.Repeat("wort ", i)
	}
	texts[3], texts[149] = "Strom", strings.Repeat("ä", 50_000)
	ctx := w.AsTenant(w.anna.Tenant)
	res, err := w.ai.Embed(ctx, model.EmbedRequest{Scope: docs(doc), Texts: texts})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Vectors) != 150 || len(res.Vectors[149]) != 1024 || res.Model != "embed" || len(w.fake.Requests("")) != 3 {
		t.Errorf("%d vectors, model %s, %d requests", len(res.Vectors), res.Model, len(w.fake.Requests("")))
	}
	single, err := w.ai.Embed(ctx, model.EmbedRequest{Scope: docs(doc), Texts: []string{"Strom"}})
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range single.Vectors[0] {
		if res.Vectors[3][i] != x {
			t.Fatal("the vectors are in the wrong order")
		}
	}
	w.fake.Fail(fakeai.Failure{Cut: true, Times: 9})
	if res, err := w.ai.Embed(ctx, model.EmbedRequest{Scope: docs(doc), Texts: []string{"a", "b"}}); err == nil || res.Vectors != nil {
		t.Errorf("a missing vector went unnoticed: %v", err)
	}
}

// How a job goes on after an error: what the queue does with it.
func TestErrorsAndRetries(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Brief")
	ctx := w.Context(w.anna)
	permanent, later := jobs.Permanent(errors.New("x")), jobs.RetryAfter(errors.New("x"), 1)
	for _, c := range []struct {
		name     string
		failure  fakeai.Failure
		requests int
		kind     error // the wrapper for the queue
		is       error
	}{
		{"passes", fakeai.Failure{Status: 503, Times: 2}, 3, nil, nil},
		{"outage", fakeai.Failure{Status: 503, Times: 9}, 3, later, &httpx.Error{Code: "ai_unavailable"}},
		{"broken off", fakeai.Failure{Cut: true, Times: 9}, 3, later, &httpx.Error{Code: "ai_unavailable"}},
		{"budget", fakeai.Failure{Status: 429, Message: "ResourceExhausted - token limit exceeded"}, 1, later, httpx.ErrRateLimited},
		{"too long", fakeai.Failure{Status: 504}, 1, errors.New("counts"), &httpx.Error{Code: "ai_unavailable"}},
		{"key", fakeai.Failure{Status: 401}, 1, errors.New("counts"), &httpx.Error{Code: "ai_unavailable"}},
		{"refused", fakeai.Failure{Status: 400, Message: secret}, 1, permanent, &httpx.Error{Code: "ai_unavailable"}},
		{"short limit", fakeai.Failure{Status: 429, RetryAfter: 1}, 2, nil, nil},
		{"long limit", fakeai.Failure{Status: 429, RetryAfter: 60}, 1, later, httpx.ErrRateLimited}, // blocks the model: last
	} {
		w.fake.Reset()
		w.fake.Fail(c.failure)
		_, err := w.extract(ctx, docs(doc))
		if (err == nil) != (c.kind == nil) || c.is != nil && !errors.Is(err, c.is) || errors.Is(err, app.ErrUnavailable) {
			t.Errorf("%s: %v", c.name, err)
		}
		if err != nil {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error quotes the provider: %v", c.name, err)
			}
			for kind, want := range map[string]error{"permanent": permanent, "later": later} {
				if got := sameType(err, want); got != (c.kind == want) {
					t.Errorf("%s: %s = %v", c.name, kind, got)
				}
			}
		}
		if n := len(w.fake.Requests("")); n != c.requests {
			t.Errorf("%s: %d requests, want %d", c.name, n, c.requests)
		}
	}
	// The next request to this model does not even try.
	if _, err := w.extract(ctx, docs(doc)); !errors.Is(err, httpx.ErrRateLimited) || len(w.fake.Requests("")) != 1 {
		t.Errorf("while blocked: %v", err)
	}
	if err := w.chat(ctx, docs(doc)); err != nil {
		t.Errorf("another model: %v", err)
	}
}

func TestTimeouts(t *testing.T) {
	t.Parallel()
	w := setup(t)
	ai.SetTimeouts(w.App, 300*time.Millisecond, 100*time.Millisecond)
	w.fake.Fail(fakeai.Failure{Delay: 5 * time.Second, Times: 9})
	ctx := w.Context(w.anna)
	start := time.Now()
	if _, err := w.extract(ctx, model.AIScope{NoDocuments: true}); err == nil || !strings.Contains(err.Error(), "no answer in time") {
		t.Errorf("slow: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := w.chat(ctx, model.AIScope{NoDocuments: true}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("canceled: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestWithoutKey(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.HetznerAPIKey, c.MistralAPIKey = "", "" })
	for op, err := range w.all(w.Context(w.anna), model.AIScope{NoDocuments: true}) {
		if !errors.Is(err, app.ErrUnavailable) {
			t.Errorf("%s: %v", op, err)
		}
	}
}

func TestOCR(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.ModelOCR = "mistral-ocr-latest" })
	scan, err := fakeai.ScanPDF("Rechnung der Stadtwerke\n\nGesamtbetrag: 84,75 EUR", "Zweite Seite mit etwas Text")
	if err != nil {
		t.Fatal(err)
	}
	read := func(ctx context.Context, doc model.ID, local bool) (model.OCRResult, error) {
		return w.ai.OCR(ctx, model.OCRRequest{Scope: docs(doc), Data: scan, MIME: "application/pdf", Lang: "de", Local: local})
	}
	check := func(name string, r model.OCRResult, err error, source string, requests int) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.Source != source || len(r.Pages) != 2 || r.Pages[1].N != 2 || !strings.Contains(r.Pages[0].Text, "84,75") || r.Pages[0].Confidence == nil {
			t.Errorf("%s: %+v", name, r)
		}
		if n := len(w.fake.Requests("ocr")); n != requests {
			t.Errorf("%s: %d requests, want %d", name, n, requests)
		}
	}
	open, closed := w.Document(w.anna.Tenant, "Scan"), w.Document(w.anna.Tenant, "Privat")
	w.none(closed)
	job := w.AsTenant(w.anna.Tenant)

	r, err := read(job, closed, false)
	check("none", r, err, "tesseract", 0)
	r, err = read(job, open, true)
	check("local", r, err, "tesseract", 0)
	if _, err := read(w.Context(w.ben), open, false); !errors.Is(err, app.ErrPolicyNone) {
		t.Errorf("not visible: %v", err)
	}
	r, err = read(job, open, false)
	check("provider", r, err, "mistral_ocr", 1)
	if r.Usage.Cost != "0.008" || r.Usage.Currency != "USD" || r.Usage.Pages != 2 {
		t.Errorf("usage %+v", r.Usage)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage where provider = 'mistral' and pages = 2 and cost = 0.008 and currency = 'USD'`); n != 1 {
		t.Errorf("%d usage rows", n)
	}

	w.fake.Reset()
	w.fake.Fail(fakeai.Failure{Status: 503, Times: 9})
	if r, err := read(job, open, false); err == nil || len(r.Pages) != 0 {
		t.Errorf("an outage switched to %s, %v", r.Source, err)
	}

	w.fake.Reset()
	w.fake.Fail(fakeai.Failure{Status: 503})
	w.fake.OnRequest(func(fakeai.Request) { w.none(open) })
	r, err = read(job, open, false)
	check("switched to none between two tries", r, err, "tesseract", 1)

	if _, err := w.ai.OCR(job, model.OCRRequest{Scope: docs(closed), Data: []byte("%PDF- broken"), MIME: "application/pdf"}); !sameType(err, jobs.Permanent(errors.New("x"))) {
		t.Errorf("broken file: %v", err)
	}
	big := w.Document(w.anna.Tenant, "Riesig")
	if _, err := w.ai.OCR(job, model.OCRRequest{Scope: docs(big), Data: make([]byte, 51<<20), MIME: "application/pdf"}); !errors.Is(err, httpx.ErrTooLarge) {
		t.Errorf("large file: %v", err)
	}
}

func TestOCRUsesTheConfiguredProvider(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.OCRProvider = config.OCRTesseract })
	scan, err := fakeai.ScanPDF("Guten Tag")
	if err != nil {
		t.Fatal(err)
	}
	doc := w.Document(w.anna.Tenant, "Scan")
	r, err := w.ai.OCR(w.Context(w.anna), model.OCRRequest{Scope: docs(doc), Data: scan, MIME: "application/pdf"})
	if err != nil || r.Source != "tesseract" || len(w.fake.Requests("")) != 0 {
		t.Errorf("%+v, %v", r, err)
	}
}

func TestParallelUse(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Brief")
	ctx := w.Context(w.anna)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := w.extract(ctx, docs(doc)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

// sameType reports whether err is wrapped like want, whose type is private to
// package jobs.
func sameType(err, want error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if strings.TrimPrefix(typeName(err), "*") == strings.TrimPrefix(typeName(want), "*") {
			return true
		}
	}
	return false
}

func typeName(err error) string { return fmt.Sprintf("%T", err) }

// Each use has its own model and effort, also if two uses have the same model.
func TestModelAndEffortOfEachUse(t *testing.T) {
	t.Parallel()
	const flash, qwen = "zai-org/GLM-5.3-Flash", "Qwen/Qwen4-35B-A3B"
	for name, c := range map[string]struct{ sort, effort string }{"another model": {qwen, "none"}, "the same model": {flash, "high"}} {
		w := setup(t, func(c2 *config.Config) {
			c2.ModelChat, c2.ModelExtract, c2.ModelSort = flash, flash, c.sort
			c2.EffortChat, c2.EffortExtract, c2.EffortSort = "max", "low", c.effort
		})
		ctx := w.Context(w.anna)
		var a answer
		for _, use := range []string{"", model.UseSort} {
			if _, err := w.ai.Extract(ctx, model.ExtractRequest{Scope: model.AIScope{NoDocuments: true}, Use: use, Prompt: secret, Schema: json.RawMessage(schema)}, &a); err != nil {
				t.Fatal(name, err)
			}
		}
		for _, use := range []string{"", model.UseExtract} {
			if _, err := w.ai.Chat(ctx, model.ChatRequest{Scope: model.AIScope{NoDocuments: true}, Use: use, Messages: []model.ChatTurn{{Role: model.TurnUser, Content: secret}}}, nil); err != nil {
				t.Fatal(name, err)
			}
		}
		log := w.fake.Requests("")
		want := [][2]string{{flash, "low"}, {c.sort, c.effort}, {flash, "max"}, {flash, "low"}}
		if len(log) != len(want) {
			t.Fatalf("%s: %d requests", name, len(log))
		}
		for i, x := range want {
			var got struct {
				Model  string   `json:"model"`
				Effort string   `json:"reasoning_effort"`
				Heat   *float64 `json:"temperature"`
			}
			if err := json.Unmarshal(log[i].Body, &got); err != nil || (got.Heat != nil) != (i < 2) || got.Model != x[0] || got.Effort != x[1] {
				t.Errorf("%s, request %d: %+v, want %v", name, i, got, x)
			}
		}
	}
}

// A model that does not think can lose itself in a loop. Asked again it thinks.
func TestAnswerWithoutEnd(t *testing.T) {
	t.Parallel()
	w := setup(t, func(c *config.Config) { c.ModelExtract, c.EffortExtract = "Qwen/Qwen4-35B-A3B", "none" })
	w.fake.Fail(fakeai.Failure{Path: "chat", Endless: true})
	var a answer
	if _, err := w.ai.Extract(w.Context(w.anna), model.ExtractRequest{Scope: model.AIScope{NoDocuments: true}, Prompt: secret, Schema: json.RawMessage(schema)}, &a); err != nil {
		t.Fatal(err)
	}
	log := w.fake.Requests("chat")
	if len(log) != 2 || !strings.Contains(string(log[0].Body), `"reasoning_effort":"none"`) || !strings.Contains(string(log[1].Body), `"reasoning_effort":"low"`) {
		t.Errorf("%d requests", len(log))
	}
}
