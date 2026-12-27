package modules_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

// stack makes one document of two parts. The parts have in them all that some
// place could list, count or sum.
func stack(s *apptest.Server, tenant model.ID) (whole model.ID, parts [2]model.ID) {
	tag := s.Tag(tenant, "Stapel")
	fill := func(title string) model.ID {
		id := s.Document(tenant, title)
		s.Exec(`update documents set status = 'filed', filed_at = now(), doc_date = '2026-03-01', correspondent_name = 'Stadtwerke' where id = $1`, id)
		s.Exec(`insert into pages (document_id, n, text, source) values ($1, 1, $2, 'pdf_text')`, id, "Rechnung über Strom "+title)
		s.Exec(`insert into chunks (id, document_id, tenant_id, idx, page_from, page_to, text) values (uuidv7(), $1, $2, 0, 1, 1, $3)`, id, tenant, "Rechnung über Strom "+title)
		s.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', '10.00', 'EUR', 'user')`, id)
		s.Exec(`insert into deadlines (document_id, tenant_id, kind, derived, date) values ($1, $2, 'due', true, current_date + 2)`, id, tenant)
		s.Exec(`insert into document_tags (document_id, tag_id, tenant_id, state) values ($1, $2, $3, 'confirmed')`, id, tag, tenant)
		return id
	}
	whole = fill("Ganzes")
	parts = [2]model.ID{fill("Teilstück eins"), fill("Teilstück zwei")}
	for i, id := range parts {
		s.Exec(`update documents set part_from = status, status = 'part', part_of = $2, part_no = $3 where id = $1`, id, whole, i+1)
	}
	return whole, parts
}

// Whoever sees a stack finds its parts nowhere else, and nothing counts twice.
func TestPartsAreShownOnce(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}})
	anna, ben := s.User("Anna"), s.User("Ben")
	whole, parts := stack(s, anna.Tenant)
	s.ShareDocument(anna.Tenant, parts[0], ben.Tenant, "read")

	a := s.As(anna)
	for _, path := range []string{
		"/documents", "/documents?status=filed", "/documents?q=Teilst%C3%BCck", "/search?q=Strom", "/search?q=Teilst%C3%BCck", "/search/quick?q=Teilst", "/deadlines",
		"/stats", "/stats/documents?list=largest", "/stats/documents?list=filed", "/stats/documents?list=open", "/stats/spending", "/stats/filing", "/tips", "/chats", "/exports",
	} {
		var out json.RawMessage
		if status, code := a.JSON(http.MethodGet, path, nil, &out); status != http.StatusOK {
			t.Errorf("%s: %d %s", path, status, code)
		}
		for i, id := range parts {
			if text := string(out); strings.Contains(text, string(id)) || strings.Contains(text, "Teilstück") {
				t.Errorf("%s shows part %d: %.300s", path, i+1, text)
			}
		}
	}
	if n := apptest.Get[model.Page[model.Document]](a, "/documents").Total; n != 1 {
		t.Errorf("%d documents, want 1", n)
	}
	for _, x := range apptest.Get[model.Page[model.Tag]](a, "/tags").Items {
		if x.Name == "Stapel" && (x.DocumentCount == nil || *x.DocumentCount != 1) {
			t.Errorf("the tag counts %d documents, want 1", *x.DocumentCount)
		}
	}
	if n := dbtest.Get[int](s.Env, `select sum(n)::int from metrics_library`); n != 1 {
		t.Errorf("metrics count %d documents, want 1", n)
	}
	if status, _ := a.JSON(http.MethodGet, "/documents/"+string(parts[0]), nil, nil); status != http.StatusOK {
		t.Errorf("the page of a part: %d", status)
	}

	// Ben sees one part and knows nothing of the rest.
	list := apptest.Get[model.Page[model.Document]](s.As(ben), "/documents")
	if list.Total != 1 || list.Items[0].ID != parts[0] {
		t.Errorf("Ben sees %+v", list)
	}
	s.ShareDocument(anna.Tenant, whole, ben.Tenant, "read")
	list = apptest.Get[model.Page[model.Document]](s.As(ben), "/documents")
	if list.Total != 1 || list.Items[0].ID != whole {
		t.Errorf("Ben sees the stack as %+v", list)
	}
}
