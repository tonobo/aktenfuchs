package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	searchLimit  = 8      // documents
	readLimit    = 40_000 // characters of one document at a time
	citedSources = 10
	listLimit    = 50        // documents on a page
	maxNote      = 200       // characters
	lastPage     = 1_000_000 // what comes behind it is not worth a look
	maxRelated   = 50        // documents named with another one

	noteInvalid     = "The arguments are not valid for this tool."
	noteDates       = "Dates must be days such as 2025-01-31."
	noteStatus      = "status must be inbox or filed."
	noteAmounts     = "Amounts must be numbers such as 50.00."
	noteGone        = "This document is not available."
	noteUnavailable = "This tool is not available right now."
)

// Box runs the tools.
type Box struct {
	App *app.App
	// Number gives a place its number to cite; page 0 is the whole document.
	// Nil: no numbers.
	Number func(document model.ID, page int, title string) int
	// Link makes the address of a document; nil: none.
	Link func(document model.ID) string
	Now  func() time.Time
	// Archive is for the tools of Vocabulary.Archive: results say what they do
	// not contain, because sums will be relied on.
	Archive bool
	// Act carries out a plan or proposes it. Without it there are no tools that
	// change something, whatever a program asks for.
	Act func(ctx context.Context, c Call, p Plan) (Output, error)
}

// Call is what the model wants.
type Call struct {
	Name      string
	Arguments json.RawMessage
	Scope     Scope
	// Derived are the documents the model has read before it made the call.
	Derived []model.ID
	// Mails are those of them whose mail the model has read.
	Mails  []model.ID
	Locale string // for the summary of an action
}

// arguments of all tools together.
type arguments struct {
	Query         string     `json:"query"`
	DocumentID    string     `json:"document_id"`
	PageFrom      int        `json:"page_from"`
	PageTo        int        `json:"page_to"`
	Category      string     `json:"category"`
	Correspondent string     `json:"correspondent"`
	Tag           string     `json:"tag"`
	From          string     `json:"from"`
	To            string     `json:"to"`
	AmountMin     looseText  `json:"amount_min"`
	AmountMax     looseText  `json:"amount_max"`
	Key           string     `json:"key"`
	AmountKind    string     `json:"amount_kind"`
	Aggregate     string     `json:"aggregate"`
	GroupBy       looseTexts `json:"group_by"`
	Owner         string     `json:"owner"`
	Status        string     `json:"status"`
	Missing       string     `json:"missing"`
	Page          int        `json:"page"`
}

// lacks are the conditions for "missing", on "documents d".
var lacks = map[string]string{
	"amount":        "not exists (select 1 from facts x where x.document_id = d.id and x.key in ('gross', 'net') and x.num is not null)",
	"date":          "d.doc_date is null",
	"correspondent": "d.correspondent_name is null",
	"category":      "d.category_id is null and not exists (select 1 from document_categories x where x.document_id = d.id)",
}

var (
	missingValues = slices.Sorted(maps.Keys(lacks))
	statusValues  = []string{string(model.StatusInbox), string(model.StatusFiled)}
)

// invalid tells the model what to change.
func invalid(note string) Output { return Output{Note: note, Invalid: true} }

// looseText accepts a number where a text is expected; models mix them up.
type looseText string

func (t *looseText) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = strings.TrimSpace(string(b))
	}
	if s != "null" {
		*t = looseText(s)
	}
	return nil
}

type looseTexts []string

