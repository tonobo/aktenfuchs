// Package sharing creates and changes shares. The modules shares and documents
// both use it.
package sharing

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// Per person and hour. The limits are against flooding others, not against
// sharing a whole archive: a bulk call reaches one target, however many
// documents it has.
const (
	maxSent = 200
	maxBulk = 100
)

// StillSuggested is false in SQL for an open suggestion s that came from a
// suggested tag, if nobody would get in through one any more: the tag was
// refused, deleted, or is shared with others now.
const StillSuggested = `(s.reason <> '` + model.ReasonTagShares + `' or exists (select 1 from document_tags dt
	join shares x on x.tag_id = dt.tag_id and x.owner_tenant = dt.tenant_id and x.revoked_at is null
	where dt.document_id = s.document_id and dt.state = 'suggested' and x.target_tenant = s.target_tenant))`

// subjects are the tables of what can be shared, and which documents that
// concerns.
var subjects = map[model.ShareSubject]struct{ table, documents string }{
	model.ShareOfDocument: {table: "documents"},
	model.ShareOfTag:      {"tags", `select document_id from document_tags where tag_id = $1`},
	model.ShareOfChannel:  {"channels", `select id from documents where channel_id = $1`},
}

// Input describes a new share.
type Input struct {
	Subject    model.ShareSubject `json:"subject"`
	SubjectID  model.ID           `json:"subjectId"`
	Target     model.ID           `json:"targetTenantId"`
	Permission model.Permission   `json:"permission"` // empty: read
}

// List returns the active shares that the caller gives or gets, or only one.
func List(ctx context.Context, tx pgx.Tx, only model.ID) ([]model.Share, error) {
	// A document in the owner's trash is out of sight for the recipient.
	rows, err := tx.Query(ctx, `select s.id, case when s.document_id is not null then 'document' when s.tag_id is not null then 'tag' else 'channel' end,
			coalesce(s.document_id, s.tag_id, s.channel_id), coalesce(d.title, n.name, ''),
			s.owner_tenant, s.target_tenant, coalesce(t.name, ''), coalesce(t.kind, 'person'), s.permission, s.created_at
		from shares s left join documents d on d.id = s.document_id and d.tenant_id = s.owner_tenant
		left join app_share_names() n on n.share_id = s.id
		left join app_directory() t on t.id = s.target_tenant
		where s.revoked_at is null and ($1::uuid is null or s.id = $1::uuid) and (s.document_id is null or d.id is not null)
		order by s.created_at desc, s.id desc`, only)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.Share])
}

func get(ctx context.Context, tx pgx.Tx, id model.ID) (s model.Share, err error) {
	list, err := List(ctx, tx, id)
	if err == nil && len(list) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return s, err
	}
	return list[0], nil
}

