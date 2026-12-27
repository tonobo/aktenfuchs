package search

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const quickItems = 5

// handleQuick serves the palette, at every key stroke: names only, no provider.
func (s *service) handleQuick(w http.ResponseWriter, r *http.Request) (err error) {
	var out model.QuickResult
	text := strings.TrimSpace(clip(r.URL.Query().Get("q"), 200))
	if text == "" {
		return httpx.JSON(w, http.StatusOK, out)
	}
	ctx := r.Context()
	q := parse(text, false, s.now())
	var ids []model.ID
	defer func() {
		s.count(ctx, "quick", false, len(out.Documents)+len(out.Tags)+len(out.Correspondents), err)
	}()
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		hits, documents, err := findText(ctx, tx, q, model.DocumentFilter{})
		if err != nil {
			return err
		}
		found := fuse(q, hits, documents)
		for _, d := range found[:min(quickItems, len(found))] {
			ids = append(ids, d.id)
		}
		// Names that begin with the text come first.
		rows, err := tx.Query(ctx, `select id, tenant_id, name, color, parent_id from tags where name ilike app_like($1)
			order by starts_with(lower(name), lower($1)) desc, lower(name), id limit $2::int`, text, quickItems)
		if err != nil {
			return err
		}
		out.Tags, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (t model.Tag, err error) {
			var parent model.ID
			err = r.Scan(&t.ID, &t.TenantID, &t.Name, &t.Color, &parent)
			t.ParentID = parent.Ptr()
			return t, err
		})
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `select id, tenant_id, name, aliases, email_domains, ibans from correspondents
			where name ilike app_like($1) or array_to_string(aliases, ' ') ilike app_like($1)
			order by starts_with(lower(name), lower($1)) desc, lower(name), id limit $2::int`, text, quickItems)
		if err != nil {
			return err
		}
		out.Correspondents, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (c model.Correspondent, err error) {
			return c, r.Scan(&c.ID, &c.TenantID, &c.Name, &c.Aliases, &c.EmailDomains, &c.IBANs)
		})
		return err
	})
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		if out.Documents, err = s.app.Services.Documents().ByIDs(ctx, ids); err != nil {
			return err
		}
	}
	return httpx.JSON(w, http.StatusOK, out)
}
