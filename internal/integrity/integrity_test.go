package integrity

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// standIn takes the place of package ingest.
type standIn struct {
	app.Ingestor
	again []model.ID
}

func (s *standIn) Reprocess(_ context.Context, _ pgx.Tx, id model.ID, o model.ReprocessOptions) error {
	if !o.OCR {
		s.again = append(s.again, id)
	}
	return nil
}

type home struct {
	*apptest.Server
	c     *checker
	in    *standIn
	anna  model.ID
	whole model.ID
}

// newHome has one document with everything it needs.
func newHome(t *testing.T) *home {
	in := &standIn{}
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{Register, func(a *app.App) error {
		a.Services.SetIngestor(in)
		return nil
	}}})
	h := &home{Server: s, c: &checker{app: s.App}, in: in, anna: s.User("Anna").Tenant}
	h.whole = h.document(t, "whole", "application/pdf", "original:1", "archive:1", "archive:2", "thumbnail:2")
	return h
}

// document stores one with files given as role:version. Their content is the
// title and the role.
func (h *home) document(t *testing.T, title, mime string, files ...string) model.ID {
	t.Helper()
	id := h.Document(h.anna, title)
	h.Exec(`insert into pages (document_id, n, text, source) values ($1, 1, 'some words', 'text')`, id)
	h.Exec(`insert into chunks (tenant_id, document_id, idx, text) values ($1, $2, 0, 'some words')`, h.anna, id)
	for _, f := range files {
		role, version, _ := strings.Cut(f, ":")
		sum := h.blob(t, title+" "+f)
		h.Exec(`insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename) values ($1, $2, $3, $4::int, $5, 'x/x', 1, '')`, h.anna, id, role, version, sum)
		if role == "original" {
			h.Exec(`update documents set original_sha256 = $2 where id = $1`, id, sum)
		}
	}
	h.Exec(`update documents set mime = $2, added_at = now() - interval '2 days', updated_at = now() - interval '2 days',
		original_sha256 = coalesce(original_sha256, repeat('0', 64)) where id = $1`, id, mime)
	return id
}

