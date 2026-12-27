package documents

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// optional tells a missing field from null, which clears a value.
type optional[T any] struct {
	Set   bool
	Value *T
}

func (o *optional[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	return json.Unmarshal(b, &o.Value)
}

type patchInput struct {
	Title             optional[string]         `json:"title"`
	DocDate           optional[model.Date]     `json:"docDate"`
	CorrespondentName optional[string]         `json:"correspondentName"`
	CategoryID        optional[model.ID]       `json:"categoryId"`
	TagIDs            optional[[]model.ID]     `json:"tagIds"`
	SuggestedTagIDs   optional[[]model.ID]     `json:"suggestedTagIds"`
	AddTagIDs         []model.ID               `json:"addTagIds"`
	RemoveTagIDs      []model.ID               `json:"removeTagIds"`
	AIPolicy          optional[model.AIPolicy] `json:"aiPolicy"`
	Lang              optional[string]         `json:"lang"`
	// Was holds what the sender saw. Then a value that somebody else has changed since is not overwritten.
	Was struct {
		Title             optional[string]     `json:"title"`
		DocDate           optional[model.Date] `json:"docDate"`
		CorrespondentName optional[string]     `json:"correspondentName"`
		CategoryID        optional[model.ID]   `json:"categoryId"`
		Lang              optional[string]     `json:"lang"`
	} `json:"was"`
}

// clean checks everything that can be checked without the database.
func (in *patchInput) clean() error {
	var bad []string
	if in.Title.Set {
		title := ""
		if in.Title.Value != nil {
			title = text.Line(*in.Title.Value)
		}
		if title == "" {
			bad = append(bad, "title", "required")
		} else if len(title) > text.MaxTitle {
			bad = append(bad, "title", "too_long")
		}
		in.Title.Value = &title
	}
	if in.CorrespondentName.Value != nil {
		if *in.CorrespondentName.Value = text.Line(*in.CorrespondentName.Value); len(*in.CorrespondentName.Value) > text.MaxName {
			bad = append(bad, "correspondentName", "too_long")
		}
	}
	if in.Lang.Value != nil && *in.Lang.Value != "de" && *in.Lang.Value != "en" {
		bad = append(bad, "lang", "invalid")
	}
	if in.AIPolicy.Set && (in.AIPolicy.Value == nil || *in.AIPolicy.Value != model.AIStandard && *in.AIPolicy.Value != model.AINone) {
		bad = append(bad, "aiPolicy", "invalid")
	}
	if in.TagIDs.Set && (in.TagIDs.Value == nil || slices.Contains(*in.TagIDs.Value, "")) {
		bad = append(bad, "tagIds", "invalid")
	}
	if in.SuggestedTagIDs.Set && (in.SuggestedTagIDs.Value == nil || slices.Contains(*in.SuggestedTagIDs.Value, "")) {
		bad = append(bad, "suggestedTagIds", "invalid")
	}
	if slices.Contains(in.AddTagIDs, "") {
		bad = append(bad, "addTagIds", "invalid")
	}
	if slices.Contains(in.RemoveTagIDs, "") {
		bad = append(bad, "removeTagIds", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return nil
}

func (m *module) patch(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[patchInput](r)
	if err != nil {
		return err
	}
	if err := in.clean(); err != nil {
		return err
	}
	return m.change(func(ctx context.Context, tx pgx.Tx, id model.ID) error { return m.update(ctx, tx, id, in) })(w, r)
}

// update applies a patch. People the document is shared with set tags and
// category for themselves; the rest is a matter of the owner's side, of which
// an edit share covers title, date and sender.
func (m *module) update(ctx context.Context, tx pgx.Tx, id model.ID, in patchInput) error {
	if rest := in; in.AIPolicy.Set {
		if rest.AIPolicy = (optional[model.AIPolicy]{}); reflect.DeepEqual(rest, patchInput{}) { // possible for a part, too
			return m.SetAIPolicy(ctx, tx, id, *in.AIPolicy.Value)
		}
	}
	t, err := open(ctx, tx, id, mayRead)
	if err != nil {
		return err
	}
	shared := in.Title.Set || in.DocDate.Set || in.CorrespondentName.Set
	if shared && !t.editable || !t.owned && (in.SuggestedTagIDs.Set || in.AIPolicy.Set || in.Lang.Set) {
		return httpx.ErrForbidden
	}
	if err := in.overtaken(ctx, tx, t); err != nil {
		return err
	}

	named := in.AddTagIDs
	if in.TagIDs.Value != nil {
		named = append(slices.Clone(named), *in.TagIDs.Value...)
	}
	if len(named) > 0 {
		if err := lockTags(ctx, tx, named); err != nil {
			return err
		}
	}
	if in.SuggestedTagIDs.Set { // before tagIds, which confirms some of them
		if err := keepSuggested(ctx, tx, t, *in.SuggestedTagIDs.Value); err != nil {
			return err
		}
	}
	if shared || in.Lang.Set {
		if _, err := tx.Exec(ctx, `update documents set updated_at = now(),
				title = coalesce($2::text, title),
				doc_date = case when $3::boolean then $4::date else doc_date end,
				correspondent_name = case when $5::boolean then nullif($6::text, '') else correspondent_name end,
				lang = case when $7::boolean then $8::text else lang end
			where id = $1`, id, in.Title.Value, in.DocDate.Set, in.DocDate.Value,
			in.CorrespondentName.Set, in.CorrespondentName.Value, in.Lang.Set, in.Lang.Value); err != nil {
			return err
		}
	}
	var own []model.ID // tenants of the caller's own tags and category
	some := len(in.AddTagIDs)+len(in.RemoveTagIDs) > 0
	if (in.TagIDs.Set || some || in.CategoryID.Set) && !t.owned {
		if own, err = t.overlays(ctx, tx); err != nil {
			return err
		}
	}
	if in.TagIDs.Set {
		if err := setTags(ctx, tx, t, own, *in.TagIDs.Value); err != nil {
			return err
		}
	}
	if some {
		if err := changeTags(ctx, tx, t, own, in.AddTagIDs, in.RemoveTagIDs); err != nil {
			return err
		}
	}
	if in.CategoryID.Set {
		category := model.ID("")
		if in.CategoryID.Value != nil {
			category = *in.CategoryID.Value
		}
		if err := setCategory(ctx, tx, t, own, category); err != nil {
			return err
		}
	}

	var fields []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"title", in.Title.Set}, {"docDate", in.DocDate.Set}, {"correspondentName", in.CorrespondentName.Set},
		{"categoryId", in.CategoryID.Set && t.owned}, {"tagIds", (in.TagIDs.Set || some) && t.owned},
		{"suggestedTagIds", in.SuggestedTagIDs.Set}, {"lang", in.Lang.Set},
	} {
		if f.set {
			fields = append(fields, f.name)
		}
	}
	if len(fields) > 0 {
		if err := t.audit(ctx, tx, model.HistoryUpdated, map[string]any{"fields": fields}); err != nil {
			return err
		}
		if err := t.changed(ctx, tx); err != nil {
			return err
		}
	}
	for _, tenant := range own {
		if err := t.publish(ctx, tx, tenant, nil); err != nil {
			return err
		}
	}
	if in.AIPolicy.Set {
		return m.SetAIPolicy(ctx, tx, id, *in.AIPolicy.Value)
	}
	return nil
}

// overtaken refuses to overwrite what another person has entered since the
// sender looked. What a machine wrote gives way.
func (in *patchInput) overtaken(ctx context.Context, tx pgx.Tx, t target) error {
	was := in.Was
	if !was.Title.Set && !was.DocDate.Set && !was.CorrespondentName.Set && !was.CategoryID.Set && !was.Lang.Set {
		return nil
	}
	var title, date, sender, category, lang string
	var auto map[string]struct{ Value string }
	if err := tx.QueryRow(ctx, `select title, coalesce(doc_date::text, ''), coalesce(correspondent_name, ''), coalesce(category_id::text, ''), coalesce(lang, ''),
			coalesce((select auto -> 'fields' from document_ingest where document_id = d.id), '{}') from documents d where id = $1`, t.id).
		Scan(&title, &date, &sender, &category, &lang, &auto); err != nil {
		return err
	}
	var bad []string
	for _, f := range []struct {
		name, machine, now, was, next string
		check                         bool
	}{
		{"title", "title", title, text.Line(or(was.Title.Value)), or(in.Title.Value), in.Title.Set && was.Title.Set},
		{"docDate", "date", date, string(or(was.DocDate.Value)), string(or(in.DocDate.Value)), in.DocDate.Set && was.DocDate.Set},
		{"correspondentName", "correspondent", sender, text.Line(or(was.CorrespondentName.Value)), or(in.CorrespondentName.Value), in.CorrespondentName.Set && was.CorrespondentName.Set},
		// People the document is shared with have a category of their own.
		{"categoryId", "category", category, string(or(was.CategoryID.Value)), string(or(in.CategoryID.Value)), in.CategoryID.Set && was.CategoryID.Set && t.owned},
		{"lang", "lang", lang, or(was.Lang.Value), or(in.Lang.Value), in.Lang.Set && was.Lang.Set},
	} {
		if f.check && f.now != f.was && f.now != f.next && f.now != "" && auto[f.machine].Value != f.now {
			bad = append(bad, f.name, "changed")
		}
	}
	if len(bad) > 0 {
		return overtakenBy(bad...)
	}
	return nil
}

func or[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// keepSuggested drops the suggested tags that are not in keep. Filing confirms
// what is left, so a refused tag never shares anything. keep may name confirmed
// tags too: another window may have been faster.
func keepSuggested(ctx context.Context, tx pgx.Tx, t target, keep []model.ID) error {
	var unknown bool
	if err := tx.QueryRow(ctx, `select exists (select unnest($3::uuid[]) except
		select tag_id from document_tags where document_id = $1 and tenant_id = $2)`, t.id, t.tenant, keep).Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return httpx.Invalid("suggestedTagIds", "invalid")
	}
	_, err := tx.Exec(ctx, `delete from document_tags where document_id = $1 and tenant_id = $2 and state = 'suggested'
		and tag_id <> all ($3::uuid[])`, t.id, t.tenant, keep)
	return err
}

// setTags makes tags the confirmed tags of the owner or, with own, of the
// caller on somebody else's document. Then the owner's tags may be in the list,
// since the caller sees them, and stay as they are.
func setTags(ctx context.Context, tx pgx.Tx, t target, own, tags []model.ID) error {
	tenants := own
	if t.owned {
		tenants = []model.ID{t.tenant}
	}
	var unknown bool
	if err := tx.QueryRow(ctx, `select exists (select unnest($1::uuid[]) except select id from tags where tenant_id = any ($2::uuid[])
		except select tag_id from document_tags where document_id = $3 and tenant_id = $4 and not $5::boolean)`,
		tags, tenants, t.id, t.tenant, t.owned).Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return httpx.Invalid("tagIds", "invalid")
	}
	if _, err := tx.Exec(ctx, `delete from document_tags where document_id = $1 and tenant_id = any ($2::uuid[]) and state = 'confirmed'
		and tag_id <> all ($3::uuid[])`, t.id, tenants, tags); err != nil {
		return err
	}
	return addTags(ctx, tx, t, tenants, tags)
}

