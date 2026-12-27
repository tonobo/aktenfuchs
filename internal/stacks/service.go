package stacks

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	jobFind  = "stacks.find"
	settle   = 3 * time.Minute // without a new document, before anybody looks: a page may still be in the scanner
	maxDocs  = 5000            // the newest that are compared
	maxJoins = 100             // in one run; the next one goes on
	showJoin = "30 days"       // how long the page shows what was joined by itself
)

// errChanged ends an automatic join because a document is not as it was found.
var errChanged = errors.New("the documents have changed")

type service struct {
	app    *app.App
	settle time.Duration
}

// Register adds the module to the application.
func Register(a *app.App) error { return RegisterWith(settle)(a) }

// RegisterWith is Register with another time to wait for more documents.
func RegisterWith(settle time.Duration) func(*app.App) error {
	return func(a *app.App) error { return register(a, settle) }
}

func register(a *app.App, settle time.Duration) error {
	s := &service{a, settle}
	a.Jobs.Handle(jobFind, jobs.HandlerOpts{Concurrency: 1, Timeout: time.Hour}, s.run)
	a.Jobs.Handle(jobJudge, jobs.HandlerOpts{Concurrency: 1, AsksAI: true, Timeout: time.Hour}, s.judge)
	// What was moved, restored from the trash or given away since then.
	a.Jobs.Every(jobFind, 24*time.Hour, func(ctx context.Context) error {
		return a.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error {
			return a.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return Later(ctx, tx, tenant) })
		})
	})
	a.Handle("GET /stacks", s.list)
	a.Handle("POST /stacks/{id}/join", s.join)
	a.Handle("POST /stacks/{id}/refuse", s.refuse)
	a.Handle("POST /stacks/{id}/undo", s.undo)
	return nil
}

// Later has the documents of a tenant looked through soon. Call it when one has
// been read.
func Later(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobFind, Tenant: tenant, RunAt: time.Now().Add(settle), DedupeKey: "all"})
}