func (t *looseTexts) UnmarshalJSON(b []byte) error {
	var list []string
	if json.Unmarshal(b, &list) == nil {
		*t = list
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	if one != "" {
		*t = []string{one}
	}
	return nil
}

// Known returns the name of a tool for the metrics. What is none of ours was
// made up by a model, or by the program at the other end.
func Known(name string) string {
	if slices.Contains([]string{Search, Get, Facts, Tags, Correspondents, List}, name) || Changes(name) ||
		slices.ContainsFunc(lookTools(), func(t lookTool) bool { return t.name == name }) {
		return name
	}
	return metrics.Unknown
}

// Result says for the metrics how a call ended.
func Result(out Output, err error) string {
	switch {
	case err != nil:
		return metrics.Error
	case out.Note != "":
		return "note"
	}
	return metrics.OK
}

// Run does what the model wants. What the model got wrong is a note in the
// output, so that it can try again; an error means that we have a problem.
func (b *Box) Run(ctx context.Context, c Call) (Output, error) {
	var a arguments
	// Postgres stores no NUL character, and no name has one.
	if json.Unmarshal(c.Arguments, &a) != nil || bytes.Contains(c.Arguments, []byte(`\u0000`)) {
		return invalid(noteInvalid), nil
	}
	var out Output
	var err error
	switch c.Name {
	case Search:
		out, err = b.search(ctx, c, a)
	case Get:
		out, err = b.read(ctx, c, a)
	case Facts:
		out, err = b.facts(ctx, c, a)
	case Tags, Correspondents:
		out, err = b.names(ctx, c)
	case List:
		out, err = b.list(ctx, c, a)
	default:
		look := slices.IndexFunc(lookTools(), func(t lookTool) bool { return t.name == c.Name })
		switch {
		case b.Act == nil || look < 0 && !Changes(c.Name): // also for a tool that this caller must not use
			return Output{Note: "There is no such tool."}, nil
		case look >= 0:
			out, err = lookTools()[look].run(ctx, b, c)
		default:
			return b.change(ctx, c)
		}
	}
	if errors.Is(err, app.ErrUnavailable) {
		return Output{Note: noteUnavailable}, nil
	}
	if err == nil {
		err = b.markMails(ctx, &out)
	}
	if err == nil {
		return out, nil
	}
	// Also what only the database notices, such as the year 0.
	if e := httpx.FromError(err); e.Status == http.StatusBadRequest || e.Status == http.StatusUnprocessableEntity {
		if b.Archive { // may repeat words of the model, which a chat would keep
			return invalid(noteInvalid + " " + e.Message), nil
		}
		return invalid(noteInvalid), nil
	}
	return out, err
}

// markMails finds the titles that are the subject of the mail a document came
// with. They are left out at once if the mail is closed to the AI, and later if
// it is closed then.
func (b *Box) markMails(ctx context.Context, out *Output) error {
	var ids []model.ID
	for _, i := range slices.Concat(out.Items, out.Sources) {
		ids = append(ids, i.ID)
		for _, r := range i.Related {
			ids = append(ids, r.ID)
		}
	}
	for _, r := range out.Rows {
		if r.Document != "" {
			ids = append(ids, r.Document)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	closed := map[model.ID]bool{} // of those whose title is a subject
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, app_mail_closed(id) from documents where id = any ($1::uuid[]) and title <> ''
			and position(lower(title) in lower(regexp_replace(source ->> 'subject', '\s+', ' ', 'g'))) > 0`, ids)
		if err != nil {
			return err
		}
		var id model.ID
		var is bool
		_, err = pgx.ForEachRow(rows, []any{&id, &is}, func() error { closed[id] = is; return nil })
		return err
	}); err != nil {
		return err
	}
	mark := func(id model.ID, title *string, marked *bool) {
		is, ok := closed[id]
		if *marked = ok; is {
			*title = untitled
		}
	}
	for _, items := range [][]Item{out.Items, out.Sources} {
		for i := range items {
			mark(items[i].ID, &items[i].Title, &items[i].MailTitle)
			for n := range items[i].Related {
				r := &items[i].Related[n]
				mark(r.ID, &r.Title, &r.MailTitle)
			}
		}
	}
	for i := range out.Rows {
		mark(out.Rows[i].Document, &out.Rows[i].Title, &out.Rows[i].MailTitle)
	}
	return nil
}

// filter turns the arguments into a filter. wrong says what makes no sense.
// Names that fit nothing give a filter that fits nothing: whether a name exists
// only on documents without AI is not for the model to know.
func (b *Box) filter(ctx context.Context, s Scope, a arguments) (f model.DocumentFilter, wrong string, err error) {
	if s.OneDocument {
		return model.DocumentFilter{ForAI: true, AIClosed: s.Closed, IDs: slices.DeleteFunc([]model.ID{s.Document}, func(id model.ID) bool { return id == "" })}, "", nil
	}
	f.Tenant, f.AIClosed = s.Tenant, s.Closed // ForAI only where nobody counts what is left out
	if f.From.UnmarshalText([]byte(a.From)) != nil || f.To.UnmarshalText([]byte(a.To)) != nil {
		return f, noteDates, nil
	}
	if a.Status != "" && !slices.Contains(statusValues, a.Status) {
		return f, noteStatus, nil
	}
	f.Status = model.DocStatus(a.Status)
	f.AmountMin, f.AmountMax = string(a.AmountMin), string(a.AmountMax)
	for _, v := range []string{f.AmountMin, f.AmountMax} {
		if v != "" && !model.ValidAmount(v) {
			return f, noteAmounts, nil
		}
	}
	if a.Category == "" && a.Correspondent == "" && a.Tag == "" && a.Owner == "" {
		return f, "", nil
	}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if a.Owner != "" && f.Tenant == "" {
			// Owners of shared documents too.
			err := tx.QueryRow(ctx, `select t.id from app_directory() t where lower(t.name) = lower($1)
				and (t.id = any (app_read_tenants()) or exists (select 1 from documents d where d.tenant_id = t.id))
				order by t.id = any (app_read_tenants()) desc, t.user_id = app_user() desc nulls last, t.id limit 1`, a.Owner).Scan(&f.Tenant)
			if errors.Is(err, pgx.ErrNoRows) {
				wrong = "There is no such owner."
				return nil
			}
			if err != nil {
				return err
			}
		}
		if a.Category != "" {
			err := tx.QueryRow(ctx, `select c.id from categories c join tenants t on t.id = c.tenant_id
				where c.key = $1 or lower(c.name) = lower($1) order by t.user_id = app_user() desc nulls last, c.key = $1 desc nulls last, c.id limit 1`, a.Category).Scan(&f.Category)
			if errors.Is(err, pgx.ErrNoRows) {
				f.IDs = []model.ID{}
			} else if err != nil {
				return err
			}
		}
		// By name, since the owners of shared documents have their own lists.
		among := func(sql, name string) error {
			rows, err := tx.Query(ctx, sql, name)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
			if f.IDs != nil {
				ids = slices.DeleteFunc(ids, func(id model.ID) bool { return !slices.Contains(f.IDs, id) })
			}
			f.IDs = append([]model.ID{}, ids...)
			return err
		}
		if a.Correspondent != "" {
			// Parts of the name; only if there are none, similar ones.
			if err := among(`with c as materialized (select document_id, score from app_trgm_correspondents($1, null, array(select id from documents)))
				select document_id from c where score = 1 or (score >= 0.6 and not exists (select 1 from c where score = 1))`, a.Correspondent); err != nil {
				return err
			}
		}
		if a.Tag != "" {
			return among(`select distinct dt.document_id from document_tags dt join tags t on t.id = dt.tag_id where dt.state = 'confirmed' and lower(t.name) = lower($1)`, a.Tag)
		}
		return nil
	})
	return f, wrong, err
}

func (b *Box) search(ctx context.Context, c Call, a arguments) (Output, error) {
	f, wrong, err := b.filter(ctx, c.Scope, a)
	if err != nil || wrong != "" {
		return invalid(wrong), err
	}
	out := Output{Summary: strings.TrimSpace(a.Query)}
	r := model.SearchRequest{Query: a.Query, Filter: f, Limit: searchLimit, NoPeriod: f.From != "" || f.To != "", ExcludeNoAI: true, Passages: true, QueryDocs: c.Derived, QueryMails: c.Mails}
	found, err := b.App.Services.Searcher().Search(ctx, r)
	if err != nil {
		return out, err
	}
	out.Excluded = found.ExcludedNoAI
	if len(found.Items) == 0 && (a.Category != "" || a.Correspondent != "" || a.Tag != "" || found.Interpreted.PeriodText != "") {
		a.Category, a.Correspondent, a.Tag = "", "", ""
		r.NoPeriod = true // the date in the query need not be that of the document
		if r.Filter, _, err = b.filter(ctx, c.Scope, a); err != nil {
			return out, err
		}
		if found, err = b.App.Services.Searcher().Search(ctx, r); err != nil {
			return out, err
		}
		if len(found.Items) > 0 {
			out.Note = "Nothing fits the filters category, correspondent, tag or the date in the query. These documents were found without them."
		}
		out.Excluded = max(out.Excluded, found.ExcludedNoAI)
	}
	for _, h := range found.Items {
		item := b.item(ctx, h.Document)
		for _, p := range found.Passages {
			if p.DocumentID == item.ID {
				item.Pages = append(item.Pages, Page{N: b.number(item.ID, p.PageFrom, item.Title), Page: p.PageFrom, Text: p.Text, Mail: p.Mail})
			}
		}
		if len(item.Pages) == 0 {
			item.N = b.number(item.ID, 0, item.Title)
		}
		out.Items = append(out.Items, item)
	}
	if len(found.Items) == searchLimit && out.Note == "" && !c.Scope.OneDocument {
		out.Note = "These are the best results, there may be more. For all documents of a period, sender or category use "
		if b.Archive {
			out.Note += "list_documents."
		} else {
			out.Note += `query_facts with "list", or search with other words.`
		}
	}
	return out, nil
}

// list goes through all documents that fit.
func (b *Box) list(ctx context.Context, c Call, a arguments) (Output, error) {
	f, wrong, err := b.filter(ctx, c.Scope, a)
	if err != nil || wrong != "" {
		return invalid(wrong), err
	}
	return b.pages(ctx, f, a)
}

// pages gives the documents of a filter, page by page.
func (b *Box) pages(ctx context.Context, f model.DocumentFilter, a arguments) (Output, error) {
	all := f
	f.AI, f.ForAI = model.AIStandard, true
	missing := "true"
	if a.Missing != "" {
		if missing = lacks[a.Missing]; missing == "" {
			return invalid("missing must be one of: " + strings.Join(missingValues, ", ") + "."), nil
		}
	}
	page := min(max(a.Page, 1), lastPage)
	var ids []model.ID
	var total, excluded int
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		from := ` from documents d where ` + db.DocumentWhere(f, &args) + ` and ` + missing
		if err := tx.QueryRow(ctx, `select count(*)`+from, args...).Scan(&total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select d.id`+from+` order by coalesce(d.doc_date, d.added_at::date), d.id limit `+args.Add(listLimit)+` offset `+args.Add((page-1)*listLimit), args...)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[model.ID]); err != nil || b.Archive {
			return err
		}
		args = nil
		return tx.QueryRow(ctx, `select count(*) from documents d where `+db.DocumentWhere(all, &args)+` and `+db.WithoutAI(all, &args), args...).Scan(&excluded)
	}); err != nil {
		return Output{}, err
	}
	found, err := b.App.Services.Documents().ByIDs(ctx, ids)
	if err != nil {
		return Output{}, err
	}
	out := Output{Summary: a.Missing, Excluded: excluded}
	for _, d := range found {
		if d.AIPolicy == model.AIStandard {
			i := b.item(ctx, d)
			i.N = b.number(d.ID, 0, d.Title)
			out.Items = append(out.Items, i)
		}
	}
	pages := (total + listLimit - 1) / listLimit
	switch {
	case total == 0:
	case page > pages:
		out.Note = "There is no such page. " + count(total) + " fit, on " + strconv.Itoa(pages) + " pages."
	case page < pages:
		out.Note = "Page " + strconv.Itoa(page) + " of " + strconv.Itoa(pages) + ", " + count(total) + " in all. Go on with page " + strconv.Itoa(page+1) + "."
		if !b.Archive && f.Status == model.StatusInbox {
			out.Note += " If you file these first, ask for page 1 again."
		}
	default:
		out.Note = "This is the end of the list, " + count(total) + " in all."
	}
	return out, nil
}

