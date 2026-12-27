package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

// Fields that can be emptied.
const (
	fieldSender   = "sender"
	fieldCategory = "category"
	fieldDate     = "date"
	fieldLanguage = "language"
)

const noteName = "Names may have at most 200 characters."

// englishCategories are the names of the built-in ones, which are stored in German.
var englishCategories = map[string]string{
	"electricity": "Electricity", "heating": "Gas and heating", "water": "Water", "telecom": "Internet and phone", "insurance": "Insurance",
	"housing": "Rent and housing", "craftsmen": "Craftspeople", "health": "Health", "shopping": "Shopping", "tax": "Tax", "other": "Other",
}

// changes are the arguments of change_documents. The new values have names of
// their own, so that no model takes them for filters.
type changes struct {
	Documents  []string `json:"document_ids"`
	Title      string   `json:"new_title"`
	Sender     string   `json:"new_sender"`
	Category   string   `json:"new_category"`
	Date       string   `json:"new_date"`
	Language   string   `json:"new_language"`
	Clear      []string `json:"clear"`
	AddTags    []string `json:"add_tags"`
	RemoveTags []string `json:"remove_tags"`
}

func aboutDocuments(v *Vocabulary, _ Scope) *model.ToolDef {
	return define(ChangeDocuments, "Changes what is known about documents: title, sender, category, date, language and tags. Give only what shall change.", []string{"document_ids"}, object{
		"document_ids": documentsArg(),
		"new_title":    textArg("new title, for one document only"),
		"new_sender":   textArg("new sender, by name; one that does not exist yet is created"),
		"new_category": textArg("new category: one of " + strings.Join(v.categories(), ", ") + ", or the name of another one; one that does not exist yet is created"),
		"new_date":     textArg("new date of the document, YYYY-MM-DD"),
		"new_language": oneOfArg("language of the document", "de", "en"),
		"clear":        object{"type": "array", "items": object{"type": "string", "enum": []string{fieldSender, fieldCategory, fieldDate, fieldLanguage}}, "description": "values to empty"},
		"add_tags":     listArg("names of tags to add; one that does not exist yet is created"),
		"remove_tags":  listArg("names of tags to take away"),
	})
}

// clean returns a note if something makes no sense.
func (a *changes) clean(docs int) string {
	for _, s := range []*string{&a.Title, &a.Sender, &a.Category} {
		if *s = typed(*s); tooLong(*s) {
			return noteName
		}
	}
	for _, list := range []*[]string{&a.AddTags, &a.RemoveTags} {
		var names []string
		for _, s := range *list {
			if s = typed(s); tooLong(s) {
				return noteName
			}
			if s != "" && !hasName(names, s) {
				names = append(names, s)
			}
		}
		*list = names
	}
	for field, value := range map[string]string{fieldSender: a.Sender, fieldCategory: a.Category, fieldDate: a.Date, fieldLanguage: a.Language} {
		if value != "" && slices.Contains(a.Clear, field) {
			return "The same value cannot be set and emptied."
		}
	}
	switch {
	case a.Title != "" && docs > 1:
		return "A title is for one document. Make one call for each."
	case a.Language != "" && a.Language != "de" && a.Language != "en":
		return "new_language must be de or en."
	case slices.ContainsFunc(a.AddTags, func(s string) bool { return hasName(a.RemoveTags, s) }):
		return "The same tag cannot be added and taken away."
	}
	if a.Date != "" {
		if d, err := model.ParseDate(a.Date); err != nil || d < "0001" {
			return noteDates
		}
	}
	return ""
}

func hasName(names []string, name string) bool {
	return slices.ContainsFunc(names, func(s string) bool { return strings.EqualFold(s, name) })
}

// young are names that may have been made up a moment ago, on a document of the
// person alone. They count as words of the model for one more day, or a second
// step would carry them to where others read them.
const young = `created_at > now() - interval '1 day'`

// editing collects the changes. fields are the new values by document, which
// go out in one request for each.
type editing struct {
	*draft
	fields  map[model.ID]object
	changed map[model.ID]bool
	at      map[model.ID]place
	// Documents and lists into which something goes that the model has made up.
	free, lists []model.ID
}

