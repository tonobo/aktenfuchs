// Package searchtest has documents with text for the tests of search, chat and
// MCP, and a stand-in for the documents module.
package searchtest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search"
)

// World is the application with a fake provider.
type World struct {
	*apptest.Server
	Fake *fakeai.Server
	T    testing.TB
}

// Doc describes a document. Every page becomes one passage.
type Doc struct {
	Title, From, Date, Lang, Category, IBAN, Number string
	Gross                                           string
	Tags                                            []string
	Pages                                           []string
	None                                            bool
}

// New starts the application with search, the AI client and modules.
func New(t testing.TB, change func(*config.Config), modules ...func(*app.App) error) *World {
	t.Helper()
	return NewPaused(t, 0, change, modules...)
}

// NewPaused is New with a provider that rests between the pieces of an answer.
func NewPaused(t testing.TB, pause time.Duration, change func(*config.Config), modules ...func(*app.App) error) *World {
	t.Helper()
	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{Pause: pause})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	s := apptest.New(t, apptest.Options{Modules: append([]func(*app.App) error{ai.Register, search.Register, Documents}, modules...),
		Config: func(c *config.Config) {
			fake.Configure(c)
			if change != nil {
				change(c)
			}
		}})
	return &World{Server: s, Fake: fake, T: t}
}

// Add stores a filed document with text, facts and embeddings.
func (w *World) Add(tenant model.ID, d Doc) model.ID {
	w.T.Helper()
	id := w.Document(tenant, d.Title)
	policy := model.AIStandard
	if d.None {
		policy = model.AINone
	}
	w.Exec(`update documents set correspondent_name = nullif($2, ''), doc_date = nullif($3, '')::date, lang = coalesce(nullif($4, ''), 'de'), ai_policy = $5,
		category_id = (select id from categories where tenant_id = $6 and key = $7), page_count = $8 where id = $1`,
		id, d.From, d.Date, d.Lang, string(policy), tenant, d.Category, len(d.Pages))
	fact := func(key, kind, value, currency string) {
		if value != "" {
			w.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, $2, $3, $4, nullif($5, ''), 'ai')`, id, key, kind, value, currency)
		}
	}
	fact("gross", "money", d.Gross, "EUR")
	fact("iban", "iban", d.IBAN, "")
	fact("invoice_number", "text", d.Number, "")
	for _, name := range d.Tags {
		w.Exec(`insert into tags (tenant_id, name) values ($1, $2) on conflict do nothing`, tenant, name)
		w.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select tenant_id, $2, id from tags where tenant_id = $1 and name = $3`, tenant, id, name)
	}
	for i, text := range d.Pages {
		w.Exec(`insert into pages (document_id, n, text, source) values ($1, $2, $3, 'pdf_text')`, id, i+1, text)
		w.Exec(`insert into chunks (tenant_id, document_id, idx, page_from, page_to, text) values ($1, $2, $3, $4, $4, $5)`, tenant, id, i, i+1, text)
	}
	if !d.None && len(d.Pages) > 0 && w.App.Config.HetznerAPIKey != "" {
		// Like ingest, which embeds a passage together with its title.
		texts := make([]string, len(d.Pages))
		for i, p := range d.Pages {
			texts[i] = d.Title + "\n" + p
		}
		r, err := w.App.Services.AI().Embed(w.AsTenant(tenant), model.EmbedRequest{Texts: texts, Scope: model.AIScope{Docs: []model.ID{id}}})
		if err != nil {
			w.T.Fatal(err)
		}
		for i, v := range r.Vectors {
			w.Exec(`update chunks set embedding = $3::vector, embed_model = $4 where document_id = $1 and idx = $2`, id, i, db.Vector(v), r.Model)
		}
	}
	return id
}

// NoAI switches a document to "none", as its owner would.
func (w *World) NoAI(id model.ID) {
	w.Exec(`update documents set ai_policy = 'none' where id = $1`, id)
}

