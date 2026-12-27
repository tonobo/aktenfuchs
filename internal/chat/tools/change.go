package tools

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// Names of the tools that change something. Each plans requests to our own
// routes, so whatever a person may not do in the user interface fails here, too.
const (
	ChangeDocuments  = "change_documents"  // title, date, sender, category, language, tags
	ChangeValues     = "change_values"     // amounts, numbers and other facts
	FileDocuments    = "file_documents"    // from the inbox to the archive and back
	RemoveDocuments  = "remove_documents"  // trash
	ShareDocuments   = "share_documents"   // share, move, hand over
	ProcessDocuments = "process_documents" // read again, with or without AI
	ArrangePages     = "arrange_pages"     // join, split, turn, take apart
	AnswerProposal   = "answer_proposal"   // duplicates, stacks, handovers
	SetReminder      = "set_reminder"
	LinkDocuments    = "link_documents"
)

// Names of the tools that only read and that only a chat has which may change
// something.
const (
	ListPeople    = "list_people"
	ListProposals = "list_proposals"
	ListTrash     = "list_trash"
	ListReminders = "list_reminders"
)

// Reach says how far a change goes. The zero value belongs to nothing.
type Reach int

const (
	_ Reach = iota
	// ReachEdit is a small change to documents of the person's own side that can
	// be undone.
	ReachEdit
	// ReachWide is one that takes documents out of sight, puts them together or
	// apart, concerns the documents of others, or costs money.
	ReachWide
	// ReachAsk waits for the button in every mode: somebody else gets to see
	// something, the AI gets to read more, or nothing brings it back. The model
	// reads letters from strangers, who can ask it for exactly this.
	ReachAsk
)

const (
	maxChanged = 200 // documents of one action
	// So many documents at once are more than a small change.
	manyDocuments = 20
	namedTitles   = 3 // in a summary
)

// Does reports whether a change of this reach is made at once in this mode.
// Otherwise the person has to confirm it. Nothing is changed in mode read.
func Does(mode model.ChatMode, r Reach) bool {
	switch mode {
	case model.ChatEdit:
		return r == ReachEdit
	case model.ChatAuto:
		return r == ReachEdit || r == ReachWide
	}
	return false
}

// ReachOfMany raises the reach by the number of documents that all changes for
// one question concern, so that many small ones do not add up to a big one.
func ReachOfMany(documents int) Reach {
	switch {
	case documents > maxChanged:
		return ReachAsk
	case documents > manyDocuments:
		return ReachWide
	}
	return 0
}

// Plan is a change that has been thought through, but not made.
type Plan struct {
	Op        string     // what exactly, for the icon and text of the UI: "trash", "share"
	Documents []model.ID // all that change
	// Summary tells the person in their language everything that will happen, by
	// the titles as they are now. It is ours, never the words of the model.
	Summary string
	Reach   Reach
	Calls   []app.Request // in this order; one that fails ends it
	// Facts are what the person has to know before they agree and what does not
	// stand in Calls: who gets to see something, which version of a file is meant.
	// If they differ when the button is pressed, nothing happens.
	Facts []string
	// Made returns the documents that the calls have made. The model learns their
	// ids, so it can go on with them. nil: none.
	Made func(answers [][]byte) []model.ID
	// Undo returns the requests that take back the calls that were answered,
	// which can be fewer than all. nil: it cannot be undone.
	Undo func(answers [][]byte) ([]app.Request, error)
}

// changeTool is a tool that plans a change. A note says to the model why there
// is no plan.
type changeTool struct {
	name string
	// about describes it to the model, for a chat about everything or about one
	// document. nil: not in this chat.
	about func(v *Vocabulary, s Scope) *model.ToolDef
	plan  func(ctx context.Context, b *Box, c Call) (p Plan, note string, err error)
}

// lookTool is a tool that reads.
type lookTool struct {
	name  string
	about func(v *Vocabulary, s Scope) *model.ToolDef
	run   func(ctx context.Context, b *Box, c Call) (Output, error)
}

func changeTools() []changeTool {
	return slices.Concat(editTools, reachTools, paperTools, smallTools)
}

func lookTools() []lookTool { return slices.Concat(reachLooks, paperLooks, smallLooks) }

