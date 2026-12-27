package ingest_test

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func TestJoinAndTakeApart(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	one := e.add(anna, "eins.pdf", textPDF("Erste Seite: Ein Brief über den Garten"))
	two := e.add(anna, "zwei.pdf", textPDF("Zweite Seite: mit der Bitte um Rückruf"))
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(two.ID)+"/file", nil, nil); status >= 300 {
		t.Fatal(status, code)
	}
	for _, id := range []model.ID{one.ID, two.ID} {
		e.ShareDocument(anna.Tenant, id, ben.Tenant, "read")
	}
	e.ShareDocument(anna.Tenant, two.ID, cleo.Tenant, "read")
	order := ids{[]model.ID{two.ID, one.ID}}
	join := func() (model.ID, int, string) {
		t.Helper()
		var out ids
		status, code := e.As(anna).JSON("POST", "/documents/merge", order, &out)
		e.WaitForJobs()
		if len(out.IDs) != 1 {
			return "", status, code
		}
		return out.IDs[0], status, code
	}
	id, status, code := join()
	if status != http.StatusOK {
		t.Fatal(status, code)
	}

	d := e.get(anna, id)
	if len(d.MadeOf) != 2 || d.MadeOf[0].ID != two.ID || d.MadeOf[1].ID != one.ID || d.Status != model.StatusInbox || d.PageCount != 2 {
		t.Errorf("made of %+v, %s, %d pages", d.MadeOf, d.Status, d.PageCount)
	}
	if text := e.text(id); strings.Index(text, "Zweite") > strings.Index(text, "Erste") {
		t.Errorf("order of the pages: %q", text)
	}
	part := e.get(anna, one.ID)
	if part.Status != model.StatusPart || part.PartOf == nil || part.PartOf.ID != id {
		t.Errorf("the part: %s %+v", part.Status, part.PartOf)
	}
	if n := apptest.Get[model.Page[model.Document]](e.As(anna), "/documents").Total; n != 1 {
		t.Errorf("%d documents in the list", n)
	}
	// Ben saw both, Cleo one of them.
	if status, _ := e.As(ben).JSON("GET", "/documents/"+string(id), nil, nil); status != http.StatusOK {
		t.Errorf("Ben: %d", status)
	}
	if status, _ := e.As(cleo).JSON("GET", "/documents/"+string(id), nil, nil); status != http.StatusNotFound {
		t.Errorf("Cleo sees the whole: %d", status)
	}
	if d := e.get(cleo, two.ID); d.PartOf != nil {
		t.Error("Cleo learns that there is more")
	}

	path := "/documents/" + string(one.ID)
	for what, status := range map[string]int{
		"trash": first(e.As(anna).JSON("DELETE", path, nil, nil)), "title": first(e.As(anna).JSON("PATCH", path, map[string]any{"title": "x"}, nil)),
		"split": first(e.As(anna).JSON("POST", path+"/split", map[string]any{"ranges": [][]int{{1, 1}}}, nil)), "read again": first(e.As(anna).JSON("POST", path+"/reprocess", nil, nil)),
		"join twice": first(e.As(anna).JSON("POST", "/documents/merge", order, nil)),
	} {
		if status != http.StatusConflict {
			t.Errorf("a part alone, %s: %d", what, status)
		}
	}

	if status, _ := e.As(ben).JSON("POST", "/documents/"+string(id)+"/apart", nil, nil); status != http.StatusForbidden {
		t.Errorf("Ben takes it apart: %d", status)
	}
	var back ids
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/apart", nil, &back); status != http.StatusOK || !slices.Equal(back.IDs, order.IDs) {
		t.Fatal(status, code, back)
	}
	if a, b, whole := e.get(anna, one.ID), e.get(anna, two.ID), e.get(anna, id); a.Status != model.StatusInbox || b.Status != model.StatusFiled || whole.Status != model.StatusTrashed || a.PartOf != nil {
		t.Errorf("taken apart: %s, %s, %s", a.Status, b.Status, whole.Status)
	}
	if a, before := e.get(anna, one.ID), one; a.Title != before.Title || len(a.Facts) != len(before.Facts) {
		t.Errorf("%+v, before %+v", a.Document, before.Document)
	}
	if status, _ := e.As(anna).JSON("POST", "/documents/"+string(id)+"/apart", nil, nil); status != http.StatusConflict {
		t.Errorf("apart twice: %d", status)
	}

	// The same again: the file is known, and comes back out of the trash.
	again, status, code := join()
	if status != http.StatusOK {
		t.Fatal(status, code)
	}
	if d := e.get(anna, again); d.Status != model.StatusInbox || len(d.MadeOf) != 2 {
		t.Errorf("joined again: %s, %d parts", d.Status, len(d.MadeOf))
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from documents where status <> 'trashed' and part_of is null`); n != 1 {
		t.Errorf("%d documents", n)
	}
}

// An order of mails is undone, but one of its documents was joined since.
func TestTrashingAPartTakesTheStackApart(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	list := []model.ID{}
	for _, text := range []string{"Der erste Brief", "Der zweite Brief", "Der dritte Brief"} {
		list = append(list, e.add(anna, text+".pdf", textPDF(text+" über den Garten")).ID)
	}
	var inner, outer ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{list[:2]}, &inner); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{[]model.ID{inner.IDs[0], list[2]}}, &outer); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if err := e.App.DB.Tx(e.Context(anna), func(ctx context.Context, tx pgx.Tx) error { return e.App.Services.Documents().Trash(ctx, tx, list[0]) }); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[model.ID]model.DocStatus{list[0]: model.StatusTrashed, list[1]: model.StatusInbox, list[2]: model.StatusInbox, inner.IDs[0]: model.StatusTrashed, outer.IDs[0]: model.StatusTrashed} {
		if d := e.get(anna, id); d.Status != want {
			t.Errorf("%s is %s, want %s", d.Title, d.Status, want)
		}
	}
}

// What people have set on the parts goes to the whole. If two differ, the first wins.
func TestAStackKeepsWhatPeopleHaveSet(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	one := e.add(anna, "eins.pdf", textPDF("Erste Seite: Ein Brief über den Garten"))
	two := e.add(anna, "zwei.pdf", textPDF("Zweite Seite: mit der Bitte um Rückruf"))
	a := e.As(anna)
	patch := func(id model.ID, body map[string]any) {
		t.Helper()
		if status, code := a.JSON("PATCH", "/documents/"+string(id), body, nil); status >= 300 {
			t.Fatal(status, code)
		}
	}
	patch(one.ID, map[string]any{"title": "Gartenbrief"})
	patch(two.ID, map[string]any{"title": "Rückruf", "docDate": "2025-03-04"})
	plain, sharing := model.NewID(), model.NewID()
	for id, name := range map[model.ID]string{plain: "Garten", sharing: "Familie"} {
		e.Exec(`insert into tags (id, tenant_id, name) values ($1, $2, $3)`, id, anna.Tenant, name)
		e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, two.ID, id)
	}
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, sharing, ben.Tenant)
	e.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', '12.00', 'EUR', 'user'), ($2, 'gross', 'money', '13.00', 'EUR', 'user')`, one.ID, two.ID)
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note, done_at) values ($1, $2, 'reminder', '2026-02-01', 'anrufen', now())`, anna.Tenant, two.ID)
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, derived, date, done_at) values ($1, $2, 'due', true, '2026-03-01', now())`, anna.Tenant, two.ID)
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note) values ($1, $2, 'reminder', '2026-02-02', 'von Ben')`, ben.Tenant, two.ID)

	var out ids
	if status, code := a.JSON("POST", "/documents/merge", ids{[]model.ID{one.ID, two.ID}}, &out); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	d := e.get(anna, out.IDs[0])
	if d.Title != "Gartenbrief" || d.DocDate == nil || *d.DocDate != "2025-03-04" {
		t.Errorf("title %q, date %v", d.Title, d.DocDate)
	}
	if i := slices.IndexFunc(d.Facts, func(f model.Fact) bool { return f.Key == "gross" }); i < 0 || d.Facts[i].Value != "12.00" {
		t.Errorf("facts: %+v", d.Facts)
	}
	if len(d.Tags) != 1 || d.Tags[0].ID != plain || !slices.ContainsFunc(d.SuggestedTags, func(x model.Tag) bool { return x.ID == sharing }) {
		t.Errorf("tags %+v, suggested %+v", d.Tags, d.SuggestedTags)
	}
	if status, _ := e.As(ben).JSON("GET", "/documents/"+string(d.ID), nil, nil); status != http.StatusNotFound {
		t.Errorf("Ben had only one page and sees all: %d", status)
	}
	if got := dbtest.Get[string](e.Env, `select string_agg(note || ' ' || (done_at is not null), ', ') from deadlines where document_id = $1 and not derived`, d.ID); got != "anrufen true" {
		t.Errorf("reminders: %s", got)
	}
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, '2026-03-01')`, anna.Tenant, d.ID)
	if !dbtest.Get[bool](e.Env, `select done_at is not null from deadlines where document_id = $1 and derived`, d.ID) {
		t.Error("what was paid is due again")
	}
	if got := dbtest.Get[string](e.Env, `select detail->>'others' from audit_log where document_id = $1 and action = 'made_of'`, d.ID); !strings.Contains(got, "Rückruf") || !strings.Contains(got, "13.00 EUR") {
		t.Errorf("history: %s", got)
	}
}

