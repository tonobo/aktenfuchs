package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const (
	maxReminders = 100 // of one look

	noteNoReminder = "This reminder is not available. Take its id from " + ListReminders + "."
	notePast       = "The date lies in the past."
)

type reminderArgs struct {
	Action   string  `json:"action"`
	Document string  `json:"document_id"`
	Reminder string  `json:"reminder_id"`
	Date     string  `json:"date"`
	Note     *string `json:"note"`
}

// reminder is one that is there, with the document it stands at.
type reminder struct {
	Reminder
	mine bool // the person's own, not that of a family or business
	doc  model.Document
	of   model.ID // whose it is
}

func aboutReminder(*Vocabulary, Scope) *model.ToolDef {
	return define(SetReminder, "Reminds the person of a document on a day, and changes, finishes, reopens or deletes what "+ListReminders+" shows.", []string{}, object{
		"action":      oneOfArg("default create; change, done, reopen and delete need reminder_id", "create", "change", "done", "reopen", "delete"),
		"document_id": textArg("for create: id of the document, a UUID from an earlier result"),
		"reminder_id": textArg("id of a reminder or deadline from " + ListReminders),
		"date":        textArg("day of the reminder, YYYY-MM-DD; for create, or for change if the day changes"),
		"note":        textArg("what to remember, short; for change only if it changes, empty to remove it"),
	})
}

func planReminder(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a reminderArgs
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if a.Note != nil {
		*a.Note = oneLine(StripLinks(*a.Note, ""), maxNote)
	}
	switch a.Action {
	case "", "create":
		return b.createReminder(ctx, c, a)
	case "change", "done", "reopen", "delete":
	default:
		return Plan{}, noteAction("create", "change", "done", "reopen", "delete"), nil
	}
	r, note, err := b.reminder(ctx, c.Scope, a.Reminder)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	p := Plan{Op: a.Action, Documents: []model.ID{r.doc.ID}, Reach: ReachEdit}
	if !r.mine { // that of a family or business, or it follows from the document for all who see it
		p.Reach = ReachWide
		if r.Kind != model.DeadlineReminder {
			p.Reach = reachOf([]model.Document{r.doc}, ReachEdit)
		}
	}
	switch a.Action {
	case "change":
		return b.changeReminder(ctx, c, a, r, p)
	case "delete":
		return deleteReminder(c, r, p)
	}
	return finishReminder(c, r, p, a.Action == "done")
}

func (b *Box) createReminder(ctx context.Context, c Call, a reminderArgs) (Plan, string, error) {
	docs, note, err := b.targets(ctx, c.Scope, []string{a.Document})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	date, note := b.day(a.Date)
	if note != "" {
		return Plan{}, note, nil
	}
	text := ""
	if a.Note != nil {
		text = *a.Note
	}
	// A reminder is the person's own, whoever has the document.
	p := Plan{Op: "create", Reach: ReachEdit, Documents: idsOf(docs), Calls: []app.Request{
		request("POST", "/deadlines", object{"documentId": docs[0].ID, "date": date, "note": text}),
	}}
	p.Summary = c.say("Erinnerung am ", "Reminder on ") + c.day(date) + c.say(" für ", " for ") + c.titles(docs)
	if text != "" {
		p.Summary += ": " + c.quote(text)
		if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var own []model.ID
			if err := tx.QueryRow(ctx, `select array(select id from tenants where user_id = app_user())`).Scan(&own); err != nil {
				return err
			}
			return c.noteFor(ctx, tx, &p, own)
		}); err != nil {
			return Plan{}, "", err
		}
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		var made model.Deadline
		if err := json.Unmarshal(answers[0], &made); err != nil {
			return nil, err
		}
		return []app.Request{request("DELETE", "/deadlines/"+string(made.ID), nil)}, nil
	}
	return p, "", nil
}

// instead makes the body of a change that leaves alone what is not as it was.
func instead(next, was object) object {
	body := object{"was": was}
	for field, value := range next {
		body[field] = value
	}
	return body
}

// noteFor asks before others read a note of the model in their reminders.
func (c Call) noteFor(ctx context.Context, tx pgx.Tx, p *Plan, of []model.ID) error {
	text, facts, err := c.readBy(ctx, tx, nil, of)
	if err == nil && text != "" {
		p.Reach, p.Facts = ReachAsk, facts
		p.Summary = strings.TrimSuffix(p.Summary, ".") + ". " + text + "."
	}
	return err
}

