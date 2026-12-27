package tools

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	maxPapers = 100 // documents of a join, and pieces of a split; as the routes have it

	opMerge = "merge"
	opSplit = "split"
	opPages = "pages"
	opApart = "apart"

	noteOneDocument = "Name exactly one document for this action."
	noteNotYours    = "Only somebody who may edit the archive that the document belongs to can do that."
)

// Pages and stacks, and what aktenfuchs has proposed itself.
var (
	paperTools = []changeTool{{ArrangePages, aboutPages, planPages}, {AnswerProposal, aboutAnswer, planAnswer}}
	paperLooks = []lookTool{{ListProposals, aboutProposals, listProposals}}
)

func aboutPages(_ *Vocabulary, s Scope) *model.ToolDef {
	about := "Joins documents to one, or changes the pages of one. merge: several documents become one, in the given order. "
	if s.OneDocument {
		about = "Changes the pages of the document. "
	}
	number := func(about string) object { return object{"type": "integer", "minimum": 1, "description": about} }
	list := func(about string, required []string, properties object) object {
		return object{"type": "array", "description": about, "items": object{"type": "object", "properties": properties, "required": required, "additionalProperties": false}}
	}
	return define(ArrangePages, about+"split: ranges of pages become new documents, and the document stays. pages: turns or removes pages; they cannot be put in another order. "+
		"apart: takes a document that was joined from others apart again. Page numbers are those of get_document.", []string{"action", "document_ids"}, object{
		"action":       oneOfArg("what to do", pageActions(s)...),
		"document_ids": documentsArg(),
		"ranges": list("for split: the pages of each new document, in order", []string{"from", "to"}, object{
			"from": number("first page"), "to": number("last page")}),
		"turn": list("for pages: the pages to turn", []string{"page", "degrees"}, object{
			"page": number("page"), "degrees": object{"type": "integer", "enum": []int{90, 180, 270}, "description": "clockwise"}}),
		"remove": object{"type": "array", "items": object{"type": "integer", "minimum": 1}, "description": "for pages: the pages to remove, only if the person wants that"},
	})
}

func pageActions(s Scope) []string {
	if s.OneDocument { // there is nothing to join it with
		return []string{opSplit, opPages, opApart}
	}
	return []string{opMerge, opSplit, opPages, opApart}
}

type pageRange struct {
	From int `json:"from"`
	To   int `json:"to"`
}

type pageTurn struct {
	Page    int `json:"page"`
	Degrees int `json:"degrees"`
}

func planPages(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a struct {
		Action    string      `json:"action"`
		Documents []string    `json:"document_ids"`
		Ranges    []pageRange `json:"ranges"`
		Turn      []pageTurn  `json:"turn"`
		Remove    []int       `json:"remove"`
	}
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if actions := pageActions(c.Scope); !slices.Contains(actions, a.Action) {
		return Plan{}, noteAction(actions...), nil
	}
	docs, note, err := b.targets(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	if note := arrangeable(ctx, docs); note != "" {
		return Plan{}, note, nil
	}
	if a.Action == opMerge {
		return b.merge(ctx, c, docs)
	}
	if len(docs) != 1 {
		return Plan{}, noteOneDocument, nil
	}
	switch a.Action {
	case opSplit:
		return b.split(ctx, c, docs[0], a.Ranges)
	case opPages:
		version, fact, err := b.versionFact(ctx, docs[0].ID)
		if err != nil {
			return Plan{}, "", err
		}
		p, note := turnPages(c, docs[0], version, a.Turn, a.Remove)
		p.Facts = []string{fact}
		return p, note, nil
	}
	return b.apart(ctx, c, docs[0], opApart, documentPath(docs[0].ID, "apart"))
}

func documentPath(id model.ID, action string) string {
	return "/documents/" + string(id) + "/" + action
}

// arrangeable says why the routes would refuse these documents.
func arrangeable(ctx context.Context, docs []model.Document) string {
	actor, _ := tenancy.For(ctx)
	for _, d := range docs {
		switch {
		case !actor.CanEdit(d.TenantID):
			return noteNotYours
		case d.Status == model.StatusPart:
			return "One of these documents cannot be changed by itself."
		}
	}
	return ""
}

func (b *Box) merge(ctx context.Context, c Call, docs []model.Document) (Plan, string, error) {
	if note := joinable(docs); note != "" {
		return Plan{}, note, nil
	}
	p := Plan{Op: opMerge, Reach: ReachWide, Documents: idsOf(docs), Calls: []app.Request{request("POST", "/documents/merge", object{"ids": idsOf(docs)})}}
	p.Summary, p.Made = joinText(c, docs), madeIn
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		made := madeIn(answers)
		if len(made) != 1 {
			return nil, nil
		}
		return []app.Request{request("POST", documentPath(made[0], "apart"), nil)}, nil
	}
	return b.endOffers(ctx, c, p, docs)
}