func planDocuments(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a changes
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	docs, note, err := b.targets(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	if note = a.clean(len(docs)); note != "" {
		return Plan{}, note, nil
	}
	e := editing{draft: &draft{Call: c}, fields: map[model.ID]object{}, changed: map[model.ID]bool{}}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if e.at, err = places(ctx, tx, docs); err != nil {
			return err
		}
		if note = e.refused(a, docs); note != "" {
			return nil
		}
		e.title(a, docs)
		if err := e.sender(ctx, tx, a, docs); err != nil {
			return err
		}
		if err := e.category(ctx, tx, a, docs); err != nil {
			return err
		}
		e.dateAndLanguage(a, docs)
		e.patch(docs)
		if note, err = e.removeTags(ctx, tx, a.RemoveTags, docs); err != nil || note != "" {
			return err
		}
		if err := e.addTags(ctx, tx, a.AddTags, docs); err != nil {
			return err
		}
		return e.draft.free(ctx, tx, e.free, e.lists)
	})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	op := "edit"
	if len(e.fields) == 0 {
		op = "tag"
	}
	docs = slices.DeleteFunc(docs, func(d model.Document) bool { return !e.changed[d.ID] })
	return e.plan(op, docs), "", nil
}

// refused gives the note for what the person may not do with these documents.
func (e *editing) refused(a changes, docs []model.Document) string {
	switch {
	case a.Language != "" || slices.Contains(a.Clear, fieldLanguage):
		return closedTo(docs, e.at, true)
	case a.Title+a.Sender+a.Date != "" || slices.Contains(a.Clear, fieldSender) || slices.Contains(a.Clear, fieldDate):
		return closedTo(docs, e.at, false)
	}
	for _, d := range docs {
		if e.at[d.ID].Owned && d.Status == model.StatusPart {
			return closedTo(docs, e.at, true)
		}
	}
	return ""
}

func (e *editing) set(d model.Document, field string, value any) {
	if e.fields[d.ID] == nil {
		e.fields[d.ID] = object{}
	}
	e.fields[d.ID][field], e.changed[d.ID] = value, true
}

// madeUp notes a new tag or category: who reads it depends on whose it is.
func (e *editing) madeUp(g group, docs []model.Document) {
	if g.Owned {
		e.free = append(e.free, idsOf(docs)...)
	} else {
		e.lists = append(e.lists, g.Tenant)
	}
}

func (e *editing) title(a changes, docs []model.Document) {
	if a.Title == "" || a.Title == docs[0].Title {
		return
	}
	e.set(docs[0], "title", a.Title)
	e.free = append(e.free, docs[0].ID)
	e.tell("Titel von "+e.titles(docs)+" wird "+e.quote(a.Title), "The title of "+e.titles(docs)+" becomes "+e.quote(a.Title))
}

// becomes tells the new value and those of before.
func (e *editing) becomes(de, en string, docs []model.Document, where, value string, old []string) {
	was := ""
	slices.Sort(old)
	old = slices.Compact(old)
	if known := slices.DeleteFunc(slices.Clone(old), func(s string) bool { return s == "" }); len(known) > 0 {
		was = e.say(", bisher ", ", until now ") + strings.Join(known[:min(len(known), namedTitles)], ", ")
		if more := len(known) - namedTitles; more > 0 {
			was += e.say(" und "+strconv.Itoa(more)+" andere", " and "+strconv.Itoa(more)+" others")
		}
	}
	if value == "" {
		value = e.say("entfernt", "removed")
		e.tell(de+" von "+e.titles(docs)+" wird"+where+" "+value+was, "The "+en+" of "+e.titles(docs)+" is "+value+where+was)
		return
	}
	e.tell(de+" von "+e.titles(docs)+" wird"+where+" "+value+was, "The "+en+" of "+e.titles(docs)+" becomes "+value+where+was)
}

