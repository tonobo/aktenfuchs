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
	"aktenfuchs/internal/tenancy"
)

const (
	opDuplicateMerge    = "duplicate_merge"
	opDuplicateRefuse   = "duplicate_refuse"
	opDuplicateSeparate = "duplicate_separate"
	opStackJoin         = "stack_join"
	opStackRefuse       = "stack_refuse"
	opStackUndo         = "stack_undo"
	opHandoverAccept    = "handover_accept"
	opHandoverDecline   = "handover_decline"

	maxProposals = 40 // of one kind in a list

	// The same for what is hidden and for what does not exist.
	noteNoProposal = "There is no such proposal. Take the id from " + ListProposals + "."
)

// proposed is an open question about documents, as the user interface has it.
type proposed struct {
	ID        model.ID `json:"id"`
	Documents []struct {
		ID model.ID `json:"id"`
	} `json:"documents"`
	Missing []int `json:"missing"` // pages of a stack that nobody has
}

func (p proposed) ids() (out []string) {
	for _, d := range p.Documents {
		out = append(out, string(d.ID))
	}
	return out
}

// ask reads one of our own routes.
func ask[T any](ctx context.Context, b *Box, path string) (out T, err error) {
	answer, err := b.App.Call(ctx, app.Request{Method: "GET", Path: path})
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(answer, &out)
}

func openProposals(ctx context.Context, b *Box, path string) ([]proposed, error) {
	list, err := ask[struct {
		Open []proposed `json:"open"`
	}](ctx, b, path)
	return list.Open, err
}

// offers returns the handovers that the person can answer in this chat.
func offers(ctx context.Context, b *Box, s Scope) ([]model.Handover, error) {
	if s.OneDocument {
		return nil, nil
	}
	list, err := ask[model.Page[model.Handover]](ctx, b, "/handovers")
	actor, _ := tenancy.For(ctx)
	return slices.DeleteFunc(list.Items, func(h model.Handover) bool {
		return !actor.CanEdit(h.ToTenantID) || s.Tenant != "" && h.ToTenantID != s.Tenant || slices.Contains(s.Closed, h.ToTenantID) || slices.Contains(s.Closed, h.FromTenantID)
	}), err
}

func aboutProposals(_ *Vocabulary, s Scope) *model.ToolDef {
	if s.OneDocument {
		return nil
	}
	return define(ListProposals, "Lists what waits for an answer of the person: duplicate, two documents that seem to be the same paper, first the one that is better to read; "+
		"stack, documents that seem to belong together, in order; handover, a document that somebody wants to give to the person. Answer with "+AnswerProposal+".", []string{}, object{})
}

func listProposals(ctx context.Context, b *Box, c Call) (Output, error) {
	var out Output
	if c.Scope.OneDocument {
		return Output{Note: noteUnavailable}, nil
	}
	for _, kind := range []struct{ name, path string }{{"duplicate", "/duplicates"}, {"stack", "/stacks"}} {
		list, err := openProposals(ctx, b, kind.path)
		if err != nil {
			return Output{}, err
		}
		shown := 0
		for _, p := range list {
			docs, note, err := b.targets(ctx, c.Scope, p.ids())
			if err != nil {
				return Output{}, err
			}
			if note != "" { // the model must not learn that there is more
				continue
			}
			if shown++; shown > maxProposals {
				out.Note = "There are more. Answer these first. "
				break
			}
			for _, d := range docs {
				row := Row{Value: kind.name, Group: map[string]string{"proposal": string(p.ID)}, Document: d.ID, Title: d.Title}
				if d.DocDate != nil {
					row.Date = string(*d.DocDate)
				}
				if len(p.Missing) > 0 {
					row.Group["missing_pages"] = numberList(p.Missing)
				}
				if b.Link != nil {
					row.URL = b.Link(d.ID)
				}
				out.Rows, out.Documents = append(out.Rows, row), append(out.Documents, d.ID)
			}
		}
	}
	slices.Sort(out.Documents)
	out.Documents = slices.Compact(out.Documents)
	list, err := offers(ctx, b, c.Scope)
	if err != nil {
		return Output{}, err
	}
	for _, h := range list[:min(len(list), maxProposals)] {
		// Nobody here can know whether the owner keeps the document from the AI.
		out.Rows = append(out.Rows, Row{Value: "handover", Group: map[string]string{"proposal": string(h.ID), "from": h.FromName, "to": h.ToName}})
	}
	switch {
	case len(list) > 0:
		out.Note += "You are not told which document a handover is about. The person sees it in the inbox."
	case len(out.Rows) == 0:
		out.Note = "There is nothing that you can answer."
	}
	out.Note = strings.TrimSpace(out.Note)
	return out, nil
}