// changeTags adds and removes single tags, confirmed and suggested ones, and
// leaves alone what another device has done to the others. Whose tags they are
// follows the rule of setTags.
func changeTags(ctx context.Context, tx pgx.Tx, t target, own, add, remove []model.ID) error {
	tenants := own
	if t.owned {
		tenants = []model.ID{t.tenant}
	}
	var unknown bool
	if err := tx.QueryRow(ctx, `select exists (select unnest($1::uuid[]) except select id from tags where tenant_id = any ($2::uuid[]))`,
		add, tenants).Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return httpx.Invalid("addTagIds", "invalid")
	}
	if _, err := tx.Exec(ctx, `delete from document_tags where document_id = $1 and tenant_id = any ($2::uuid[]) and tag_id = any ($3::uuid[])`,
		t.id, tenants, remove); err != nil {
		return err
	}
	return addTags(ctx, tx, t, tenants, add)
}

func addTags(ctx context.Context, tx pgx.Tx, t target, tenants, tags []model.ID) error {
	// What was confirmed before keeps the mark for unfile.
	var fresh []model.ID
	if err := tx.QueryRow(ctx, `select array(select id from tags where id = any ($1::uuid[]) and tenant_id = any ($2::uuid[])
		except select tag_id from document_tags where document_id = $3 and state = 'confirmed')`, tags, tenants, t.id).Scan(&fresh); err != nil {
		return err
	}
	if err := confirmTags(ctx, tx, t.id, fresh); err != nil {
		return err
	}
	if !t.owned {
		return nil
	}
	return settleSuggestions(ctx, tx, t.id)
}

// setCategory sets or clears the category, with own the caller's own one.
func setCategory(ctx context.Context, tx pgx.Tx, t target, own []model.ID, category model.ID) error {
	tenants := own
	if t.owned {
		tenants = []model.ID{t.tenant}
	}
	if category != "" {
		var known bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from categories where id = $1 and tenant_id = any ($2::uuid[]))`, category, tenants).Scan(&known); err != nil {
			return err
		}
		if !known {
			return httpx.Invalid("categoryId", "invalid")
		}
	}
	if t.owned {
		_, err := tx.Exec(ctx, `update documents set category_id = $2::uuid, updated_at = now() where id = $1`, t.id, category)
		return err
	}
	if _, err := tx.Exec(ctx, `delete from document_categories where document_id = $1 and tenant_id = any ($2::uuid[])`, t.id, tenants); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into document_categories (tenant_id, document_id, category_id)
		select tenant_id, $1, id from categories where id = $2::uuid`, t.id, category)
	return err
}
