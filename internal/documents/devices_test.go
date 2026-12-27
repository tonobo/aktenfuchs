package documents_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// overtaken sends a change that somebody else was faster with, and returns the fields that the answer names.
func overtaken(t *testing.T, c *apptest.Client, method, path string, in body) map[string]string {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	resp := c.Request(method, path, bytes.NewReader(b), http.Header{"Content-Type": {"application/json"}})
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Error struct{ Fields map[string]string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusConflict {
		t.Errorf("%s %s: %d, %v", method, path, resp.StatusCode, err)
	}
	return out.Error.Fields
}

// Two devices, two people or a job and a person work on one document at the
// same time. Nothing of what one of them wrote goes away without a word.
func TestFactsFromTwoDevices(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := s.Document(anna.Tenant, "Rechnung")
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	a, b := s.As(anna), s.As(ben)
	path := at(doc) + "/facts"
	facts := func() string {
		return dbtest.Get[string](s.Env, `select coalesce(string_agg(key || '=' || value, ' ' order by key collate "C"), '') from facts where document_id = $1`, doc)
	}
	is := func(step, want string) {
		t.Helper()
		if got := facts(); got != want {
			t.Errorf("%s: %s, want %s", step, got, want)
		}
	}
	gross := func(v string) body { return body{"key": "gross", "type": "money", "value": v} }
	number := func(v string) body { return body{"key": "Kundennummer", "type": "text", "value": v} }
	due := body{"key": "due_date", "type": "date", "value": "2099-05-01"}

	send(t, a, "PUT", path, body{"facts": []body{gross("12")}, "was": []body{}})
	seen := []body{gross("12")}
	// Ben and a job add something while Anna's form is open.
	send(t, b, "PUT", path, body{"facts": []body{gross("12"), number("K-1")}, "was": seen})
	s.Exec(`insert into facts (document_id, key, type, value, currency, source, confidence) values ($1, 'net', 'money', '10.00', 'EUR', 'ai', 0.9)`, doc)
	send(t, a, "PUT", path, body{"facts": []body{gross("12"), due}, "was": seen})
	is("both have added", "Kundennummer=K-1 due_date=2099-05-01 gross=12.00 net=10.00")

	// What a machine wrote gives way to a person, whatever the form showed.
	send(t, a, "PUT", path, body{"facts": []body{{"key": "net", "type": "money", "value": "11"}}, "was": []body{}})
	is("corrects the machine", "Kundennummer=K-1 due_date=2099-05-01 gross=12.00 net=11.00")

	// Both change the same one: the second hears of it, and nothing is written.
	seen = []body{gross("12.00"), number("K-1")}
	send(t, b, "PUT", path, body{"facts": []body{gross("13"), number("K-1")}, "was": seen})
	for step, mine := range map[string][]body{"change": {gross("14"), number("K-2")}, "remove": {number("K-2")}} {
		if fields := overtaken(t, a, "PUT", path, body{"facts": mine, "was": seen}); len(fields) != 1 || fields["gross"] != "changed" {
			t.Errorf("%s: %v", step, fields)
		}
	}
	is("after the conflict", "Kundennummer=K-1 due_date=2099-05-01 gross=13.00 net=11.00")
	// The same value is no conflict, and whoever has seen the new one may change it.
	send(t, a, "PUT", path, body{"facts": []body{gross("13"), number("K-1")}, "was": seen})
	send(t, a, "PUT", path, body{"facts": []body{number("K-1")}, "was": []body{gross("13"), number("K-1")}})
	is("removed what was seen", "Kundennummer=K-1 due_date=2099-05-01 net=11.00")
	// Without was the list is the whole truth, as before.
	send(t, a, "PUT", path, body{"facts": []body{due}})
	is("replaced", "due_date=2099-05-01")
}

func TestTagsFromTwoDevices(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := inbox(s, anna.Tenant, "Rechnung")
	x, y, z := s.Tag(anna.Tenant, "Steuer"), s.Tag(anna.Tenant, "Haus"), s.Tag(anna.Tenant, "Auto")
	a := s.As(anna)
	suggest(s, anna.Tenant, doc, z)
	send(t, a, "PATCH", at(doc), body{"addTagIds": []any{x}})
	d := send(t, a, "PATCH", at(doc), body{"addTagIds": []any{y}}) // this device still shows no tag
	if len(d.Tags) != 2 || len(d.SuggestedTags) != 1 {
		t.Errorf("tags %v, suggested %v", names(d.Tags), names(d.SuggestedTags))
	}
	d = send(t, a, "PATCH", at(doc), body{"removeTagIds": []any{x, z}})
	if n := names(d.Tags); len(n) != 1 || n[0] != "Haus" || len(d.SuggestedTags) != 0 {
		t.Errorf("tags %v, suggested %v", n, names(d.SuggestedTags))
	}
	send(t, a, "PATCH", at(doc), body{"removeTagIds": []any{x}}) // the other device was faster

	// Somebody else has only their own tags to give and to take.
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	b, own := s.As(ben), s.Tag(ben.Tenant, "Bens")
	expect(t, b, "PATCH", at(doc), body{"addTagIds": []any{x}}, 422, "unprocessable")
	send(t, b, "PATCH", at(doc), body{"addTagIds": []any{own}, "removeTagIds": []any{y}})
	if n := dbtest.Get[int](s.Env, `select count(*) from document_tags where document_id = $1 and tag_id = any ($2::uuid[])`, doc, []model.ID{y, own}); n != 2 {
		t.Errorf("%d tags of both", n)
	}
}

func TestFieldsFromTwoDevices(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna := s.User("Anna")
	doc := s.Document(anna.Tenant, "Scan 1")
	a := s.As(anna)
	post, bill := category(s, anna.Tenant, "electricity"), category(s, anna.Tenant, "housing")
	for field, v := range map[string][3]any{
		"title": {"Scan 1", "Strom", "Gas"}, "docDate": {nil, "2099-01-01", "2099-01-02"},
		"correspondentName": {nil, "Stadtwerke", "Netz"}, "categoryId": {nil, post, bill}, "lang": {nil, "de", "en"},
	} {
		first, second := body{field: v[1], "was": body{field: v[0]}}, body{field: v[2], "was": body{field: v[0]}}
		send(t, a, "PATCH", at(doc), first)
		send(t, a, "PATCH", at(doc), first) // sent twice
		if fields := overtaken(t, a, "PATCH", at(doc), second); len(fields) != 1 || fields[field] != "changed" {
			t.Errorf("%s: %v", field, fields)
		}
		send(t, a, "PATCH", at(doc), body{field: v[2], "was": body{field: v[1]}})
		send(t, a, "PATCH", at(doc), body{field: v[1]}) // on purpose
	}

	// What a machine has found since gives way, in the spelling in which the pipeline notes it.
	s.Exec(`update documents set title = 'Found', doc_date = '2099-03-04', correspondent_name = 'Found GmbH', category_id = $2 where id = $1`, doc, bill)
	s.Exec(`insert into document_ingest (document_id, auto) values ($1, jsonb_build_object('fields', jsonb_build_object(
		'title', jsonb_build_object('value', 'Found', 'by', 2), 'date', jsonb_build_object('value', '2099-03-04', 'by', 2),
		'correspondent', jsonb_build_object('value', 'Found GmbH', 'by', 2), 'category', jsonb_build_object('value', $2::text, 'by', 2))))
		on conflict (document_id) do update set auto = excluded.auto`, doc, string(bill))
	for field, v := range map[string][2]any{"title": {"Old", "Mine"}, "docDate": {"2098-01-01", "2098-01-02"},
		"correspondentName": {"Old", "Mine"}, "categoryId": {nil, post}} {
		send(t, a, "PATCH", at(doc), body{field: v[1], "was": body{field: v[0]}})
	}
}
