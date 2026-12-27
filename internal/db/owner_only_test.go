package db_test

import (
	"context"
	"testing"

	"aktenfuchs/internal/dbtest"
)

// The text of the mail that a document came with is for the owner's side, however
// it is asked for. When the document moves, a new owner has it only if the old
// one says so.
func TestTextOfTheMailIsForTheOwner(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	firm := e.Tenant("business", "Tischlerei")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, cleo.ID, "viewer", "active")
	bill, mail := e.Document(firm, "Rechnung"), e.Document(firm, "Eine Mail")
	e.Exec(`update documents set mime = 'message/rfc822' where id = $1`, mail)
	for _, doc := range []any{bill, mail} {
		// Whoever writes a page cannot get the mark wrong.
		e.Exec(`insert into pages (document_id, n, text, source, owner_only) values ($1, 1, 'offen', 'pdf_text', true), ($1, 2, 'vertraulich', 'mail', false)`, doc)
		e.Exec(`insert into chunks (tenant_id, document_id, idx, text, owner_only) select $1, document_id, n, text, owner_only from pages where document_id = $2`, firm, doc)
	}
	e.ShareDocument(firm, bill, ben.Tenant, "edit")
	e.ShareDocument(firm, mail, ben.Tenant, "read")
	check := func(who string, ctx context.Context, want int) {
		t.Helper()
		for what, sql := range map[string]string{
			"pages":    `select count(*) from pages where document_id = $1`,
			"chunks":   `select count(*) from chunks where document_id = $1`,
			"function": `select count(*) from app_fts_chunks(to_tsquery('simple', 'offen | vertraulich'), null, array[$1::uuid])`,
		} {
			if n := query[int](t, e.DB, ctx, sql, bill); n != want {
				t.Errorf("%s sees %d %s, want %d", who, n, what, want)
			}
			if n := query[int](t, e.DB, ctx, sql, mail); n != 2 {
				t.Errorf("%s sees %d %s of the mail itself", who, n, what)
			}
		}
	}
	check("the owner", e.As(anna.ID), 2)
	check("a member of the owner", e.As(cleo.ID), 2)
	check("a recipient", e.As(ben.ID), 1)
	check("a job of the recipient", e.AsTenant(ben.Tenant), 1)

	e.Exec(`with x as materialized (select set_config('app.with_mail', 'on', true)) update documents set tenant_id = $2 from x where id = $1`, bill, ben.Tenant)
	if n := query[int](t, e.DB, e.As(ben.ID), `select count(*) from chunks where document_id = $1`, bill); n != 2 {
		t.Errorf("the new owner sees %d chunks", n)
	}
	if n := query[int](t, e.DB, e.As(anna.ID), `select count(*) from pages where document_id = $1 and owner_only`, bill); n != 0 {
		t.Errorf("the old owner still sees the text of the mail")
	}
}
