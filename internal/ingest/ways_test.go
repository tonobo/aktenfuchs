package ingest_test

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// Whatever way a document comes into an archive without AI, it is without AI
// there, and nothing of it reaches a provider, also not when it is read again.
// Only a person who uploads and says so can let AI read one. Restoring an export
// is in internal/export, TestRestoreKeepsTheStricterRule.
func TestEveryWayIntoAnArchiveWithoutAI(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	closed := e.Tenant("business", "Praxis")
	e.Member(closed, anna.ID, "admin", "active")
	e.Exec(`update tenants set ai_policy_default = 'none' where id = any ($1::uuid[])`, []model.ID{closed, ben.Tenant})
	n := 0
	word := func() string { n++; return fmt.Sprintf("Geheimwort%dende", n) }
	pdf := func(w string) []byte {
		return textPDF(letter+"\n"+w, "Zweite Seite mit etwas Text darauf und dem Wort "+w)
	}
	post := func(p dbtest.Person, path string, in, out any) {
		t.Helper()
		if status, code := e.As(p).JSON("POST", path, in, out); status/100 != 2 {
			t.Fatal(path, status, code)
		}
	}
	take := func(r model.IngestRequest, w string) model.ID {
		t.Helper()
		r.Files = []model.IngestFile{{Name: "x.pdf", Data: bytes.NewReader(pdf(w))}}
		return e.ingest(closed, r).Items[0].DocumentID
	}
	channel := model.NewID()
	e.Exec(`insert into channels (id, tenant_id, kind, name, ai_policy) values ($1, $2, 'watch', 'Ordner', 'standard')`, channel, closed)

	type way struct {
		name string
		by   dbtest.Person
		// come brings a document that contains w and returns what is there then.
		come func(w string) []model.ID
	}
	// These are read with AI where they are before.
	before := func(w string) model.ID { return e.add(anna, w+".pdf", pdf(w)).ID }
	move := func(w string) model.ID {
		id := before(w)
		post(anna, "/documents/"+string(id)+"/move", map[string]any{"tenantId": closed}, nil)
		return id
	}
	ways := []way{
		{"upload", anna, func(w string) []model.ID {
			return []model.ID{e.add(anna, w+".pdf", pdf(w), "tenantId", string(closed)).ID}
		}},
		{"channel", anna, func(w string) []model.ID {
			return []model.ID{take(model.IngestRequest{Channel: channel, AIPolicy: model.AIStandard, Source: model.Source{Kind: model.SourceWatch}}, w)}
		}},
		{"import", anna, func(w string) []model.ID {
			return []model.ID{take(model.IngestRequest{Tenant: closed, Source: model.Source{Kind: model.SourceImport}, Preset: &model.Preset{Title: "Alt", Pages: []string{w}, Classify: true}}, w)}
		}},
		{"move", anna, func(w string) []model.ID { return []model.ID{move(w)} }},
		{"bulk", anna, func(w string) []model.ID {
			id := before(w)
			var out model.BulkResult
			post(anna, "/documents/bulk", map[string]any{"ids": []model.ID{id}, "action": "move", "tenantId": closed}, &out)
			if len(out.OK) != 1 {
				t.Fatal(out)
			}
			return []model.ID{id}
		}},
		{"handover", ben, func(w string) []model.ID {
			id := before(w)
			var h model.Handover
			post(anna, "/documents/"+string(id)+"/handover", map[string]any{"tenantId": ben.Tenant}, &h)
			post(ben, "/handovers/"+string(h.ID)+"/accept", nil, nil)
			return []model.ID{id}
		}},
		{"split", anna, func(w string) []model.ID {
			var out ids
			post(anna, "/documents/"+string(move(w))+"/split", map[string]any{"ranges": [][]int{{1, 1}, {2, 2}}}, &out)
			return out.IDs
		}},
		{"merge", anna, func(w string) []model.ID {
			var out ids
			post(anna, "/documents/merge", map[string]any{"ids": []model.ID{move(w), e.add(anna, "y.pdf", pdf(word()), "tenantId", string(closed)).ID}}, &out)
			return out.IDs
		}},
	}
	for _, way := range ways {
		w := word()
		docs := way.come(w)
		e.WaitForJobs()
		if len(docs) == 0 || docs[0] == "" {
			t.Fatalf("%s: no document", way.name)
		}
		e.fake.Reset()
		for _, id := range docs {
			if p := dbtest.Get[string](e.Env, `select ai_policy from documents where id = $1`, id); p != "none" {
				t.Errorf("%s: %s", way.name, p)
			}
			if n := e.count(`select count(*) from chunks where document_id = $1 and embedding is not null`, id); n != 0 {
				t.Errorf("%s: %d vectors are left", way.name, n)
			}
			if status, code := e.As(way.by).JSON("POST", "/documents/"+string(id)+"/reprocess", nil, nil); status != http.StatusOK {
				t.Fatal(way.name, status, code)
			}
		}
		e.WaitForJobs()
		if got := e.fake.Requests(""); len(got) != 0 {
			t.Errorf("%s: %d requests, the first to %s", way.name, len(got), got[0].Path)
		}
	}
	// What comes in directly has never been with AI, not even at first.
	for i, name := range []string{"upload", "channel", "import"} {
		e.fake.Reset()
		if ways[i].name != name {
			t.Fatal(ways[i].name)
		}
		ways[i].come(word())
		e.WaitForJobs()
		if n := len(e.fake.Requests("")); n != 0 {
			t.Errorf("%s: %d requests", name, n)
		}
	}
	// The same path does send where the archive allows it.
	e.fake.Reset()
	w := word()
	before(w)
	e.WaitForJobs()
	if !e.fake.Saw(w) {
		t.Error("nothing is ever sent, so this test proves nothing")
	}
}