func count(documents int) string {
	if documents == 1 {
		return "1 document"
	}
	return strconv.Itoa(documents) + " documents"
}

func (b *Box) item(ctx context.Context, d model.Document) Item {
	actor, _ := tenancy.For(ctx)
	i := Item{ID: d.ID, Title: d.Title, Owner: d.TenantName, PageCount: d.PageCount, Shared: !actor.CanRead(d.TenantID), Status: statusOf(d.Status)}
	if d.DocDate != nil {
		i.Date = string(*d.DocDate)
	}
	if d.Correspondent != nil {
		i.Correspondent = d.Correspondent.Name
	}
	if d.Category != nil {
		i.Category = d.Category.Name
	}
	for _, t := range d.Tags {
		i.Tags = append(i.Tags, t.Name)
	}
	for _, f := range d.Facts {
		i.Facts = append(i.Facts, Fact{Key: f.Key, Value: f.Value, Currency: f.Currency})
	}
	if b.Link != nil {
		i.URL = b.Link(d.ID)
	}
	return i
}

// statusOf leaves out what is told in another way: that a document lies in the
// trash or behind another one.
func statusOf(s model.DocStatus) string {
	if s == model.StatusProcessing || slices.Contains(statusValues, string(s)) {
		return string(s)
	}
	return ""
}