// Changes reports whether the tool changes something.
func Changes(name string) bool {
	return slices.ContainsFunc(changeTools(), func(t changeTool) bool { return t.name == name })
}

// Plan thinks a change through with the rights of this moment. The same call
// gives the same plan as long as nothing that matters has changed.
func (b *Box) Plan(ctx context.Context, c Call) (Plan, string, error) {
	for _, t := range changeTools() {
		if t.name != c.Name {
			continue
		}
		p, note, err := t.plan(ctx, b, c)
		if err != nil {
			if e := httpx.FromError(err); e.Status < 500 {
				return Plan{}, noteInvalid, nil
			}
			return Plan{}, "", err
		}
		if note == "" && len(p.Calls) == 0 {
			note = "Nothing would change."
		}
		return p, note, nil
	}
	return Plan{}, "There is no such tool.", nil
}

// Agreed reports whether somebody who has agreed to p also agrees to now, which
// is the same call thought through again. Titles and old values may have changed
// since, often by the card before this one. It may concern fewer documents,
// because some are done already, but no others, and not reach further.
func (p Plan) Agreed(now Plan) bool {
	if p.Op != now.Op || p.Reach != now.Reach || !slices.Equal(p.Facts, now.Facts) ||
		slices.ContainsFunc(now.Documents, func(id model.ID) bool { return !slices.Contains(p.Documents, id) }) {
		return false
	}
	if p.Reach != ReachAsk {
		return true
	}
	// A new tag or category can have been made by the card before this one.
	names := func(r app.Request) bool {
		return r.Method == http.MethodPost && (r.Path == "/tags" || r.Path == "/categories")
	}
	same := func(x, y app.Request) bool {
		return x.Method == y.Method && x.Path == y.Path && sameJSON(x.Body, y.Body)
	}
	for _, y := range now.Calls {
		if names(y) && !slices.ContainsFunc(p.Calls, func(x app.Request) bool { return same(x, y) }) {
			return false
		}
	}
	return slices.EqualFunc(slices.DeleteFunc(slices.Clone(p.Calls), names), slices.DeleteFunc(slices.Clone(now.Calls), names), same)
}

// sameJSON compares what is meant: the database stores it in its own order.
func sameJSON(x, y json.RawMessage) bool {
	if len(x) == 0 || len(y) == 0 {
		return len(x) == len(y)
	}
	var a, b any
	return json.Unmarshal(x, &a) == nil && json.Unmarshal(y, &b) == nil && sameValue(a, b)
}

func isID(s string) bool {
	var id model.ID
	return id.UnmarshalText([]byte(s)) == nil && id != ""
}

// sameValue compares two values of JSON. The id of something that an earlier
// request makes is the same as the id that it has by now: both come from the
// name in the call.
func sameValue(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		return ok && maps.EqualFunc(a, b, sameValue)
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, sameValue)
	case string:
		b, ok := b.(string)
		return ok && (a == b || strings.HasPrefix(a, madeBy) && (strings.HasPrefix(b, madeBy) || isID(b)))
	}
	return a == b
}

// reachOf raises the reach of a small change to many documents or to those of
// somebody else.
func reachOf(docs []model.Document, r Reach) Reach {
	if len(docs) > manyDocuments || slices.ContainsFunc(docs, func(d model.Document) bool { return !d.Access.Owner }) {
		return max(r, ReachWide)
	}
	return r
}

// into reads the arguments of a tool.
func into(c Call, args any) (ok bool) { return json.Unmarshal(loosen(c.Arguments, args), args) == nil }

// define makes the definition of a tool. properties are JSON schemas by name.
func define(name, about string, required []string, properties object) *model.ToolDef {
	schema, _ := json.Marshal(object{"type": "object", "properties": properties, "required": required, "additionalProperties": false})
	return &model.ToolDef{Name: name, Description: about, Parameters: schema}
}

func textArg(about string) object { return object{"type": "string", "description": about} }

func oneOfArg(about string, values ...string) object {
	return object{"type": "string", "description": about, "enum": values}
}

func listArg(about string) object {
	return object{"type": "array", "items": object{"type": "string"}, "description": about}
}

