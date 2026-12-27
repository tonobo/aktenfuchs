package firefly

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
	"aktenfuchs/internal/tenancy"
)

const (
	maxToken = 8192

	// The database adds integration_disabled, see app_check_hooks.
	auditChanged = "integration_changed"
)

// Suggestion is a transaction that may belong to a document.
type Suggestion struct {
	ID            model.ID   `json:"id"`
	DocumentID    model.ID   `json:"documentId"`
	DocumentTitle string     `json:"documentTitle"`
	TransactionID string     `json:"transactionId"`
	Title         string     `json:"title"`
	Counterparty  string     `json:"counterparty"`
	Amount        string     `json:"amount"`
	Currency      string     `json:"currency"`
	Date          model.Date `json:"date"`
	Confidence    float64    `json:"confidence"`
	URL           string     `json:"url"`
}

func transactionURL(baseURL, id string) string {
	return baseURL + "/transactions/show/" + url.PathEscape(id)
}

// managed returns the tenant of the request if the caller manages it.
func managed(r *http.Request) (model.ID, error) {
	tenant, err := httpx.QueryID(r, "tenant")
	if err != nil {
		return "", err
	}
	if tenant == "" {
		return "", httpx.ErrBadRequest.With("tenant is missing.")
	}
	actor, _ := tenancy.For(r.Context())
	switch {
	case actor.CanAdmin(tenant):
		return tenant, nil
	case actor.CanRead(tenant):
		return "", httpx.ErrForbidden
	}
	return "", httpx.ErrNotFound
}

func load(ctx context.Context, tx pgx.Tx, tenant model.ID) (f model.Firefly, err error) {
	err = tx.QueryRow(ctx, `select coalesce(config->>'enabled' = 'true', false), coalesce(config->>'baseUrl', ''), secret is not null,
		case when created_by is not null then jsonb_build_object('id', created_by, 'name',
		coalesce((select u.name from app_directory_users() u where u.id = created_by), '')) end
		from integrations where tenant_id = $1::uuid and kind = $2`, tenant, kind).Scan(&f.Enabled, &f.BaseURL, &f.HasToken, &f.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, nil
	}
	return f, err
}

func (s *service) settings(w http.ResponseWriter, r *http.Request) error {
	tenant, err := managed(r)
	if err != nil {
		return err
	}
	var out model.Firefly
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		out, err = load(ctx, tx, tenant)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) change(w http.ResponseWriter, r *http.Request) error {
	tenant, err := managed(r)
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Enabled  bool   `json:"enabled"`
		BaseURL  string `json:"baseUrl"`
		Token    string `json:"token"`
		HasToken bool   `json:"hasToken"` // ignored, so that a client can send back what it got
	}](r)
	if err != nil {
		return err
	}
	in.BaseURL, in.Token = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"), strings.TrimSpace(in.Token)
	if in.BaseURL != "" || in.Enabled {
		if err := outbound.CheckURL(s.config, in.BaseURL); err != nil {
			return outbound.FieldError("baseUrl", err)
		}
		if strings.Contains(in.BaseURL, "?") {
			return httpx.Invalid("baseUrl", "invalid")
		}
	}
	if len(in.Token) > maxToken || strings.ContainsAny(in.Token, " \r\n\t") {
		return httpx.Invalid("token", "invalid")
	}
	var sealed []byte
	if in.Token != "" {
		if sealed, err = s.config.Seal(sealContext(tenant), []byte(in.Token)); err != nil {
			return err
		}
	}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		old, err := load(ctx, tx, tenant)
		if err != nil {
			return err
		}
		// A stored token is for the server it was entered for. Otherwise another
		// admin could have it sent to an address of their own.
		keep := old.HasToken && (in.BaseURL == "" || origin(in.BaseURL) == origin(old.BaseURL))
		if in.Enabled && sealed == nil && !keep {
			return httpx.Invalid("token", "required")
		}
		// Whoever entered the token answers for it, also when others change the
		// rest.
		_, err = tx.Exec(ctx, `insert into integrations as i (tenant_id, kind, config, secret) values ($1::uuid, $2,
				jsonb_build_object('enabled', $3::boolean, 'baseUrl', $4::text), $5::bytea)
			on conflict (tenant_id, kind) do update set config = excluded.config, secret = coalesce(excluded.secret, case when $6::boolean then i.secret end),
				created_by = case when excluded.secret is null and $6::boolean then i.created_by else app_user() end, last_error = null, busy_until = null, updated_at = now()`, tenant, kind, in.Enabled, in.BaseURL, sealed, keep)
		if err != nil {
			return err
		}
		return events.Audit(ctx, tx, tenant, "", auditChanged, map[string]any{"kind": kind, "enabled": in.Enabled, "newToken": sealed != nil})
	})
	if err != nil {
		return err
	}
	return s.settings(w, r)
}