// Revoke ends a share.
func (w *World) Revoke(share model.ID) {
	w.Exec(`update shares set revoked_at = now() where id = $1`, share)
}

// Group makes a virtual tenant with the people as members.
func (w *World) Group(name string, people ...dbtest.Person) model.ID {
	id := w.Tenant("virtual", name)
	for _, p := range people {
		w.Member(id, p.ID, "viewer", "active")
	}
	return id
}

// Documents is a stand-in for the module of that name. Tags of the owner are
// set directly, tags of others go to their own tenant.
func Documents(a *app.App) error {
	a.Services.SetDocuments(documents{db: a.DB})
	return nil
}

type documents struct {
	app.Documents
	db *db.DB
}

func (s documents) ByIDs(ctx context.Context, ids []model.ID) (out []model.Document, err error) {
	err = s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select d.id, d.tenant_id, d.title, d.doc_date::text, d.added_at, d.status, d.ai_policy, d.page_count, d.correspondent_name, d.category_name, d.category_key,
				(select f.value from facts f where f.document_id = d.id and f.key = 'gross'),
				array(select t.name from document_tags dt join tags t on t.id = dt.tag_id where dt.document_id = d.id and dt.state = 'confirmed' order by t.name)
			from documents d where d.id = any ($1::uuid[]) order by array_position($1::uuid[], d.id)`, ids)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (d model.Document, err error) {
			var date *model.Date
			var from, category, key, gross *string
			var tags []string
			err = r.Scan(&d.ID, &d.TenantID, &d.Title, &date, &d.AddedAt, &d.Status, &d.AIPolicy, &d.PageCount, &from, &category, &key, &gross, &tags)
			d.DocDate = date
			for _, name := range tags {
				d.Tags = append(d.Tags, model.Tag{Name: name})
			}
			if from != nil {
				d.Correspondent = &model.CorrespondentRef{Name: *from}
			}
			if category != nil {
				d.Category = &model.CategoryRef{Name: *category, Key: key}
			}
			if gross != nil {
				d.Facts = []model.Fact{{Key: model.FactGross, Type: model.FactMoney, Value: *gross, Currency: "EUR"}}
			}
			return d, err
		})
		return err
	})
	return out, err
}

func (s documents) Get(ctx context.Context, id model.ID) (model.DocumentDetail, error) {
	docs, err := s.ByIDs(ctx, []model.ID{id})
	if err == nil && len(docs) == 0 {
		err = httpx.ErrNotFound
	}
	if err != nil {
		return model.DocumentDetail{}, err
	}
	return model.DocumentDetail{Document: docs[0]}, nil
}

func (s documents) AddTags(ctx context.Context, tx pgx.Tx, id model.ID, names []string) error {
	for _, name := range names {
		var tenant, tag model.ID
		if err := tx.QueryRow(ctx, `select coalesce(app_overlay_tenant(d.id), d.tenant_id) from documents d where d.id = $1`, id).Scan(&tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tags (tenant_id, name) values ($1, $2) on conflict do nothing`, tenant, strings.TrimSpace(name)); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select id from tags where tenant_id = $1 and lower(name) = lower($2)`, tenant, strings.TrimSpace(name)).Scan(&tag); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3) on conflict do nothing`, tenant, id, tag); err != nil {
			return err
		}
	}
	return nil
}

func (documents) File(context.Context, pgx.Tx, model.ID, bool) error { return app.ErrUnavailable }
func (documents) Trash(context.Context, pgx.Tx, model.ID) error      { return app.ErrUnavailable }
func (documents) Restore(context.Context, pgx.Tx, model.ID) error    { return app.ErrUnavailable }
func (documents) SetAIPolicy(context.Context, pgx.Tx, model.ID, model.AIPolicy) error {
	return app.ErrUnavailable
}
func (documents) WithoutAI(context.Context, pgx.Tx, model.ID, model.ID, bool) error {
	return app.ErrUnavailable
}
func (documents) AddLink(context.Context, pgx.Tx, model.ID, model.Link) error {
	return app.ErrUnavailable
}