// Refuse notes that these documents are no stack. They are neither joined nor
// asked about again, wherever they go.
func Refuse(ctx context.Context, tx pgx.Tx, docs []model.ID) error {
	docs = slices.Compact(slices.Sorted(slices.Values(docs))) // two empty pages are one document
	if len(docs) < 2 {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into stack_refusals (refusal, document_id, size) select $1, unnest($2::uuid[]), $3`, model.NewID(), docs, len(docs)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `delete from stack_proposals where state = 'open' and tenant_id = any (app_edit_tenants())
		and (select count(*) from unnest(documents) x where x = any ($1::uuid[])) > 1`, docs)
	return err
}

// candidate is the condition for documents "d" that may be parts. An attachment
// is what somebody has sent, not a loose page, and what is offered to others
// stays as it is. Whose history ends with "joined" is a part that a restore has
// not put back yet, or one whose stack was deleted.
const candidate = `d.status in ('inbox', 'filed') and d.page_count between 1 and 10 and d.source_kind <> 'mail' and d.mime <> 'message/rfc822'
	and not exists (select 1 from handovers h where h.document_id = d.id and h.state = 'open')
	and coalesce((select a.action from audit_log a where a.document_id = d.id and a.action in ('joined', 'apart') order by a.at desc, a.id desc limit 1), '') <> 'joined'`

// kind is what all parts must have in common to be joined without asking:
// whether the AI may read them, and who else sees them. A stack is never a part
// by itself.
const kind = `concat_ws(' ', d.ai_policy, (select string_agg(distinct g.target_tenant || g.permission, ',' order by g.target_tenant || g.permission) from document_grants g where g.document_id = d.id),
	case when exists (select 1 from documents p where p.part_of = d.id) or exists (select 1 from audit_log a where a.document_id = d.id and a.action = 'made_of') then d.id end)`

// refusal is what is left of one in an archive. size is how many documents it
// was about.
type refusal struct {
	docs []model.ID
	size int
}

// refusals of the documents of a tenant.
func refusals(ctx context.Context, tx pgx.Tx, tenant model.ID) ([]refusal, error) {
	rows, err := tx.Query(ctx, `select array_agg(r.document_id), max(r.size) from stack_refusals r join documents d on d.id = r.document_id where d.tenant_id = $1 group by r.refusal`, tenant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r refusal, err error) { return r, row.Scan(&r.docs, &r.size) })
}

// weigh says what the refusals mean for a stack: the same one is not wanted. With
// another page more or less it can be right, but that is for a person to say.
func weigh(refused []refusal, ids []model.ID) (never, ask bool) {
	for _, r := range refused {
		n := common(r.docs, ids)
		never = never || n == len(ids) && n == r.size
		ask = ask || n > 1
	}
	return never, ask
}

// openStack is a question as it was found.
type openStack struct {
	id      model.ID
	docs    []model.ID
	missing []int
}

func (o openStack) is(x Stack) bool {
	return slices.Equal(o.docs, x.IDs) && slices.Equal(o.missing, x.Missing)
}

type found struct {
	docs    []Doc
	kinds   map[model.ID]string
	refused []refusal
	open    []openStack
}

// load returns nil if it is too early to look.
func (s *service) load(ctx context.Context, tenant model.ID) (f *found, err error) {
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		f = nil
		var early bool
		// The id holds the time a document was made; added_at can come from elsewhere.
		if err := tx.QueryRow(ctx, `select exists (select 1 from documents d where tenant_id = $1 and uuid_extract_timestamp(id) > now() - $2::interval
				and status <> 'part' and not exists (select 1 from documents p where p.part_of = d.id))
			or exists (select 1 from jobs where tenant_id = $1 and kind in ('process', 'classify') and (state = 'running' or state = 'queued' and run_at <= now()))`,
			tenant, s.settle).Scan(&early); err != nil {
			return err
		}
		if early {
			return Later(ctx, tx, tenant)
		}
		out := &found{kinds: map[model.ID]string{}}
		rows, err := tx.Query(ctx, `select d.id, coalesce((select f.filename from document_files f where f.document_id = d.id and f.role = 'original' order by f.version desc limit 1), ''),
				d.added_at, coalesce(d.correspondent_name, ''), coalesce(d.doc_date::text, ''), `+kind+`,
				array(select p.text from pages p where p.document_id = d.id and not p.owner_only order by p.n)
			from documents d where d.tenant_id = $1 and `+candidate+` order by d.added_at desc, d.id limit $2`, tenant, maxDocs)
		if err != nil {
			return err
		}
		var d Doc
		var k string
		if _, err := pgx.ForEachRow(rows, []any{&d.ID, &d.Name, &d.Added, &d.Sender, &d.Date, &k, &d.Texts}, func() error {
			x := d
			x.Texts = slices.Clone(d.Texts)
			out.docs, out.kinds[x.ID] = append(out.docs, x), k
			return nil
		}); err != nil {
			return err
		}
		if out.refused, err = refusals(ctx, tx, tenant); err != nil {
			return err
		}
		if rows, err = tx.Query(ctx, `select id, coalesce(found, '{}'), missing from stack_proposals where tenant_id = $1 and state = 'open'`, tenant); err != nil {
			return err
		}
		if out.open, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (o openStack, err error) { return o, row.Scan(&o.id, &o.docs, &o.missing) }); err != nil {
			return err
		}
		f = out
		return nil
	})
	return f, err
}

func (s *service) run(ctx context.Context, j jobs.Job) error {
	f, err := s.load(ctx, j.Tenant)
	if err != nil || f == nil {
		return err
	}
	var ask []Stack
	joins, more := 0, false
	for _, x := range Find(f.docs) {
		never, unsure := weigh(f.refused, x.IDs)
		if never {
			continue
		}
		mixed := slices.ContainsFunc(x.IDs, func(id model.ID) bool { return f.kinds[id] != f.kinds[x.IDs[0]] })
		if !x.Sure || unsure || mixed {
			ask = append(ask, x)
			continue
		}
		if joins == maxJoins {
			more = true
			continue
		}
		err := s.byItself(ctx, j.Tenant, x.IDs)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil { // one damaged file must not stop the others
			s.app.Log.WarnContext(ctx, "a stack was not joined", "tenant", j.Tenant, "documents", x.IDs, "err", err)
			continue
		}
		joins++
	}
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, o := range f.open { // the documents have changed, or another page has come
			if slices.ContainsFunc(ask, o.is) {
				continue
			}
			if _, err := tx.Exec(ctx, `delete from stack_proposals where id = $1 and state = 'open'`, o.id); err != nil {
				return err
			}
		}
		refused, err := refusals(ctx, tx, j.Tenant) // there may be more of them by now
		if err != nil {
			return err
		}
		for _, x := range ask {
			if never, _ := weigh(refused, x.IDs); never || slices.ContainsFunc(f.open, func(o openStack) bool { return o.is(x) }) {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into stack_proposals (tenant_id, documents, found, missing) values ($1, $2, $2, $3) on conflict do nothing`,
				j.Tenant, x.IDs, append([]int{}, x.Missing...)); err != nil {
				return err
			}
		}
		if more {
			if err := Later(ctx, tx, j.Tenant); err != nil {
				return err
			}
		}
		list, err := questions(ctx, tx, j.Tenant)
		if err != nil || len(list) == 0 {
			return err
		}
		return judgeLater(ctx, tx, j.Tenant, 0)
	})
}

