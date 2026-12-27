package documents

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

func (m *module) postLink(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Kind     model.LinkKind `json:"kind"`
		TargetID string         `json:"targetId"`
		URL      string         `json:"url"`
		Title    string         `json:"title"`
	}](r)
	if err != nil {
		return err
	}
	var link model.Link
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		made, err := addLink(ctx, tx, id, model.Link{Kind: in.Kind, TargetID: in.TargetID, URL: in.URL, Title: in.Title})
		if err != nil {
			return err
		}
		links, err := loadLinks(ctx, tx, id)
		for _, l := range links {
			if l.ID == made {
				link = l
			}
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, link)
}

// deleteLink removes a link at either end, by an editor of the document where
// it was made.
func (m *module) deleteLink(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	link, err := httpx.PathID(r, "link")
	if err != nil {
		return err
	}
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		t, err := open(ctx, tx, id, mayRead)
		if err != nil {
			return err
		}
		var there bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from links where id = $1 and (document_id = $2 or target_document_id = $2))`, link, id).Scan(&there); err != nil {
			return err
		}
		if !there {
			return httpx.ErrNotFound
		}
		tag, err := tx.Exec(ctx, `delete from links where id = $1`, link)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.ErrForbidden
		}
		return t.changed(ctx, tx)
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (m *module) text(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var out struct {
		Pages []model.PageText `json:"pages"`
	}
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select id from documents where id = $1`, id).Scan(&id); err != nil {
			return err
		}
		out.Pages, err = collect[model.PageText](ctx, tx, `select n, text, source from pages where document_id = $1 order by n`, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
