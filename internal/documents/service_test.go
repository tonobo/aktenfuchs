package documents_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares"
)

// recorder stands in for the modules that documents tells about changes.
type recorder struct {
	app.Ingestor
	reprocessed, filed, derived []model.ID
	notes                       []model.Notification
}

func (r *recorder) Reprocess(_ context.Context, _ pgx.Tx, id model.ID, _ model.ReprocessOptions) error {
	r.reprocessed = append(r.reprocessed, id)
	return nil
}

func (r *recorder) DocumentFiled(_ context.Context, _ pgx.Tx, id model.ID) error {
	r.filed = append(r.filed, id)
	return nil
}

func (r *recorder) Notify(_ context.Context, _ pgx.Tx, n model.Notification) error {
	r.notes = append(r.notes, n)
	return nil
}

func (r *recorder) Derive(_ context.Context, _ pgx.Tx, id model.ID) error {
	r.derived = append(r.derived, id)
	return nil
}

func (r *recorder) CreateReminder(context.Context, pgx.Tx, model.ID, model.Date, string) (model.Deadline, error) {
	return model.Deadline{}, app.ErrUnavailable
}

func start(t *testing.T) (*apptest.Server, *recorder) {
	t.Helper()
	r := &recorder{}
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{documents.Register, shares.Register, func(a *app.App) error {
		a.Services.SetIngestor(r)
		a.Services.SetNotifier(r)
		a.Services.SetDeadlines(r)
		return nil
	}}}), r
}

// inTx calls a service method as a module would.
func inTx(s *apptest.Server, ctx context.Context, fn func(ctx context.Context, tx pgx.Tx, d app.Documents) error) error {
	return s.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, tx, s.App.Services.Documents()) })
}

func inbox(s *apptest.Server, tenant model.ID, title string) model.ID {
	id := s.Document(tenant, title)
	s.Exec(`update documents set status = 'inbox', filed_at = null where id = $1`, id)
	return id
}

func suggest(s *apptest.Server, tenant, doc, tag model.ID) {
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state, source) values ($1, $2, $3, 'suggested', 'ai')`, tenant, doc, tag)
}

func shareTag(s *apptest.Server, owner, tag, target model.ID) {
	s.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, owner, tag, target)
}

func names(tags []model.Tag) (n []string) {
	for _, t := range tags {
		n = append(n, t.Name)
	}
	return n
}

func TestAutomaticFilingSharesNothing(t *testing.T) {
	t.Parallel()
	s, r := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := inbox(s, anna.Tenant, "Stromrechnung")
	plain, family := s.Tag(anna.Tenant, "Rechnung"), s.Tag(anna.Tenant, "Familie")
	shareTag(s, anna.Tenant, family, ben.Tenant)
	suggest(s, anna.Tenant, doc, plain)
	suggest(s, anna.Tenant, doc, family)

	job := s.AsTenant(anna.Tenant) // as a job, without a user
	for range 2 {                  // jobs run at least once
		if err := inTx(s, job, func(ctx context.Context, tx pgx.Tx, d app.Documents) error { return d.File(ctx, tx, doc, true) }); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.App.Services.Documents().Get(s.Context(anna), doc)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != model.StatusFiled || !slices.Equal(names(d.Tags), []string{"Rechnung"}) || !slices.Equal(names(d.SuggestedTags), []string{"Familie"}) {
		t.Errorf("status %s, tags %v, suggested %v", d.Status, names(d.Tags), names(d.SuggestedTags))
	}
	if len(d.Suggestions) != 1 || d.Suggestions[0] != (model.Suggestion{Kind: model.SuggestShare, TenantID: ben.Tenant, TenantName: "Ben", Reason: model.ReasonTagShares}) {
		t.Errorf("suggestions = %+v", d.Suggestions)
	}
	if len(r.filed) != 1 || len(r.derived) != 1 || len(d.History) != 1 {
		t.Errorf("filed %d times, derived %d times, history %+v", len(r.filed), len(r.derived), d.History)
	}
	if _, err := s.App.Services.Documents().Get(s.Context(ben), doc); !errors.Is(err, httpx.ErrNotFound) {
		t.Errorf("Ben: err = %v, want not found", err)
	}

	// Setting the tag by hand shares it and settles the suggestion.
	if err := inTx(s, s.Context(anna), func(ctx context.Context, tx pgx.Tx, d app.Documents) error {
		return d.AddTags(ctx, tx, doc, []string{"familie", " Neu\n"})
	}); err != nil {
		t.Fatal(err)
	}
	if d, err = s.App.Services.Documents().Get(s.Context(ben), doc); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(d.Tags), []string{"Familie", "Neu", "Rechnung"}) || d.Access.Owner || d.Access.CanEdit || len(d.Access.SharedVia) != 1 {
		t.Errorf("for Ben: %v %+v", names(d.Tags), d.Access)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from document_suggestions where state = 'open'`); n != 0 {
		t.Error("the suggestion is still open")
	}
}

