package duplicates

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	jobFind    = "duplicates.find"
	settle     = time.Minute     // what is new often comes together
	rest       = 5 * time.Second // between two steps through an archive
	stepSize   = 50              // documents of one step
	candidates = 8               // that are read for one document: its copy has the same numbers and comes first
	maxShown   = 100

	// free is the condition for documents "d" that may become a main document or a
	// copy. What is offered to others stays as it is. A rule that keeps documents
	// from being changed belongs here.
	free = `d.status in ('inbox', 'filed') and d.mime <> 'message/rfc822' and not exists (select 1 from handovers h where h.document_id = d.id and h.state = 'open')`

	// ready documents have been read, and nothing is on its way any more.
	ready = `d.status in ('inbox', 'filed') and not exists (select 1 from jobs j where j.document_id = d.id and j.kind in ('process', 'classify') and j.state in ('queued', 'running'))`

	// Open selects the questions p that can be answered.
	Open = `duplicate_proposals p where p.tenant_id = any (app_edit_tenants())
		and (select count(*) = 2 and count(distinct d.ai_policy) = 1 from documents d where d.id = any (p.documents) and d.tenant_id = p.tenant_id and ` + free + `)`
)

type service struct{ app *app.App }

// Register adds the module to the application.
func Register(a *app.App) error {
	s := &service{a}
	a.Jobs.Handle(jobFind, jobs.HandlerOpts{Concurrency: 1, Timeout: 10 * time.Minute}, s.run)
	// Those from before there was this module, back from the trash, or from another archive.
	a.Jobs.Every(jobFind, 24*time.Hour, func(ctx context.Context) error {
		return a.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error {
			return a.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return Later(ctx, tx, tenant) })
		})
	})
	a.Handle("GET /duplicates", s.list)
	a.Handle("POST /duplicates/{id}/merge", s.merge)
	a.Handle("POST /duplicates/{id}/refuse", s.refuse)
	a.Handle("POST /documents/{id}/separate", s.separate)
	return nil
}

// Later has documents looked at soon. Call it when they have been read. Without
// any it goes on with those that nobody has looked at.
func Later(ctx context.Context, tx pgx.Tx, tenant model.ID, docs ...model.ID) error {
	if len(docs) > 0 {
		if _, err := tx.Exec(ctx, `delete from document_prints where document_id = any ($1::uuid[])`, docs); err != nil {
			return err
		}
	}
	return enqueue(ctx, tx, tenant, settle)
}

func enqueue(ctx context.Context, tx pgx.Tx, tenant model.ID, wait time.Duration) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobFind, Tenant: tenant, RunAt: time.Now().Add(wait), DedupeKey: "all"})
}

// load reads documents for a comparison: what a recipient of a share reads, too.
func load(ctx context.Context, tx pgx.Tx, ids []model.ID) (map[model.ID]Doc, error) {
	rows, err := tx.Query(ctx, `select d.id, d.page_count, coalesce(d.doc_date::text, ''),
			array(select p.text from pages p where p.document_id = d.id and not p.owner_only and d.mime <> 'message/rfc822' order by p.n),
			array(select f.key from facts f where f.document_id = d.id order by f.key), array(select f.norm from facts f where f.document_id = d.id order by f.key)
		from documents d where d.id = any ($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	out := map[model.ID]Doc{}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (x struct{}, err error) {
		var d Doc
		var names, values []string
		if err = row.Scan(&d.ID, &d.Pages, &d.Date, &d.Texts, &names, &values); err != nil {
			return x, err
		}
		d.Facts = map[string]string{}
		for i, name := range names {
			d.Facts[name] = values[i]
		}
		out[d.ID] = d
		return x, nil
	})
	return out, err
}

// run takes one step and leaves the rest for later, so that an old archive does
// not hold up what is new.
func (s *service) run(ctx context.Context, j jobs.Job) error {
	more, err := step(ctx, s.app.DB, j.Tenant)
	if err != nil || !more {
		return err
	}
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return enqueue(ctx, tx, j.Tenant, rest) })
}

func step(ctx context.Context, d *db.DB, tenant model.ID) (more bool, err error) {
	var ids []model.ID
	var docs map[model.ID]Doc
	if err := d.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select d.id from documents d where d.tenant_id = $1 and `+ready+`
			and not exists (select 1 from document_prints p where p.document_id = d.id and p.version = $2) order by d.id desc limit $3`, tenant, printVersion, stepSize)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[model.ID]); err != nil {
			return err
		}
		docs, err = load(ctx, tx, ids)
		return err
	}); err != nil {
		return false, err
	}
	for _, id := range ids {
		p := Fingerprint(docs[id].Texts)
		if err := d.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return look(ctx, tx, tenant, docs[id], p) }); err != nil {
			return false, err
		}
	}
	return len(ids) == stepSize, nil
}

