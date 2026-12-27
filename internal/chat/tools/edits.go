package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

// madeBy stands in a request for the id that an earlier one of the same plan
// has made: a tag must be there before a document can get it.
const madeBy = "$made-by:"

// Title, date, sender, category, language and tags, facts, and filing.
var editTools = []changeTool{
	{ChangeDocuments, aboutDocuments, planDocuments},
	{ChangeValues, aboutValues, planValues},
	{FileDocuments, aboutFiling, planFiling},
}

func madeID(call int) model.ID { return model.ID(madeBy + strconv.Itoa(call)) }

// Fill puts the ids that earlier requests of a plan have made into the next one,
// but only where an id belongs: titles and names can be any text.
func Fill(r app.Request, answers [][]byte) app.Request {
	var body map[string]json.RawMessage
	if !bytes.Contains(r.Body, []byte(madeBy)) || json.Unmarshal(r.Body, &body) != nil {
		return r
	}
	made := func(id model.ID) model.ID {
		for i, b := range answers {
			var a struct {
				ID model.ID `json:"id"`
			}
			if id == madeID(i) && json.Unmarshal(b, &a) == nil && a.ID != "" {
				return a.ID
			}
		}
		return id
	}
	var category string
	if json.Unmarshal(body["categoryId"], &category) == nil && category != "" {
		body["categoryId"], _ = json.Marshal(made(model.ID(category)))
	}
	var tags []string
	if json.Unmarshal(body["tagIds"], &tags) == nil && len(tags) > 0 {
		for i, id := range tags {
			tags[i] = string(made(model.ID(id)))
		}
		body["tagIds"], _ = json.Marshal(tags)
	}
	return request(r.Method, r.Path, body)
}

// draft is a plan in the making.
type draft struct {
	Call
	sentences []string
	reach     Reach
	facts     []string
	calls     []app.Request
	undo      []func(answer []byte) ([]app.Request, error) // for each call; nil: nothing to take back
}

func (d *draft) tell(de, en string) { d.sentences = append(d.sentences, d.say(de, en)) }

// do adds a request and returns its number.
func (d *draft) do(r app.Request, undo func(answer []byte) ([]app.Request, error)) int {
	d.calls, d.undo = append(d.calls, r), append(d.undo, undo)
	return len(d.calls) - 1
}

// plan finishes the draft. docs are those that change.
func (d *draft) plan(op string, docs []model.Document) Plan {
	p := Plan{Op: op, Facts: sorted(d.facts), Documents: idsOf(docs), Summary: strings.Join(d.sentences, ". "), Reach: reachOf(docs, max(d.reach, ReachEdit)), Calls: d.calls}
	p.Undo = func(answers [][]byte) (out []app.Request, err error) {
		for i := len(answers) - 1; i >= 0; i-- {
			if d.undo[i] == nil {
				continue
			}
			back, err := d.undo[i](answers[i])
			if err != nil {
				return nil, err
			}
			for _, r := range back {
				out = append(out, Fill(r, answers))
			}
		}
		return out, nil
	}
	return p
}

// each picks the verb for one or several documents.
func (c Call) each(docs []model.Document, one, many string) string {
	if len(docs) == 1 {
		return one
	}
	return many
}

func (c Call) day(d model.Date) string {
	return c.say(d.Time().Format("02.01.2006"), d.Time().Format("2 January 2006"))
}

// free is for words of the model in documents, or in the lists of tenants: they
// need the button if somebody else reads them.
func (d *draft) free(ctx context.Context, tx pgx.Tx, docs, lists []model.ID) error {
	text, facts, err := d.readBy(ctx, tx, docs, lists)
	if err == nil && text != "" {
		d.reach, d.facts, d.sentences = ReachAsk, append(d.facts, facts...), append(d.sentences, text)
	}
	return err
}

// quotes names several things: „a“, „b“.
func (c Call) quotes(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = c.quote(n)
	}
	return strings.Join(out, ", ")
}

// place is where the tags and the category go that the person gives a document:
// to its owner, or to a list of their own if they do not edit the owner's side.
type place struct {
	Document model.ID
	Owned    bool
	Tenant   model.ID
	Foreign  string     // name of the list if it is that of a business
	Category *model.ID  // the one that the person has set in such a list
	Lists    []model.ID // from these the person can take tags away
}

func places(ctx context.Context, tx pgx.Tx, docs []model.Document) (map[model.ID]place, error) {
	rows, err := tx.Query(ctx, `select d.id, d.tenant_id = any (app_edit_tenants()), h.id, case when h.user_id is distinct from app_user() then h.name else '' end,
			(select dc.category_id from document_categories dc where dc.document_id = d.id and dc.tenant_id = any (l.ids) order by dc.tenant_id <> h.id, dc.tenant_id limit 1), l.ids
		from documents d
		join tenants h on h.id = coalesce(app_overlay_tenant(d.id), d.tenant_id)
		cross join lateral (select case when d.tenant_id = any (app_edit_tenants()) then array[d.tenant_id] else array(select t.id from tenants t where t.user_id = app_user()
			or t.kind = 'business' and t.id = any (app_edit_tenants())
				and exists (select 1 from document_grants g where g.document_id = d.id and g.target_tenant = t.id)) end as ids) l
		where d.id = any ($1::uuid[])`, idsOf(docs))
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[place])
	out := make(map[model.ID]place, len(list))
	for _, p := range list {
		out[p.Document] = p
	}
	return out, err
}

// group is documents whose tags and category go to the same list.
type group struct {
	place
	docs []model.Document
}

func groups(docs []model.Document, at map[model.ID]place) (out []group) {
	for _, d := range docs {
		p := at[d.ID]
		i := slices.IndexFunc(out, func(g group) bool { return g.Tenant == p.Tenant && g.Owned == p.Owned })
		if i < 0 {
			i, out = len(out), append(out, group{place: p})
		}
		out[i].docs = append(out[i].docs, d)
	}
	return out
}

// where says in whose list something is seen, if that is not the document's owner.
func (g group) where(c Call) string {
	switch {
	case g.Owned:
		return ""
	case g.Foreign != "":
		return c.say(" in der Liste von ", " in the list of ") + c.quote(g.Foreign)
	}
	return c.say(" nur in deiner eigenen Liste", " in your own list only")
}

// closedTo gives the note for documents that the person cannot change this way.
func closedTo(docs []model.Document, at map[model.ID]place, ownerOnly bool) string {
	for _, d := range docs {
		switch {
		case at[d.ID].Owned && d.Status == model.StatusPart:
			return "At least one of these documents is part of a stack. Change the whole stack instead."
		case ownerOnly && !at[d.ID].Owned:
			return "At least one of these documents belongs to somebody else, and only they can do this."
		case !ownerOnly && !d.Access.CanEdit:
			return "The person may only read at least one of these documents. Only tags and a category of their own are possible there."
		}
	}
	return ""
}

// typed is a text of the model as it goes into the change: what the person
// reads in the summary must be all of it.
func typed(s string) string { return oneLine(StripLinks(s, ""), maxNote+1) }

func tooLong(s string) bool { return len([]rune(s)) > maxNote || len(s) > maxNote }
