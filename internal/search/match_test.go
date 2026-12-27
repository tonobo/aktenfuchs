package search_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
)

func column(t *testing.T, w *searchtest.World, ctx context.Context, sql string, args ...any) (out []string) {
	t.Helper()
	err := w.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	return out
}

// The text of the mail that a document came with is for the owner's side. The
// functions of the search step around the policy that says so.
func TestSearchKeepsTheTextOfTheMailToTheOwner(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna, ben := w.User("Anna"), w.User("Ben")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Anlage", Pages: []string{"Offen", "Geheime Hausratversicherung für 17,35 €"}})
	w.Exec(`update chunks set owner_only = true where document_id = $1 and idx = 1`, doc)
	w.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")

	for _, q := range []string{"Hausratversicherung", "Versicherung", "17,35", `"geheime Hausratversicherung"`} {
		if r := find(t, w, anna, q); r.Total != 1 {
			t.Errorf("the owner finds %d documents for %s", r.Total, q)
		}
		for _, h := range find(t, w, ben, q).Items {
			if slices.ContainsFunc(h.Matched, func(k model.MatchKind) bool { return k != model.MatchVector }) {
				t.Errorf("a recipient finds the text of the mail with %s: %v", q, h.Matched)
			}
		}
	}
	for name, sql := range map[string]string{
		"app_match_chunks":     `select chunk_id::text from app_match_chunks(array[to_tsquery('simple', 'offen | geheime')], 9, array[$1::uuid])`,
		"app_word_ends":        `select 'open' union all select document_id::text from app_word_ends(array['gnurehcisrev:*'::tsquery], array[$1::uuid])`,
		"app_near_chunks":      `select chunk_id::text from app_near_chunks((select embedding from chunks where document_id = $1 and idx = 0), 9, array[$1::uuid], false)`,
		"app_near_chunks, all": `select chunk_id::text from app_near_chunks((select embedding from chunks where document_id = $1 and idx = 0), 9, array[$1::uuid], true)`,
	} {
		if n := len(column(t, w, w.Context(anna), sql, doc)); n != 2 {
			t.Errorf("%s: the owner gets %d rows", name, n)
		}
		if n := len(column(t, w, w.Context(ben), sql, doc)); n != 1 {
			t.Errorf("%s: a recipient gets %d rows", name, n)
		}
	}
}

// Own passages are found by an index with other words in it than those of the
// text, shared ones by reading. Both must find what "@@" finds.
func TestIndexFindsWhatTheTextHas(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna, ben := w.User("Anna"), w.User("Ben")
	group := w.Group("Familie", anna, ben)
	texts := []string{
		"Strom Rechnung vom Mai", "Rechnung Strom", "Stromrechnung", "O'Neill zahlt 17,90 €", `C:\Ablage\Strom.pdf`,
		"Siehe https://example.org/a?b=1&c=2 und post@example.org", "RE-2024/0815", "a & b | c ! d <-> e : f * g", "", "Ünïcödé Straße",
	}
	var docs []model.ID
	for _, p := range []dbtest.Person{anna, ben} {
		for _, text := range texts {
			docs = append(docs, w.Add(p.Tenant, searchtest.Doc{Title: "x", Pages: []string{text}}))
		}
	}
	w.ShareDocument(anna.Tenant, docs[0], ben.Tenant, "read")
	w.ShareDocument(anna.Tenant, docs[1], group, "read")
	w.ShareDocument(anna.Tenant, docs[3], group, "read")

	phrases := append([]string{"Strom Rechnung", "Rechnung Strom", "17,90 €", "b c", "example.org", "Ablage Strom", "nichts davon"}, texts...)
	for name, who := range map[string]dbtest.Person{"Anna": anna, "Ben": ben} {
		for _, make := range []string{`phraseto_tsquery('simple', $1)`, `plainto_tsquery('german', $1)`,
			`(phraseto_tsquery('simple', $1) || plainto_tsquery('simple', 'mai'))`, `coalesce((nullif(phraseto_tsquery('simple', $1)::text, '') || ':*')::tsquery, '')`} {
			for _, p := range phrases {
				got := column(t, w, w.Context(who), `select chunk_id::text from app_match_chunks(array['zzz'::tsquery, `+make+`], 100, $2::uuid[]) where query = 1 order by 1`, p, docs)
				want := column(t, w, w.Context(who), `select id::text from chunks where tsv @@ `+make+` and document_id = any ($2::uuid[]) order by 1`, p, docs)
				if !slices.Equal(got, want) {
					t.Errorf("%s finds %d passages with %s of %q, want %d", name, len(got), make, p, len(want))
				}
			}
		}
		for _, p := range []string{"gnunhcer", "llien", "gro"} {
			got := column(t, w, w.Context(who), `select document_id::text from app_word_ends(array[($1 || ':*')::tsquery], $2::uuid[]) order by 1`, p, docs)
			want := column(t, w, w.Context(who), `select document_id::text from chunks where ends @@ ($1 || ':*')::tsquery and document_id = any ($2::uuid[]) order by 1`, p, docs)
			if len(want) == 0 || !slices.Equal(got, want) {
				t.Errorf("%s finds %d documents with words that end with %s, want %d", name, len(got), p, len(want))
			}
		}
	}
}
