package app

import (
	"context"
	"net/http"
	"net/mail"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	pdfPasswordContext = "pdf-password"
	maxPassword        = 1000
	maxWaiting         = 200 // documents that a new password is tried on at once
)

func (a *App) listPDFPasswords(w http.ResponseWriter, r *http.Request) error {
	tenant, err := httpx.QueryID(r, "tenant")
	if err != nil {
		return err
	}
	var page model.Page[model.PDFPassword]
	if err := a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, tenant_id, label, sender, created_at from pdf_passwords
			where $1::uuid is null or tenant_id = $1 order by lower(label), id`, tenant)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.PDFPassword])
		return err
	}); err != nil {
		return err
	}
	page.Total = len(page.Items)
	return httpx.JSON(w, http.StatusOK, page)
}

func (a *App) addPDFPassword(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		TenantID                model.ID `json:"tenantId"`
		Label, Password, Sender string
	}](r)
	if err != nil {
		return err
	}
	switch {
	case in.Password == "":
		return httpx.Invalid("password", "required")
	case len(in.Password) > maxPassword:
		return httpx.Invalid("password", "too_long")
	case in.TenantID == "":
		return httpx.Invalid("tenantId", "required")
	}
	sender, ok := senderPattern(in.Sender)
	if !ok {
		return httpx.Invalid("sender", "invalid")
	}
	p := model.PDFPassword{TenantID: in.TenantID, Label: strings.TrimSpace(in.Label), Sender: sender}
	if err := a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := a.AddPassword(ctx, tx, &p, in.Password); err != nil {
			return err
		}
		return a.tryPasswords(ctx, tx, p.TenantID)
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, p)
}

// senderPattern accepts an address, or a domain with or without @.
func senderPattern(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", true
	}
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address, true
	}
	s = "@" + strings.TrimPrefix(s, "@")
	_, err := mail.ParseAddress("x" + s)
	return s, err == nil && len(s) < 300 && strings.Contains(s, ".")
}

// AddPassword seals and stores a password for the files of p.TenantID.
func (a *App) AddPassword(ctx context.Context, tx pgx.Tx, p *model.PDFPassword, password string) error {
	sealed, err := a.Config.Seal(pdfPasswordContext, []byte(password))
	if err != nil {
		return err
	}
	p.ID = model.NewID()
	if err := tx.QueryRow(ctx, `insert into pdf_passwords (id, tenant_id, label, sender, secret) values ($1, $2, $3, $4, $5) returning created_at`,
		p.ID, p.TenantID, p.Label, p.Sender, sealed).Scan(&p.CreatedAt); err != nil {
		return err
	}
	return events.Audit(ctx, tx, p.TenantID, "", "pdf_password_added", map[string]any{"label": p.Label})
}

// tryPasswords starts again with what waits for a password.
func (a *App) tryPasswords(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	rows, err := tx.Query(ctx, `select id from documents where tenant_id = $1 and status <> 'trashed' and processing_error in ('pdf_encrypted', 'left_encrypted')
		order by added_at desc limit $2`, tenant, maxWaiting)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return err
	}
	slices.Sort(ids) // the order in which documents are locked
	for _, id := range ids {
		if err := a.Services.Ingestor().Reprocess(ctx, tx, id, model.ReprocessOptions{}); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) deletePDFPassword(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := a.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var tenant model.ID
		var label string
		if err := tx.QueryRow(ctx, `delete from pdf_passwords where id = $1 returning tenant_id, label`, id).Scan(&tenant, &label); err != nil {
			return err
		}
		return events.Audit(ctx, tx, tenant, "", "pdf_password_deleted", map[string]any{"label": label})
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// PDFPasswords returns the passwords to try on protected files of the tenant,
// with the rights of the actor in ctx. from is the sender of the mail that a file
// came with, or empty. Passwords for this sender come first, those for others
// are left out.
func (a *App) PDFPasswords(ctx context.Context, tenant model.ID, from string) (passwords []string, err error) {
	if p, err := mail.ParseAddress(from); err == nil {
		from = p.Address
	}
	from = strings.ToLower(strings.TrimSpace(from))
	_, domain, _ := strings.Cut(from, "@")
	err = a.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		passwords = nil
		rows, err := tx.Query(ctx, `select secret from pdf_passwords where tenant_id = $1 and sender in ('', $2, '@' || $3)
			order by sender <> '' desc, created_at desc`, tenant, from, domain)
		if err != nil {
			return err
		}
		sealed, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		for _, s := range sealed {
			p, err := a.Config.Open(pdfPasswordContext, s)
			if err != nil {
				return err
			}
			passwords = append(passwords, string(p))
		}
		return nil
	})
	return passwords, err
}
