package duplicates_test

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// AKTENFUCHS_TEST_DUPLICATES=20000 go test ./internal/duplicates -run TestLarge -v -timeout 1h
// measures an archive of that many invented documents: long rows of monthly
// bills, contracts, and every fiftieth document once more as a scan.
func TestLarge(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("AKTENFUCHS_TEST_DUPLICATES"))
	if n == 0 {
		t.Skip("AKTENFUCHS_TEST_DUPLICATES is not set")
	}
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	var ids []model.ID
	var texts [][]string
	var kinds []string
	twins := map[model.ID]model.ID{}
	add := func(t []string, kind string) model.ID {
		ids, texts, kinds = append(ids, model.NewID()), append(texts, t), append(kinds, kind)
		return ids[len(ids)-1]
	}
	for i := 0; len(ids) < n; i++ {
		text := duplicates.Bill(uint64(i/120), i%120) // ten years of one sender
		if i%10 == 0 {
			text = duplicates.Contract(uint64(i), 1+i/10%4)
		}
		id := add(text, "pdf_text")
		if i%50 == 7 || i%50 == 20 {
			twins[id] = add(duplicates.Blurred(text, uint64(i), 0.002), "mistral_ocr")
		}
	}
	err := pgx.BeginFunc(t.Context(), e.Super, func(tx pgx.Tx) error {
		docs, pages := [][]any{}, [][]any{}
		for i, id := range ids {
			docs = append(docs, []any{id, anna.Tenant, "x", "filed", len(texts[i])})
			for p, s := range texts[i] {
				pages = append(pages, []any{id, p + 1, s, kinds[i]})
			}
		}
		if _, err := tx.CopyFrom(t.Context(), pgx.Identifier{"documents"}, []string{"id", "tenant_id", "title", "status", "page_count"}, pgx.CopyFromRows(docs)); err != nil {
			return err
		}
		_, err := tx.CopyFrom(t.Context(), pgx.Identifier{"pages"}, []string{"document_id", "n", "text", "source"}, pgx.CopyFromRows(pages))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.Exec(`analyze`)

	ctx := tenancy.With(t.Context(), tenancy.TenantActor(anna.Tenant))
	begin, slowest, last, steps := time.Now(), time.Duration(0), time.Duration(0), 0
	for {
		at := time.Now()
		left, err := duplicates.Step(ctx, e.DB, anna.Tenant)
		if err != nil {
			t.Fatal(err)
		}
		last, steps = time.Since(at), steps+1
		slowest = max(slowest, last)
		if !left {
			break
		}
	}
	all := time.Since(begin)
	right := 0
	for a, b := range twins {
		right += dbtest.Get[int](e, `select count(*) from duplicate_proposals where documents @> array[$1::uuid, $2::uuid]`, a, b)
	}
	proposals := dbtest.Get[int](e, `select count(*) from duplicate_proposals`)
	t.Logf("%d documents in %d steps: %v, %.1f ms for each; the slowest step %v; %d of %d twins, %d wrong; prints and index %s", len(ids), steps, all.Round(time.Second), float64(all.Milliseconds())/float64(len(ids)),
		slowest.Round(time.Millisecond), right, len(twins), proposals-right, dbtest.Get[string](e, `select pg_size_pretty(pg_total_relation_size('document_prints'))`))
	if proposals != right {
		t.Error("documents that are not the same were proposed")
	}
	at := time.Now()
	e.Exec(`delete from document_prints where document_id = $1`, ids[len(ids)/2])
	if _, err := duplicates.Step(ctx, e.DB, anna.Tenant); err != nil {
		t.Fatal(err)
	}
	t.Logf("one new document: %v", time.Since(at).Round(time.Millisecond))
}