// look finds the duplicates of one document and asks about them.
func look(ctx context.Context, tx pgx.Tx, tenant model.ID, d Doc, p Print) error {
	tag, err := tx.Exec(ctx, `insert into document_prints (document_id, version, bands, numbers) select id, $2, $3, $4 from documents where id = $1 and tenant_id = $5
		on conflict (document_id) do update set version = excluded.version, bands = excluded.bands, numbers = excluded.numbers`,
		d.ID, printVersion, append([]int64{}, p.Bands...), append([]int64{}, p.Numbers...), tenant)
	if err != nil || tag.RowsAffected() == 0 { // deleted or moved by now
		return err
	}
	// It may have been read anew, and look different now.
	if _, err := tx.Exec(ctx, `delete from duplicate_proposals where $1 = any (documents) and tenant_id = $2`, d.ID, tenant); err != nil || len(p.Bands) == 0 {
		return err
	}
	rows, err := tx.Query(ctx, `select document_id from app_like_document($1, $2)`, d.ID, candidates)
	if err != nil {
		return err
	}
	like, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return err
	}
	others, err := load(ctx, tx, like)
	if err != nil {
		return err
	}
	for _, id := range like {
		if !Compare(d, others[id]).Same {
			continue
		}
		if err := ask(ctx, tx, tenant, d.ID, id); err != nil {
			return err
		}
	}
	return nil
}

// ask opens a question, unless somebody has answered it with no.
func ask(ctx context.Context, tx pgx.Tx, tenant, a, b model.ID) error {
	_, err := tx.Exec(ctx, `insert into duplicate_proposals (tenant_id, documents) select $1, array[least($2::uuid, $3::uuid), greatest($2::uuid, $3::uuid)]
		where not exists (select 1 from duplicate_refusals x join duplicate_refusals y using (refusal) where x.document_id = $2 and y.document_id = $3)
		on conflict do nothing`, tenant, a, b)
	return err
}

type paper struct {
	ID            model.ID         `json:"id"`
	Title         string           `json:"title"`
	PageCount     int              `json:"pageCount"`
	MIME          string           `json:"mime"`
	Status        model.DocStatus  `json:"status"`
	Date          *model.Date      `json:"date"`
	Correspondent string           `json:"correspondent"`
	Amount        string           `json:"amount"`
	Currency      string           `json:"currency"`
	Number        string           `json:"number"` // of the invoice
	Source        model.SourceKind `json:"source"`
	AddedAt       time.Time        `json:"addedAt"`
	HasEInvoice   bool             `json:"hasEInvoice"`
	Digital       bool             `json:"digital"` // has its own text, not one read from a picture
	Only          []string         `json:"only"`    // words that the other one has not

	letters int
	shared  string
}

type proposal struct {
	ID        model.ID `json:"id"`
	TenantID  model.ID `json:"tenantId"`
	Documents []paper  `json:"documents"` // two, first the one that is better to read
	Mixed     bool     `json:"mixed"`     // others see them differently
}

// better orders by what one would rather keep in front.
func better(a, b paper) int {
	yes := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	return cmp.Or(yes(b.HasEInvoice)-yes(a.HasEInvoice), yes(b.Digital)-yes(a.Digital), cmp.Compare(b.letters/50, a.letters/50),
		yes(b.Status == model.StatusFiled)-yes(a.Status == model.StatusFiled), cmp.Compare(a.ID, b.ID))
}