func origin(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func (s *service) suggestions(w http.ResponseWriter, r *http.Request) error {
	tenant, err := httpx.QueryID(r, "tenant")
	if err != nil {
		return err
	}
	document, err := httpx.QueryID(r, "document")
	if err != nil {
		return err
	}
	page := model.Page[Suggestion]{}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select f.id, f.document_id, d.title, f.transaction_id, f.title, f.counterparty,
				round(f.amount, greatest(2, min_scale(f.amount)))::text, f.currency, f.date::text, round(f.confidence::numeric, 2)::float8, coalesce(i.config->>'baseUrl', '')
			from firefly_suggestions f join documents d on d.id = f.document_id
				join integrations i on i.tenant_id = f.tenant_id and i.kind = $3
			where f.state = 'open' and `+db.Shown+` and ($1::uuid is null or f.tenant_id = $1::uuid) and ($2::uuid is null or f.document_id = $2::uuid)
			order by f.created_at desc, f.document_id, f.confidence desc, f.id limit 200`, tenant, document, kind)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Suggestion])
		return err
	})
	if err != nil {
		return err
	}
	for i := range page.Items {
		page.Items[i].URL = transactionURL(page.Items[i].URL, page.Items[i].TransactionID)
	}
	page.Total = len(page.Items)
	return httpx.JSON(w, http.StatusOK, page)
}

// accept links the document. The other suggestions for it are gone then.
func (s *service) accept(w http.ResponseWriter, r *http.Request) error {
	return s.decide(w, r, "accepted")
}

func (s *service) dismiss(w http.ResponseWriter, r *http.Request) error {
	return s.decide(w, r, "dismissed")
}

func (s *service) decide(w http.ResponseWriter, r *http.Request, state string) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// The document is locked before its suggestions, here and in the job.
		// Otherwise two decisions about one document wait for each other.
		var tenant, document model.ID
		if err := tx.QueryRow(ctx, `select tenant_id, document_id from firefly_suggestions where id = $1::uuid`, id).Scan(&tenant, &document); err != nil {
			return err
		}
		if there, err := lock(ctx, tx, tenant, document); err != nil {
			return err
		} else if !there {
			return httpx.ErrNotFound
		}
		var baseURL, transaction, amount, currency string
		var date model.Date
		err := tx.QueryRow(ctx, `update firefly_suggestions f set state = $2 where f.id = $1::uuid and f.state = 'open'
			returning f.transaction_id, round(f.amount, greatest(2, min_scale(f.amount)))::text, f.currency, f.date::text,
				coalesce((select i.config->>'baseUrl' from integrations i where i.tenant_id = f.tenant_id and i.kind = $3), '')`, id, state, kind).
			Scan(&transaction, &amount, &currency, &date, &baseURL)
		if err != nil || state != "accepted" {
			return err
		}
		return s.link(ctx, tx, document, baseURL, transaction, amount, currency, date)
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