// madeIn reads the ids of new documents from the only answer of a plan.
func madeIn(answers [][]byte) []model.ID {
	var made struct {
		ID  model.ID   `json:"id"`
		IDs []model.ID `json:"ids"`
	}
	if len(answers) == 0 || json.Unmarshal(answers[0], &made) != nil {
		return nil
	}
	if made.ID != "" {
		return []model.ID{made.ID}
	}
	return made.IDs
}

func joinable(docs []model.Document) string {
	switch {
	case len(docs) < 2:
		return "Name two or more documents to join."
	case len(docs) > maxPapers:
		return "At most " + strconv.Itoa(maxPapers) + " documents can be joined."
	}
	for _, d := range docs {
		switch {
		case d.TenantID != docs[0].TenantID:
			return "Only documents of the same owner can be joined."
		case d.Status != model.StatusInbox && d.Status != model.StatusFiled:
			return "One of the documents is still being read. Try again later."
		}
	}
	return ""
}

// joinText tells the order, so it names all of them.
func joinText(c Call, docs []model.Document) string {
	names := make([]string, len(docs))
	for i, d := range docs {
		names[i] = c.quote(d.Title)
	}
	s := c.say(c.and(names)+" werden in dieser Reihenfolge zu einem Dokument zusammengefügt. Die einzelnen bleiben dahinter erhalten.",
		c.and(names)+" become one document, in this order. The single ones are kept behind it.")
	if slices.ContainsFunc(docs, shared) {
		s += c.say(" Wer alle davon sieht, sieht auch das Ganze; wer nur einzelne sieht, sieht weiter nur diese.",
			" Whoever sees all of them sees the whole, too; whoever sees only some goes on seeing only those.")
	}
	return s
}

func shared(d model.Document) bool { return len(d.Access.SharedVia) > 0 }