func numberList(list []int) string {
	out := make([]string, len(list))
	for i, n := range list {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ", ")
}

func aboutAnswer(_ *Vocabulary, s Scope) *model.ToolDef {
	if s.OneDocument {
		return nil
	}
	return define(AnswerProposal, "Answers a proposal of "+ListProposals+". duplicate_merge: one document stays, the other one is kept behind it. duplicate_refuse and stack_refuse: they stay as they are, and nobody asks again. "+
		"duplicate_separate: makes a duplicate a document of its own again. stack_join: joins them. stack_undo: takes back a stack_join of all its documents. handover_accept and handover_decline: whether the person takes the document.", []string{"action", "id"}, object{
		"action": oneOfArg("the answer", answers...),
		"id":     textArg("id of the proposal; for duplicate_separate that of the document"),
		"main":   textArg("for duplicate_merge: id of the document that stays in front; without it the one that is better to read"),
		"document_ids": listArg("for stack_join, only if the person wants another order or some left out: ids of the documents to join, in order; " +
			"those left out are not proposed again"),
	})
}

var answers = []string{opDuplicateMerge, opDuplicateRefuse, opDuplicateSeparate, opStackJoin, opStackRefuse, opStackUndo, opHandoverAccept, opHandoverDecline}

type answerArguments struct {
	Action    string   `json:"action"`
	ID        string   `json:"id"`
	Main      string   `json:"main"`
	Documents []string `json:"document_ids"`
}

func planAnswer(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a answerArguments
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if !slices.Contains(answers, a.Action) {
		return Plan{}, noteAction(answers...), nil
	}
	if a.Action == opDuplicateSeparate {
		return b.separate(ctx, c, a.ID)
	}
	id, err := model.ParseID(strings.TrimSpace(a.ID))
	if err != nil {
		return Plan{}, noteNoProposal, nil
	}
	switch a.Action {
	case opDuplicateMerge, opDuplicateRefuse, opStackJoin, opStackRefuse:
		return b.answerOpen(ctx, c, a, id)
	case opStackUndo:
		return b.undoStack(ctx, c, id)
	}
	return b.answerOffer(ctx, c, a.Action, id)
}

func (b *Box) answerOpen(ctx context.Context, c Call, a answerArguments, id model.ID) (Plan, string, error) {
	path := "/stacks"
	if a.Action == opDuplicateMerge || a.Action == opDuplicateRefuse {
		path = "/duplicates"
	}
	list, err := openProposals(ctx, b, path)
	if err != nil {
		return Plan{}, "", err
	}
	at := slices.IndexFunc(list, func(p proposed) bool { return p.ID == id })
	if at < 0 {
		return Plan{}, noteNoProposal, nil
	}
	docs, note, err := b.targets(ctx, c.Scope, list[at].ids())
	if err != nil {
		return Plan{}, "", err
	}
	if note != "" {
		return Plan{}, noteNoProposal, nil
	}
	path += "/" + string(id)
	switch a.Action {
	case opDuplicateMerge:
		return b.mergeDuplicates(ctx, c, docs, a.Main, path)
	case opStackJoin:
		return b.joinStack(ctx, c, docs, a.Documents, list[at].Missing, path)
	}
	p := Plan{Op: a.Action, Reach: ReachWide, Documents: idsOf(docs), Calls: []app.Request{request("POST", path+"/refuse", nil)}}
	if a.Action == opDuplicateRefuse {
		p.Summary = c.say(c.titles(docs)+" sind keine Duplikate und bleiben beide.", c.titles(docs)+" are no duplicates, and both stay.")
	} else {
		p.Summary = c.say(c.titles(docs)+" gehören nicht zusammen und bleiben einzeln.", c.titles(docs)+" do not belong together and stay single.")
	}
	p.Summary += c.say(" aktenfuchs fragt danach nicht noch einmal, das lässt sich nicht rückgängig machen.", " aktenfuchs does not ask about that again, which cannot be undone.")
	return p, "", nil
}