// Whoever closes a part, its channel or its archive to the AI later closes the whole.
func TestAStackIsClosedWithItsParts(t *testing.T) {
	t.Parallel()
	for what, close := range map[string]func(e *env, anna dbtest.Person, part model.ID){
		"part": func(e *env, anna dbtest.Person, part model.ID) {
			if err := e.App.DB.Tx(e.Context(anna), func(ctx context.Context, tx pgx.Tx) error {
				return e.App.Services.Documents().SetAIPolicy(ctx, tx, part, model.AINone)
			}); err != nil {
				t.Error(err)
			}
		},
		"the same file without AI": func(e *env, anna dbtest.Person, _ model.ID) {
			e.ingest(anna.Tenant, model.IngestRequest{Tenant: anna.Tenant, AIPolicy: model.AINone, Source: model.Source{Kind: model.SourceMail},
				Files: []model.IngestFile{{Name: "noch einmal.pdf", Data: bytes.NewReader(textPDF("Zweite Seite: mit der Bitte um Rückruf"))}}})
		},
	} {
		e := start(t)
		anna := e.User("Anna")
		one := e.add(anna, "eins.pdf", textPDF("Erste Seite: Ein Brief über den Garten"))
		two := e.add(anna, "zwei.pdf", textPDF("Zweite Seite: mit der Bitte um Rückruf"))
		var out ids
		if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{[]model.ID{one.ID, two.ID}}, &out); status != http.StatusOK {
			t.Fatal(status, code)
		}
		e.WaitForJobs()
		close(e, anna, two.ID)
		e.WaitForJobs()
		if d := e.get(anna, out.IDs[0]); d.AIPolicy != model.AINone {
			t.Errorf("%s: the whole is %s", what, d.AIPolicy)
		}
		if n := dbtest.Get[int](e.Env, `select count(*) from chunks where document_id = $1 and embedding is not null`, out.IDs[0]); n != 0 {
			t.Errorf("%s: %d vectors are left", what, n)
		}
	}
}

// Whoever uploads a page again is led to the document that it is a part of, and gets that back out of the trash.
func TestAPartArrivesAgain(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	one := e.add(anna, "eins.pdf", textPDF("Erste Seite: Ein Brief über den Garten"))
	page := textPDF("Zweite Seite: mit der Bitte um Rückruf")
	two := e.add(anna, "zwei.pdf", page)
	var out ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{[]model.ID{one.ID, two.ID}}, &out); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("DELETE", "/documents/"+string(out.IDs[0]), nil, nil); status >= 300 {
		t.Fatal(status, code)
	}
	if res, _ := e.upload(anna, nil, file{"zwei.pdf", page}); len(res) != 1 || res[0].DuplicateOf != out.IDs[0] {
		t.Errorf("led to %+v", res)
	}
	if d := e.get(anna, out.IDs[0]); d.Status != model.StatusInbox || len(d.MadeOf) != 2 {
		t.Errorf("the whole is %s with %d parts", d.Status, len(d.MadeOf))
	}
}

func first(status int, _ string) int { return status }