// endOffers is for what withdraws open handovers of the documents. Nothing
// brings an offer back.
func (b *Box) endOffers(ctx context.Context, c Call, p Plan, docs []model.Document) (Plan, string, error) {
	var ids []model.ID
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce(array_agg(document_id), '{}') from handovers where document_id = any ($1::uuid[]) and state = 'open'`, idsOf(docs)).Scan(&ids)
	}); err != nil {
		return Plan{}, "", err
	}
	offered := slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool { return !slices.Contains(ids, d.ID) })
	if len(offered) > 0 {
		p.Undo = nil
		p.Summary += c.say(" Dass jemand anderem "+c.titles(offered)+reachCount(offered, " angeboten ist", " angeboten sind")+", endet damit. Das lässt sich nicht rückgängig machen.",
			" The offer to hand over "+c.titles(offered)+" ends with that. This cannot be undone.")
	}
	return p, "", nil
}

func (b *Box) split(ctx context.Context, c Call, d model.Document, parts []pageRange) (Plan, string, error) {
	if len(parts) == 0 || len(parts) > maxPapers {
		return Plan{}, "Say with ranges which pages become a new document, at most " + strconv.Itoa(maxPapers) + " of them.", nil
	}
	ranges, names, files, left, next := [][2]int{}, []string{}, []string{}, []int{}, 1
	for _, r := range parts {
		if r.From < next || r.To < r.From || r.To > d.PageCount {
			return Plan{}, pagesNote(d) + " Ranges must be in order and must not overlap.", nil
		}
		for ; next < r.From; next++ {
			left = append(left, next)
		}
		next = r.To + 1
		ranges, names = append(ranges, [2]int{r.From, r.To}), append(names, c.pages(numbers(r.From, r.To)))
		files = append(files, pieceName(r))
	}
	left = append(left, numbers(next, d.PageCount)...)
	if len(ranges) == 1 && len(left) == 0 {
		return Plan{}, "That would only be a copy of the document. Say where it is to be cut.", nil
	}
	// The same pages as at another time are the same document, which can be in the
	// trash since then.
	back, err := b.piecesInTrash(ctx, d, files)
	if err != nil {
		return Plan{}, "", err
	}
	var trashed []model.ID
	p := Plan{Op: opSplit, Reach: ReachWide, Documents: []model.ID{d.ID}, Calls: []app.Request{request("POST", documentPath(d.ID, "split"), object{"ranges": ranges})}}
	if n := strconv.Itoa(len(names)); len(names) > 1 {
		p.Summary = c.say("Aus "+c.quote(d.Title)+" werden "+n+" neue Dokumente: "+c.and(names)+".", c.quote(d.Title)+" is split into "+n+" new documents: "+c.and(names)+".")
	} else {
		p.Summary = c.say("Aus "+c.quote(d.Title)+" wird ein neues Dokument: "+names[0]+".", "A new document is made from "+c.quote(d.Title)+": "+names[0]+".")
	}
	if len(left) > 0 {
		switch {
		case len(names) == 1:
			p.Summary += c.say(" Nicht dabei: ", " Left out: ")
		case len(left) == 1:
			p.Summary += c.say(" In keines davon kommt ", " Left out: ")
		default:
			p.Summary += c.say(" In keines davon kommen ", " Left out: ")
		}
		p.Summary += c.pages(left) + "."
	}
	p.Summary += c.say(" Das bisherige Dokument bleibt, wie es ist.", " The document itself stays as it is.")
	_, version, err := b.versionFact(ctx, d.ID)
	if err != nil {
		return Plan{}, "", err
	}
	p.Facts = []string{version}
	if len(back) > 0 {
		for _, x := range back {
			trashed = append(trashed, x.ID)
		}
		if err := b.fromTrash(ctx, c, &p, back, names, files); err != nil {
			return Plan{}, "", err
		}
	}
	before := model.NewID() // ids are in the order of time
	p.Made = madeIn
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		ids := slices.DeleteFunc(madeIn(answers), func(id model.ID) bool { return id < before && !slices.Contains(trashed, id) })
		if len(ids) == 0 {
			return nil, nil
		}
		return []app.Request{bulk(ids, "trash", nil)}, nil
	}
	return p, "", nil
}

// pieceName is how the file of a piece ends, see the route.
func pieceName(r pageRange) string {
	if r.From == r.To {
		return " (" + strconv.Itoa(r.From) + ").pdf"
	}
	return " (" + strconv.Itoa(r.From) + "-" + strconv.Itoa(r.To) + ").pdf"
}

// piece was made by an earlier split.
type piece struct {
	ID   model.ID // of the document in the trash, which can be one that it was joined to
	File string
}

// piecesInTrash finds those that the same split brings back as they were.
func (b *Box) piecesInTrash(ctx context.Context, d model.Document, files []string) (out []piece, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select distinct w.id, x.file from documents d join document_files f on f.document_id = d.id and f.role = 'original'
				join unnest($3::text[]) x(file) on right(f.filename, length(x.file)) = x.file
				join documents w on w.id = app_whole(d.id) and w.status = 'trashed'
			where d.tenant_id = $1 and exists (select 1 from links l where l.document_id = d.id and l.target_document_id = $2) order by w.id, x.file`, d.TenantID, d.ID, files)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[piece])
		return err
	})
	return out, err
}