func (s *service) list(w http.ResponseWriter, r *http.Request) error {
	out := struct {
		Open []proposal `json:"open"`
	}{}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		out.Open = []proposal{}
		rows, err := tx.Query(ctx, `select p.id, p.tenant_id, d.id, d.title, d.page_count, d.mime, d.status, d.doc_date, coalesce(d.correspondent_name, ''),
				coalesce(g.value, ''), coalesce(g.currency, ''), coalesce(n.value, ''), d.source_kind, d.added_at, d.has_einvoice,
				exists (select 1 from pages x where x.document_id = d.id and x.source = 'pdf_text'),
				(select coalesce(sum(length(x.text)), 0) from pages x where x.document_id = d.id and not x.owner_only),
				coalesce((select string_agg(distinct x.target_tenant || x.permission, ',' order by x.target_tenant || x.permission) from document_grants x where x.document_id = d.id), '')
			from (select p.* from `+Open+` order by p.created_at desc, p.id limit $1) p join documents d on d.id = any (p.documents)
				left join facts g on g.document_id = d.id and g.key = 'gross' left join facts n on n.document_id = d.id and n.key = 'invoice_number'
			order by p.created_at desc, p.id, d.id`, maxShown)
		if err != nil {
			return err
		}
		var list []proposal
		var ids []model.ID
		var p proposal
		var d paper
		if _, err := pgx.ForEachRow(rows, []any{&p.ID, &p.TenantID, &d.ID, &d.Title, &d.PageCount, &d.MIME, &d.Status, &d.Date, &d.Correspondent, &d.Amount, &d.Currency, &d.Number,
			&d.Source, &d.AddedAt, &d.HasEInvoice, &d.Digital, &d.letters, &d.shared}, func() error {
			if n := len(list); n == 0 || list[n-1].ID != p.ID {
				list = append(list, proposal{ID: p.ID, TenantID: p.TenantID})
			}
			last := &list[len(list)-1]
			last.Documents = append(last.Documents, d)
			ids = append(ids, d.ID)
			return nil
		}); err != nil {
			return err
		}
		docs, err := load(ctx, tx, ids)
		if err != nil {
			return err
		}
		for _, p := range list {
			a, b := &p.Documents[0], &p.Documents[1]
			// Somebody may have corrected an amount since it was found.
			v := Compare(docs[a.ID], docs[b.ID])
			if !v.Same {
				continue
			}
			a.Only, b.Only = append([]string{}, v.Only[0]...), append([]string{}, v.Only[1]...)
			p.Mixed = a.shared != b.shared
			slices.SortFunc(p.Documents, better)
			out.Open = append(out.Open, p)
		}
		return nil
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// find returns the documents of a question and holds it.
func find(ctx context.Context, tx pgx.Tx, id model.ID) (tenant model.ID, docs []model.ID, err error) {
	err = tx.QueryRow(ctx, `select tenant_id, documents from duplicate_proposals where id = $1 and tenant_id = any (app_edit_tenants()) for update`, id).Scan(&tenant, &docs)
	return tenant, docs, err
}

func (s *service) merge(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Main model.ID `json:"main"`
	}](r)
	if err != nil {
		return err
	}
	var second model.ID
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// The documents are locked before the question, as everywhere.
		var docs []model.ID
		if err := tx.QueryRow(ctx, `select documents from duplicate_proposals where id = $1 and tenant_id = any (app_edit_tenants())`, id).Scan(&docs); err != nil {
			return err
		}
		if err := lock.Stacks(ctx, tx, false, docs...); err != nil {
			return err
		}
		tenant, docs, err := find(ctx, tx, id)
		if err != nil {
			return err
		}
		at := slices.Index(docs, in.Main)
		if at < 0 {
			return httpx.Invalid("main", "invalid")
		}
		second = docs[1-at]
		if err := s.hide(ctx, tx, tenant, in.Main, second); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `delete from duplicate_proposals where id = $1`, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"id": in.Main, "copyId": second})
}