func (b *Box) mergeDuplicates(ctx context.Context, c Call, docs []model.Document, main, path string) (Plan, string, error) {
	if main = strings.TrimSpace(main); main != "" {
		id, err := model.ParseID(main)
		at := slices.IndexFunc(docs, func(d model.Document) bool { return d.ID == id })
		if err != nil || at < 0 {
			return Plan{}, "main must be one of the two documents.", nil
		}
		docs[0], docs[at] = docs[at], docs[0]
	}
	front, second := docs[0], docs[1]
	p := Plan{Op: opDuplicateMerge, Reach: ReachWide, Documents: idsOf(docs), Calls: []app.Request{request("POST", path+"/merge", object{"main": front.ID})}}
	name := c.quote(front.Title)
	p.Summary = c.say(name+" bleibt, und "+c.quote(second.Title)+" kommt als Duplikat dahinter. Was nur am Duplikat steht, wie Angaben, Tags und Verknüpfungen, bekommt das andere dazu.",
		name+" stays, and "+c.quote(second.Title)+" goes behind it as its duplicate. What only the duplicate has, such as values, tags and links, is added to the other one.")
	if names := onlySee(front, second); len(names) > 0 { // these get to see what comes from a document they do not know
		for i := range names {
			names[i] = c.quote(names[i])
		}
		seen, err := b.granted(ctx, front.ID)
		if err != nil {
			return Plan{}, "", err
		}
		seen = slices.DeleteFunc(seen, func(s sight) bool {
			return slices.ContainsFunc(second.Access.SharedVia, func(v model.SharedVia) bool { return v.TargetTenantID == s.Tenant })
		})
		if p.Facts, err = b.sights(ctx, seen...); err != nil {
			return Plan{}, "", err
		}
		p.Reach = ReachAsk
		p.Summary += c.say(" Das kann dann auch sehen, wer das Duplikat bisher nicht sieht: "+c.and(names)+".", " Those who do not see the duplicate so far can then see that, too: "+c.and(names)+".")
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		return []app.Request{request("POST", documentPath(second.ID, "separate"), nil)}, nil
	}
	return p, "", nil
}

