package mcp_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
)

// The text of the mail that a document came with is for the side of the owner:
// a recipient of a share finds it neither with the search nor with the tools,
// which are those of the chat as well.
func TestTextOfTheMailIsNotForRecipients(t *testing.T) {
	t.Parallel()
	w := start(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	id := w.Add(anna.Tenant, searchtest.Doc{Title: "Rechnung", Pages: []string{"Rechnung der Werkstatt", "Nur fuer dich: Quastenflosserbefund"}})
	w.Exec(`update pages set source = 'mail' where document_id = $1 and n = 2`, id)
	w.Exec(`update chunks set owner_only = true where document_id = $1 and page_from = 2`, id)
	w.ShareDocument(anna.Tenant, id, ben.Tenant, "read")

	for _, c := range []struct {
		name  string
		who   dbtest.Person
		reads bool
	}{{"Anna", anna, true}, {"Ben", ben, false}} {
		key := token(t, w, c.who).Token
		pages := call(t, w, key, "get_document", map[string]any{"document_id": id})
		if !strings.Contains(pages, "Werkstatt") || strings.Contains(pages, "Quastenflosser") != c.reads {
			t.Errorf("%s reads %s", c.name, pages)
		}
		// Whole, the end of a compound, a typing error, and by its meaning.
		for _, q := range []string{"Quastenflosserbefund", "befund", "Quastenflosserbefnud", "nur für dich"} {
			if got := call(t, w, key, "search_documents", map[string]any{"query": q}); !c.reads && (strings.Contains(got, "Quastenflosser") || strings.Contains(got, "fuer dich")) {
				t.Errorf("%s finds %q: %s", c.name, q, got)
			}
		}
		var out model.SearchResult
		if status, code := w.As(c.who).JSON("GET", "/search?q=Quastenflosserbefund", nil, &out); status != http.StatusOK {
			t.Fatal(status, code)
		}
		found := slices.ContainsFunc(out.Items, func(h model.SearchHit) bool {
			return slices.Contains(h.Matched, model.MatchText) || slices.ContainsFunc(h.Snippets, func(s model.Snippet) bool { return strings.Contains(s.HTML, "Quastenflosser") })
		})
		if found != c.reads {
			t.Errorf("%s: %+v", c.name, out)
		}
	}
}

// For a connected program it is the same as for an AI: one document without AI
// closes the mail that it came with, for its owner too.
func TestClosedMailsAreNotForPrograms(t *testing.T) {
	t.Parallel()
	w := start(t)
	anna := w.User("Anna")
	bill := w.Add(anna.Tenant, searchtest.Doc{Title: "Kur an der Nordsee", Pages: []string{"Rechnung der Werkstatt", "Nur fuer dich: Quastenflosserbefund"}})
	mail := w.Add(anna.Tenant, searchtest.Doc{Title: "Nachricht", Pages: []string{"Quastenflosserbefund im Original"}})
	part := w.Add(anna.Tenant, searchtest.Doc{Title: "Anlage", Pages: []string{"Ein Blatt."}})
	w.Exec(`update documents set source = '{"subject":"Kur an der Nordsee"}' where id = $1`, bill)
	w.Exec(`update documents set mime = 'message/rfc822' where id = $1`, mail)
	w.Exec(`update pages set source = 'mail' where document_id = $1 and n = 2`, bill)
	w.Exec(`update chunks set owner_only = true where document_id = $1 and page_from = 2`, bill)
	w.Exec(`insert into document_mails (archive, mail, document_id) select $1::uuid, 'key:1', unnest($2::uuid[])`, anna.Tenant, []model.ID{bill, mail, part})
	key := token(t, w, anna).Token
	see := func() string {
		t.Helper()
		out := call(t, w, key, "get_document", map[string]any{"document_id": bill}) + call(t, w, key, "get_document", map[string]any{"document_id": mail})
		for _, q := range []string{"Quastenflosserbefund", "Werkstatt", "Nordsee"} {
			out += call(t, w, key, "search_documents", map[string]any{"query": q})
		}
		return out
	}
	if out := see(); !strings.Contains(out, "Nur fuer dich") || !strings.Contains(out, "im Original") || !strings.Contains(out, "Nordsee") {
		t.Fatalf("setup: %s", out)
	}
	w.NoAI(part)
	out := see()
	if !strings.Contains(out, "Werkstatt") {
		t.Error("the bill itself is still there")
	}
	for _, secret := range []string{"Nur fuer dich", "im Original", "Kur an der"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q is shown: %s", secret, out)
		}
	}
}