// byItself joins a clear stack, unless something has happened to it since it was
// found.
func (s *service) byItself(ctx context.Context, tenant model.ID, ids []model.ID) error {
	_, err := s.app.Services.Ingestor().Join(ctx, app.JoinRequest{
		IDs: ids,
		Check: func(ctx context.Context, tx pgx.Tx) error {
			var ready, kinds int
			if err := tx.QueryRow(ctx, `select count(*), count(distinct `+kind+`) from documents d where d.tenant_id = $1 and d.id = any ($2::uuid[]) and `+candidate, tenant, ids).Scan(&ready, &kinds); err != nil {
				return err
			}
			refused, err := refusals(ctx, tx, tenant)
			if err != nil {
				return err
			}
			if never, ask := weigh(refused, ids); never || ask || ready != len(ids) || kinds != 1 {
				return errChanged
			}
			return nil
		},
		Then: func(ctx context.Context, tx pgx.Tx, whole model.ID) error {
			if _, err := tx.Exec(ctx, `insert into stack_proposals (tenant_id, documents, state, whole) values ($1, $2, 'joined', $3)`, tenant, ids, whole); err != nil {
				return err
			}
			return fileLater(ctx, tx, whole)
		},
	})
	return err
}

// fileLater keeps filed documents out of the inbox: if all parts were filed, the
// stack is as well when it has been read.
func fileLater(ctx context.Context, tx pgx.Tx, whole model.ID) error {
	_, err := tx.Exec(ctx, `update document_ingest set arrived_at = null, file_after = true
		where document_id = $1 and not exists (select 1 from documents where part_of = $1 and part_from <> 'filed')`, whole)
	return err
}

func common(a, b []model.ID) (n int) {
	for _, id := range a {
		if slices.Contains(b, id) {
			n++
		}
	}
	return n
}

type part struct {
	ID        model.ID `json:"id"`
	Title     string   `json:"title"`
	PageCount int      `json:"pageCount"`
	MIME      string   `json:"mime"`
}

type proposal struct {
	ID        model.ID `json:"id"`
	TenantID  model.ID `json:"tenantId"`
	Documents []part   `json:"documents"`
	Missing   []int    `json:"missing"` // page numbers that nobody has
	Verdict   string   `json:"verdict"` // of the small model: yes, no, unsure, or empty
	// Mixed: the documents differ in who sees them or in whether the AI may read
	// them, or one is a stack. Joined, the stricter rule is for all.
	Mixed bool `json:"mixed"`
}

type joined struct {
	ID       model.ID  `json:"id"`
	TenantID model.ID  `json:"tenantId"`
	Document part      `json:"document"`
	Parts    int       `json:"parts"`
	At       time.Time `json:"at"`
}

// OpenStacks selects the open proposals p of which all documents are still there.
const OpenStacks = `stack_proposals p where p.state = 'open' and p.tenant_id = any (app_edit_tenants())
	and cardinality(p.documents) = (select count(*) from documents d where d.id = any (p.documents) and d.tenant_id = p.tenant_id and d.status in ('inbox', 'filed'))`

