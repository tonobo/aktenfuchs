package documents

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
)

const (
	maxBulk = 1000
	// So long after a document was read again the bulk action leaves it alone.
	rereadPause = time.Hour
)

var errJustRead = &httpx.Error{Status: http.StatusConflict, Code: "just_read", Message: "The document was read again within the last hour."}

type bulkInput struct {
	IDs        []model.ID       `json:"ids"`
	Action     string           `json:"action"`
	TagIDs     []model.ID       `json:"tagIds"`
	TenantID   model.ID         `json:"tenantId"`
	Permission model.Permission `json:"permission"`
	WithMail   bool             `json:"withMail"` // see newOwner
	AIPolicy   model.AIPolicy   `json:"aiPolicy"`
}

// bulk does the same to many documents. Each has its own transaction: one that
// fails stops no other, and locks are short.
func (m *module) bulk(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[bulkInput](r)
	if err != nil {
		return err
	}
	if len(in.IDs) == 0 || slices.Contains(in.IDs, "") {
		return httpx.Invalid("ids", "required")
	}
	if len(in.IDs) > maxBulk {
		return httpx.Invalid("ids", "too_long")
	}
	var result model.BulkResult
	fn, err := m.bulkAction(in, func(share model.ID) { result.ShareIDs = append(result.ShareIDs, share) })
	if err != nil {
		return err
	}
	if in.Action == "share" {
		if err := m.app.DB.Tx(r.Context(), sharing.CountBulk); err != nil {
			return err
		}
	}
	done := make(map[model.ID]bool, len(in.IDs))
	for _, id := range in.IDs {
		if done[id] {
			continue
		}
		done[id] = true
		err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, tx, id) })
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if err == nil {
			result.OK = append(result.OK, id)
			continue
		}
		e := httpx.FromError(err)
		if e.Status == http.StatusInternalServerError {
			m.app.Log.ErrorContext(r.Context(), "bulk action failed", "action", in.Action, "document", id, "err", err)
		}
		result.Failed = append(result.Failed, model.BulkFailure{ID: id, Code: e.Code})
	}
	return httpx.JSON(w, http.StatusOK, result)
}

func (m *module) bulkAction(in bulkInput, shared func(model.ID)) (changeFunc, error) {
	needTenant := func(fn changeFunc) (changeFunc, error) {
		if in.TenantID == "" {
			return nil, httpx.Invalid("tenantId", "required")
		}
		return fn, nil
	}
	needTags := func(fn changeFunc) (changeFunc, error) {
		if len(in.TagIDs) == 0 || slices.Contains(in.TagIDs, "") {
			return nil, httpx.Invalid("tagIds", "required")
		}
		return fn, nil
	}
	switch in.Action {
	case "file":
		return m.fileByHand, nil
	case "trash":
		return m.trash, nil
	case "restore":
		return m.restore, nil
	case "deletePermanently":
		return m.destroy, nil
	case "reprocess":
		return m.reprocess, nil
	case "addTags":
		return needTags(func(ctx context.Context, tx pgx.Tx, id model.ID) error {
			return m.bulkTags(ctx, tx, id, in.TagIDs, true)
		})
	case "removeTags":
		return needTags(func(ctx context.Context, tx pgx.Tx, id model.ID) error {
			return m.bulkTags(ctx, tx, id, in.TagIDs, false)
		})
	case "move":
		return needTenant(func(ctx context.Context, tx pgx.Tx, id model.ID) error {
			return m.move(ctx, tx, id, newOwner{in.TenantID, in.WithMail})
		})
	case "aiPolicy":
		if in.AIPolicy != model.AIStandard && in.AIPolicy != model.AINone {
			return nil, httpx.Invalid("aiPolicy", "invalid")
		}
		return func(ctx context.Context, tx pgx.Tx, id model.ID) error {
			return m.SetAIPolicy(ctx, tx, id, in.AIPolicy)
		}, nil
	case "share":
		return needTenant(func(ctx context.Context, tx pgx.Tx, id model.ID) error {
			share, err := m.bulkShare(ctx, tx, id, in.TenantID, in.Permission)
			if err == nil && share != "" {
				shared(share)
			}
			return err
		})
	}
	return nil, httpx.Invalid("action", "invalid")
}

// reprocess also recognizes the text again: the way to a new OCR provider. It
// costs money for each page, so a second press of the button does nothing, nor
// one while the document is still being read.
func (m *module) reprocess(ctx context.Context, tx pgx.Tx, id model.ID) error {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return err
	}
	if t.status == model.StatusTrashed {
		return errTrashed
	}
	var just bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from audit_log where document_id = $1 and action = $2 and at > now() - make_interval(secs => $3))
			or exists (select 1 from jobs where document_id = $1 and kind = 'process' and state in ('queued', 'running'))`,
		id, model.HistoryReprocessed, rereadPause.Seconds()).Scan(&just); err != nil {
		return err
	}
	if just {
		return errJustRead
	}
	if err := m.app.Services.Ingestor().Reprocess(ctx, tx, id, model.ReprocessOptions{OCR: true}); err != nil {
		return err
	}
	if err := t.audit(ctx, tx, model.HistoryReprocessed, nil); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

// bulkTags adds or removes tags of the owner, or the caller's own ones on
// somebody else's document.
func (m *module) bulkTags(ctx context.Context, tx pgx.Tx, id model.ID, tags []model.ID, add bool) error {
	t, err := open(ctx, tx, id, mayRead)
	if err != nil {
		return err
	}
	tenants := []model.ID{t.tenant}
	if !t.owned {
		if tenants, err = t.overlays(ctx, tx); err != nil {
			return err
		}
	}
	var unknown bool
	if err := tx.QueryRow(ctx, `select exists (select unnest($1::uuid[]) except select id from tags where tenant_id = any ($2::uuid[]))`, tags, tenants).Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return httpx.Invalid("tagIds", "invalid")
	}
	if add {
		err = confirmTags(ctx, tx, id, tags)
	} else {
		_, err = tx.Exec(ctx, `delete from document_tags where document_id = $1 and tenant_id = any ($2::uuid[]) and tag_id = any ($3::uuid[])`, id, tenants, tags)
	}
	if err != nil {
		return err
	}
	if t.owned {
		return t.tagged(ctx, tx, t.tenant)
	}
	for _, tenant := range tenants {
		if err := t.publish(ctx, tx, tenant, nil); err != nil {
			return err
		}
	}
	return nil
}

// bulkShare returns the new share, or nothing if the document was already
// shared with the target. So undo ends only what was made here.
func (m *module) bulkShare(ctx context.Context, tx pgx.Tx, id, to model.ID, p model.Permission) (model.ID, error) {
	if _, err := open(ctx, tx, id, mayOwn); err != nil {
		return "", err
	}
	var share model.ID
	err := tx.QueryRow(ctx, `select s.id from shares s join documents d on d.id = s.document_id and d.tenant_id = s.owner_tenant
		where s.document_id = $1 and s.target_tenant = $2 and s.revoked_at is null`, id, to).Scan(&share)
	if err == nil {
		if p == model.PermissionEdit {
			_, err = sharing.SetPermission(ctx, tx, share, p)
		}
		return "", err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	s, err := sharing.Create(ctx, tx, m.app.Services.Notifier(), sharing.Input{Subject: model.ShareOfDocument, SubjectID: id, Target: to, Permission: p})
	return s.ID, err
}
