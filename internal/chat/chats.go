package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	maxTitle    = 200 // characters
	chatColumns = `c.id, c.title, c.tenant_scope, c.document_id, c.mode, c.updated_at`
)

func scanChat(r pgx.CollectableRow) (c model.Chat, err error) {
	var tenant, document model.ID
	err = r.Scan(&c.ID, &c.Title, &tenant, &document, &c.Mode, &c.UpdatedAt)
	c.TenantScope, c.DocumentID = tenant.Ptr(), document.Ptr()
	return c, err
}

func loadChat(ctx context.Context, tx pgx.Tx, id model.ID) (model.Chat, error) {
	rows, err := tx.Query(ctx, `select `+chatColumns+` from chats c where c.id = $1`, id)
	if err != nil {
		return model.Chat{}, err
	}
	return pgx.CollectExactlyOneRow(rows, scanChat)
}

func (s *service) list(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	var after struct {
		At time.Time
		ID model.ID
	}
	more, err := httpx.DecodeCursor(r, &after)
	if err != nil {
		return err
	}
	const where = ` from chats c where c.user_id = app_user() and ($1 = '' or c.title ilike app_like($1)
		or exists (select 1 from chat_messages m where m.chat_id = c.id and m.content ilike app_like($1)))`
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	var out model.Page[model.Chat]
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select count(*)`+where, q).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select `+chatColumns+where+` and (not $2::boolean or (c.updated_at, c.id) < ($3::timestamptz, $4::uuid))
			order by c.updated_at desc, c.id desc limit $5::int`, q, more, after.At, after.ID, limit+1)
		if err != nil {
			return err
		}
		out.Items, err = pgx.CollectRows(rows, scanChat)
		return err
	})
	if err != nil {
		return err
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		after.At, after.ID = out.Items[limit-1].UpdatedAt, out.Items[limit-1].ID
		out.NextCursor = httpx.EncodeCursor(after)
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Title       string         `json:"title"`
		TenantScope model.ID       `json:"tenantScope"`
		DocumentID  model.ID       `json:"documentId"`
		Mode        model.ChatMode `json:"mode"`
	}](r)
	if err != nil {
		return err
	}
	if in.Mode == "" {
		in.Mode = model.ChatRead
	}
	if !validMode(in.Mode) {
		return httpx.Invalid("mode", "invalid")
	}
	if in.TenantScope != "" && in.DocumentID != "" {
		return httpx.Invalid("tenantScope", "invalid")
	}
	var out model.Chat
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if in.DocumentID != "" {
			var policy model.AIPolicy
			var closed bool
			if err := tx.QueryRow(ctx, `select case when `+db.WithoutAI(model.DocumentFilter{}, nil)+` then 'none' else 'standard' end, tenant_id = any ((select app_ai_closed_to_me())::uuid[]) from documents d where id = $1 and status <> 'trashed'`, in.DocumentID).
				Scan(&policy, &closed); err != nil {
				return err
			}
			if policy != model.AIStandard {
				return app.ErrPolicyNone
			}
			if closed {
				return app.ErrAIClosed
			}
		}
		if err := readable(ctx, tx, in.TenantScope); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `insert into chats as c (user_id, title, tenant_scope, document_id, about_document, mode)
			values (app_user(), $1, $2::uuid, $3::uuid, $3::uuid is not null, $4) returning `+chatColumns, clip(strings.TrimSpace(in.Title), maxTitle), in.TenantScope, in.DocumentID, string(in.Mode))
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, scanChat)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

func readable(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	var ok bool
	if err := tx.QueryRow(ctx, `select $1::uuid is null or $1::uuid = any (app_read_tenants())`, tenant).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.ErrNotFound
	}
	return nil
}

func (s *service) show(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var out model.ChatDetail
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if out.Chat, err = loadChat(ctx, tx, id); err != nil {
			return err
		}
		out.Messages, err = showMessages(ctx, tx, id, "")
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) change(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Title       *string         `json:"title"`
		TenantScope json.RawMessage `json:"tenantScope"` // null is a value: everything
		Mode        *model.ChatMode `json:"mode"`
	}](r)
	if err != nil {
		return err
	}
	if in.Mode != nil && !validMode(*in.Mode) {
		return httpx.Invalid("mode", "invalid")
	}
	var out model.Chat
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := loadChat(ctx, tx, id); err != nil {
			return err
		}
		if in.Title != nil {
			title := clip(strings.TrimSpace(*in.Title), maxTitle)
			if title == "" {
				return httpx.Invalid("title", "required")
			}
			if _, err := tx.Exec(ctx, `update chats set title = $2 where id = $1`, id, title); err != nil {
				return err
			}
		}
		if in.Mode != nil {
			if _, err := tx.Exec(ctx, `update chats set mode = $2 where id = $1`, id, string(*in.Mode)); err != nil {
				return err
			}
		}
		if len(in.TenantScope) > 0 {
			var tenant *model.ID
			if json.Unmarshal(in.TenantScope, &tenant) != nil {
				return httpx.Invalid("tenantScope", "invalid")
			}
			var scope model.ID
			if tenant != nil {
				scope = *tenant
			}
			if err := readable(ctx, tx, scope); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `update chats set tenant_scope = $2::uuid where id = $1 and not about_document`, id, scope)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return httpx.Invalid("tenantScope", "invalid")
			}
		}
		out, err = loadChat(ctx, tx, id)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) remove(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from chats where id = $1`, id)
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

func validMode(m model.ChatMode) bool {
	return slices.Contains([]model.ChatMode{model.ChatRead, model.ChatAsk, model.ChatEdit, model.ChatAuto}, m)
}

func clip(s string, runes int) string {
	if r := []rune(s); len(r) > runes {
		return strings.TrimSpace(string(r[:runes]))
	}
	return s
}