func (e *editing) sender(ctx context.Context, tx pgx.Tx, a changes, docs []model.Document) error {
	if a.Sender == "" && !slices.Contains(a.Clear, fieldSender) {
		return nil
	}
	for _, g := range groups(docs, e.at) {
		name, fresh, recent := a.Sender, false, false
		// The list of somebody else is not the person's to know.
		if name != "" && g.Owned {
			err := tx.QueryRow(ctx, `select name, `+young+` from correspondents where tenant_id = $1 and lower(name) = lower($2)`, g.Tenant, name).Scan(&name, &recent)
			if fresh = errors.Is(err, pgx.ErrNoRows); err != nil && !fresh {
				return err
			}
		}
		var next []model.Document
		var old []string
		for _, d := range g.docs {
			was := senderOf(d)
			if was == name {
				continue
			}
			e.set(d, "correspondentName", orNull(name))
			next = append(next, d)
			if was != "" {
				old = append(old, e.quote(was))
			}
		}
		if len(next) == 0 {
			continue
		}
		if name != "" && (fresh || recent || !g.Owned) {
			e.free = append(e.free, idsOf(next)...)
		}
		value := ""
		if name != "" {
			value = e.quote(name)
		}
		if fresh {
			value += e.say(" (neu angelegt)", " (newly created)")
		}
		e.becomes("Absender", "sender", next, "", value, old)
	}
	return nil
}

func senderOf(d model.Document) string {
	if d.Correspondent == nil {
		return ""
	}
	return d.Correspondent.Name
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (e *editing) categoryName(name string, key *string) string {
	if key != nil && englishCategories[*key] != "" {
		return e.quote(e.say(name, englishCategories[*key]))
	}
	return e.quote(name)
}

func (e *editing) category(ctx context.Context, tx pgx.Tx, a changes, docs []model.Document) error {
	if a.Category == "" && !slices.Contains(a.Clear, fieldCategory) {
		return nil
	}
	wanted := a.Category
	for key, name := range englishCategories {
		if strings.EqualFold(name, wanted) {
			wanted = key
		}
	}
	for _, g := range groups(docs, e.at) {
		var id model.ID
		value, recent := "", false
		if a.Category != "" {
			var name string
			var key *string
			err := tx.QueryRow(ctx, `select id, name, key, key is null and `+young+` from categories where tenant_id = $1 and (key = lower($2) or lower(name) in (lower($2), lower($3)))
				order by lower(name) = lower($3) desc, id limit 1`, g.Tenant, wanted, a.Category).Scan(&id, &name, &key, &recent)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				value = e.quote(a.Category) + e.say(" (neu angelegt)", " (newly created)")
			case err != nil:
				return err
			default:
				value = e.categoryName(name, key)
			}
		}
		var next []model.Document
		var old []string
		for _, d := range g.docs {
			was := e.categoryOf(d)
			if a.Category != "" && id != "" && was == id || a.Category == "" && was == "" {
				continue
			}
			next = append(next, d)
			if d.Category != nil {
				old = append(old, e.categoryName(d.Category.Name, d.Category.Key))
			}
		}
		if len(next) == 0 {
			continue
		}
		if a.Category != "" && (id == "" || recent) {
			e.madeUp(g, next)
		}
		if a.Category != "" && id == "" {
			id = madeID(e.do(request("POST", "/categories", object{"tenantId": g.Tenant, "name": a.Category}), nil))
		}
		for _, d := range next {
			e.set(d, "categoryId", orNull(string(id)))
		}
		e.becomes("Kategorie", "category", next, g.where(e.Call), value, old)
	}
	return nil
}

// categoryOf is the one that the person can change.
func (e *editing) categoryOf(d model.Document) model.ID {
	p := e.at[d.ID]
	if p.Owned && d.Category != nil && d.Category.ID != nil {
		return *d.Category.ID
	}
	if !p.Owned && p.Category != nil {
		return *p.Category
	}
	return ""
}

func (e *editing) dateAndLanguage(a changes, docs []model.Document) {
	if a.Date != "" || slices.Contains(a.Clear, fieldDate) {
		var next []model.Document
		var old []string
		for _, d := range docs {
			if dateOf(d) == model.Date(a.Date) {
				continue
			}
			e.set(d, "docDate", orNull(a.Date))
			next = append(next, d)
			if d.DocDate != nil {
				old = append(old, e.day(*d.DocDate))
			}
		}
		if len(next) > 0 {
			value := ""
			if a.Date != "" {
				value = e.day(model.Date(a.Date))
			}
			e.becomes("Datum", "date", next, "", value, old)
		}
	}
	if a.Language != "" || slices.Contains(a.Clear, fieldLanguage) {
		var next []model.Document
		var old []string
		for _, d := range docs {
			if languageOf(d) == a.Language {
				continue
			}
			e.set(d, "lang", orNull(a.Language))
			next, old = append(next, d), append(old, e.language(languageOf(d)))
		}
		if len(next) > 0 {
			e.becomes("Sprache", "language", next, "", e.language(a.Language), old)
		}
	}
}

