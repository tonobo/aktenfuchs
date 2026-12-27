package db_test

import (
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func stacked(e *dbtest.Env, tenant model.ID) (whole model.ID, parts [2]model.ID) {
	whole = e.Document(tenant, "Ganzes")
	for i := range parts {
		parts[i] = e.Document(tenant, "Teil")
		e.Exec(`update documents set part_from = 'inbox', status = 'part', part_of = $2, part_no = $3 where id = $1`, parts[i], whole, i+1)
	}
	return whole, parts
}

func TestAPartWithoutAIClosesTheStack(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	whole, parts := stacked(e, anna.Tenant)
	outer := e.Document(anna.Tenant, "Noch größer")
	e.Exec(`update documents set part_from = 'inbox', status = 'part', part_of = $2, part_no = 1 where id = $1`, whole, outer)
	e.Exec(`update documents set ai_policy = 'none' where id = $1`, parts[1])
	for _, id := range []model.ID{whole, outer} {
		if got := dbtest.Get[string](e, `select ai_policy from documents where id = $1`, id); got != "none" {
			t.Errorf("%s: %s", id, got)
		}
	}
	if _, err := inTx(e.DB, e.As(anna.ID), `update documents set ai_policy = 'standard' where id = $1`, whole); err == nil {
		t.Error("the stack was opened although a part is closed")
	}
	if got := dbtest.Get[string](e, `select ai_policy from documents where id = $1`, parts[0]); got != "standard" {
		t.Errorf("the other part: %s", got)
	}
}

func TestAStackMovesAsAWhole(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	whole, _ := stacked(e, anna.Tenant)
	e.Exec(`update documents set tenant_id = $2 where id = $1`, whole, ben.Tenant)
	if n := dbtest.Get[int](e, `select count(*) from documents where tenant_id = $1`, ben.Tenant); n != 3 {
		t.Errorf("%d of 3 documents have moved", n)
	}
}

// Nothing is deleted with a stack: its parts lie in the trash afterwards.
func TestDeletingAStackKeepsItsParts(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	whole, parts := stacked(e, anna.Tenant)
	if _, err := inTx(e.DB, e.As(anna.ID), `delete from documents where id = $1`, whole); err == nil {
		t.Error("a stack was deleted past its parts")
	}
	e.Exec(`update documents set trashed_from = status, status = 'trashed', trashed_at = now() where id = $1`, whole)
	if _, err := inTx(e.DB, e.As(anna.ID), `select app_delete_document($1)`, whole); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](e, `select count(*) from documents where id = any ($1::uuid[]) and status = 'trashed' and trashed_from = 'inbox' and part_of is null`, parts[:]); n != 2 {
		t.Errorf("%d of 2 parts are in the trash", n)
	}
}
