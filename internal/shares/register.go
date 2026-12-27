// Package shares manages shares.
package shares

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
)

type module struct {
	app *app.App
}

// Register adds the module to the application.
func Register(a *app.App) error {
	m := &module{app: a}
	a.Handle("GET /shares", m.list)
	a.Handle("POST /shares", m.create)
	a.Handle("PATCH /shares/{id}", m.change)
	a.Handle("DELETE /shares/{id}", m.revoke)
	return nil
}

func (m *module) list(w http.ResponseWriter, r *http.Request) error {
	var page model.Page[model.Share]
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		page.Items, err = sharing.List(ctx, tx, "")
		return err
	}); err != nil {
		return err
	}
	page.Total = len(page.Items)
	return httpx.JSON(w, http.StatusOK, page)
}

func (m *module) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[sharing.Input](r)
	if err != nil {
		return err
	}
	var s model.Share
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if s, err = sharing.Create(ctx, tx, m.app.Services.Notifier(), in); err != nil {
			return err
		}
		return sharing.CountSent(ctx, tx, 1)
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, s)
}

func (m *module) change(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Permission model.Permission `json:"permission"`
	}](r)
	if err != nil {
		return err
	}
	var s model.Share
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		s, err = sharing.SetPermission(ctx, tx, id, in.Permission)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, s)
}

func (m *module) revoke(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error { return sharing.Revoke(ctx, tx, id) }); err != nil {
		return err
	}
	return httpx.NoContent(w)
}