func (b *Box) changeReminder(ctx context.Context, c Call, a reminderArgs, r reminder, p Plan) (Plan, string, error) {
	if r.Kind != model.DeadlineReminder {
		return Plan{}, "This date follows from the values of the document. Change them with " + ChangeValues + " instead.", nil
	}
	body, before := object{}, object{}
	var changes []string
	if a.Date != "" {
		date, note := b.day(a.Date)
		if note != "" {
			return Plan{}, note, nil
		}
		if date != r.Date {
			body["date"], before["date"] = date, r.Date
			changes = append(changes, c.say("neuer Tag ", "new day ")+c.day(date))
		}
	}
	if a.Note != nil && *a.Note != r.Note {
		body["note"], before["note"] = *a.Note, r.Note
		if *a.Note == "" {
			changes = append(changes, c.say("die Notiz entfällt", "the note is removed"))
		} else {
			changes = append(changes, c.say("neue Notiz ", "new note ")+c.quote(*a.Note))
		}
	}
	if len(changes) == 0 {
		return Plan{}, "", nil
	}
	path := "/deadlines/" + string(r.ID)
	p.Calls = []app.Request{request("PATCH", path, instead(body, before))}
	p.Summary = c.reminder(r) + ": " + strings.Join(changes, ", ") + "."
	if a.Note != nil && *a.Note != "" && *a.Note != r.Note {
		if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return c.noteFor(ctx, tx, &p, []model.ID{r.of}) }); err != nil {
			return Plan{}, "", err
		}
	}
	p.Undo = undoWith(request("PATCH", path, instead(before, body)))
	return p, "", nil
}

func finishReminder(c Call, r reminder, p Plan, done bool) (Plan, string, error) {
	if r.Kind != model.DeadlineReminder && !r.doc.Access.CanEdit {
		return Plan{}, "The person may only read this document, so this deadline is not theirs to change.", nil
	}
	if r.Done == done {
		return Plan{}, "", nil
	}
	path := "/deadlines/" + string(r.ID)
	p.Calls = []app.Request{request("PATCH", path, instead(object{"done": done}, object{"done": !done}))}
	p.Summary = c.reminder(r) + c.say(" ist dann wieder offen.", " will be open again.")
	if done {
		p.Summary = c.reminder(r) + c.say(" wird als erledigt markiert.", " will be marked as done.")
	}
	p.Undo = undoWith(request("PATCH", path, instead(object{"done": !done}, object{"done": done})))
	return p, "", nil
}

func deleteReminder(c Call, r reminder, p Plan) (Plan, string, error) {
	if r.Kind != model.DeadlineReminder {
		return Plan{}, "This deadline follows from the document and cannot be deleted. It can be marked as done.", nil
	}
	p.Calls = []app.Request{request("DELETE", "/deadlines/"+string(r.ID), nil)}
	p.Summary = c.reminder(r) + c.say(" wird gelöscht.", " will be deleted.")
	// A new one is always open and belongs to who makes it.
	if r.mine && !r.Done {
		p.Reach = ReachWide
		p.Undo = undoWith(request("POST", "/deadlines", object{"documentId": r.doc.ID, "date": r.Date, "note": r.Note}))
	} else {
		p.Reach = ReachAsk
		p.Summary += c.say(" Das lässt sich nicht rückgängig machen.", " This cannot be undone.")
	}
	return p, "", nil
}

