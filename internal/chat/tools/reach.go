package tools

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// The trash, sharing and new owners, and what the AI may read.
var (
	reachTools = []changeTool{
		{RemoveDocuments, aboutRemove, planRemove},
		{ShareDocuments, aboutShare, planShare},
		{ProcessDocuments, aboutProcess, planProcess},
	}
	reachLooks = []lookTool{{ListTrash, aboutTrash, lookTrash}}
)

func aboutRemove(*Vocabulary, Scope) *model.ToolDef {
	return define(RemoveDocuments, "Puts documents into the trash, takes them out again, or deletes for good what lies there already.", []string{"action", "document_ids"}, object{
		"action":       oneOfArg("trash; restore from the trash; delete for good, only from the trash and only if the person wants exactly that", "trash", "restore", "delete"),
		"document_ids": documentsArg(),
	})
}

func planRemove(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a struct {
		Action    string   `json:"action"`
		Documents []string `json:"document_ids"`
	}
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	switch a.Action {
	case "trash":
		return b.planTrash(ctx, c, a.Documents)
	case "restore":
		return b.planRestore(ctx, c, a.Documents)
	case "delete":
		return b.planDelete(ctx, c, a.Documents)
	}
	return Plan{}, noteAction("trash", "restore", "delete"), nil
}

func (b *Box) planTrash(ctx context.Context, c Call, ids []string) (Plan, string, error) {
	docs, note, err := b.reachOwn(ctx, c.Scope, ids)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	offers, err := b.reachOffers(ctx, idsOf(docs))
	if err != nil {
		return Plan{}, "", err
	}
	p := Plan{Op: "trash", Reach: ReachWide, Documents: idsOf(docs), Calls: []app.Request{bulk(idsOf(docs), "trash", nil)}, Undo: reachUndoBulk("restore", nil)}
	parts := []string{c.titles(docs) + reachCount(docs, c.say(" kommt in den Papierkorb.", " goes to the trash."), c.say(" kommen in den Papierkorb.", " go to the trash."))}
	if names := viaNames(docs); len(names) > 0 {
		parts = append(parts, reachCount(docs, c.say("Solange sehen es nicht mehr: ", "Until it is restored, no longer visible to: "), c.say("Solange sehen sie nicht mehr: ", "Until they are restored, no longer visible to: "))+c.reachNames(names)+".")
	}
	if len(offers) > 0 {
		parts = append(parts, c.offersEnd(offers, true)+".")
	}
	p.Summary = strings.Join(parts, " ")
	return p, "", nil
}

func (b *Box) planRestore(ctx context.Context, c Call, ids []string) (Plan, string, error) {
	docs, note, err := b.reachThrown(ctx, c.Scope, ids)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	p := Plan{Op: "restore", Reach: ReachWide, Documents: idsOf(docs), Calls: []app.Request{bulk(idsOf(docs), "restore", nil)}, Undo: reachUndoBulk("trash", nil)}
	parts := []string{c.titles(docs) + reachCount(docs, c.say(" kommt aus dem Papierkorb zurück.", " comes back from the trash."), c.say(" kommen aus dem Papierkorb zurück.", " come back from the trash."))}
	if names := viaNames(docs); len(names) > 0 {
		// The trash has hidden them from these people.
		p.Reach = ReachAsk
		people, err := b.reachPeople(ctx, viaTargets(docs))
		if err != nil {
			return Plan{}, "", err
		}
		parts = append(parts, reachCount(docs, c.say("Danach sehen es auch wieder: ", "Visible again for: "), c.say("Danach sehen sie auch wieder: ", "Visible again for: "))+c.reachNames(names)+".")
		for _, x := range people {
			parts = append(parts, c.audience(x)...)
		}
		seen, err := b.granted(ctx, idsOf(docs)...)
		if err != nil {
			return Plan{}, "", err
		}
		if p.Facts, err = b.sights(ctx, seen...); err != nil {
			return Plan{}, "", err
		}
	}
	p.Summary = strings.Join(parts, " ")
	return p, "", nil
}

