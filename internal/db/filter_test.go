package db_test

import (
	"testing"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func TestDocumentWhere(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	tax := func(p dbtest.Person) model.ID {
		return dbtest.Get[model.ID](e, `select id from categories where tenant_id = $1 and key = 'tax'`, p.Tenant)
	}
	power := dbtest.Get[model.ID](e, `select id from categories where tenant_id = $1 and key = 'electricity'`, ben.Tenant)
	shared := e.Document(anna.Tenant, "shared")
	e.Exec(`update documents set doc_date = '2025-03-01', correspondent_name = 'Stadtwerke', category_id = $2, mime = 'image/jpeg', ai_policy = 'none' where id = $1`, shared, tax(anna))
	e.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'gross', 'money', '89.90', 'ai')`, shared)
	e.ShareDocument(anna.Tenant, shared, ben.Tenant, "read")
	own := e.Document(ben.Tenant, "own")
	e.Exec(`update documents set correspondent_name = 'stadtwerke' where id = $1`, own)
	tag := e.Tag(ben.Tenant, "wichtig")
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, ben.Tenant, own, tag)
	trash := e.Document(ben.Tenant, "trash")
	e.Exec(`update documents set status = 'trashed' where id = $1`, trash)
	correspondent := dbtest.Get[model.ID](e, `select id from correspondents where tenant_id = $1`, ben.Tenant)

	check := func(name string, f model.DocumentFilter, want string) {
		t.Helper()
		var args db.Args
		where := db.DocumentWhere(f, &args)
		got := query[string](t, e.DB, e.As(ben.ID), `select coalesce(string_agg(title, ' ' order by title), '') from documents d where `+where, args...)
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	check("nothing", model.DocumentFilter{}, "own shared")
	check("trash", model.DocumentFilter{Status: model.StatusTrashed}, "trash")
	e.Exec(`insert into documents (tenant_id, title) values ($1, 'new')`, ben.Tenant)
	check("inbox", model.DocumentFilter{Status: model.StatusInbox}, "new")
	e.Exec(`delete from documents where title = 'new'`)
	check("tenant", model.DocumentFilter{Tenant: anna.Tenant}, "shared")
	check("tag", model.DocumentFilter{Tags: []model.ID{tag}}, "own")
	check("dates", model.DocumentFilter{From: "2025-01-01", To: "2025-12-31"}, "shared")
	check("amount", model.DocumentFilter{AmountMin: "89.90", AmountMax: "89.90"}, "shared")
	check("amount too high", model.DocumentFilter{AmountMin: "90"}, "")
	check("mime", model.DocumentFilter{MIME: "image/"}, "shared")
	check("with me", model.DocumentFilter{Shared: model.SharedWithMe}, "shared")
	check("by me", model.DocumentFilter{Shared: model.SharedByMe}, "")
	check("ai", model.DocumentFilter{AI: model.AINone}, "shared")
	check("own", model.DocumentFilter{Own: true}, "own")
	e.Exec(`update documents set source_kind = 'mail' where id = $1`, own)
	check("source", model.DocumentFilter{Source: "mail"}, "own")
	check("ids", model.DocumentFilter{IDs: []model.ID{own}}, "own")
	check("no ids", model.DocumentFilter{IDs: []model.ID{}}, "")
	check("correspondent by name", model.DocumentFilter{Correspondent: correspondent}, "own shared")
	check("own category of the same kind", model.DocumentFilter{Category: tax(ben)}, "shared")
	e.Exec(`insert into document_categories values ($1, $2, $3)`, ben.Tenant, shared, power)
	check("overlay wins", model.DocumentFilter{Category: tax(ben)}, "")
	check("overlay", model.DocumentFilter{Category: power}, "shared")
}