func dateOf(d model.Document) model.Date {
	if d.DocDate == nil {
		return ""
	}
	return *d.DocDate
}

func languageOf(d model.Document) string {
	if d.Lang == nil {
		return ""
	}
	return *d.Lang
}

func (e *editing) language(s string) string {
	switch s {
	case "de":
		return e.say("Deutsch", "German")
	case "en":
		return e.say("Englisch", "English")
	}
	return s
}

// patch makes the requests for the fields. Each says what was there before, so
// that a value of somebody else is not overwritten, and neither by the undo.
func (e *editing) patch(docs []model.Document) {
	for _, d := range docs {
		body := e.fields[d.ID]
		if body == nil {
			continue
		}
		before := object{"title": d.Title, "docDate": orNull(string(dateOf(d))), "correspondentName": orNull(senderOf(d)), "categoryId": orNull(string(e.categoryOf(d))), "lang": orNull(languageOf(d))}
		old, was := object{}, object{}
		for field := range body {
			old[field] = before[field]
			was[field] = before[field]
		}
		next := object{"was": was}
		for field, value := range body {
			next[field] = value
		}
		path := "/documents/" + string(d.ID)
		e.do(request("PATCH", path, next), func(answer []byte) ([]app.Request, error) {
			var now model.Document
			if err := json.Unmarshal(answer, &now); err != nil {
				return nil, err
			}
			category := any(nil)
			if now.Category != nil {
				category = now.Category.ID
			}
			after := object{"title": now.Title, "docDate": now.DocDate, "correspondentName": orNull(senderOf(now)), "categoryId": category, "lang": now.Lang}
			back, was := object{}, object{}
			for field, value := range old {
				back[field] = value
				was[field] = after[field]
			}
			back["was"] = was
			return []app.Request{request("PATCH", path, back)}, nil
		})
	}
}

// tagging makes a request that adds or removes a tag, and its undo, which
// touches only the documents of back that were really changed.
func (d *draft) tagging(action, opposite string, tag model.ID, docs, back []model.Document) {
	d.do(bulk(idsOf(docs), action, object{"tagIds": []model.ID{tag}}), func(answer []byte) ([]app.Request, error) {
		done, err := doneOf(answer)
		if err != nil {
			return nil, err
		}
		ids := slices.DeleteFunc(idsOf(back), func(id model.ID) bool { return !slices.Contains(done, id) })
		if len(ids) == 0 {
			return nil, nil
		}
		return []app.Request{bulk(ids, opposite, object{"tagIds": []model.ID{tag}})}, nil
	})
}

func (e *editing) removeTags(ctx context.Context, tx pgx.Tx, names []string, docs []model.Document) (note string, err error) {
	for _, name := range names {
		type having struct {
			tag             model.Tag
			docs, confirmed []model.Document
			group           group
		}
		var all []having
		theirs := false
		for _, g := range groups(docs, e.at) {
			for _, d := range g.docs {
				for i, t := range slices.Concat(d.Tags, d.SuggestedTags) {
					if !strings.EqualFold(typed(t.Name), name) {
						continue
					}
					if !slices.Contains(e.at[d.ID].Lists, t.TenantID) {
						theirs = true
						continue
					}
					n := slices.IndexFunc(all, func(h having) bool { return h.tag.ID == t.ID })
					if n < 0 {
						n, all = len(all), append(all, having{tag: t, group: g})
					}
					all[n].docs = append(all[n].docs, d)
					if i < len(d.Tags) {
						all[n].confirmed = append(all[n].confirmed, d)
					}
				}
			}
		}
		switch {
		case len(all) == 0 && theirs:
			return "This tag belongs to the owner of the document, and only they can take it away.", nil
		case len(all) == 0:
			return "None of these documents has one of the tags to take away.", nil
		}
		for _, h := range all {
			e.tell(e.titles(h.docs)+e.each(h.docs, " verliert", " verlieren")+h.group.where(e.Call)+" das Tag "+e.quote(h.tag.Name),
				e.titles(h.docs)+e.each(h.docs, " loses", " lose")+" the tag "+e.quote(h.tag.Name)+h.group.where(e.Call))
			if h.group.Owned && len(h.confirmed) > 0 {
				_, with, err := SharesOfTag(ctx, tx, h.confirmed[0].ID, h.tag.Name, false)
				if err != nil {
					return "", err
				}
				e.unshared(with)
			}
			for _, d := range h.docs {
				e.changed[d.ID] = true
			}
			// A suggestion that is refused cannot be made again.
			e.tagging("removeTags", "addTags", h.tag.ID, h.docs, h.confirmed)
		}
	}
	return "", nil
}