func (b *Box) planDelete(ctx context.Context, c Call, ids []string) (Plan, string, error) {
	docs, note, err := b.reachThrown(ctx, c.Scope, ids)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	var parts, copies bool
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce(bool_or(not part_copy), false), coalesce(bool_or(part_copy), false) from documents where part_of = any ($1::uuid[])`, idsOf(docs)).Scan(&parts, &copies)
	}); err != nil {
		return Plan{}, "", err
	}
	p := Plan{Op: "delete", Reach: ReachAsk, Documents: idsOf(docs), Calls: []app.Request{bulk(idsOf(docs), "deletePermanently", nil)}}
	text := []string{c.titles(docs) + reachCount(docs,
		c.say(" wird mit Datei, Text und Freigaben endgültig gelöscht.", " is deleted for good, with its file, text and shares."),
		c.say(" werden mit Dateien, Texten und Freigaben endgültig gelöscht.", " are deleted for good, with their files, texts and shares."))}
	if parts {
		text = append(text, c.say("Zusammengefügte Dokumente darin kommen einzeln in den Papierkorb.", "Documents that were joined go to the trash one by one."))
	}
	if copies {
		text = append(text, c.say("Duplikate davon kommen in den Papierkorb.", "The duplicates go to the trash."))
	}
	text = append(text, reachCount(docs, c.say("Das lässt sich nicht rückgängig machen, nichts bringt es zurück.", "This cannot be undone, nothing brings it back."),
		c.say("Das lässt sich nicht rückgängig machen, nichts bringt sie zurück.", "This cannot be undone, nothing brings them back.")))
	p.Summary = strings.Join(text, " ")
	return p, "", nil
}

func aboutProcess(*Vocabulary, Scope) *model.ToolDef {
	return define(ProcessDocuments, "Reads documents again from their files, or closes them to the AI.", []string{"action", "document_ids"}, object{
		"action": oneOfArg("read_again recognizes the text and the values anew, which costs money for each page; ai_off means that no AI may read them, and that they are gone from this chat",
			"read_again", "ai_off"),
		"document_ids": documentsArg(),
	})
}

func planProcess(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a struct {
		Action    string   `json:"action"`
		Documents []string `json:"document_ids"`
	}
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if a.Action != "read_again" && a.Action != "ai_off" {
		return Plan{}, noteAction("read_again", "ai_off") + " Only the person can let the AI read a document again, on its page.", nil
	}
	docs, note, err := b.reachOwn(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	p := Plan{Op: a.Action, Documents: idsOf(docs)}
	if a.Action == "read_again" {
		p.Reach, p.Calls = ReachWide, []app.Request{bulk(p.Documents, "reprocess", nil)}
		p.Summary = c.titles(docs) + reachCount(docs, c.say(" wird neu gelesen.", " is read again."), c.say(" werden neu gelesen.", " are read again.")) +
			c.say(" Das kostet Geld für jede Seite und lässt sich nicht rückgängig machen.", " This costs money for each page and cannot be undone.")
		return p, "", nil
	}
	p.Reach, p.Calls = ReachAsk, []app.Request{bulk(p.Documents, "aiPolicy", object{"aiPolicy": model.AINone})}
	p.Undo = reachUndoBulk("aiPolicy", object{"aiPolicy": model.AIStandard})
	p.Summary = c.say("Keine KI darf danach mehr lesen: ", "No AI may read any more: ") + c.titles(docs) + "." +
		reachCount(docs, c.say(" Ich sehe es dann nicht mehr", " I cannot see it any more then"), c.say(" Ich sehe sie dann nicht mehr", " I cannot see them any more then")) +
		c.say(", auch nicht in diesem Chat. „Rückgängig“ erlaubt es wieder und sendet den Inhalt erneut an die KI.",
			", not in this chat either. Undo allows it again and sends the content to the AI once more.")
	return p, "", nil
}

// reachUndoBulk does something with those documents that a bulk action has changed.
func reachUndoBulk(action string, more object) func([][]byte) ([]app.Request, error) {
	return func(answers [][]byte) ([]app.Request, error) {
		done, err := doneOf(answers[0])
		if err != nil || len(done) == 0 {
			return nil, err
		}
		return []app.Request{bulk(done, action, more)}, nil
	}
}

func aboutTrash(_ *Vocabulary, s Scope) *model.ToolDef {
	if s.OneDocument {
		return nil
	}
	return define(ListTrash, "Lists the documents in the trash, those thrown away last first.", []string{}, object{
		"page": object{"type": "integer", "minimum": 1, "description": "page of the list, default 1"},
	})
}

func lookTrash(ctx context.Context, b *Box, c Call) (Output, error) {
	if c.Scope.OneDocument {
		return Output{Note: noteUnavailable}, nil
	}
	var a struct {
		Page int `json:"page"`
	}
	if !into(c, &a) {
		return invalid(noteInvalid), nil
	}
	f := model.DocumentFilter{Status: model.StatusTrashed, Tenant: c.Scope.Tenant, AI: model.AIStandard, ForAI: true, AIClosed: c.Scope.Closed}
	page := min(max(a.Page, 1), lastPage)
	var ids []model.ID
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		// One more than fits says whether there is another page.
		rows, err := tx.Query(ctx, `select d.id from documents d where `+db.DocumentWhere(f, &args)+` order by d.trashed_at desc nulls last, d.id limit `+args.Add(listLimit+1)+` offset `+args.Add((page-1)*listLimit), args...)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return err
	}); err != nil {
		return Output{}, err
	}
	out := Output{Trash: true}
	if len(ids) > listLimit {
		ids, out.Note = ids[:listLimit], "There are more. Go on with page "+strconv.Itoa(page+1)+"."
	}
	docs, err := b.App.Services.Documents().ByIDs(ctx, ids)
	for _, d := range docs {
		out.Items = append(out.Items, b.item(ctx, d))
	}
	return out, err
}

// reachOwn loads documents that the person may give away, close or remove.
func (b *Box) reachOwn(ctx context.Context, s Scope, ids []string) ([]model.Document, string, error) {
	docs, note, err := b.targets(ctx, s, ids)
	if err != nil || note != "" {
		return nil, note, err
	}
	return docs, notOwn(ctx, docs), nil
}

func (b *Box) reachThrown(ctx context.Context, s Scope, ids []string) ([]model.Document, string, error) {
	docs, note, err := b.trashed(ctx, s, ids)
	if err != nil {
		return nil, "", err
	}
	if note != "" {
		return nil, note + " This works only with documents in the trash.", nil
	}
	return docs, notOwn(ctx, docs), nil
}

// notOwn names the documents by which an action would fail, so that the model
// can leave them out.
func notOwn(ctx context.Context, docs []model.Document) string {
	actor, _ := tenancy.For(ctx)
	if foreign := reachIDs(docs, func(d model.Document) bool { return !actor.CanEdit(d.TenantID) }); foreign != "" {
		return "Only the owner can do that. Leave out these documents: " + foreign + "."
	}
	if parts := reachIDs(docs, func(d model.Document) bool { return d.Status == model.StatusPart }); parts != "" {
		return "These documents are parts of another one and cannot be changed alone. Leave them out: " + parts + "."
	}
	return ""
}

func reachIDs(docs []model.Document, which func(model.Document) bool) string {
	var out []string
	for _, d := range docs {
		if which(d) {
			out = append(out, string(d.ID))
		}
	}
	return strings.Join(out, ", ")
}

func reachCount(docs []model.Document, one, many string) string {
	if len(docs) == 1 {
		return one
	}
	return many
}

func viaTargets(docs []model.Document) (ids []model.ID) {
	for _, d := range docs {
		for _, v := range d.Access.SharedVia {
			if !slices.Contains(ids, v.TargetTenantID) {
				ids = append(ids, v.TargetTenantID)
			}
		}
	}
	return ids
}

func viaNames(docs []model.Document) (names []string) {
	for _, d := range docs {
		for _, v := range d.Access.SharedVia {
			names = append(names, v.TargetName)
		}
	}
	return names
}