// fromTrash tells what comes back, by its pages: the title is not for everybody
// to know here. What others see then needs the button.
func (b *Box) fromTrash(ctx context.Context, c Call, p *Plan, back []piece, names, files []string) error {
	var what []string
	var docs []model.ID
	for i, file := range files {
		if slices.ContainsFunc(back, func(x piece) bool { return x.File == file }) {
			what = append(what, names[i])
		}
	}
	for _, x := range back {
		docs = append(docs, x.ID)
		p.Facts = append(p.Facts, "restores "+string(x.ID))
	}
	p.Summary += c.say(" Im Papierkorb liegt davon schon und kommt zurück, wie es war: "+c.and(what)+".", " Already in the trash, and comes back as it was: "+c.and(what)+".")
	return b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		list, err := readers(ctx, tx, docs, nil)
		// Those of the archive itself see everything in it anyway.
		list = slices.DeleteFunc(list, func(r reader) bool { return r.Right == rightOwn })
		if err != nil || len(list) == 0 {
			return err
		}
		names, facts, err := c.readingNow(ctx, tx, list)
		p.Reach, p.Facts = ReachAsk, sorted(append(p.Facts, facts...))
		p.Summary += c.say(" Danach sehen das auch wieder: ", " Visible again for: ") + names + "."
		return err
	})
}

func pagesNote(d model.Document) string {
	return "The document has the pages 1 to " + strconv.Itoa(d.PageCount) + "."
}

// numbers lists the numbers from a to b.
func numbers(a, b int) (out []int) {
	for ; a <= b; a++ {
		out = append(out, a)
	}
	return out
}

func turnPages(c Call, d model.Document, version int, turn []pageTurn, remove []int) (Plan, string) {
	type op struct {
		Page   int  `json:"page"`
		Rotate int  `json:"rotate,omitempty"`
		Delete bool `json:"delete,omitempty"`
	}
	ops, back, turned := map[int]op{}, []op{}, map[int][]int{}
	for _, n := range remove {
		ops[n] = op{Page: n, Delete: true}
	}
	gone := slices.Sorted(maps.Keys(ops))
	for _, t := range turn {
		if _, twice := ops[t.Page]; twice || !slices.Contains([]int{90, 180, 270}, t.Degrees) {
			return Plan{}, "Name each page once, and turn it by 90, 180 or 270 degrees."
		}
		ops[t.Page] = op{Page: t.Page, Rotate: t.Degrees}
		turned[t.Degrees] = append(turned[t.Degrees], t.Page)
	}
	pages := slices.Sorted(maps.Keys(ops))
	switch {
	case len(pages) == 0:
		return Plan{}, "Say which pages to turn or to remove."
	case pages[0] < 1 || pages[len(pages)-1] > d.PageCount:
		return Plan{}, pagesNote(d)
	case len(gone) == d.PageCount:
		return Plan{}, "At least one page must stay. To remove the whole document use " + RemoveDocuments + "."
	}
	list := []op{}
	for _, n := range pages {
		list = append(list, ops[n])
		back = append(back, op{Page: n, Rotate: 360 - ops[n].Rotate})
	}
	path := documentPath(d.ID, "pages")
	p := Plan{Op: opPages, Reach: ReachWide, Documents: []model.ID{d.ID}, Calls: []app.Request{request("POST", path, object{"ops": list, "version": version})}}
	var what []string
	if len(gone) > 0 {
		what = append(what, c.pages(gone)+c.say(" wird gelöscht", " is removed"))
		if len(gone) > 1 {
			what[0] = c.pages(gone) + c.say(" werden gelöscht", " are removed")
		}
	}
	angles := map[int]string{90: c.say("um 90° nach rechts", "90° to the right"), 180: c.say("um 180°", "by 180°"), 270: c.say("um 90° nach links", "90° to the left")}
	for _, degrees := range slices.Sorted(maps.Keys(turned)) {
		list := slices.Sorted(slices.Values(turned[degrees]))
		is := c.say("wird", "is")
		if len(list) > 1 {
			is = c.say("werden", "are")
		}
		what = append(what, c.pages(list)+" "+is+c.say(" "+angles[degrees]+" gedreht", " turned "+angles[degrees]))
	}
	p.Summary = c.quote(d.Title) + ": " + c.and(what) + "."
	if len(gone) > 0 {
		p.Reach = ReachAsk
		p.Summary += c.say(" Das lässt sich nicht rückgängig machen; nur die ursprüngliche Datei bleibt erhalten.", " This cannot be undone; only the original file is kept.")
		return p, ""
	}
	p.Undo = func([][]byte) ([]app.Request, error) {
		return []app.Request{request("POST", path, object{"ops": back, "version": version + 1})}, nil // what this one has made
	}
	return p, ""
}

