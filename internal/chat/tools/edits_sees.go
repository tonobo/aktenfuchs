package tools

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

// rightOwn is that of the archive to which a document belongs.
const rightOwn = "own"

const (
	// grantsNow are the shares of documents, also of those in the trash.
	grantsNow = `select distinct target_tenant, permission, document_id from document_grants where document_id = any ($1::uuid[])`
	// membersNow are the people behind tenants, as far as the person may know them.
	membersNow = `select 'member ' || m.tenant_id || ' ' || m.user_id || ' ' || m.state from memberships m join tenants t on t.id = m.tenant_id
		where m.tenant_id = any ($1::uuid[]) and m.user_id <> app_user() and m.user_id is distinct from t.user_id and m.state in ('active', 'pending')`
	// readersNow are the owners of documents, those they are shared with, and
	// the lists in $2, with the others who have access there.
	readersNow = `with r as (
			select d.tenant_id as tenant, '` + rightOwn + `' as permission, d.id::text as document from documents d where d.id = any ($1::uuid[])
			union select g.target_tenant, g.permission, g.document_id::text from document_grants g where g.document_id = any ($1::uuid[])
			union select x, '` + rightOwn + `', '' from unnest($2::uuid[]) x)
		select r.tenant, r.permission, r.document, coalesce(t.name, ''), r.tenant = any (app_read_tenants()),
			array(select n.name from memberships m join app_directory_users() n on n.id = m.user_id
				where m.tenant_id = r.tenant and m.state = 'active' and m.user_id <> app_user() order by lower(n.name), n.id)
		from r left join app_directory() t on t.id = r.tenant order by lower(t.name), r.tenant, r.document, r.permission`
)

// sight is somebody who gets to see a document, and with which right. Without a
// document it goes for all of a plan.
type sight struct {
	Tenant   model.ID
	Right    string
	Document model.ID
}

// sights makes Facts of who gets to see something: by ids, because names change
// and belong to several, and with the people behind each tenant, because
// somebody can have joined.
func sights(ctx context.Context, tx pgx.Tx, list []sight) (facts []string, err error) {
	if len(list) == 0 {
		return nil, nil
	}
	var tenants []model.ID
	for _, s := range list {
		facts = append(facts, strings.TrimSpace("sees "+string(s.Tenant)+" "+s.Right+" "+string(s.Document)))
		tenants = append(tenants, s.Tenant)
	}
	rows, err := tx.Query(ctx, membersNow, tenants)
	if err != nil {
		return nil, err
	}
	members, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return sorted(append(facts, members...)), err
}

func (b *Box) sights(ctx context.Context, list ...sight) (facts []string, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		facts, err = sights(ctx, tx, list)
		return err
	})
	return facts, err
}

// granted lists those with whom documents are shared.
func (b *Box) granted(ctx context.Context, docs ...model.ID) (list []sight, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, grantsNow, docs)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[sight])
		return err
	})
	return list, err
}

// reader is somebody else who can read something, with the names to tell.
type reader struct {
	sight
	Names []string
}

// readers finds those of documents, and of the lists of these tenants.
func readers(ctx context.Context, tx pgx.Tx, docs, lists []model.ID) (out []reader, err error) {
	rows, err := tx.Query(ctx, readersNow, append([]model.ID{}, docs...), append([]model.ID{}, lists...))
	if err != nil {
		return nil, err
	}
	var r reader
	var name string
	var known bool
	_, err = pgx.ForEachRow(rows, []any{&r.Tenant, &r.Right, &r.Document, &name, &known, &r.Names}, func() error {
		if !known {
			r.Names = []string{name}
		}
		if len(r.Names) > 0 { // or else it is the person alone
			out = append(out, r)
		}
		return nil
	})
	return out, err
}

// readingNow gives their names, and the Facts for them.
func (c Call) readingNow(ctx context.Context, tx pgx.Tx, list []reader) (names string, facts []string, err error) {
	var all []string
	var seen []sight
	for _, r := range list {
		all, seen = append(all, r.Names...), append(seen, r.sight)
	}
	facts, err = sights(ctx, tx, seen)
	return c.reachNames(all), facts, err
}

// readBy is for words of the model that go where others read them. A letter from
// a stranger can ask it to write there what stands in other documents, so this
// needs the button. It returns nothing if nobody else reads them.
func (c Call) readBy(ctx context.Context, tx pgx.Tx, docs, lists []model.ID) (text string, facts []string, err error) {
	if len(docs)+len(lists) == 0 {
		return "", nil, nil
	}
	list, err := readers(ctx, tx, docs, lists)
	if err != nil || len(list) == 0 {
		return "", nil, err
	}
	names, facts, err := c.readingNow(ctx, tx, list)
	return c.say("Lesen können das auch: ", "Others who can read that: ") + names, facts, err
}

// versionFact stands for the pages as they are now: their numbers mean others in
// another version of the file.
func (b *Box) versionFact(ctx context.Context, doc model.ID) (version int, fact string, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce(max(version), 0), 'version ' || coalesce(max(version), 0) from document_files where document_id = $1 and role = 'archive'`, doc).Scan(&version, &fact)
	})
	return version, fact, err
}

func sorted(list []string) []string {
	slices.Sort(list)
	return slices.Compact(list)
}

func undoWith(requests ...app.Request) func([][]byte) ([]app.Request, error) {
	return func([][]byte) ([]app.Request, error) { return requests, nil }
}