func (s *service) list(w http.ResponseWriter, r *http.Request) error {
	out := struct {
		Open   []proposal `json:"open"`
		Joined []joined   `json:"joined"`
	}{[]proposal{}, []joined{}}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		out.Open, out.Joined = []proposal{}, []joined{}
		rows, err := tx.Query(ctx, `select p.id, p.tenant_id, p.missing, coalesce(p.verdict, ''), (select count(distinct `+kind+`) > 1 from documents d where d.id = any (p.documents)), d.id, d.title, d.page_count, d.mime
			from (select p.* from `+OpenStacks+` order by p.verdict = 'yes' desc nulls last, p.verdict is not distinct from 'no', p.created_at desc, p.id limit 200) p
				cross join lateral unnest(p.documents) with ordinality x(id, n) join documents d on d.id = x.id
			order by p.verdict = 'yes' desc nulls last, p.verdict is not distinct from 'no', p.created_at desc, p.id, x.n`)
		if err != nil {
			return err
		}
		var p proposal
		var d part
		if _, err := pgx.ForEachRow(rows, []any{&p.ID, &p.TenantID, &p.Missing, &p.Verdict, &p.Mixed, &d.ID, &d.Title, &d.PageCount, &d.MIME}, func() error {
			if n := len(out.Open); n == 0 || out.Open[n-1].ID != p.ID {
				out.Open = append(out.Open, proposal{ID: p.ID, TenantID: p.TenantID, Missing: append([]int{}, p.Missing...), Verdict: p.Verdict, Mixed: p.Mixed})
			}
			last := &out.Open[len(out.Open)-1]
			last.Documents = append(last.Documents, d)
			return nil
		}); err != nil {
			return err
		}
		if rows, err = tx.Query(ctx, `select p.id, p.tenant_id, d.id, d.title, d.page_count, d.mime, cardinality(p.documents), p.created_at
			from stack_proposals p join documents d on d.id = p.whole
			where p.state = 'joined' and p.tenant_id = any (app_edit_tenants()) and d.tenant_id = p.tenant_id and d.status <> 'trashed' and d.part_of is null
				and p.created_at > now() - $1::interval
			order by p.created_at desc, p.id limit 200`, showJoin); err != nil {
			return err
		}
		var j joined
		_, err = pgx.ForEachRow(rows, []any{&j.ID, &j.TenantID, &j.Document.ID, &j.Document.Title, &j.Document.PageCount, &j.Document.MIME, &j.Parts, &j.At}, func() error {
			out.Joined = append(out.Joined, j)
			return nil
		})
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// find returns the documents of an open proposal and holds it.
func find(ctx context.Context, tx pgx.Tx, id model.ID) (docs []model.ID, err error) {
	err = tx.QueryRow(ctx, `select documents from stack_proposals where id = $1 and state = 'open' and tenant_id = any (app_edit_tenants()) for update`, id).Scan(&docs)
	return docs, err
}

// join does what was proposed, or what the person has made of it: another order,
// or without some of the documents.
func (s *service) join(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		IDs []model.ID `json:"ids"`
	}](r)
	if err != nil {
		return err
	}
	whole, err := s.app.Services.Ingestor().Join(r.Context(), app.JoinRequest{IDs: in.IDs, Then: func(ctx context.Context, tx pgx.Tx, whole model.ID) error {
		docs, err := find(ctx, tx, id)
		if err != nil {
			return err
		}
		if common(in.IDs, docs) != len(in.IDs) {
			return httpx.Invalid("ids", "invalid")
		}
		if len(in.IDs) == len(docs) {
			if _, err := tx.Exec(ctx, `update stack_proposals set state = 'accepted', whole = $2 where id = $1`, id, whole); err != nil {
				return err
			}
			return fileLater(ctx, tx, whole)
		}
		if _, err := tx.Exec(ctx, `delete from stack_proposals where id = $1`, id); err != nil {
			return err
		}
		for _, d := range docs { // does not belong there, as the person knows better
			if slices.Contains(in.IDs, d) {
				continue
			}
			if err := Refuse(ctx, tx, []model.ID{whole, d}); err != nil {
				return err
			}
		}
		if err := Refuse(ctx, tx, docs); err != nil { // also if the stack is taken apart one day
			return err
		}
		return fileLater(ctx, tx, whole)
	}})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"id": whole})
}

func (s *service) refuse(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		docs, err := find(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from stack_proposals where id = $1`, id); err != nil {
			return err
		}
		// What is elsewhere by now is not ours to judge.
		rows, err := tx.Query(ctx, `select id from documents where id = any ($1::uuid[]) and tenant_id = any (app_edit_tenants())`, docs)
		if err != nil {
			return err
		}
		if docs, err = pgx.CollectRows(rows, pgx.RowTo[model.ID]); err != nil {
			return err
		}
		return Refuse(ctx, tx, docs)
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// undo takes back that a person has joined a stack as it was proposed. Unlike
// "Take apart" it says nothing about the documents: the question is open again.
func (s *service) undo(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var whole model.ID
		var before []model.ID
		if err := tx.QueryRow(ctx, `select whole, array(select distinct r.refusal from stack_refusals r where r.document_id = any (p.documents)) from stack_proposals p
			where id = $1 and state = 'accepted' and tenant_id = any (app_edit_tenants())`, id).Scan(&whole, &before); err != nil {
			return err
		}
		parts, err := s.app.Services.Documents().Apart(ctx, tx, whole)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from stack_refusals where document_id = any ($1::uuid[]) and refusal <> all ($2::uuid[])`, parts, before); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update stack_proposals set state = 'open', whole = null where id = $1`, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}
