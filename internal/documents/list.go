package documents

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// orders gives the sort key of each order, as text and as a type to compare. The
// text of a cursor must come back as exactly the same value. Titles sort as in
// a dictionary, whatever the database was created with.
var orders = map[string]struct{ key, cast string }{
	"added":  {`d.added_at`, `::timestamptz`},
	"date":   {`coalesce(d.doc_date, d.added_at::date)`, `::date`},
	"title":  {`lower(d.title) collate "und-x-icu"`, `::text`},
	"amount": {`(select f.num from facts f where f.document_id = d.id and f.key = 'gross')`, `::numeric`},
}

// cursor is the place after the last document of a page.
type cursor struct {
	Sort string   `json:"s"`
	Dir  string   `json:"d"`
	Key  *string  `json:"k"` // nil: no amount, these come last in both directions
	ID   model.ID `json:"i"`
}

func (m *module) list(w http.ResponseWriter, r *http.Request) error {
	f, err := httpx.DocumentFilter(r)
	if err != nil {
		return err
	}
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	if f.Sort == "" {
		f.Sort = "added"
	}
	if f.Dir == "" {
		f.Dir = "desc"
	}
	var after cursor
	more, err := httpx.DecodeCursor(r, &after)
	if err != nil {
		return err
	}
	if more && (after.Sort != f.Sort || after.Dir != f.Dir || after.ID == "" || !validKey(f.Sort, after.Key)) {
		return httpx.ErrBadRequest.With("The cursor is not valid.")
	}
	var page model.Page[model.Document]
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		where := db.DocumentWhere(f, &args)
		if err := tx.QueryRow(ctx, `select count(*) from documents d where `+where, args...).Scan(&page.Total); err != nil {
			return err
		}
		type row struct {
			ID  model.ID
			Key *string
		}
		sql := pageSQL(f, where, &args, more, after, limit+1)
		rows, err := collect[row](ctx, tx, sql, args...)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			end := rows[limit-1]
			page.NextCursor = httpx.EncodeCursor(cursor{f.Sort, f.Dir, end.Key, end.ID})
		}
		ids := make([]model.ID, len(rows))
		for i, x := range rows {
			ids[i] = x.ID
		}
		page.Items, err = load(ctx, tx, ids)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, page)
}

// pageSQL selects the ids of a page. Pages continue after the key and id of the
// last document, so new and deleted ones shift nothing.
func pageSQL(f model.DocumentFilter, where string, args *db.Args, more bool, after cursor, n int) string {
	o := orders[f.Sort]
	op, dir := "<", "desc"
	if f.Dir == "asc" {
		op, dir = ">", "asc"
	}
	var b strings.Builder
	b.WriteString(`select x.id, x.k::text from (select d.id, ` + o.key + ` as k from documents d where ` + where + `) x`)
	if more {
		id := args.Add(after.ID) + "::uuid"
		if after.Key == nil {
			b.WriteString(` where k is null and id ` + op + ` ` + id)
		} else {
			key := args.Add(*after.Key) + o.cast
			b.WriteString(` where k is null or (k, id) ` + op + ` (` + key + `, ` + id + `)`)
		}
	}
	// "x.k" and not "k", which would be the text of the first line.
	b.WriteString(` order by x.k ` + dir + ` nulls last, x.id ` + dir + ` limit ` + args.Add(n) + `::int`)
	return b.String()
}

// validKey keeps a made-up cursor from becoming a database error.
func validKey(sort string, key *string) bool {
	if key == nil {
		return sort == "amount"
	}
	switch sort {
	case "amount":
		_, frac, _ := strings.Cut(*key, ".")
		return model.ValidAmount(*key) || len(frac) > 6 && len(*key) < 1000 && strings.Trim(*key, "-.0123456789") == ""
	case "date":
		_, err := model.ParseDate(*key)
		return err == nil
	case "added":
		for _, layout := range []string{"2006-01-02 15:04:05-07", "2006-01-02 15:04:05-07:00"} { // as Postgres writes it
			if _, err := time.Parse(layout, *key); err == nil {
				return true
			}
		}
		return false
	}
	return !strings.ContainsRune(*key, 0)
}
