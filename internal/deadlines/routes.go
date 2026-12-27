package deadlines

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	// The page shows everything at once, so a list is long unless a limit is given.
	defaultRows = 1000

	columns = `l.id, l.document_id, d.title, l.tenant_id, l.kind, l.date::text,
		coalesce(round(l.amount, greatest(2, min_scale(l.amount)))::text, ''), coalesce(l.currency, case when l.amount is not null then 'EUR' end, ''),
		l.done_at is not null, coalesce(l.note, '')`

	// visible leaves out the trash, and a deadline of a shared document if the
	// same file with the same deadline is also among the viewer's own.
	visible = ` from deadlines l join documents d on d.id = l.document_id where ` + db.Shown + `
		and not (l.derived and d.original_sha256 is not null and d.tenant_id <> all ((select app_read_tenants())::uuid[]) and exists (
			select 1 from deadlines l2 join documents d2 on d2.id = l2.document_id
			where l2.derived and l2.kind = l.kind and d2.original_sha256 = d.original_sha256 and d2.status not in ('trashed', 'part')
				and d2.tenant_id = any ((select app_read_tenants())::uuid[])))`
)

func scan(rows pgx.CollectableRow) (d model.Deadline, err error) {
	err = rows.Scan(&d.ID, &d.DocumentID, &d.DocumentTitle, &d.TenantID, &d.Kind, &d.Date, &d.Amount, &d.Currency, &d.Done, &d.Note)
	return d, err
}

func one(ctx context.Context, tx pgx.Tx, id model.ID) (model.Deadline, error) {
	rows, err := tx.Query(ctx, `select `+columns+` from deadlines l join documents d on d.id = l.document_id where l.id = $1::uuid`, id)
	if err != nil {
		return model.Deadline{}, err
	}
	return pgx.CollectExactlyOneRow(rows, scan)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var args db.Args
	where := visible
	var newestFirst bool
	for name, op := range map[string]string{"from": ">=", "to": "<="} {
		v := q.Get(name)
		if v == "" {
			continue
		}
		if _, err := model.ParseDate(v); err != nil {
			return httpx.ErrBadRequest.With("%s is not a date.", name)
		}
		where += " and l.date " + op + " " + args.Add(v) + "::date"
	}
	if v := q.Get("done"); v != "" {
		done, err := strconv.ParseBool(v)
		if err != nil {
			return httpx.ErrBadRequest.With("done is not true or false.")
		}
		where += " and (l.done_at is not null) = " + args.Add(done) + "::boolean"
		newestFirst = done
	}
	tenant, err := httpx.QueryID(r, "tenant")
	if err != nil {
		return err
	}
	if tenant != "" { // one's own reminders on documents of this tenant as well
		p := args.Add(tenant)
		where += " and (l.tenant_id = " + p + "::uuid or d.tenant_id = " + p + "::uuid)"
	}
	limit := defaultRows
	if q.Get("limit") != "" {
		if limit, err = httpx.Limit(r); err != nil {
			return err
		}
	}
	page := model.Page[model.Deadline]{}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "select count(*)"+where, args...).Scan(&page.Total); err != nil {
			return err
		}
		order := " order by l.date, l.id limit "
		if newestFirst { // of what is done the oldest matter least
			order = " order by l.date desc, l.id desc limit "
		}
		rows, err := tx.Query(ctx, "select "+columns+where+order+args.Add(limit), args...)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, scan)
		return err
	})
	if err != nil {
		return err
	}
	if newestFirst {
		slices.Reverse(page.Items)
	}
	return httpx.JSON(w, http.StatusOK, page)
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		DocumentID model.ID   `json:"documentId"`
		Date       model.Date `json:"date"`
		Note       string     `json:"note"`
	}](r)
	if err != nil {
		return err
	}
	if in.DocumentID == "" {
		return httpx.Invalid("documentId", "required")
	}
	if in.Date == "" {
		return httpx.Invalid("date", "required")
	}
	var d model.Deadline
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		d, err = s.CreateReminder(ctx, tx, in.DocumentID, in.Date, in.Note)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, d)
}

// manual fails for deadlines that follow from facts: change the fact instead.
func manual(d model.Deadline) error {
	if d.Kind != model.DeadlineReminder {
		return httpx.ErrConflict.With("This deadline follows from the document. Change the document instead.")
	}
	return nil
}

// overtaken reports whether a value is neither what the sender saw nor what it
// is to become.
func overtaken[T comparable](now T, was, next *T) bool {
	return was != nil && next != nil && now != *was && now != *next
}

func (s *Service) change(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Done *bool       `json:"done"`
		Date *model.Date `json:"date"`
		Note *string     `json:"note"`
		// Was holds what the sender saw. What somebody else has changed since is not overwritten.
		Was struct {
			Done *bool       `json:"done"`
			Date *model.Date `json:"date"`
			Note *string     `json:"note"`
		} `json:"was"`
	}](r)
	if err != nil {
		return err
	}
	if in.Date != nil && *in.Date == "" {
		return httpx.Invalid("date", "required")
	}
	if in.Note != nil {
		if *in.Note, err = cleanNote(*in.Note); err != nil {
			return err
		}
	}
	var d model.Deadline
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if d, err = one(ctx, tx, id); err != nil {
			return err
		}
		if in.Date != nil || in.Note != nil {
			if err := manual(d); err != nil {
				return err
			}
		}
		var bad []string
		for _, f := range []struct {
			name    string
			changed bool
		}{
			{"done", overtaken(d.Done, in.Was.Done, in.Done)},
			{"date", overtaken(d.Date, in.Was.Date, in.Date)},
			{"note", overtaken(d.Note, in.Was.Note, in.Note)},
		} {
			if f.changed {
				bad = append(bad, f.name, "changed")
			}
		}
		if len(bad) > 0 {
			e := httpx.ErrConflict.With("Somebody else has changed this in the meantime.")
			e.Fields = httpx.Invalid(bad...).Fields
			return e
		}
		// clock_timestamp differs from created_at, see upsertDerived.
		tag, err := tx.Exec(ctx, `update deadlines set
				done_at = case when $2::boolean is null then done_at when $2::boolean then coalesce(done_at, clock_timestamp()) end,
				date = coalesce($3::date, date), reminded_at = case when $3::date is null or $3::date = date then reminded_at end,
				note = case when $4::text is null then note else nullif($4::text, '') end
			where id = $1::uuid`, id, in.Done, in.Date, in.Note)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.ErrForbidden
		}
		if d, err = one(ctx, tx, id); err != nil {
			return err
		}
		return publish(ctx, tx, d)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, d)
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		d, err := one(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := manual(d); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from deadlines where id = $1::uuid`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.ErrForbidden
		}
		return publish(ctx, tx, d)
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