func (b *Box) number(document model.ID, page int, title string) int {
	if b.Number == nil {
		return 0
	}
	return b.Number(document, page, title)
}

// allowed checks that the document may be used here and now.
func (b *Box) allowed(ctx context.Context, s Scope, text string) (id model.ID, title string, excluded int, err error) {
	id, err = model.ParseID(strings.TrimSpace(text))
	if err != nil || (s.OneDocument && id != s.Document) {
		return "", "", 0, nil
	}
	var policy model.AIPolicy
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select title, case when tenant_id = any (coalesce($3::uuid[], '{}')) or mime = 'message/rfc822' and app_mail_closed(id) then 'none' else ai_policy end
			from documents where id = $1 and status <> 'trashed' and ($2::uuid is null or tenant_id = $2::uuid)`, id, s.Tenant, s.Closed).Scan(&title, &policy)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", "", 0, nil
	case err != nil:
		return "", "", 0, err
	case policy != model.AIStandard:
		return "", "", 1, nil
	}
	return id, title, 0, nil
}

func (b *Box) read(ctx context.Context, c Call, a arguments) (Output, error) {
	id, title, excluded, err := b.allowed(ctx, c.Scope, a.DocumentID)
	if err != nil || id == "" {
		return Output{Note: noteGone, Excluded: excluded}, err
	}
	d, err := b.App.Services.Documents().Get(ctx, id)
	if errors.Is(err, httpx.ErrNotFound) || (err == nil && (d.AIPolicy != model.AIStandard || d.Status == model.StatusTrashed)) {
		return Output{Note: noteGone}, nil
	}
	if err != nil {
		return Output{}, err
	}
	out := Output{Summary: title}
	item := b.item(ctx, d.Document)
	from, to := min(max(a.PageFrom, 1), lastPage), min(a.PageTo, lastPage)
	if to < from {
		to = lastPage
	}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select p.n, p.text, p.owner_only from pages p join documents d on d.id = p.document_id and d.ai_policy = 'standard'
			where p.document_id = $1 and p.n between $2::int and $3::int
				and (not p.owner_only and d.mime <> 'message/rfc822' or not app_mail_closed(d.id)) order by p.n`, id, from, to)
		if err != nil {
			return err
		}
		left := readLimit
		var n int
		var text string
		var mail bool
		_, err = pgx.ForEachRow(rows, []any{&n, &text, &mail}, func() error {
			if left <= 0 {
				if out.Note == "" {
					out.Note = "There is more. Go on with page_from " + strconv.Itoa(n) + "."
				}
				return nil
			}
			if r := []rune(text); len(r) > left {
				text = string(r[:left])
				out.Note = "Page " + strconv.Itoa(n) + " was cut off, it is very long."
			}
			left -= len([]rune(text))
			item.Pages = append(item.Pages, Page{N: b.number(id, n, item.Title), Page: n, Text: text, Mail: mail})
			return nil
		})
		return err
	})
	if len(item.Pages) == 0 {
		item.N = b.number(id, 0, item.Title)
		out.Note = cmp.Or(out.Note, "There is no text for these pages.")
	}
	if err == nil && b.Act != nil && from == 1 {
		var more bool
		if more, err = b.around(ctx, c.Scope, d, &item); more {
			out.Note = strings.TrimSpace(out.Note + " Only the first " + strconv.Itoa(maxRelated) + " related documents are listed.")
		}
	}
	out.Items = []Item{item}
	return out, err
}