// apart plans that a joined document falls into its parts again. That cannot be
// undone: joined again they are a new document.
func (b *Box) apart(ctx context.Context, c Call, d model.Document, op, path string) (Plan, string, error) {
	whole, err := b.App.Services.Documents().Get(ctx, d.ID)
	if err != nil {
		return Plan{}, "", err
	}
	if len(whole.MadeOf) == 0 {
		return Plan{}, "This document was not joined from others.", nil
	}
	parts := make([]model.Document, len(whole.MadeOf))
	for i, x := range whole.MadeOf {
		parts[i] = model.Document{ID: x.ID, Title: x.Title}
	}
	p := Plan{Op: op, Reach: ReachWide, Documents: append([]model.ID{d.ID}, idsOf(parts)...), Calls: []app.Request{request("POST", path, nil)}}
	p.Summary = c.say(c.quote(d.Title)+" wird wieder getrennt: "+c.titles(parts)+" kommen unverändert zurück. Das Ganze kommt in den Papierkorb, mit allem, was daran geändert wurde.",
		c.quote(d.Title)+" is taken apart: "+c.titles(parts)+" come back unchanged. The whole goes into the trash, with everything that was changed on it.")
	if len(whole.Duplicates) > 0 {
		if len(whole.Duplicates) == 1 {
			p.Summary += c.say(" Sein Duplikat ist dann wieder ein eigenes Dokument.", " Its duplicate is a document of its own again.")
		} else {
			p.Summary += c.say(" Seine Duplikate sind dann wieder eigene Dokumente.", " Its duplicates are documents of their own again.")
		}
	}
	if shared(d) {
		p.Summary += c.say(" Wer nur das Ganze geteilt bekommen hat, sieht danach nichts mehr davon.", " Whoever was given only the whole sees nothing of it after that.")
	}
	return b.endOffers(ctx, c, p, []model.Document{d})
}

// and joins texts: a, b und c.
func (c Call) and(list []string) string {
	if len(list) < 2 {
		return strings.Join(list, "")
	}
	last := len(list) - 1
	return strings.Join(list[:last], ", ") + c.say(" und ", " and ") + list[last]
}

// pages names sorted pages: Seiten 1–3 und 5.
func (c Call) pages(list []int) string {
	var runs []string
	for i := 0; i < len(list); {
		end := i
		for end+1 < len(list) && list[end+1] == list[end]+1 {
			end++
		}
		run := strconv.Itoa(list[i])
		if end > i {
			run += "–" + strconv.Itoa(list[end])
		}
		runs, i = append(runs, run), end+1
	}
	word := c.say("Seite ", "page ")
	if len(list) > 1 {
		word = c.say("Seiten ", "pages ")
	}
	return word + c.and(runs)
}
