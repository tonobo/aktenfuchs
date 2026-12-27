package tools

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

const (
	opFile   = "file"
	opUnfile = "unfile"

	// filedTags are the suggested tags that filing sets. As in package documents:
	// one that would let somebody in, or let them do more, stays a suggestion.
	filedTags = `select distinct t.name from document_tags dt join documents d on d.id = dt.document_id and d.tenant_id = dt.tenant_id join tags t on t.id = dt.tag_id
		where d.id = any ($1::uuid[]) and dt.state = 'suggested' and not exists (
			select 1 from shares s where s.tag_id = dt.tag_id and s.owner_tenant = dt.tenant_id and s.revoked_at is null and not exists (
				select 1 from document_grants g where g.document_id = dt.document_id and g.target_tenant = s.target_tenant and g.permission in (s.permission, 'edit')))
		order by t.name`
	unfiledTags = `select distinct t.name from document_tags dt join documents d on d.id = dt.document_id and d.tenant_id = dt.tenant_id join tags t on t.id = dt.tag_id
		where d.id = any ($1::uuid[]) and dt.confirmed_by_filing order by t.name`
	// sharedSince are tags that filing has set and that share by now.
	sharedSince = `select dt.document_id, dt.tag_id, coalesce(o.name, '') from document_tags dt join documents d on d.id = dt.document_id and d.tenant_id = dt.tenant_id
		join shares s on s.tag_id = dt.tag_id and s.owner_tenant = dt.tenant_id and s.revoked_at is null
		left join app_directory() o on o.id = s.target_tenant
		where d.id = any ($1::uuid[]) and dt.confirmed_by_filing order by 3, 1, 2`
	// The address goes into Facts, but not in words: it can hold a secret.
	hooked = `select 'webhook ' || h.id || ' ' || h.address from app_hooks_of($1::uuid[]) h order by h.id`
)

func aboutFiling(*Vocabulary, Scope) *model.ToolDef {
	return define(FileDocuments, "Moves documents from the inbox to the archive (file), or back to the inbox (unfile).", []string{"document_ids", "action"}, object{
		"document_ids": documentsArg(),
		"action":       oneOfArg("what to do", opFile, opUnfile),
	})
}

func planFiling(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a struct {
		Documents []string `json:"document_ids"`
		Action    string   `json:"action"`
	}
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if a.Action != opFile && a.Action != opUnfile {
		return Plan{}, noteAction(opFile, opUnfile), nil
	}
	docs, note, err := b.targets(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	d := draft{Call: c}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		at, err := places(ctx, tx, docs)
		if err != nil {
			return err
		}
		if note = closedTo(docs, at, true); note != "" {
			return nil
		}
		if slices.ContainsFunc(docs, func(d model.Document) bool { return d.Status == model.StatusProcessing }) {
			note = "At least one of these documents is still being read. Try again later."
			return nil
		}
		from := model.StatusInbox
		if a.Action == opUnfile {
			from = model.StatusFiled
		}
		docs = slices.DeleteFunc(docs, func(d model.Document) bool { return d.Status != from })
		switch {
		case len(docs) == 0:
			return nil
		case a.Action == opFile:
			return d.file(ctx, tx, docs)
		}
		return d.unfile(ctx, tx, docs)
	})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	return d.plan(a.Action, docs), "", nil
}

func (d *draft) file(ctx context.Context, tx pgx.Tx, docs []model.Document) error {
	d.tell(d.titles(docs)+d.each(docs, " wird abgelegt", " werden abgelegt"), d.titles(docs)+d.each(docs, " is filed", " are filed"))
	tags, err := names(ctx, tx, filedTags, docs)
	if err != nil {
		return err
	}
	if len(tags) > 0 {
		d.tell("Vorgeschlagene Tags werden übernommen: "+d.quotes(tags), "Suggested tags are accepted: "+d.quotes(tags))
	}
	hooks, err := names(ctx, tx, hooked, docs)
	if err != nil {
		return err
	}
	if len(hooks) > 0 {
		d.facts = append(d.facts, hooks...)
		d.reach = ReachWide // the person has set the address up themselves, for this
		d.tell("Titel, Absender, Tags und Werte gehen dabei an die Adresse, die als Webhook eingerichtet ist. Das lässt sich nicht zurückholen",
			"Title, sender, tags and values go to the address that is set up as a webhook. That cannot be taken back")
	}
	d.do(bulk(idsOf(docs), opFile, nil), func(answer []byte) (out []app.Request, err error) {
		done, err := doneOf(answer)
		for _, id := range done {
			out = append(out, request("POST", "/documents/"+string(id)+"/unfile", nil))
		}
		return out, err
	})
	return nil
}

func (d *draft) unfile(ctx context.Context, tx pgx.Tx, docs []model.Document) error {
	d.tell(d.titles(docs)+d.each(docs, " kommt", " kommen")+" zurück in den Eingang", d.titles(docs)+d.each(docs, " goes", " go")+" back to the inbox")
	tags, err := names(ctx, tx, unfiledTags, docs)
	if err != nil {
		return err
	}
	if len(tags) > 0 {
		d.tell("Tags vom Ablegen sind dann wieder Vorschläge: "+d.quotes(tags), "Tags that came with filing are suggestions again: "+d.quotes(tags))
	}
	rows, err := tx.Query(ctx, sharedSince, idsOf(docs))
	if err != nil {
		return err
	}
	var with []string
	sharing := map[model.ID][]model.ID{} // tags by document
	var id, tag model.ID
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &tag, &name}, func() error {
		if with = append(with, name); !slices.Contains(sharing[id], tag) {
			sharing[id] = append(sharing[id], tag)
		}
		return nil
	}); err != nil {
		return err
	}
	if with = slices.Compact(with); len(with) > 0 {
		d.reach = ReachWide
		d.tell("Damit endet die Freigabe über diese Tags für: "+d.quotes(with), "This ends the sharing by these tags with: "+d.quotes(with))
	}
	for _, doc := range docs {
		d.do(request("POST", "/documents/"+string(doc.ID)+"/unfile", nil), func([]byte) ([]app.Request, error) {
			back := []app.Request{request("POST", "/documents/"+string(doc.ID)+"/file", nil)}
			if tags := sharing[doc.ID]; len(tags) > 0 { // filing alone does not share
				back = append(back, bulk([]model.ID{doc.ID}, "addTags", object{"tagIds": tags}))
			}
			return back, nil
		})
	}
	return nil
}

func names(ctx context.Context, tx pgx.Tx, sql string, docs []model.Document) ([]string, error) {
	rows, err := tx.Query(ctx, sql, idsOf(docs))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