func (h *home) blob(t *testing.T, content string) (sum string) {
	t.Helper()
	if err := h.App.DB.Tx(h.AsTenant(h.anna), func(ctx context.Context, tx pgx.Tx) error {
		ref, err := h.App.Blobs.Put(ctx, tx, h.anna, strings.NewReader(content))
		sum = ref.SHA256
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return sum
}

func (h *home) check(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := h.c.command(t.Context(), &out, &out, args)
	return out.String(), err
}

func (h *home) metric(check string) float64 {
	return testutil.ToFloat64(h.App.Metrics.IntegrityErrors.WithLabelValues(check))
}

func TestAllWell(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	out, err := h.check(t)
	if err != nil || !strings.Contains(out, "4 files read, 0 MB: 0 damaged, 0 without a document, 0 documents incomplete") {
		t.Errorf("%v\n%s", err, out)
	}
	if err := h.c.night(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.metric("hash")+h.metric("orphan")+h.metric("missing") != 0 || testutil.ToFloat64(h.App.Metrics.IntegrityLastRun) == 0 {
		t.Error("the metrics do not say that all is well")
	}
}

func TestDamagedFiles(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	changed := h.document(t, "changed", "text/plain", "original:1")
	lost := h.document(t, "lost", "text/plain", "original:1")
	h.Exec(`update blob_chunks set data = 'Changed original:1' where sha256 = (select original_sha256 from documents where id = $1)`, changed)
	h.Exec(`delete from blob_chunks where sha256 = (select original_sha256 from documents where id = $1)`, lost)
	out, err := h.check(t, "--repair")
	if err == nil || strings.Count(out, "hash: damaged file") != 2 || !strings.Contains(out, "document "+string(changed)+" (original)") || !strings.Contains(out, string(lost)) {
		t.Errorf("%v\n%s", err, out)
	}
	if strings.Contains(out, "changed original") || len(h.in.again) > 0 {
		t.Errorf("a title in the output, or an original was repaired: %v\n%s", h.in.again, out)
	}
	// The night has a budget, but what is damaged stays in the metric.
	for range 3 {
		r, err := h.c.all(t.Context(), options{files: 2})
		if err != nil || r.counts[checkHash] != 2 {
			t.Errorf("%v, %v", r.counts, err)
		}
	}
	if err := h.c.night(t.Context()); err != nil || h.metric("hash") != 2 {
		t.Errorf("%v, metric %v", err, h.metric("hash"))
	}
}

// With a small budget every file has its turn after a few nights.
func TestSampleGoesRound(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	for i := range 4 {
		if r, err := h.c.all(t.Context(), options{bytes: 1}); err != nil || r.files != 1 {
			t.Fatalf("night %d: %d files, %v", i, r.files, err)
		}
		if n := dbtest.Get[int](h.Env, `select count(*) from blob_checks where ok`); n != i+1 {
			t.Errorf("night %d: %d files checked", i, n)
		}
	}
}

func TestOrphans(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	fresh, old := h.blob(t, "fresh"), h.blob(t, "old")
	h.Exec(`update blobs set touched_at = now() - interval '8 days' where sha256 <> $1`, fresh)
	out, err := h.check(t)
	if err == nil || !strings.Contains(out, "orphan: file "+old) || strings.Contains(out, fresh) {
		t.Errorf("%v\n%s", err, out)
	}
	if n := dbtest.Get[int](h.Env, `select count(*) from blobs`); n != 6 {
		t.Errorf("the command deleted something: %d files", n)
	}
	if err := h.c.night(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](h.Env, `select count(*) from blobs`); n != 5 || h.metric("orphan") != 0 {
		t.Errorf("%d files after the night, metric %v", n, h.metric("orphan"))
	}
}

func TestMissingDerivatives(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	want := map[model.ID]string{
		h.document(t, "old thumbnail", "application/pdf", "original:1", "archive:1", "archive:2", "thumbnail:1"): "thumbnail",
		h.document(t, "no archive", "application/pdf", "original:1"):                                             "archive",
		h.document(t, "mail", "message/rfc822", "original:1"):                                                    "rendered",
		h.document(t, "no original", "text/plain"):                                                               "original",
	}
	noIndex := h.document(t, "no index", "text/plain", "original:1")
	h.Exec(`delete from chunks where document_id = $1`, noIndex)
	want[noIndex] = "index"
	// These are fine, or known to be not.
	h.document(t, "plain text", "text/plain", "original:1")
	for title, change := range map[string]string{
		"broken": `processing_error = 'pdf_broken'`, "on its way": `processing_step = 'process'`, "just added": `added_at = now()`, "trash": `status = 'trashed'`,
	} {
		h.Exec(`update documents set `+change+` where id = $1`, h.document(t, title, "application/pdf", "original:1"))
	}
	h.Exec(`insert into jobs (kind, tenant_id, document_id) values ('process', $1, $2)`, h.anna, h.document(t, "waiting", "application/pdf", "original:1"))

	out, err := h.check(t)
	if err == nil || strings.Count(out, "missing: ") != len(want) {
		t.Errorf("%v\n%s", err, out)
	}
	for id, what := range want {
		if !strings.Contains(out, "document "+string(id)+" has no "+what) {
			t.Errorf("%s of %s is not reported in\n%s", what, id, out)
		}
	}
	if len(h.in.again) != 0 {
		t.Error("repaired without being asked")
	}
	if out, _ := h.check(t, "--repair"); len(h.in.again) != 4 || !strings.Contains(out, "4 documents are processed again") {
		t.Errorf("%d repaired\n%s", len(h.in.again), out)
	}
	if err := h.c.night(t.Context()); err != nil || h.metric("missing") != 5 {
		t.Errorf("%v, metric %v", err, h.metric("missing"))
	}
}