// around adds what the page of the document shows beside its text, so that the
// model knows what it can change. more: there are other documents than those.
func (b *Box) around(ctx context.Context, s Scope, d model.DocumentDetail, i *Item) (more bool, err error) {
	for _, t := range d.SuggestedTags {
		i.SuggestedTags = append(i.SuggestedTags, t.Name)
	}
	var related []Related
	add := func(as string, parts ...model.Part) {
		for _, p := range parts {
			related = append(related, Related{ID: p.ID, Title: p.Title, As: as})
		}
	}
	add(asPart, d.MadeOf...)
	add(asDuplicate, d.Duplicates...)
	if d.PartOf != nil {
		as := asWhole
		if d.DuplicateOf == d.PartOf.ID {
			as = asFront
		}
		add(as, *d.PartOf)
	}
	for _, l := range d.Links {
		switch l.Kind {
		case model.LinkDocument:
			add(asLinked, model.Part{ID: model.ID(l.TargetID), Title: l.Title})
		case model.LinkURL: // what follows the path can be a key
			if u, err := url.Parse(l.URL); err == nil && u.Host != "" {
				i.Links = append(i.Links, oneLine(u.Host+u.EscapedPath(), maxAddress))
			}
		}
	}
	if s.OneDocument {
		related = nil
	}
	offers, err := b.reachOffers(ctx, []model.ID{d.ID})
	if err != nil {
		return false, err
	}
	for _, o := range offers {
		t := target(o.Target, o.Name)
		i.OfferedTo = &Target{ID: t.ID, Name: t.Name}
	}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if d.Access.Owner {
			if i.SharedWith, err = sharedWith(ctx, tx, d); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `select id, kind, date::text, coalesce(note, '') from deadlines where document_id = $1 and done_at is null order by date, id limit $2`, d.ID, maxReminders)
		if err != nil {
			return err
		}
		if i.Reminders, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (r Reminder, err error) {
			return r, row.Scan(&r.ID, &r.Kind, &r.Date, &r.Note)
		}); err != nil || len(related) == 0 {
			return err
		}
		ids := []model.ID{}
		for _, r := range related {
			if r.ID != "" {
				ids = append(ids, r.ID)
			}
		}
		// Only what this chat may read, as in load.
		var args db.Args
		rows, err = tx.Query(ctx, `select d.id, d.tenant_id <> all (app_read_tenants()) from documents d where d.id = any (`+args.Add(ids)+`::uuid[]) and d.status <> 'trashed'
			and (`+args.Add(s.Tenant)+`::uuid is null or d.tenant_id = `+args.Add(s.Tenant)+`::uuid) and not `+db.WithoutAI(model.DocumentFilter{AIClosed: s.Closed}, &args), args...)
		if err != nil {
			return err
		}
		foreign := map[model.ID]bool{} // and those that are missing here do not exist
		var id model.ID
		var is bool
		if _, err = pgx.ForEachRow(rows, []any{&id, &is}, func() error { foreign[id] = is; return nil }); err != nil {
			return err
		}
		for _, r := range related {
			is, ok := foreign[r.ID]
			if !ok {
				continue
			}
			if len(i.Related) == maxRelated {
				more = true
				break
			}
			r.Shared = is
			i.Related = append(i.Related, r)
		}
		return nil
	})
	return more, err
}

