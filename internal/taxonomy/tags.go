package taxonomy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// listTags counts the documents that a click on the tag would show.
func listTags(ctx context.Context, tx pgx.Tx, tenant, id model.ID) ([]model.Tag, error) {
	rows, err := tx.Query(ctx, `with n as (select dt.tag_id, count(*) as n from document_tags dt join documents d on d.id = dt.document_id
			where dt.state = 'confirmed' and `+db.Shown+` and dt.tenant_id = any (app_read_tenants()) group by dt.tag_id)
		select t.id, t.tenant_id, t.name, t.color, t.parent_id, coalesce(n.n, 0)::int from tags t left join n on n.tag_id = t.id
		where t.tenant_id = any (app_read_tenants()) and ($1::uuid is null or t.tenant_id = $1::uuid) and ($2::uuid is null or t.id = $2::uuid)
		order by lower(t.name), t.id`, tenant, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.Tag])
}

func (m *module) createTag(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		TenantID model.ID `json:"tenantId"`
		Name     string   `json:"name"`
		Color    string   `json:"color"`
		ParentID model.ID `json:"parentId"`
	}](r)
	if err != nil {
		return err
	}
	bad := checkName(&in.Name)
	if in.Color != "" && !text.Color(in.Color) {
		bad = append(bad, "color", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return write(m, w, r, http.StatusCreated, listTags, func(ctx context.Context, tx pgx.Tx) (model.ID, error) {
		if err := checkOwner(ctx, tx, in.TenantID); err != nil {
			return "", err
		}
		if err := checkParent(ctx, tx, in.TenantID, "", in.ParentID); err != nil {
			return "", err
		}
		id := model.NewID()
		_, err := tx.Exec(ctx, `insert into tags (id, tenant_id, name, color, parent_id) values ($1, $2, $3, coalesce(nullif($4::text, ''), '#a8a29e'), $5::uuid)`,
			id, in.TenantID, in.Name, in.Color, in.ParentID)
		return id, err
	})
}

func (m *module) changeTag(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Name     *string         `json:"name"`
		Color    *string         `json:"color"`
		ParentID json.RawMessage `json:"parentId"` // null takes the tag out of its parent
	}](r)
	if err != nil {
		return err
	}
	bad := checkName(in.Name)
	if in.Color != nil && !text.Color(*in.Color) {
		bad = append(bad, "color", "invalid")
	}
	var parent model.ID
	if in.ParentID != nil && !bytes.Equal(in.ParentID, []byte("null")) && json.Unmarshal(in.ParentID, &parent) != nil {
		bad = append(bad, "parentId", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return write(m, w, r, http.StatusOK, listTags, func(ctx context.Context, tx pgx.Tx) (model.ID, error) {
		tenant, err := owned(ctx, tx, "tags", id)
		if err != nil {
			return "", err
		}
		if err := checkParent(ctx, tx, tenant, id, parent); err != nil {
			return "", err
		}
		if err := hold(ctx, tx, "tags", tenant, id); err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `update tags set name = coalesce($2::text, name), color = coalesce($3::text, color),
			parent_id = case when $4::boolean then $5::uuid else parent_id end where id = $1`, id, in.Name, in.Color, in.ParentID != nil, parent)
		return id, err
	})
}

// checkParent refuses parents of other tenants and circles.
func checkParent(ctx context.Context, tx pgx.Tx, tenant, id, parent model.ID) error {
	if parent == "" {
		return nil
	}
	// One change of the tree at a time, or two of them could close a circle.
	if err := serialize(ctx, tx, tenant); err != nil {
		return err
	}
	var ok bool
	if err := tx.QueryRow(ctx, `with recursive up as (
			select id, parent_id from tags where id = $2::uuid and tenant_id = $1::uuid
			union select t.id, t.parent_id from tags t join up on t.id = up.parent_id)
		select exists (select 1 from up) and not exists (select 1 from up where id = $3::uuid)`, tenant, parent, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.Invalid("parentId", "invalid")
	}
	return nil
}

