// Package documents serves documents: lists, details, changes, bulk actions, handovers and content.
package documents

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// module has the routes and is the app.Documents service.
type module struct {
	app *app.App
}

// Register adds the module to the application. Upload, reprocess, pages, split
// and merge belong to package ingest.
func Register(a *app.App) error {
	m := &module{app: a}
	a.Services.SetDocuments(m)
	a.Jobs.Handle(jobWithoutAI, withoutAIJob, m.closeToAI)

	a.Handle("GET /documents", m.list)
	a.Handle("POST /documents/bulk", m.bulk)
	a.Handle("GET /documents/{id}", m.get)
	a.Handle("PATCH /documents/{id}", m.patch)
	a.Handle("DELETE /documents/{id}", m.remove)
	a.Handle("POST /documents/{id}/file", m.change(m.fileByHand))
	a.Handle("POST /documents/{id}/unfile", m.change(m.unfile))
	a.Handle("POST /documents/{id}/restore", m.change(m.restore))
	a.Handle("POST /documents/{id}/apart", m.apart)
	a.Handle("POST /documents/{id}/move", m.moveRoute)
	a.Handle("PUT /documents/{id}/facts", m.putFacts)
	a.Handle("GET /documents/{id}/text", m.text)
	a.Handle("GET /documents/{id}/content/{kind}", m.content)
	a.Handle("POST /documents/{id}/links", m.postLink)
	a.Handle("DELETE /documents/{id}/links/{link}", m.deleteLink)

	a.Handle("POST /documents/{id}/handover", m.offer)
	a.Handle("GET /handovers", m.listHandovers)
	a.Handle("POST /handovers/{id}/accept", m.acceptHandover)
	a.Handle("POST /handovers/{id}/decline", m.declineHandover)
	a.Handle("DELETE /handovers/{id}", m.withdrawHandover)
	return nil
}

type changeFunc func(ctx context.Context, tx pgx.Tx, id model.ID) error

// change makes a route that changes the document of the path and answers with
// its new state, read in the same transaction.
func (m *module) change(fn changeFunc) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := httpx.PathID(r, "id")
		if err != nil {
			return err
		}
		var d model.DocumentDetail
		if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
			if err = fn(ctx, tx, id); err != nil {
				return err
			}
			d, err = detail(ctx, tx, id)
			return err
		}); err != nil {
			return err
		}
		return httpx.JSON(w, http.StatusOK, d)
	}
}

func (m *module) get(w http.ResponseWriter, r *http.Request) error {
	return m.change(func(context.Context, pgx.Tx, model.ID) error { return nil })(w, r)
}
