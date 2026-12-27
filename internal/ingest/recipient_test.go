package ingest_test

import (
	"context"
	"encoding/json"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// letterAI says for whom every document is.
type letterAI struct {
	app.AI
	addressee string
}

func (a *letterAI) Extract(ctx context.Context, r model.ExtractRequest, out any) (model.AIUsage, error) {
	if r.SchemaName != "document" {
		return a.AI.Extract(ctx, r, out)
	}
	b, err := json.Marshal(map[string]any{"title": "Rechnung", "docDate": "2025-01-10", "correspondent": "Stadtwerk", "lang": "de", "confidence": 1, "addressee": a.addressee})
	if err != nil {
		return model.AIUsage{}, err
	}
	return model.AIUsage{}, json.Unmarshal(b, out)
}

func TestLettersForStrangers(t *testing.T) {
	e := start(t)
	ai := &letterAI{AI: e.App.Services.AI()}
	e.App.Services.SetAI(ai)
	anna, ben := e.User("Anna"), e.User("Ben")
	both := e.Tenant("virtual", "Eltern")
	e.Member(both, anna.ID, "admin", "active")
	e.Member(both, ben.ID, "viewer", "active")
	e.Exec(`update tenants set ai_policy_default = 'none' where id = $1`, ben.Tenant) // so the model does not know the name
	recipient := func(id model.ID) string {
		return dbtest.Get[string](e.Env, `select coalesce((select value from facts where key = 'recipient' and document_id = '`+string(id)+`'), '')`)
	}
	ai.addressee = "Karl Fremd"
	doc := e.add(anna, "a.pdf", textPDF("Rechnung 10.01.2025 an Karl Fremd")).ID
	if got := recipient(doc); got != "Karl Fremd" {
		t.Errorf("a stranger: %q", got)
	}
	ai.addressee = "Ben Muster"
	if got := recipient(e.add(anna, "b.pdf", textPDF("Rechnung 11.01.2025 an Ben Muster")).ID); got != "" {
		t.Errorf("somebody without AI is no stranger: %q", got)
	}
	ai.addressee = "Paul Erfunden"
	c := e.add(anna, "c.pdf", textPDF("Hausordnung ohne Empfaenger")).ID
	if got := recipient(c); got != "" {
		t.Errorf("made up: %q", got)
	}
	if got := dbtest.Get[string](e.Env, `select coalesce(doc_date::text, '') from documents where id = '`+string(c)+`'`); got != "" {
		t.Errorf("a date that is not in the text: %q", got)
	}
}