func (d *draft) unshared(with []string) {
	if len(with) == 0 {
		return
	}
	d.reach = max(d.reach, ReachWide)
	d.tell("Damit endet die Freigabe über dieses Tag für: "+d.quotes(with), "This ends the sharing by this tag with: "+d.quotes(with))
}

func (e *editing) addTags(ctx context.Context, tx pgx.Tx, names []string, docs []model.Document) error {
	for _, name := range names {
		for _, g := range groups(docs, e.at) {
			var id model.ID
			shown, recent := name, false
			err := tx.QueryRow(ctx, `select id, name, `+young+` from tags where tenant_id = $1 and lower(name) = lower($2)`, g.Tenant, name).Scan(&id, &shown, &recent)
			created := errors.Is(err, pgx.ErrNoRows)
			if err != nil && !created {
				return err
			}
			fresh := slices.DeleteFunc(slices.Clone(g.docs), func(d model.Document) bool {
				return slices.ContainsFunc(d.Tags, func(t model.Tag) bool { return t.ID == id })
			})
			if len(fresh) == 0 {
				continue
			}
			e.tell(e.titles(fresh)+e.each(fresh, " bekommt", " bekommen")+g.where(e.Call)+e.newOr(created, " das neue Tag ", " das Tag ")+e.quote(shown),
				e.titles(fresh)+e.each(fresh, " gets", " get")+e.newOr(created, " the new tag ", " the tag ")+e.quote(shown)+g.where(e.Call))
			if created || recent {
				e.madeUp(g, fresh)
			}
			if created {
				// It stays when this is undone: by then other documents may have it.
				id = madeID(e.do(request("POST", "/tags", object{"tenantId": g.Tenant, "name": name}), nil))
			} else if err := e.shared(ctx, tx, fresh, id, shown); err != nil {
				return err
			}
			e.tagging("addTags", "removeTags", id, fresh, fresh)
			for _, d := range fresh {
				e.changed[d.ID] = true
			}
		}
	}
	return nil
}

func (e *editing) newOr(created bool, yes, no string) string {
	if created {
		return yes
	}
	return no
}

// shared tells who gets to see documents of one owner by a tag.
func (e *editing) shared(ctx context.Context, tx pgx.Tx, docs []model.Document, id model.ID, tag string) error {
	_, with, err := SharesOfTag(ctx, tx, docs[0].ID, tag, false)
	if err != nil || len(with) == 0 {
		return err
	}
	rows, err := tx.Query(ctx, `select target_tenant, permission from shares where tag_id = $1 and revoked_at is null`, id)
	if err != nil {
		return err
	}
	seen, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (s sight, err error) {
		return s, r.Scan(&s.Tenant, &s.Right)
	})
	if err != nil {
		return err
	}
	facts, err := sights(ctx, tx, seen)
	if err != nil {
		return err
	}
	e.reach, e.facts = ReachAsk, append(e.facts, facts...)
	e.tell(e.each(docs, "Damit wird das Dokument geteilt mit: ", "Damit werden die Dokumente geteilt mit: ")+e.quotes(with),
		e.each(docs, "This shares the document with: ", "This shares the documents with: ")+e.quotes(with))
	return nil
}
