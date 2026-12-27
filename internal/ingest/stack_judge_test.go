package ingest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// stackAI answers questions about stacks, everything else goes to the fake.
type stackAI struct {
	app.AI
	mu      sync.Mutex
	prompts []string
	say     string // "" for a limit that is reached
}

func (a *stackAI) Extract(ctx context.Context, r model.ExtractRequest, out any) (model.AIUsage, error) {
	if r.SchemaName != "stack" {
		return a.AI.Extract(ctx, r, out)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prompts = append(a.prompts, r.Prompt)
	if a.say == "" {
		return model.AIUsage{}, &httpx.Error{Status: 503, Code: "ai_unavailable"} // as in an outage
	}
	return model.AIUsage{}, json.Unmarshal([]byte(a.say), out)
}

func (a *stackAI) asked() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.prompts)
}

func TestTheModelSortsTheQuestions(t *testing.T) {
	e := start(t)
	ai := &stackAI{AI: e.App.Services.AI()}
	e.App.Services.SetAI(ai)
	anna := e.User("Anna")
	a := e.add(anna, "scan_1.pdf", textPDF("Vertrag V-9900-123 weiter hinten")).ID
	b := e.add(anna, "scan_2.pdf", textPDF("Vertrag V-9900-123 am Anfang")).ID
	state := func() string {
		return dbtest.Get[string](e.Env, `select coalesce(string_agg(concat_ws(' ', coalesce(verdict, '?'), asked, documents[1] = '`+string(b)+`', whole), ','), '') from stack_proposals`)
	}
	e.look()
	if got := state(); got != "? 0 f" || ai.asked() != 1 {
		t.Fatalf("in an outage: %q after %d questions", got, ai.asked())
	}
	ai.say = `{"one": "yes", "order": [2, 1]}`
	again := func() {
		e.Exec(`insert into jobs (kind, tenant_id, dedupe_key) values ('stacks.find', $1, 'all') on conflict do nothing`, anna.Tenant)
		e.look()
	}
	again()
	if got := state(); got != "yes 0 t" {
		t.Errorf("%q", got) // it only sorts: nothing is joined
	}
	again()
	if got := state(); got != "yes 0 t" || ai.asked() != 2 {
		t.Errorf("asked again: %q after %d questions", got, ai.asked())
	}
	if p := ai.prompts[0]; !strings.Contains(p, "weiter hinten") || strings.Contains(p, "scan_1") {
		t.Error(p)
	}

	// Without AI nobody is asked.
	e.Exec(`delete from stack_proposals`)
	e.As(anna).JSON("PATCH", "/documents/"+string(a), map[string]any{"aiPolicy": "none"}, nil)
	e.As(anna).JSON("PATCH", "/documents/"+string(b), map[string]any{"aiPolicy": "none"}, nil)
	again()
	if got := state(); got != "? 0 f" || ai.asked() != 2 {
		t.Errorf("without AI: %q after %d questions", got, ai.asked())
	}
}

// Undo is no refusal: the question is open again. "Take apart" is one.
func TestUndoOfAJoin(t *testing.T) {
	e := start(t)
	ai := &stackAI{AI: e.App.Services.AI(), say: `{"one": "yes", "order": [2, 1]}`}
	e.App.Services.SetAI(ai)
	anna, ben := e.User("Anna"), e.User("Ben")
	e.add(anna, "scan_1.pdf", textPDF("Vertrag V-9900-123 weiter hinten"))
	e.add(anna, "scan_2.pdf", textPDF("Vertrag V-9900-123 am Anfang"))
	e.look()
	f := e.stacks(anna)
	if len(f.Open) != 1 {
		t.Fatalf("%+v", f)
	}
	path, docs := "/stacks/"+string(f.Open[0].ID), []model.ID{f.Open[0].Documents[0].ID, f.Open[0].Documents[1].ID}
	if status, code := e.As(anna).JSON("POST", path+"/join", ids{docs}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.look()
	if status, _ := e.As(ben).JSON("POST", path+"/undo", nil, nil); status != http.StatusNotFound {
		t.Errorf("ben undoes it: %d", status)
	}
	if status, code := e.As(anna).JSON("POST", path+"/undo", nil, nil); status != http.StatusNoContent {
		t.Fatal(status, code)
	}
	e.look()
	if f := e.stacks(anna); len(f.Open) != 1 || f.Open[0].Documents[0].ID != docs[0] || ai.asked() != 1 {
		t.Errorf("after the undo: %+v, %d questions", f, ai.asked())
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from stack_refusals`); n != 0 {
		t.Errorf("%d refusals", n)
	}
	if status, code := e.As(anna).JSON("POST", path+"/undo", nil, nil); status != http.StatusNotFound {
		t.Error("twice:", status, code)
	}
}
