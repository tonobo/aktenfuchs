package httpx_test

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

func TestDocumentFilter(t *testing.T) {
	t.Parallel()
	id := string(model.NewID())
	f, err := httpx.DocumentFilter(httptest.NewRequest("GET", "/?status=inbox&tag="+id+"&tag="+id+"&from=2025-01-01&amountMin=89.90&shared=by_me&source=mail&own=1&sort=date&dir=asc", nil))
	if err != nil || f.Status != model.StatusInbox || len(f.Tags) != 2 || f.From != "2025-01-01" || f.AmountMin != "89.90" || f.Shared != model.SharedByMe || f.Source != "mail" || !f.Own {
		t.Errorf("filter %+v, err %v", f, err)
	}
	_, err = httpx.DocumentFilter(httptest.NewRequest("GET", "/?status=x&tag=x&tenant=x&from=2025-13-01&amountMax=1e9&ai=x&source=x&own=x", nil))
	e := httpx.FromError(err)
	if e.Status != 400 || len(e.Fields) != 8 {
		t.Errorf("error %+v", e)
	}
}

func TestFromError(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		"not_found":     fmt.Errorf("load: %w", pgx.ErrNoRows),
		"forbidden":     fmt.Errorf("save: %w", &pgconn.PgError{Code: "42501"}),
		"conflict":      &pgconn.PgError{Code: "23505"},
		"unprocessable": httpx.Invalid("title", "required"),
		"internal":      errors.New("anything"),
		"try_later":     fmt.Errorf("load: %w: %w", db.ErrUnreachable, errors.New("connection refused")),
	} {
		if got := httpx.FromError(err).Code; got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
	for _, code := range []string{"40P01", "40001"} { // deadlock, serialization failure
		if e := httpx.FromError(fmt.Errorf("merge: %w", &pgconn.PgError{Code: code})); e.Status != 409 || e.Code != "conflict" {
			t.Errorf("%s: %d %s", code, e.Status, e.Code)
		}
	}
	for _, code := range []string{"57P01", "57P03", "53300", "53100", "08006", "25006"} { // stopping, starting, too many, disk full, broken, read only
		if e := httpx.FromError(&pgconn.PgError{Code: code}); e.Status != 503 {
			t.Errorf("%s: %d %s", code, e.Status, e.Code)
		}
	}
	if !errors.Is(httpx.ErrNotFound.With("No such tag."), httpx.ErrNotFound) || errors.Is(httpx.ErrNotFound, httpx.ErrConflict) {
		t.Error("errors are compared by code")
	}
}

func TestCursorAndLimit(t *testing.T) {
	t.Parallel()
	type key struct{ Title string }
	var got key
	r := httptest.NewRequest("GET", "/?limit=999&cursor="+*httpx.EncodeCursor(key{"Ü"}), nil)
	if ok, err := httpx.DecodeCursor(r, &got); !ok || err != nil || got.Title != "Ü" {
		t.Errorf("cursor %+v %v %v", got, ok, err)
	}
	if n, err := httpx.Limit(r); n != 200 || err != nil {
		t.Errorf("limit %d %v", n, err)
	}
	if _, err := httpx.Limit(httptest.NewRequest("GET", "/?limit=-1", nil)); err == nil {
		t.Error("negative limit accepted")
	}
}
