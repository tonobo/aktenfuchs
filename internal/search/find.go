package search

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const (
	manyDocuments = 2000 // among more, sign chooses which vectors are compared
	nearChunks    = 100
	chunksPerList = 500
)

// The lists that are put together, see weights.
const (
	// One list for each word: names0, names1 and so on.
	inNames = "names" // title, correspondent and tags have the word
	inText  = "text"  // a passage has it
	atEnd   = "end"   // a word in the text ends with it
	alike   = "alike" // it is part of a name, or has a typing error

	inNamesAll = "every_name" // all words
	inTextAll  = "every_text"
	number     = "number" // part of a number
	near       = "near"   // the meaning
	listed     = "listed" // the query has only a period or filters
	exactly    = "exact"  // exact0, exact1: terms; phrase0, phrase1: in quotes
	quotation  = "phrase"
	size       = "size" // not a list: how many documents the filter leaves
)

// hit is one line of one list.
type hit struct {
	list     string
	document model.ID
	chunk    model.ID
	score    float64
	none     bool // no AI
	date     string
}

// where is the filter of the request with the period of the text.
func (q *query) where(f model.DocumentFilter, args *db.Args) string {
	if f.From != "" || f.To != "" || q.periodText == "" {
		return db.DocumentWhere(f, args)
	}
	dated := f
	dated.From, dated.To = q.from, q.to
	w := db.DocumentWhere(dated, args)
	if q.year != "" && len(q.words) > 0 {
		// The tax assessment for 2024 comes in 2025.
		w = fmt.Sprintf(`(%s or (%s and d.title ~ %s))`, w, db.DocumentWhere(f, args), args.Add(bounded(q.year)))
	}
	return w
}

// findText asks all text lists at once. ids are the documents of the filter.
func findText(ctx context.Context, tx pgx.Tx, q query, f model.DocumentFilter) (hits []hit, documents int, err error) {
	var args db.Args
	sql := `with ids as materialized (select coalesce(array_agg(d.id), '{}') as a from documents d where ` + q.where(f, &args) + `)`
	var lists []string
	add := func(format string, a ...any) { lists = append(lists, fmt.Sprintf(format, a...)) }
	const ids = `(select a from ids)`

	// All that is looked for in the texts, asked in one go: see app_match_chunks.
	// The names of the lists have the same order; prove is for exact ones.
	var inChunks, tsqueries, prove, ends []string
	chunks := func(list, tsquery, pattern string) {
		inChunks, tsqueries, prove = append(inChunks, list), append(tsqueries, tsquery), append(prove, pattern)
	}
	if len(q.words) > 0 {
		var each, names []string
		for i, w := range q.words {
			exact, prefix := w.queries()
			p := args.Add(exact)
			each = append(each, fmt.Sprintf(`to_tsquery('pg_catalog.german', %s) || to_tsquery('pg_catalog.english', %s) || to_tsquery('pg_catalog.simple', %s) as w%d`,
				p, p, args.Add(prefix), i))
			names = append(names, fmt.Sprintf("w%d", i))
		}
		sql += `, w as materialized (select ` + strings.Join(each, ", ") + `),
			q as materialized (select ` + strings.Join(names, " && ") + ` as every from w)`
		if len(q.words) > 1 {
			add(`select '%s', document_id, null::uuid, rank::float8 from app_fts_documents((select every from q), 500, %s)`, inNamesAll, ids)
			chunks(inTextAll, `(select every from q)`, "")
		}
		for i, w := range q.words {
			add(`select '%s%d', document_id, null::uuid, rank::float8 from app_fts_documents((select w%d from w), 500, %s)`, inNames, i, i, ids)
			chunks(fmt.Sprint(inText, i), fmt.Sprintf(`(select w%d from w)`, i), "")
			ends = append(ends, `''::tsquery`)
			if len([]rune(w.text)) >= 4 {
				p := args.Add(w.text)
				add(`select '%s%d', document_id, null::uuid, score::float8 from app_trgm_titles(%s, 200, %s)`, alike, i, p, ids)
				add(`select '%s%d', document_id, null::uuid, score::float8 from app_trgm_correspondents(%s, 200, %s)`, alike, i, p, ids)
				ends[i] = `to_tsquery('pg_catalog.simple', ` + args.Add(w.reversed()) + `)`
			}
		}
		add(`select '%s' || query, document_id, null::uuid, 1::float8 from app_word_ends(array[%s], %s)`, atEnd, strings.Join(ends, ", "), ids)
	}

	exact := func(name string, i int, t term) {
		var ways []string
		for _, w := range t.writing {
			ways = append(ways, `phraseto_tsquery('pg_catalog.simple', `+args.Add(w)+`)`)
		}
		tsquery, pattern := strings.Join(ways, " || "), args.Add(t.pattern)
		chunks(fmt.Sprint(name, i), tsquery, t.pattern)
		add(`select '%s%d', f.document_id, null::uuid, f.rank::float8 from app_fts_documents(%s, 500, %s) f
			join documents d on d.id = f.document_id where concat_ws(' ', d.title, d.correspondent_name, d.tag_names) ~* %s`, name, i, tsquery, ids, pattern)
	}
	for i, t := range q.phrases {
		exact(quotation, i, t)
	}
	for i, t := range q.exact {
		exact(exactly, i, t)
		norms, amounts := []string{}, []string{}
		if t.norm != "" {
			norms = append(norms, t.norm)
			add(`select '%s', document_id, null::uuid, score::float8 from app_trgm_facts(%s, 100, %s)`, number, args.Add(t.norm), ids)
		} else {
			amounts = append(amounts, t.amount)
		}
		add(`select '%s%d', document_id, null::uuid, 1::float8 from app_exact_facts(%s::text[], %s::numeric[], %s)`, exactly, i, args.Add(norms), args.Add(amounts), ids)
	}
	if len(inChunks) > 0 {
		add(`select l.list, m.document_id, m.chunk_id, m.rank::float8 from app_match_chunks(array[%s], %d, %s) m
			join (select list, prove, n - 1 as n from unnest(%s::text[], %s::text[]) with ordinality u(list, prove, n)) l on l.n = m.query
			where l.prove = '' or exists (select 1 from chunks c where c.id = m.chunk_id and c.text ~* l.prove)`,
			strings.Join(tsqueries, ", "), chunksPerList, ids, args.Add(inChunks), args.Add(prove))
	}
	if q.empty() {
		add(`select '%s', id, null::uuid, 0::float8 from (select unnest(a) as id from ids) x`, listed)
	}

	sql += ` select s.list, s.document, s.chunk, s.score, ` + db.WithoutAI(f, &args) + `, coalesce(d.doc_date, d.added_at::date)::text
		from (` + strings.Join(lists, "\nunion all ") + `) s(list, document, chunk, score) join documents d on d.id = s.document
		union all select '` + size + `', null::uuid, null::uuid, cardinality(a), false, '' from ids`
	// The planner takes the functions for expensive, and compiling the query
	// would take longer than running it.
	if _, err := tx.Exec(ctx, `select set_config('jit', 'off', true)`); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, 0, err
	}
	hits, err = collect(rows)
	if i := slices.IndexFunc(hits, func(h hit) bool { return h.list == size }); i >= 0 {
		documents = int(hits[i].score)
		hits = slices.Delete(hits, i, i+1)
	}
	return hits, documents, err
}

