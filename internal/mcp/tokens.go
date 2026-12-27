package mcp

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	// tokenPrefix tells people and secret scanners what the text is.
	tokenPrefix = "af_"
	maxTokens   = 50 // of one user
	maxName     = 100

	tokenColumns = `id, name, created_at, expires_at, last_used_at, off`
)

func scanToken(r pgx.CollectableRow) (t model.APIToken, err error) {
	err = r.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &t.Off)
	return t, err
}

func (s *service) listTokens(w http.ResponseWriter, r *http.Request) error {
	var out model.Page[model.APIToken]
	err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+tokenColumns+` from api_tokens where user_id = app_user() order by created_at desc, id desc`)
		if err != nil {
			return err
		}
		out.Items, err = pgx.CollectRows(rows, scanToken)
		out.Total = len(out.Items)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// createToken answers with the token. Only its hash is stored, so this is the
// only time it can be seen.
func (s *service) createToken(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Name      string     `json:"name"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}](r)
	if err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "":
		return httpx.Invalid("name", "required")
	case utf8.RuneCountInString(in.Name) > maxName:
		return httpx.Invalid("name", "too_long")
	case in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()):
		return httpx.Invalid("expiresAt", "invalid")
	}
	secret, _ := auth.NewToken()
	token := tokenPrefix + secret
	var out model.APIToken
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from api_tokens where user_id = app_user()`).Scan(&n); err != nil {
			return err
		}
		if n >= maxTokens {
			return httpx.ErrConflict.With("There are too many tokens. Delete some first.")
		}
		rows, err := tx.Query(ctx, `insert into api_tokens (user_id, name, token_hash, expires_at) values (app_user(), $1, $2, $3) returning `+tokenColumns,
			in.Name, auth.HashToken(token), in.ExpiresAt)
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, scanToken)
		return err
	})
	if err != nil {
		return err
	}
	out.Token = token
	w.Header().Set("Cache-Control", "no-store")
	return httpx.JSON(w, http.StatusCreated, out)
}

// wakeToken switches a token on again that a restore has switched off.
func (s *service) wakeToken(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var out model.APIToken
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `update api_tokens set off = false where id = $1 and user_id = app_user() returning `+tokenColumns, id)
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, scanToken)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) deleteToken(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from api_tokens where id = $1 and user_id = app_user()`, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = httpx.ErrNotFound
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