// hide puts a copy behind the main document. Both are locked.
func (s *service) hide(ctx context.Context, tx pgx.Tx, tenant, main, second model.ID) error {
	tag, err := tx.Exec(ctx, `update documents c set part_from = c.status, status = 'part', part_of = $2, part_copy = true, updated_at = now(),
			part_no = 1 + coalesce((select max(part_no) from documents where part_of = $2), 0)
		where c.id = $1 and (select count(*) = 2 and count(distinct d.ai_policy) = 1 from documents d where d.id in ($1, $2) and d.tenant_id = $3 and `+free+` and `+ready+`)`, second, main, tenant)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrConflict.With("One of the documents has changed.")
	}
	if _, err := tx.Exec(ctx, `select app_duplicate_gives($1)`, second); err != nil {
		return err
	}
	return tell(ctx, tx, &s.app.Services, tenant, main, second, model.HistoryHasDuplicate, model.HistoryDuplicateOf)
}

// tell ends a change of both: deadlines follow the facts, and people hear of it.
func tell(ctx context.Context, tx pgx.Tx, services *app.Services, tenant, main, second model.ID, ofMain, ofSecond string) error {
	if err := services.Deadlines().Derive(ctx, tx, main); err != nil && !errors.Is(err, app.ErrUnavailable) {
		return err
	}
	for _, x := range []struct {
		id, other model.ID
		action    string
	}{{main, second, ofMain}, {second, main, ofSecond}} {
		if err := events.Audit(ctx, tx, tenant, x.id, x.action, map[string]any{"documentId": x.other}); err != nil {
			return err
		}
		if err := events.PublishDocument(ctx, tx, x.id); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) refuse(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, docs, err := find(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from duplicate_proposals where id = $1`, id); err != nil {
			return err
		}
		// What is elsewhere by now is not ours to judge.
		_, err = tx.Exec(ctx, `insert into duplicate_refusals (refusal, document_id) select $1, id from documents where id = any ($2::uuid[]) and tenant_id = any (app_edit_tenants())`, model.NewID(), docs)
		return err
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) separate(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var main model.ID
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := lock.Stacks(ctx, tx, false, id); err != nil {
			return err
		}
		main, err = Separate(ctx, tx, &s.app.Services, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"id": main})
}

// Separate brings a copy back as it was, takes from the main document what it
// had from it, and opens the question again. The caller holds the locks.
func Separate(ctx context.Context, tx pgx.Tx, services *app.Services, id model.ID) (main model.ID, err error) {
	var tenant model.ID
	var owned, second bool
	if err := tx.QueryRow(ctx, `select tenant_id, tenant_id = any (app_edit_tenants()), part_copy, coalesce(part_of::text, '') from documents where id = $1`, id).Scan(&tenant, &owned, &second, &main); err != nil {
		return "", err
	}
	if !owned {
		return "", httpx.ErrForbidden
	}
	if !second {
		return "", httpx.ErrConflict.With("The document is not a duplicate of another one.")
	}
	if _, err := tx.Exec(ctx, `update documents set status = part_from, part_of = null, part_no = null, part_from = null, part_closed = false, part_copy = false, updated_at = now() where id = $1`, id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `select app_duplicate_takes_back($1)`, id); err != nil {
		return "", err
	}
	if err := tell(ctx, tx, services, tenant, main, id, model.HistoryNoDuplicate, model.HistoryNoDuplicate); err != nil {
		return "", err
	}
	return main, ask(ctx, tx, tenant, main, id)
}

// SeparateAll does that with all copies of a document that is about to go.
func SeparateAll(ctx context.Context, tx pgx.Tx, services *app.Services, main model.ID) error {
	rows, err := tx.Query(ctx, `select id from documents where part_of = $1 and part_copy order by id`, main)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := Separate(ctx, tx, services, id); err != nil {
			return err
		}
	}
	return nil
}