// Whichever way the tag goes, the suggestion to share goes with it.
func TestRefusedTagTakesItsShareAlong(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	ask := func(method, path string, body map[string]any) {
		if status, code := a.JSON(method, path, body, nil); status != 200 {
			t.Errorf("%s %s: %d %s", method, path, status, code)
		}
	}
	for name, refuse := range map[string]func(doc, tag model.ID){
		"refused": func(doc, tag model.ID) { ask("PATCH", at(doc), map[string]any{"suggestedTagIds": []model.ID{}}) },
		"removed": func(doc, tag model.ID) { ask("PATCH", at(doc), map[string]any{"removeTagIds": []model.ID{tag}}) },
		"bulk": func(doc, tag model.ID) {
			ask("POST", "/documents/bulk", map[string]any{"ids": []model.ID{doc}, "action": "removeTags", "tagIds": []model.ID{tag}})
		},
		"tag deleted": func(_, tag model.ID) { s.Exec(`delete from tags where id = $1`, tag) },
		"share ended": func(_, tag model.ID) { s.Exec(`update shares set revoked_at = now() where tag_id = $1`, tag) },
	} {
		doc, tag := inbox(s, anna.Tenant, name), s.Tag(anna.Tenant, name)
		shareTag(s, anna.Tenant, tag, ben.Tenant)
		suggest(s, anna.Tenant, doc, tag)
		if err := inTx(s, s.AsTenant(anna.Tenant), func(ctx context.Context, tx pgx.Tx, d app.Documents) error { return d.File(ctx, tx, doc, true) }); err != nil {
			t.Fatal(err)
		}
		open := func() int { return len(apptest.Get[model.DocumentDetail](a, at(doc)).Suggestions) }
		if open() != 1 {
			t.Fatalf("%s: no suggestion", name)
		}
		if refuse(doc, tag); open() != 0 {
			t.Errorf("%s: the suggestion to share is still there", name)
		}
	}
}

func TestServiceOnSharedDocuments(t *testing.T) {
	t.Parallel()
	s, r := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	doc, other := s.Document(anna.Tenant, "Rechnung"), s.Document(anna.Tenant, "Vertrag")
	s.Exec(`update documents set correspondent_name = 'Stadtwerke', source = '{"from": "a@example.org", "channelName": "Post"}',
		category_id = (select id from categories where tenant_id = $2 and key = 'electricity') where id = $1`, doc, anna.Tenant)
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	own := s.Tag(anna.Tenant, "Haus")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, own)
	docs := s.App.Services.Documents()

	if err := inTx(s, s.Context(ben), func(ctx context.Context, tx pgx.Tx, d app.Documents) error {
		return d.AddTags(ctx, tx, doc, []string{"Meins"})
	}); err != nil {
		t.Fatal(err)
	}
	b, err := docs.Get(s.Context(ben), doc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(b.Tags), []string{"Haus", "Meins"}) || b.TenantName != "Anna" || b.Correspondent.ID != nil || b.Correspondent.Name != "Stadtwerke" ||
		b.Category.ID != nil || *b.Category.Key != "electricity" || b.Source != (model.Source{Kind: "upload"}) || len(b.Shares) != 0 || len(b.History) != 0 {
		t.Errorf("for Ben: %+v", b)
	}
	a, err := docs.Get(s.Context(anna), doc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(a.Tags), []string{"Haus"}) || a.Correspondent.ID == nil || a.Category.ID == nil || a.Source.From != "a@example.org" ||
		len(a.Shares) != 1 || a.Shares[0].TargetName != "Ben" || len(a.History) != 0 {
		t.Errorf("for Anna: %+v", a)
	}

	for what, fn := range map[string]func(ctx context.Context, tx pgx.Tx, d app.Documents) error{
		"file": func(ctx context.Context, tx pgx.Tx, d app.Documents) error { return d.File(ctx, tx, doc, false) },
		"policy": func(ctx context.Context, tx pgx.Tx, d app.Documents) error {
			return d.SetAIPolicy(ctx, tx, doc, model.AINone)
		},
		"link": func(ctx context.Context, tx pgx.Tx, d app.Documents) error {
			return d.AddLink(ctx, tx, doc, model.Link{Kind: model.LinkURL, URL: "https://example.org"})
		},
	} {
		if err := inTx(s, s.Context(ben), fn); !errors.Is(err, httpx.ErrForbidden) {
			t.Errorf("%s with an edit share: %v", what, err)
		}
		if err := inTx(s, s.Context(cleo), fn); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s as a stranger: %v", what, err)
		}
	}

	// The same link twice, also from the other side, is one.
	for from, to := range map[model.ID]model.ID{doc: other, other: doc} {
		for range 2 {
			if err := inTx(s, s.Context(anna), func(ctx context.Context, tx pgx.Tx, d app.Documents) error {
				return d.AddLink(ctx, tx, from, model.Link{Kind: model.LinkDocument, TargetID: string(to)})
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for id, title := range map[model.ID]string{doc: "Vertrag", other: "Rechnung"} {
		if d, err := docs.Get(s.Context(anna), id); err != nil || len(d.Links) != 1 || d.Links[0].Title != title {
			t.Errorf("links: %+v, %v", d.Links, err)
		}
	}
	if b, err = docs.Get(s.Context(ben), doc); err != nil || len(b.Links) != 0 {
		t.Errorf("Ben sees a link to a document he cannot see: %+v, %v", b.Links, err)
	}

	for _, p := range []model.AIPolicy{model.AINone, model.AINone, model.AIStandard} {
		if err := inTx(s, s.Context(anna), func(ctx context.Context, tx pgx.Tx, d app.Documents) error { return d.SetAIPolicy(ctx, tx, doc, p) }); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.reprocessed) != 1 || dbtest.Get[int](s.Env, `select count(*) from audit_log where action = 'policy_changed'`) != 2 {
		t.Errorf("reprocessed %v", r.reprocessed)
	}

	list, err := docs.ByIDs(s.Context(ben), []model.ID{other, doc, model.NewID(), doc})
	if err != nil || len(list) != 1 || list[0].ID != doc {
		t.Errorf("ByIDs = %d documents, %v", len(list), err)
	}
}