// sharedWith lists who else sees a document of the person's own side, and why.
func sharedWith(ctx context.Context, tx pgx.Tx, d model.DocumentDetail) (out []Target, err error) {
	rights := map[model.ID]model.Permission{}
	rows, err := tx.Query(ctx, `select share_id, permission from document_grants where document_id = $1`, d.ID)
	if err != nil {
		return nil, err
	}
	var id model.ID
	var right model.Permission
	if _, err = pgx.ForEachRow(rows, []any{&id, &right}, func() error { rights[id] = right; return nil }); err != nil {
		return nil, err
	}
	for _, v := range d.Access.SharedVia {
		t := target(v.TargetTenantID, v.TargetName)
		direct := slices.ContainsFunc(d.Shares, func(s model.Share) bool { return s.ID == v.ShareID })
		out = append(out, Target{ID: t.ID, Name: t.Name, Permission: rights[v.ShareID], Indirect: !direct})
	}
	return out, nil
}

func (b *Box) facts(ctx context.Context, c Call, a arguments) (Output, error) {
	f, wrong, err := b.filter(ctx, c.Scope, a)
	if err != nil || wrong != "" {
		return invalid(wrong), err
	}
	if a.Key == model.FactAmountKind { // meant is the amount of this kind
		a.Key = model.FactGross
	}
	key := cmp.Or(a.Key, model.FactGross)
	if _, ok := model.FactTypes[key]; !ok {
		return invalid("There is no such key."), nil
	}
	// All documents, not only those with an amount.
	every := a.Key == "" && a.AmountKind == "" && (a.Aggregate == model.AggregateCount || a.Aggregate == model.AggregateList && f.Status != "")
	if every {
		key = ""
	}
	var summary []string
	for _, s := range append([]string{key, a.AmountKind, a.Aggregate, a.Status, a.Category, a.Correspondent, a.Tag, a.From, a.To}, a.GroupBy...) {
		if s != "" {
			summary = append(summary, s)
		}
	}
	if every && a.Aggregate == model.AggregateList {
		a.Missing = ""
		out, err := b.pages(ctx, f, a)
		out.Summary = strings.Join(summary, " · ")
		return out, err
	}
	r, err := b.App.Services.Facts().Query(ctx, model.FactsQuery{Filter: f, Key: key, AmountKind: a.AmountKind, Aggregate: a.Aggregate, GroupBy: a.GroupBy, ExcludeNoAI: true, Limit: 100})
	if err != nil {
		return Output{}, err
	}
	out := Output{Excluded: r.ExcludedNoAI, Documents: r.Documents}
	out.Summary = strings.Join(summary, " · ")
	for _, row := range r.Rows {
		o := Row{Group: row.Group, Value: row.Value, Currency: row.Currency, Count: row.Count, Document: row.DocumentID, Title: row.Title, AmountKind: row.AmountKind}
		if row.Date != nil {
			o.Date = string(*row.Date)
		}
		if b.Link != nil && row.DocumentID != "" {
			o.URL = b.Link(row.DocumentID)
		}
		out.Rows = append(out.Rows, o)
	}
	if r.Truncated {
		out.Note = "There are more rows. Narrow the filters or group the result."
		if b.Archive && a.Aggregate == model.AggregateList {
			out.Note = "There are more rows. Use list_documents, which has pages."
		}
	}
	if b.Archive && key == model.FactGross && a.Aggregate != model.AggregateCount {
		if err := b.noteWithoutAmount(ctx, f, &out); err != nil {
			return out, err
		}
	}
	if len(out.Rows) == 0 {
		return out, nil
	}
	// The result names at most 200 documents, but all of them count when one is
	// taken back. So take everything the filter leaves, which is never too few.
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		f.AI, f.ForAI = model.AIStandard, true
		sql := `select d.id from documents d where ` + db.DocumentWhere(f, &args)
		if key != "" {
			sql += ` and exists (select 1 from facts x where x.document_id = d.id and x.key = any (` + args.Add([]string{key, model.FactNet}) + `::text[]))`
		}
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		all, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
		if err != nil {
			return err
		}
		out.Documents = append(out.Documents, all...)
		slices.Sort(out.Documents)
		out.Documents = slices.Compact(out.Documents)

		rows, err = tx.Query(ctx, `select id, title, coalesce(doc_date::text, ''), tenant_id <> all (app_read_tenants()) from documents where id = any ($1::uuid[]) order by array_position($1::uuid[], id)`,
			r.Documents[:min(len(r.Documents), citedSources)])
		if err != nil {
			return err
		}
		out.Sources, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (i Item, err error) { return i, r.Scan(&i.ID, &i.Title, &i.Date, &i.Shared) })
		if err != nil {
			return err
		}
		var listed []model.ID
		for _, row := range out.Rows {
			if row.Document != "" {
				listed = append(listed, row.Document)
			}
		}
		if len(listed) == 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `select d.id, d.tenant_id <> all (app_read_tenants()), `+db.Status+` from documents d where d.id = any ($1::uuid[])`, listed)
		if err != nil {
			return err
		}
		var id model.ID
		var shared bool
		var status model.DocStatus
		_, err = pgx.ForEachRow(rows, []any{&id, &shared, &status}, func() error {
			for i := range out.Rows {
				if out.Rows[i].Document == id {
					out.Rows[i].Shared, out.Rows[i].Status = shared, statusOf(status)
				}
			}
			return nil
		})
		return err
	})
	for i := range out.Sources {
		out.Sources[i].N = b.number(out.Sources[i].ID, 0, out.Sources[i].Title)
		if b.Link != nil {
			out.Sources[i].URL = b.Link(out.Sources[i].ID)
		}
	}
	return out, err
}