// reminder loads one at a document that the AI may see.
func (b *Box) reminder(ctx context.Context, s Scope, text string) (r reminder, note string, err error) {
	id, err := model.ParseID(strings.TrimSpace(text))
	if err != nil {
		return r, noteNoReminder, nil
	}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select l.id, l.kind, l.date::text, coalesce(l.note, ''), l.done_at is not null, l.document_id,
				not l.derived and exists (select 1 from tenants t where t.id = l.tenant_id and t.user_id = app_user()), l.tenant_id
			from deadlines l where l.id = $1`, id).Scan(&r.ID, &r.Kind, &r.Date, &r.Note, &r.Done, &r.doc.ID, &r.mine, &r.of)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, noteNoReminder, nil
	}
	if err != nil {
		return r, "", err
	}
	docs, note, err := b.targets(ctx, s, []string{string(r.doc.ID)})
	if err != nil {
		return r, "", err
	}
	if note != "" { // not that there is one at a hidden document
		return r, noteNoReminder, nil
	}
	r.doc = docs[0]
	return r, "", nil
}

func (b *Box) day(text string) (model.Date, string) {
	date, err := model.ParseDate(text)
	switch {
	case err != nil || date == "":
		return "", noteDates
	case date < model.DateOf(b.now()):
		return "", notePast
	}
	return date, ""
}

// reminder names one in a summary.
func (c Call) reminder(r reminder) string {
	what := c.say("Erinnerung", "Reminder")
	switch r.Kind {
	case model.DeadlineDue:
		what = c.say("Zahlungsfrist", "Payment deadline")
	case model.DeadlineCancelBy:
		what = c.say("Kündigungsfrist", "Deadline to cancel")
	case model.DeadlineWarranty:
		what = c.say("Ende der Garantie", "End of the warranty")
	}
	s := what + c.say(" am ", " on ") + c.day(r.Date) + c.say(" für ", " for ") + c.quote(r.doc.Title)
	if r.Note != "" {
		s += " (" + c.quote(r.Note) + ")"
	}
	return s
}

func aboutReminders(_ *Vocabulary, s Scope) *model.ToolDef {
	properties := object{"done": object{"type": "boolean", "description": "true lists those that are done, newest first; default false, those that are open"}}
	if !s.OneDocument {
		properties["document_id"] = textArg("only those of this document, a UUID from an earlier result")
	}
	return define(ListReminders, "Lists reminders and deadlines with their ids: days to pay, to cancel, and the end of a warranty, which follow from the documents, and what the person wants to be reminded of.", []string{}, properties)
}

func listReminders(ctx context.Context, b *Box, c Call) (Output, error) {
	var a struct {
		Document string `json:"document_id"`
		Done     bool   `json:"done"`
	}
	if !into(c, &a) {
		return invalid(noteInvalid), nil
	}
	f, _, err := b.filter(ctx, c.Scope, arguments{})
	if err != nil {
		return Output{}, err
	}
	f.AI, f.ForAI = model.AIStandard, true
	if a.Document != "" {
		id, _, excluded, err := b.allowed(ctx, c.Scope, a.Document)
		if err != nil || id == "" {
			return Output{Note: noteGone, Excluded: excluded}, err
		}
		f.IDs = []model.ID{id}
	}
	byDocument := map[model.ID][]Reminder{}
	var ids []model.ID
	n := 0
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		order := " order by l.date, l.id"
		if a.Done {
			order = " order by l.date desc, l.id desc"
		}
		sql := `select d.id, l.id, l.kind, l.date::text, coalesce(l.note, ''), l.done_at is not null from deadlines l join documents d on d.id = l.document_id
			where ` + db.DocumentWhere(f, &args) + ` and (l.done_at is not null) = ` + args.Add(a.Done) + `::boolean` + order + ` limit ` + args.Add(maxReminders+1)
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		var id model.ID
		var r Reminder
		_, err = pgx.ForEachRow(rows, []any{&id, &r.ID, &r.Kind, &r.Date, &r.Note, &r.Done}, func() error {
			if n++; n > maxReminders {
				return nil
			}
			if byDocument[id] == nil {
				ids = append(ids, id)
			}
			byDocument[id] = append(byDocument[id], r)
			return nil
		})
		return err
	}); err != nil {
		return Output{}, err
	}
	docs, err := b.App.Services.Documents().ByIDs(ctx, ids)
	if err != nil {
		return Output{}, err
	}
	var out Output
	for _, d := range docs {
		if d.AIPolicy != model.AIStandard {
			continue
		}
		i := b.item(ctx, d)
		i.Facts, i.Reminders, i.N = nil, byDocument[d.ID], b.number(d.ID, 0, d.Title)
		out.Items = append(out.Items, i)
	}
	if n > maxReminders {
		out.Note = "Only the first " + strconv.Itoa(maxReminders) + " are listed. Ask for those of one document."
	}
	return out, nil
}
