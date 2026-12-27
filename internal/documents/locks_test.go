package documents_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/taxonomy"
)

type call struct {
	as     *apptest.Client
	method string
	path   string
	in     any
}

// atOnce makes requests at the same time. No answer may be an internal error or tell of a deadlock,
// which Postgres ends after a second by sacrificing one of the requests.
func atOnce(t *testing.T, calls ...call) {
	t.Helper()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, c := range calls {
		var body io.Reader
		if c.in != nil {
			b, err := json.Marshal(c.in)
			if err != nil {
				t.Fatal(err)
			}
			body = strings.NewReader(string(b))
		}
		wg.Go(func() {
			<-start
			resp := c.as.Request(c.method, c.path, body, http.Header{"Content-Type": {"application/json"}})
			defer func() { _ = resp.Body.Close() }()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 500 || slices.Contains([]int{400, 401, 405}, resp.StatusCode) || strings.Contains(string(b), "at the same moment") {
				t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, b)
			}
		})
	}
	close(start)
	wg.Wait()
}

// Every change locks documents first, then tags, senders and categories, then
// shares and offers. Two requests that did it the other way round would wait
// for each other.
func TestNoDeadlocks(t *testing.T) {
	t.Parallel()
	const rounds = 12
	s := together(t, taxonomy.Register)
	anna, ben := s.User("Anna"), s.User("Ben")
	child := s.Tenant("person", "Kind")
	s.Member(child, anna.ID, "admin", "active")
	a, b := s.As(anna), s.As(ben)
	offered := func() (doc model.ID, offer string) {
		var h model.Handover
		doc = s.Document(anna.Tenant, "Brief")
		if st, code := a.JSON("POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, &h); st != 201 {
			t.Fatalf("offer: %d %s", st, code)
		}
		return doc, "/handovers/" + string(h.ID)
	}
	entry := func(table string, tenant model.ID) model.ID {
		id := model.NewID()
		s.Exec(`insert into `+table+` (id, tenant_id, name) values ($1, $2, $1::uuid::text)`, id, tenant)
		return id
	}
	docs := func(n int) (ids []model.ID) {
		for range n {
			ids = append(ids, s.Document(anna.Tenant, "Rechnung"))
		}
		return ids
	}
	tagged := func(tenant, tag model.ID, docs []model.ID) {
		s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select $1, d, $2 from unnest($3::uuid[]) d`, tenant, tag, docs)
	}
	for name, round := range map[string]func(t *testing.T){
		"accept and trash": func(t *testing.T) {
			doc, offer := offered()
			atOnce(t, call{a, "DELETE", at(doc), nil}, call{b, "POST", offer + "/accept", nil})
		},
		"accept and move": func(t *testing.T) {
			doc, offer := offered()
			atOnce(t, call{a, "POST", at(doc) + "/move", body{"tenantId": child}}, call{b, "POST", offer + "/accept", nil})
		},
		"decline and trash": func(t *testing.T) {
			doc, offer := offered()
			atOnce(t, call{a, "DELETE", at(doc), nil}, call{b, "POST", offer + "/decline", nil})
		},
		"withdraw and trash": func(t *testing.T) {
			doc, offer := offered()
			atOnce(t, call{a, "DELETE", at(doc), nil}, call{a, "DELETE", offer, nil}, call{b, "POST", offer + "/accept", nil})
		},
		"merge tags and set tags": func(t *testing.T) {
			from, into, ids := entry("tags", anna.Tenant), entry("tags", anna.Tenant), docs(4)
			tagged(anna.Tenant, from, ids)
			calls := []call{{a, "POST", "/tags/" + string(from) + "/merge", body{"intoId": into}}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"title": "x", "tagIds": []model.ID{into, from}}})
			}
			atOnce(t, calls...)
		},
		"delete a tag and set it": func(t *testing.T) {
			tag, ids := entry("tags", anna.Tenant), docs(4)
			tagged(anna.Tenant, tag, ids[:2])
			calls := []call{{a, "DELETE", "/tags/" + string(tag), nil}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"title": "x", "tagIds": []model.ID{tag}}})
			}
			atOnce(t, calls...)
		},
		"merge senders and set the sender": func(t *testing.T) {
			from, into, ids := entry("correspondents", anna.Tenant), entry("correspondents", anna.Tenant), docs(4)
			s.Exec(`update documents set correspondent_id = $1 where id = any ($2::uuid[])`, from, ids)
			calls := []call{{a, "POST", "/correspondents/" + string(from) + "/merge", body{"intoId": into}}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"title": "x", "correspondentName": string(into)}})
			}
			atOnce(t, calls...)
		},
		"merge categories and set the category": func(t *testing.T) {
			from, into, ids := entry("categories", anna.Tenant), entry("categories", anna.Tenant), docs(4)
			s.Exec(`update documents set category_id = $1 where id = any ($2::uuid[])`, from, ids)
			calls := []call{{a, "POST", "/categories/" + string(from) + "/merge", body{"intoId": into}}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"title": "x", "categoryId": into}})
			}
			atOnce(t, calls...)
		},
		"rename a tag and take it off": func(t *testing.T) {
			tag, ids := entry("tags", anna.Tenant), docs(4)
			tagged(anna.Tenant, tag, ids)
			calls := []call{{a, "PATCH", "/tags/" + string(tag), body{"name": "Neu " + string(tag)}}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"title": "x", "tagIds": []model.ID{}}})
			}
			atOnce(t, calls...)
		},
		"share a tag and set it": func(t *testing.T) {
			tag, other, ids := entry("tags", anna.Tenant), entry("tags", anna.Tenant), docs(6)
			tagged(anna.Tenant, tag, ids)
			calls := []call{{a, "POST", "/shares", body{"subject": "tag", "subjectId": tag, "targetTenantId": ben.Tenant, "permission": "read"}}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"title": "x", "tagIds": []model.ID{tag, other}}})
			}
			atOnce(t, calls...)
		},
		"merge tags and swap to them": func(t *testing.T) {
			old, from, into, ids := entry("tags", anna.Tenant), entry("tags", anna.Tenant), entry("tags", anna.Tenant), docs(5)
			tagged(anna.Tenant, old, ids)
			calls := []call{{a, "POST", "/tags/" + string(from) + "/merge", body{"intoId": into}}}
			for _, d := range ids {
				calls = append(calls, call{a, "PATCH", at(d), body{"tagIds": []model.ID{into}}})
			}
			atOnce(t, calls...)
		},
		"end the share of a tag and merge it": func(t *testing.T) {
			from, into, ids := entry("tags", anna.Tenant), entry("tags", anna.Tenant), docs(4)
			tagged(anna.Tenant, from, ids)
			share := model.NewID()
			s.Exec(`insert into shares (id, owner_tenant, tag_id, target_tenant) values ($1, $2, $3, $4)`, share, anna.Tenant, from, ben.Tenant)
			atOnce(t, call{a, "DELETE", "/shares/" + string(share), nil}, call{a, "POST", "/tags/" + string(from) + "/merge", body{"intoId": into}},
				call{b, "DELETE", "/shares/" + string(share), nil})
		},
		"end a share and move": func(t *testing.T) {
			doc := docs(1)[0]
			share := s.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
			atOnce(t, call{a, "DELETE", "/shares/" + string(share), nil}, call{a, "POST", at(doc) + "/move", body{"tenantId": child}},
				call{b, "DELETE", "/shares/" + string(share), nil})
		},
		"move in both directions": func(t *testing.T) {
			one, two := docs(1)[0], s.Document(child, "Zeugnis")
			s.ShareDocument(anna.Tenant, one, ben.Tenant, "read")
			s.ShareDocument(child, two, ben.Tenant, "read")
			atOnce(t, call{a, "POST", at(one) + "/move", body{"tenantId": child}}, call{a, "POST", at(two) + "/move", body{"tenantId": anna.Tenant}})
		},
		"own tags of a recipient": func(t *testing.T) {
			from, into, ids := entry("tags", ben.Tenant), entry("tags", ben.Tenant), docs(4)
			calls := []call{{b, "POST", "/tags/" + string(from) + "/merge", body{"intoId": into}}}
			for _, d := range ids {
				s.ShareDocument(anna.Tenant, d, ben.Tenant, "read")
				calls = append(calls, call{b, "PATCH", at(d), body{"tagIds": []model.ID{into}}})
			}
			tagged(ben.Tenant, from, ids)
			atOnce(t, calls...)
		},
	} {
		t.Run(name, func(t *testing.T) {
			for range rounds {
				if round(t); t.Failed() {
					return
				}
			}
		})
	}
}

// A request that waits for a tag must not hold the lock on the owner's shares
// yet: whoever has the tag may want that next.
func TestTagsAreLockedBeforeShares(t *testing.T) {
	t.Parallel()
	s := together(t, taxonomy.Register)
	anna := s.User("Anna")
	child := s.Tenant("person", "Kind")
	s.Member(child, anna.ID, "admin", "active")
	a := s.As(anna)
	old, next := s.Tag(anna.Tenant, "Alt"), s.Tag(anna.Tenant, "Neu")
	childs := s.Tag(child, "Alt")
	doc := func() model.ID {
		d := s.Document(anna.Tenant, "Rechnung")
		s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, d, old)
		suggest(s, anna.Tenant, d, s.Tag(anna.Tenant, string(d)))
		return d
	}
	one, two, three := doc(), doc(), doc()
	for name, x := range map[string]struct {
		tag model.ID
		call
	}{
		"swap tags":                {next, call{a, "PATCH", at(one), body{"tagIds": []model.ID{next}}}},
		"refuse one, set another":  {next, call{a, "PATCH", at(two), body{"tagIds": []model.ID{old, next}, "suggestedTagIds": []model.ID{}}}},
		"move to a tag's namesake": {childs, call{a, "POST", at(three) + "/move", body{"tenantId": child}}},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := s.Super.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(t.Context(), `select 1 from tags where id = $1 for update`, x.tag); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); atOnce(t, x.call) }()
			s.Eventually("the request to wait for the tag", func() bool {
				return dbtest.Get[bool](s.Env, `select exists (select 1 from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock')`)
			})
			var free bool
			if err := tx.QueryRow(t.Context(), `select bool_and(pg_try_advisory_xact_lock(app_share_lock_key(t))) from unnest($1::uuid[]) t`, []model.ID{anna.Tenant, child}).Scan(&free); err != nil {
				t.Error(err)
			}
			if !free {
				t.Error("it holds the lock on the shares already")
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Error(err)
			}
			<-done
		})
	}
}