// onlySee names those with whom d is shared, but not the other one.
func onlySee(d, other model.Document) (names []string) {
	for _, v := range d.Access.SharedVia {
		if !slices.ContainsFunc(other.Access.SharedVia, func(o model.SharedVia) bool { return o.TargetTenantID == v.TargetTenantID }) {
			names = append(names, v.TargetName)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (b *Box) separate(ctx context.Context, c Call, id string) (Plan, string, error) {
	docs, note, err := b.targets(ctx, c.Scope, []string{id})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	main := docs[0].DuplicateOf // or else it is the one in front, and all behind it are meant
	copies := []string{id}
	if main == "" {
		main, copies = docs[0].ID, nil
		d, err := b.App.Services.Documents().Get(ctx, main)
		if err != nil {
			return Plan{}, "", err
		}
		for _, x := range d.Duplicates {
			copies = append(copies, string(x.ID))
		}
		if len(copies) == 0 {
			return Plan{}, "This document has no duplicate and is none.", nil
		}
	}
	if docs, note, err = b.targets(ctx, c.Scope, append([]string{string(main)}, copies...)); err != nil || note != "" {
		return Plan{}, note, err
	}
	if actor, _ := tenancy.For(ctx); !actor.CanEdit(docs[0].TenantID) {
		return Plan{}, noteNotYours, nil
	}
	p := Plan{Op: opDuplicateSeparate, Reach: ReachWide, Documents: idsOf(docs)}
	for _, d := range docs[1:] {
		p.Calls = append(p.Calls, request("POST", documentPath(d.ID, "separate"), nil))
	}
	front, behind := c.quote(docs[0].Title), c.titles(docs[1:])
	p.Summary = c.say(behind+" steht nicht mehr als Duplikat hinter "+front+", sondern wieder für sich. "+front+" verliert, was es davon bekommen hat. Ob es Duplikate sind, ist dann wieder offen.",
		behind+" is no longer behind "+front+" as a duplicate, but on its own again. "+front+" loses what it got from it. Whether they are duplicates is an open question again.")
	if len(docs) > 2 {
		p.Summary = c.say(behind+" stehen nicht mehr als Duplikate hinter "+front+", sondern wieder für sich. "+front+" verliert, was es davon bekommen hat. Ob es Duplikate sind, ist dann wieder offen.",
			behind+" are no longer behind "+front+" as duplicates, but on their own again. "+front+" loses what it got from them. Whether they are duplicates is an open question again.")
	}
	return p, "", nil
}

func (b *Box) joinStack(ctx context.Context, c Call, docs []model.Document, chosen []string, missing []int, path string) (Plan, string, error) {
	join, out := docs, []model.Document(nil)
	if len(chosen) > 0 {
		var note string
		var err error
		if join, note, err = b.targets(ctx, c.Scope, chosen); err != nil || note != "" {
			return Plan{}, note, err
		}
		has := func(list []model.Document, id model.ID) bool { return slices.Contains(idsOf(list), id) }
		if slices.ContainsFunc(join, func(d model.Document) bool { return !has(docs, d.ID) }) {
			return Plan{}, "Only documents of the proposal can be joined with it. For others use " + ArrangePages + ".", nil
		}
		out = slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool { return has(join, d.ID) })
	}
	if note := joinable(join); note != "" {
		return Plan{}, note, nil
	}
	p := Plan{Op: opStackJoin, Reach: ReachWide, Documents: idsOf(join), Calls: []app.Request{request("POST", path+"/join", object{"ids": idsOf(join)})}}
	p.Summary, p.Made = joinText(c, join), madeIn
	if len(missing) > 0 {
		p.Summary += c.say(map[bool]string{true: " Es fehlt wohl noch ", false: " Es fehlen wohl noch "}[len(missing) == 1]+c.pages(missing)+".", " Probably still missing: "+c.pages(missing)+".")
	}
	if len(out) > 0 {
		p.Summary += c.say(" Nicht dabei: "+c.titles(out)+reachCount(out, ", das schlägt aktenfuchs dann nicht noch einmal vor.", ", die schlägt aktenfuchs dann nicht noch einmal vor."), " Left out: "+c.titles(out)+", which aktenfuchs does not propose again.")
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		if len(out) == 0 { // the question is open again
			return []app.Request{request("POST", path+"/undo", nil)}, nil
		}
		made := madeIn(answers)
		if len(made) != 1 {
			return nil, nil
		}
		return []app.Request{request("POST", documentPath(made[0], "apart"), nil)}, nil
	}
	return b.endOffers(ctx, c, p, join)
}

// undoStack takes back a join. The user interface offers that right after it, so
// no route lists what was joined.
func (b *Box) undoStack(ctx context.Context, c Call, id model.ID) (Plan, string, error) {
	var whole model.ID
	err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select whole from stack_proposals where id = $1 and state = 'accepted' and whole is not null and tenant_id = any (app_edit_tenants())`, id).Scan(&whole)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, noteNoProposal, nil
	}
	if err != nil {
		return Plan{}, "", err
	}
	docs, note, err := b.targets(ctx, c.Scope, []string{string(whole)})
	if err != nil {
		return Plan{}, "", err
	}
	if note != "" {
		return Plan{}, noteNoProposal, nil
	}
	if note := arrangeable(ctx, docs); note != "" {
		return Plan{}, note, nil
	}
	p, note, err := b.apart(ctx, c, docs[0], opStackUndo, "/stacks/"+string(id)+"/undo")
	if err == nil && note == "" {
		p.Summary += c.say(" Ob sie zusammengehören, ist dann wieder offen.", " Whether they belong together is an open question again.")
	}
	return p, note, err
}

// answerOffer names the document to the person only: a summary does not go to
// the model. It is not in Documents, because the person does not see it yet.
func (b *Box) answerOffer(ctx context.Context, c Call, op string, id model.ID) (Plan, string, error) {
	list, err := offers(ctx, b, c.Scope)
	if err != nil {
		return Plan{}, "", err
	}
	at := slices.IndexFunc(list, func(h model.Handover) bool { return h.ID == id })
	if at < 0 {
		return Plan{}, noteNoProposal, nil
	}
	h := list[at]
	title, from, to := c.quote(h.Title), c.quote(h.FromName), c.quote(h.ToName)
	path := "/handovers/" + string(id)
	if op == opHandoverDecline {
		return Plan{Op: op, Reach: ReachAsk, Calls: []app.Request{request("POST", path+"/decline", nil)}, // the other side hears of it
			Summary: c.say("Du lehnst "+title+" von "+from+" ab, und es bleibt dort. Das lässt sich nicht rückgängig machen.",
				"You decline "+title+" from "+from+", and it stays there. This cannot be undone.")}, "", nil
	}
	facts, err := b.sights(ctx, sight{Tenant: h.ToTenantID, Right: rightOwn})
	return Plan{Op: op, Reach: ReachAsk, Facts: facts, Calls: []app.Request{request("POST", path+"/accept", nil)},
		Summary: c.say("Du nimmst "+title+" von "+from+" an. Es kommt in den Eingang von "+to+", und wer dort Dokumente sieht, sieht es dann auch. Bisherige Freigaben enden. "+
			"Die KI kann es lesen, wenn es nicht davon ausgenommen ist. Das lässt sich nicht rückgängig machen.",
			"You accept "+title+" from "+from+". It goes to the inbox of "+to+", and whoever sees documents there sees it, too. It is no longer shared as before. "+
				"The AI can read it unless it is kept from it. This cannot be undone.")}, "", err
}