// findNear asks for the passages closest to the vector.
func findNear(ctx context.Context, tx pgx.Tx, q query, f model.DocumentFilter, vector []float32, documents int) ([]hit, error) {
	if _, err := tx.Exec(ctx, `select set_config('jit', 'off', true)`); err != nil {
		return nil, err
	}
	var args db.Args
	rows, err := tx.Query(ctx, `with ids as materialized (select coalesce(array_agg(d.id), '{}') as a from documents d where `+q.where(f, &args)+`)
		select '`+near+`', n.document_id, n.chunk_id, 1 - n.distance, `+db.WithoutAI(f, &args)+`, coalesce(d.doc_date, d.added_at::date)::text
		from app_near_chunks(`+args.Add(db.Vector(vector))+`::vector, `+fmt.Sprint(nearChunks)+`, (select a from ids), `+fmt.Sprint(documents <= manyDocuments)+`) n
		join documents d on d.id = n.document_id`, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

func collect(rows pgx.Rows) ([]hit, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (h hit, err error) {
		return h, r.Scan(&h.list, &h.document, &h.chunk, &h.score, &h.none, &h.date)
	})
}

// queries returns the word for the dictionaries, which find other endings, and
// for "simple", which finds what begins with it and the halves of a compound.
// Words have only letters and digits, so there is nothing to escape.
func (w word) queries() (exact, prefix string) {
	var a, b []string
	for _, f := range w.forms {
		a = append(a, "'"+f+"'")
		if len([]rune(f)) >= 4 {
			b = append(b, "'"+f+"':*")
		} else {
			b = append(b, "'"+f+"'")
		}
	}
	// Two letters swapped are the most frequent typing error, and trigrams miss
	// it in short words.
	if r := []rune(w.text); len(r) >= 5 {
		for i := 1; i+1 < len(r); i++ {
			s := slices.Clone(r)
			if s[i], s[i+1] = s[i+1], s[i]; s[i] != s[i+1] {
				b = append(b, "'"+string(s)+"'")
			}
		}
	}
	if len(w.parts) == 2 {
		b = append(b, fmt.Sprintf("('%s':* & '%s':*)", w.parts[0], stem(w.parts[1])))
	}
	return strings.Join(a, " | "), strings.Join(b, " | ")
}

// reversed is the word with its endings, backwards, see app_reversed.
func (w word) reversed() string {
	var out []string
	for _, f := range spellings(stem(w.text)) {
		for _, end := range []string{"", "e", "en", "n", "s", "es", "er"} {
			r := []rune(f + end)
			slices.Reverse(r)
			out = append(out, "'"+string(r)+"':*")
		}
	}
	return strings.Join(out, " | ")
}