// Create shares something that belongs to a tenant the caller edits. An active
// share with the same target is a conflict. The caller counts it.
func Create(ctx context.Context, tx pgx.Tx, n app.Notifier, in Input) (s model.Share, err error) {
	if in.Permission == "" {
		in.Permission = model.PermissionRead
	}
	if in.Permission != model.PermissionRead && in.Permission != model.PermissionEdit {
		return s, httpx.Invalid("permission", "invalid")
	}
	if _, ok := subjects[in.Subject]; !ok {
		return s, httpx.Invalid("subject", "invalid")
	}
	if in.Subject == model.ShareOfDocument {
		if err = lock.Documents(ctx, tx, in.SubjectID); err != nil {
			return s, err
		}
	}
	var owner model.ID
	var mine, trashed bool
	if err = tx.QueryRow(ctx, `select x.tenant_id, x.tenant_id = any (app_edit_tenants()), coalesce(to_jsonb(x) ->> 'status' = 'trashed', false)
		from `+subjects[in.Subject].table+` x where x.id = $1`, in.SubjectID).Scan(&owner, &mine, &trashed); err != nil {
		return s, err
	}
	if !mine {
		return s, httpx.ErrForbidden
	}
	if trashed {
		return s, httpx.ErrConflict.With("The document is in the trash.")
	}
	var valid bool
	if err = tx.QueryRow(ctx, `select exists (select 1 from app_directory() t where t.id = $1::uuid and t.id <> $2::uuid
		and (t.kind <> 'virtual' or t.id = any (app_read_tenants())))`, in.Target, owner).Scan(&valid); err != nil {
		return s, err
	}
	if !valid {
		return s, httpx.Invalid("targetTenantId", "invalid")
	}

	if in.Subject == model.ShareOfDocument {
		err = lock.Shares(ctx, tx, owner)
	} else {
		err = lock.With(ctx, tx, subjects[in.Subject].documents, in.SubjectID, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select 1 from `+subjects[in.Subject].table+` where id = $1 for key share`, in.SubjectID); err != nil {
				return err
			}
			return lock.Shares(ctx, tx, owner)
		})
	}
	if err != nil {
		return s, err
	}
	id := model.NewID()
	column := string(in.Subject) + "_id" // checked above
	_, err = tx.Exec(ctx, `insert into shares (id, owner_tenant, `+column+`, target_tenant, permission) values ($1, $2, $3, $4, $5)`,
		id, owner, in.SubjectID, in.Target, string(in.Permission))
	if db.IsCode(err, "23505") {
		return s, httpx.ErrConflict.With("This is already shared.")
	}
	if err != nil {
		return s, err
	}
	if s, err = get(ctx, tx, id); err != nil {
		return s, err
	}
	// To share is to act on the suggestion to do so.
	if _, err = tx.Exec(ctx, `update document_suggestions g set state = 'done' where g.kind = 'share' and g.state = 'open' and g.target_tenant = $2
		and exists (select 1 from document_grants x where x.share_id = $1 and x.document_id = g.document_id)`, id, in.Target); err != nil {
		return s, err
	}
	if err = record(ctx, tx, s, model.HistoryShared); err != nil {
		return s, err
	}
	var ownerName string
	if err = tx.QueryRow(ctx, `select name from tenants where id = $1`, owner).Scan(&ownerName); err != nil {
		return s, err
	}
	note := model.Notification{
		Kind: model.NotifyShared, Tenant: in.Target,
		Params:    map[string]any{"title": s.SubjectName, "from": ownerName, "tenantId": owner},
		DedupeKey: "shared:" + string(owner) + ":" + string(in.Target),
	}
	if s.Subject == model.ShareOfDocument {
		note.Document, note.Href = in.SubjectID, "/documents/"+string(in.SubjectID)
	}
	if err = Optional(n.Notify(ctx, tx, note)); err != nil {
		return s, err
	}
	return s, announce(ctx, tx, s)
}

// CountSent counts new shares, invitations and offers of the caller, who can
// reach everybody with them. Call it last: it locks the caller's count.
func CountSent(ctx context.Context, tx pgx.Tx, n int) error { return count(ctx, tx, n, false, maxSent) }

// CountBulk counts one call that shares many documents with one target.
func CountBulk(ctx context.Context, tx pgx.Tx) error { return count(ctx, tx, 1, true, maxBulk) }

func count(ctx context.Context, tx pgx.Tx, n int, bulk bool, limit int) error {
	var total int
	if err := tx.QueryRow(ctx, `select app_count_sent($1::int, $2::bool)`, n, bulk).Scan(&total); err != nil {
		return err
	}
	if total > limit {
		return httpx.ErrRateLimited.With("You have shared, invited or offered a lot in the last hour. Please wait a while.")
	}
	return nil
}

// hold locks an active share, with what comes before it, and reads it again.
func hold(ctx context.Context, tx pgx.Tx, id model.ID) (s model.Share, err error) {
	if s, err = get(ctx, tx, id); err != nil {
		return s, err
	}
	if s.Subject == model.ShareOfDocument {
		if err = lock.Documents(ctx, tx, s.SubjectID); err != nil {
			return s, err
		}
	}
	if err = lock.Shares(ctx, tx, s.OwnerTenantID); err != nil {
		return s, err
	}
	return get(ctx, tx, id)
}

// SetPermission changes what the recipient may do.
func SetPermission(ctx context.Context, tx pgx.Tx, id model.ID, p model.Permission) (s model.Share, err error) {
	if p != model.PermissionRead && p != model.PermissionEdit {
		return s, httpx.Invalid("permission", "invalid")
	}
	if s, err = hold(ctx, tx, id); err != nil || s.Permission == p {
		return s, err
	}
	if err = update(ctx, tx, `update shares set permission = $2 where id = $1 and revoked_at is null`, id, string(p)); err != nil {
		return s, err
	}
	s.Permission = p
	if err = record(ctx, tx, s, model.HistoryShared); err != nil {
		return s, err
	}
	return s, announce(ctx, tx, s)
}

// Revoke ends a share at once: for editors of the owner, and for editors of the
// target who do not want it.
func Revoke(ctx context.Context, tx pgx.Tx, id model.ID) error {
	s, err := hold(ctx, tx, id)
	if err != nil {
		return err
	}
	var owned bool
	if err := tx.QueryRow(ctx, `select $1::uuid = any (app_edit_tenants())`, s.OwnerTenantID).Scan(&owned); err != nil {
		return err
	}
	if err := update(ctx, tx, `update shares set revoked_at = now() where id = $1 and revoked_at is null`, id); err != nil {
		return err
	}
	if !owned { // the database tells the owner, whose history is not the caller's
		return nil
	}
	if err := record(ctx, tx, s, model.HistoryUnshared); err != nil {
		return err
	}
	return announce(ctx, tx, s)
}

// update runs a statement on a share the caller sees. Row-level security leaves
// out the ones of other owners.
func update(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	tag, err := tx.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		err = httpx.ErrForbidden
	}
	return err
}

// record writes the history of the document, or of the owner for a tag or a
// channel.
func record(ctx context.Context, tx pgx.Tx, s model.Share, action string) error {
	detail := map[string]any{"to": s.TargetName, "permission": string(s.Permission)}
	if s.Subject == model.ShareOfDocument {
		return events.Audit(ctx, tx, s.OwnerTenantID, s.SubjectID, action, detail)
	}
	detail["subject"], detail["name"] = string(s.Subject), s.SubjectName
	return events.Audit(ctx, tx, s.OwnerTenantID, "", action, detail)
}

// announce tells both sides. A tag or a channel can concern thousands of
// documents, so there it is one event that says: load the data again.
func announce(ctx context.Context, tx pgx.Tx, s model.Share) error {
	e := events.Event{Type: events.TypeMembership, Tenant: s.OwnerTenantID, Audience: []model.ID{s.TargetTenantID}}
	if s.Subject == model.ShareOfDocument {
		d := model.DocumentEvent{ID: s.SubjectID}
		if err := tx.QueryRow(ctx, `select status, coalesce(processing_step, '') from documents where id = $1`, s.SubjectID).Scan(&d.Status, &d.Step); err != nil {
			return err
		}
		e.Type, e.Document, e.Data = events.TypeDocument, s.SubjectID, d
	}
	return events.Publish(ctx, tx, e)
}

// Optional ignores that another module is missing: changes work without
// notifications and deadlines.
func Optional(err error) error {
	if errors.Is(err, app.ErrUnavailable) {
		return nil
	}
	return err
}