// noteWithoutAmount says that a sum does not know everything.
func (b *Box) noteWithoutAmount(ctx context.Context, f model.DocumentFilter, out *Output) error {
	var n int
	err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		f.AI, f.ForAI = model.AIStandard, true
		return tx.QueryRow(ctx, `select count(*) from documents d where `+db.DocumentWhere(f, &args)+` and `+lacks["amount"], args...).Scan(&n)
	})
	if n > 0 {
		out.Note = strings.TrimSpace(out.Note + " Not counted, because no amount is known: " + count(n) + ". See list_documents with missing amount.")
	}
	return err
}

func (b *Box) names(ctx context.Context, c Call) (out Output, err error) {
	if c.Scope.OneDocument {
		return Output{Note: noteUnavailable}, nil
	}
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		v, err := LoadVocabulary(ctx, tx, c.Scope.Tenant, c.Scope.Closed)
		if err != nil {
			return err
		}
		if c.Name == Tags {
			out.Names = append(v.list(kindTag), v.customCategories()...)
		} else {
			out.Names = v.list(kindCorrespondent)
		}
		if len(out.Names) >= maxNames {
			out.Note = "Only the " + strconv.Itoa(maxNames) + " most used are listed."
		}
		return nil
	})
	return out, err
}

// change hands a plan to the chat, which carries it out or asks the person.
func (b *Box) change(ctx context.Context, c Call) (Output, error) {
	p, note, err := b.Plan(ctx, c)
	if err != nil {
		return Output{}, err
	}
	if note != "" {
		return invalid(note), nil
	}
	return b.Act(ctx, c, p)
}

// SharesOfTag returns the tenants that would see the document with this tag, and
// their names. With lock that stays so until the end of the transaction.
func SharesOfTag(ctx context.Context, tx pgx.Tx, document model.ID, tag string, lock bool) (ids []model.ID, names []string, err error) {
	rows, err := tx.Query(ctx, `select tenant, name from app_tag_shares($1, $2, $3)`, document, tag, lock)
	if err != nil {
		return nil, nil, err
	}
	var id model.ID
	var name string
	_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error { ids, names = append(ids, id), append(names, name); return nil })
	return ids, names, err
}

func (b *Box) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func oneLine(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > limit {
		s = strings.TrimSpace(string(r[:limit]))
	}
	return s
}