// documentsArg is for the ids that targets reads.
func documentsArg() object { return listArg("ids of the documents, UUIDs from earlier results") }

// targets loads the documents that a call names. All must be there for the AI
// in this chat: one that is not gives a note, and nothing happens.
func (b *Box) targets(ctx context.Context, s Scope, ids []string) ([]model.Document, string, error) {
	return b.load(ctx, s, ids, false)
}

// trashed does the same for documents in the trash.
func (b *Box) trashed(ctx context.Context, s Scope, ids []string) ([]model.Document, string, error) {
	return b.load(ctx, s, ids, true)
}

func (b *Box) load(ctx context.Context, s Scope, ids []string, trashed bool) (out []model.Document, note string, err error) {
	var want []model.ID
	for _, text := range ids {
		id, err := model.ParseID(strings.TrimSpace(text))
		if err != nil || s.OneDocument && id != s.Document {
			return nil, noteGone, nil
		}
		if !slices.Contains(want, id) {
			want = append(want, id)
		}
	}
	switch {
	case len(want) == 0:
		return nil, "Say which documents, by their ids.", nil
	case len(want) > maxChanged:
		return nil, "At most " + strconv.Itoa(maxChanged) + " documents at once.", nil
	}
	n := 0
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) from documents d where id = any ($1::uuid[]) and (status = 'trashed') = $4 and ($2::uuid is null or tenant_id = $2::uuid)
			and tenant_id <> all (coalesce($3::uuid[], '{}')) and not `+db.WithoutAI(model.DocumentFilter{}, nil), want, s.Tenant, s.Closed, trashed).Scan(&n)
	}); err != nil {
		return nil, "", err
	}
	if n != len(want) {
		return nil, "At least one of these documents is not available.", nil
	}
	out, err = b.App.Services.Documents().ByIDs(ctx, want)
	if err == nil && len(out) != len(want) {
		return nil, "At least one of these documents is not available.", nil
	}
	return out, "", err
}

func idsOf(docs []model.Document) []model.ID {
	out := make([]model.ID, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}

// say picks the text for the language of the person.
func (c Call) say(de, en string) string {
	if c.Locale == "en" {
		return en
	}
	return de
}

// quote puts a text of somebody else into a summary: on one line, without links,
// and so that it cannot look like a part of our own sentence. Quotation marks in
// it become simple ones, and what is invisible or turns the direction goes.
func (c Call) quote(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("\"„“”«»‟〝〞＂", r):
			return '\''
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, StripLinks(s, ""))
	if whole := oneLine(s, len(s)); len([]rune(whole)) > maxNote {
		s = oneLine(whole, maxNote-1) + "…"
	} else {
		s = whole
	}
	return c.say("„"+s+"“", "“"+s+"”")
}

// titles names documents in a summary: „Miete“, „Strom“ und 3 weitere.
func (c Call) titles(docs []model.Document) string {
	var out []string
	for _, d := range docs[:min(len(docs), namedTitles)] {
		out = append(out, c.quote(d.Title))
	}
	s := strings.Join(out, ", ")
	if more := len(docs) - namedTitles; more > 0 {
		s += " " + c.say("und "+strconv.Itoa(more)+" weitere", "and "+strconv.Itoa(more)+" more")
	}
	return s
}

// request makes one for a plan. The body is always ours and can be encoded.
func request(method, path string, body any) app.Request {
	r, err := app.NewRequest(method, path, body)
	if err != nil {
		panic(err)
	}
	return r
}

// bulk is a request to the route for many documents. Its answer says which of
// them failed; doneOf reads it for an Undo.
func bulk(ids []model.ID, action string, more object) app.Request {
	body := object{"ids": ids, "action": action}
	for k, v := range more {
		body[k] = v
	}
	return request("POST", "/documents/bulk", body)
}

// Narrow returns the same request of bulk for fewer documents.
func Narrow(r app.Request, ids []model.ID) app.Request {
	var body object
	if json.Unmarshal(r.Body, &body) != nil {
		return r
	}
	body["ids"] = ids
	return request(r.Method, r.Path, body)
}

func doneOf(answer []byte) ([]model.ID, error) {
	var r model.BulkResult
	err := json.Unmarshal(answer, &r)
	return r.OK, err
}