// mergeTags gives the documents of one tag to another. Shares of the old tag
// end: moving them over would show the recipients more than was ever shared
// with them. Shares of the other one get the documents only if share says so.
func mergeTags(ctx context.Context, tx pgx.Tx, tenant, from, into model.ID, share bool) error {
	if err := shareByMerge(ctx, tx, tenant, from, into, share); err != nil {
		return err
	}
	if err := tellRecipients(ctx, tx, tenant, from, into); err != nil {
		return err
	}
	for _, sql := range []string{
		`insert into document_tags (tenant_id, document_id, tag_id, state, source, confirmed_by_filing)
			select tenant_id, document_id, $2::uuid, state, source, confirmed_by_filing from document_tags where tag_id = $1::uuid
			on conflict (document_id, tag_id) do update set state = 'confirmed', confirmed_by_filing = excluded.confirmed_by_filing
				where document_tags.state = 'suggested' and excluded.state = 'confirmed'`,
		// The tag may be merged into one of its own children.
		`update tags t set parent_id = f.parent_id from tags f where f.id = $1::uuid and t.id = $2::uuid and t.parent_id = $1::uuid`,
		`update tags set parent_id = $2::uuid where parent_id = $1::uuid and id <> $2::uuid`,
		`select app_replace_default_tag($1::uuid, $2::uuid)`,
	} {
		if _, err := tx.Exec(ctx, sql, from, into); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `delete from tags where id = $1`, from)
	return err
}

// shareByMerge finds out whom the documents of from are new for when they get
// the tag into, and refuses unless that is wanted. Then the history of each one
// says so. The caller has locked the documents, the tags and the shares.
func shareByMerge(ctx context.Context, tx pgx.Tx, tenant, from, into model.ID, share bool) error {
	type reach struct {
		Name, Permission string
		Documents        []model.ID
		Future           bool // a channel gives from to what arrives
	}
	rows, err := tx.Query(ctx, `select coalesce(t.name, ''), s.permission, array(select dt.document_id from document_tags dt
				where dt.tag_id = $1 and dt.state = 'confirmed' and not exists (select 1 from document_grants g
					where g.document_id = dt.document_id and g.target_tenant = s.target_tenant and g.permission in (s.permission, 'edit')) order by 1),
			exists (select 1 from channels c where c.tenant_id = $3 and $1 = any (c.default_tag_ids) and $2 <> all (c.default_tag_ids))
				and not exists (select 1 from shares o where o.tag_id = $1 and o.target_tenant = s.target_tenant and o.revoked_at is null)
		from shares s left join app_directory() t on t.id = s.target_tenant
		where s.tag_id = $2 and s.revoked_at is null order by lower(t.name)`, from, into, tenant)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reach])
	if err != nil {
		return err
	}
	var names []string
	concerned := map[model.ID]bool{}
	for _, r := range all {
		if len(r.Documents) == 0 && !r.Future {
			continue
		}
		names = append(names, r.Name)
		for _, d := range r.Documents {
			concerned[d] = true
		}
	}
	if len(names) == 0 {
		return nil
	}
	if !share {
		return &httpx.Error{Status: http.StatusConflict, Code: "would_share", Message: "The other tag is shared, so more documents would be.",
			Fields: map[string]string{"with": strings.Join(names, ", "), "documents": strconv.Itoa(len(concerned))}}
	}
	for _, r := range all {
		if _, err := tx.Exec(ctx, `select app_audit($1::uuid, d, $2, jsonb_build_object('to', $4::text, 'permission', $5::text, 'subject', 'tag', 'name', (select name from tags where id = $6)))
			from unnest($3::uuid[]) d`, tenant, model.HistoryShared, r.Documents, r.Name, r.Permission, into); err != nil {
			return err
		}
	}
	return nil
}
