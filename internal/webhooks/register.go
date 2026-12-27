// Package webhooks tells other systems about filed documents.
package webhooks

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
)

const (
	jobKind = "webhook" // queued by package push, see Notifier.DocumentFiled

	timeout = 15 * time.Second
	columns = `id, tenant_id, url, enabled, last_status, last_at, case when created_by is not null then jsonb_build_object('id', created_by, 'name',
		coalesce((select u.name from app_directory_users() u where u.id = created_by), '')) end`

	// Entries in the audit log. The database adds webhook_disabled, see
	// app_check_hooks. They do not contain the address: it is often a secret, and
	// all members see them.
	auditCreated = "webhook_created"
	auditDeleted = "webhook_deleted"
	auditEnabled = "webhook_enabled"

	maxHooks = 10 // of one tenant: each filed document calls all of them, and all tenants share the workers
)

type service struct {
	db     *db.DB
	config *config.Config
	client *http.Client
}

// Register adds the module to the application.
func Register(a *app.App) error {
	s := &service{db: a.DB, config: a.Config, client: a.Metrics.Client("webhook", outbound.Client(a.Config, timeout))}
	a.Jobs.Handle(jobKind, jobs.HandlerOpts{Concurrency: 2, Timeout: time.Minute}, s.deliver)
	a.Handle("GET /webhooks", s.list)
	a.Handle("POST /webhooks", s.create)
	a.Handle("POST /webhooks/{id}/enable", s.enable)
	a.Handle("DELETE /webhooks/{id}", s.remove)
	return nil
}

func sealContext(id model.ID) string { return "webhook:" + string(id) }

func scan(row pgx.CollectableRow) (h model.Webhook, err error) {
	err = row.Scan(&h.ID, &h.TenantID, &h.URL, &h.Enabled, &h.LastStatus, &h.LastAt, &h.CreatedBy)
	return h, err
}

// list shows webhooks to those who manage them: an address is often a secret.
func (s *service) list(w http.ResponseWriter, r *http.Request) error {
	tenant, err := httpx.QueryID(r, "tenant")
	if err != nil {
		return err
	}
	page := model.Page[model.Webhook]{}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+columns+` from webhooks
			where tenant_id = any (app_admin_tenants()) and ($1::uuid is null or tenant_id = $1::uuid) order by created_at, id`, tenant)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, scan)
		return err
	})
	if err != nil {
		return err
	}
	page.Total = len(page.Items)
	return httpx.JSON(w, http.StatusOK, page)
}

func (s *service) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		TenantID model.ID `json:"tenantId"`
		URL      string   `json:"url"`
	}](r)
	if err != nil {
		return err
	}
	if in.TenantID == "" {
		return httpx.Invalid("tenantId", "required")
	}
	if err := outbound.CheckURL(s.config, in.URL); err != nil {
		return outbound.FieldError("url", err)
	}
	var b [32]byte
	_, _ = rand.Read(b[:]) // never fails
	secret := "whsec_" + base64.RawURLEncoding.EncodeToString(b[:])
	id := model.NewID()
	sealed, err := s.config.Seal(sealContext(id), []byte(secret))
	if err != nil {
		return err
	}
	var h model.Webhook
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('webhooks ' || $1::text, 0))`, in.TenantID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from webhooks where tenant_id = $1`, in.TenantID).Scan(&n); err != nil {
			return err
		}
		if n >= maxHooks {
			return httpx.Invalid("url", "too_many").With("There are already %d webhooks. Delete one first.", maxHooks)
		}
		rows, err := tx.Query(ctx, `insert into webhooks (id, tenant_id, url, secret) values ($1, $2, $3, $4) returning `+columns, id, in.TenantID, in.URL, sealed)
		if err != nil {
			return err
		}
		if h, err = pgx.CollectExactlyOneRow(rows, scan); err != nil {
			return err
		}
		return events.Audit(ctx, tx, in.TenantID, "", auditCreated, map[string]any{"id": id})
	})
	if err != nil {
		return err
	}
	h.Secret = secret
	return httpx.JSON(w, http.StatusCreated, h)
}

// enable switches a webhook on that lost the person who answered for it, or that
// a restore has switched off. From now on the caller answers for it.
func (s *service) enable(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var h model.Webhook
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `update webhooks set enabled = true, created_by = app_user() where id = $1 and not enabled returning `+columns, id)
		if err != nil {
			return err
		}
		if h, err = pgx.CollectExactlyOneRow(rows, scan); err != nil {
			return err
		}
		return events.Audit(ctx, tx, h.TenantID, "", auditEnabled, map[string]any{"id": id})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, h)
}

func (s *service) remove(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var tenant model.ID
		if err := tx.QueryRow(ctx, `delete from webhooks where id = $1 returning tenant_id`, id).Scan(&tenant); err != nil {
			return err
		}
		return events.Audit(ctx, tx, tenant, "", auditDeleted, map[string]any{"id": id})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
