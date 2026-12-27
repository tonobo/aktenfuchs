package tools

import (
	"slices"

	"aktenfuchs/internal/model"
)

// Scope limits the documents of a chat.
type Scope struct {
	Tenant      model.ID // only documents of this owner
	Document    model.ID // only this one, with OneDocument
	OneDocument bool     // even if Document is empty, because it was deleted
	// Closed are owners whose documents the AI that answers must not see.
	Closed []model.ID
}

// Output is what a tool returned. It is stored with the chat. What goes to a
// model is made by Render, right before each request.
type Output struct {
	Items     []Item     `json:"items,omitempty"`     // each comes from one document
	Rows      []Row      `json:"rows,omitempty"`      // calculated from Documents
	Sources   []Item     `json:"sources,omitempty"`   // some documents behind Rows, to be cited
	Documents []model.ID `json:"documents,omitempty"` // all documents behind Rows
	Names     []Name     `json:"names,omitempty"`     // of tags or correspondents
	Note      string     `json:"note,omitempty"`      // our own words, never from a document
	Action    *Action    `json:"action,omitempty"`    // to be confirmed
	Gone      bool       `json:"gone,omitzero"`       // Rows were removed for good

	Invalid  bool   `json:"-"` // the arguments were wrong, Note says how
	Excluded int    `json:"-"` // relevant documents without AI, for the person only
	Summary  string `json:"-"` // for the person only
}

// untitled takes the place of a title that must not be told.
const untitled = "(no title)"

func mailOf(document model.ID) Name { return Name{Kind: kindMail, Name: string(document)} }

// Unmarked is for an output that was stored before the marks for mails: any part
// of it can come from one.
func (o *Output) Unmarked() {
	for _, items := range [][]Item{o.Items, o.Sources} {
		for i := range items {
			items[i].MailTitle = true
			for p := range items[i].Pages {
				items[i].Pages[p].Mail = true
			}
		}
	}
	for i := range o.Rows {
		o.Rows[i].MailTitle = true
	}
}

// MailOf is what an answer read that knew the document, before there were marks.
func MailOf(document model.ID) Name { return mailOf(document) }

// Item is a document, or parts of it.
type Item struct {
	ID            model.ID `json:"id"`
	N             int      `json:"n,omitzero"` // number to cite, if there are no pages
	Title         string   `json:"title"`
	MailTitle     bool     `json:"mail_title,omitzero"` // the title is the subject of the mail, or part of it
	Date          string   `json:"date,omitempty"`
	Correspondent string   `json:"correspondent,omitempty"`
	Category      string   `json:"category,omitempty"`
	Owner         string   `json:"owner,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	Facts         []Fact   `json:"facts,omitempty"`
	PageCount     int      `json:"page_count,omitzero"`
	URL           string   `json:"url,omitempty"`
	Pages         []Page   `json:"pages,omitempty"`
	Shared        bool     `json:"shared_by_others,omitzero"` // somebody else's
	Gone          bool     `json:"gone,omitzero"`             // only the numbers are left
}

// Page is text from a document.
type Page struct {
	N    int    `json:"n,omitzero"` // number to cite
	Page int    `json:"page"`
	Text string `json:"text"`
	Mail bool   `json:"mail,omitzero"` // of the mail that the document came with
}

// Fact is a value known about a document.
type Fact struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Currency string `json:"currency,omitempty"`
}

// Row is a line of a calculation.
type Row struct {
	Group     map[string]string `json:"group,omitempty"`
	Value     string            `json:"value"`
	Currency  string            `json:"currency,omitempty"`
	Count     int               `json:"count,omitzero"`
	Document  model.ID          `json:"document_id,omitempty"`
	Title     string            `json:"title,omitempty"`
	MailTitle bool              `json:"mail_title,omitzero"`
	Date      string            `json:"date,omitempty"`
	URL       string            `json:"url,omitempty"`
	Shared    bool              `json:"shared_by_others,omitzero"`
}

// Name is a tag or a correspondent.
type Name struct {
	Kind string `json:"kind"` // tag, correspondent, category; for our books also mail
	Name string `json:"name"`
	Uses int    `json:"documents,omitzero"`
	// OfDocument: it was seen on a document. Then it may belong to somebody
	// else, and the rights to the document decide, see Vocabulary.Knows.
	OfDocument bool `json:"of_document,omitzero"`
}

// Action is something to do after the person has confirmed it.
type Action struct {
	ID       model.ID         `json:"id"`
	Kind     model.ActionKind `json:"kind"`
	Document model.ID         `json:"document"`
	Summary  string           `json:"summary"`
	Tag      string           `json:"tag,omitempty"`
	Date     model.Date       `json:"date,omitempty"`
	Note     string           `json:"note,omitempty"`
	Shares   []model.ID       `json:"shares,omitempty"` // tenants that get the document with the tag
}

// Docs returns every document the output was made from.
func (o *Output) Docs() []model.ID {
	out := slices.Clone(o.Documents)
	for _, i := range slices.Concat(o.Items, o.Sources) {
		out = append(out, i.ID)
	}
	if o.Action != nil {
		out = append(out, o.Action.Document)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Render writes the output for a model, without anything that comes from a
// blocked document or a name that must not be told any more. state is that of
// the action. docs and names are what the rest comes from.
func (o *Output) Render(blocked func(model.ID) bool, known func(Name) bool, state string) (text string, docs []model.ID, names []Name) {
	out := struct {
		Documents []Item `json:"documents,omitempty"`
		Rows      []Row  `json:"rows,omitempty"`
		Sources   []Item `json:"sources,omitempty"`
		Names     []Name `json:"names,omitempty"`
		Action    string `json:"action,omitempty"`
		Note      string `json:"note,omitempty"`
		Removed   string `json:"removed,omitempty"`
	}{Note: o.Note}
	const gone = "Something that was here is no longer available."
	for _, i := range o.Items {
		if i.Gone || blocked(i.ID) {
			out.Removed = gone
			continue
		}
		mine := i.names()
		names = append(names, slices.DeleteFunc(mine, func(n Name) bool { return !known(n) })...)
		out.Documents = append(out.Documents, i.without(known))
		docs = append(docs, i.ID)
	}
	// A sum cannot be taken apart.
	groups := o.groups()
	if o.Gone || slices.ContainsFunc(groups, func(n Name) bool { return !known(n) }) || slices.ContainsFunc(o.Documents, blocked) || slices.ContainsFunc(o.Sources, func(i Item) bool { return blocked(i.ID) }) {
		out.Removed = gone
	} else {
		for _, i := range o.Sources {
			out.Sources = append(out.Sources, i.without(known))
			names = append(names, slices.DeleteFunc(i.names(), func(n Name) bool { return !known(n) })...)
		}
		for _, r := range o.Rows {
			if r.MailTitle {
				if n := mailOf(r.Document); known(n) {
					names = append(names, n)
				} else {
					r.Title = untitled
				}
			}
			r.MailTitle = false
			out.Rows = append(out.Rows, r)
		}
		docs = append(docs, o.Documents...)
		names = append(names, groups...)
	}
	for _, n := range o.Names {
		if known(n) {
			out.Names = append(out.Names, n)
			names = append(names, n)
		} else {
			out.Removed = gone
		}
	}
	if o.Action != nil {
		out.Action = map[string]string{"open": "waits for the person to confirm it", "done": "confirmed and done", "rejected": "the person said no"}[state]
	}
	if len(out.Documents)+len(out.Rows)+len(out.Names) == 0 && out.Note == "" && out.Action == "" && out.Removed == "" {
		out.Note = "Nothing found."
	}
	b, _ := model.MarshalJSON(out) // plain values
	return string(b), docs, names
}

// Unlink takes the links out of everything that people have written, for
// programs that show an answer without our care. Our own links stay.
func (o *Output) Unlink() {
	for _, items := range [][]Item{o.Items, o.Sources} {
		for n := range items {
			i := &items[n]
			for _, s := range []*string{&i.Title, &i.Correspondent, &i.Category, &i.Owner} {
				*s = Unlink(*s)
			}
			for t := range i.Tags {
				i.Tags[t] = Unlink(i.Tags[t])
			}
			for f := range i.Facts {
				i.Facts[f].Value = Unlink(i.Facts[f].Value)
			}
			for p := range i.Pages {
				i.Pages[p].Text = Unlink(i.Pages[p].Text)
			}
		}
	}
	for n := range o.Rows {
		o.Rows[n].Title, o.Rows[n].Value = Unlink(o.Rows[n].Title), Unlink(o.Rows[n].Value)
		for k, v := range o.Rows[n].Group {
			o.Rows[n].Group[k] = Unlink(v)
		}
	}
	for n := range o.Names {
		o.Names[n].Name = Unlink(o.Names[n].Name)
	}
}

// names lists those that the item tells.
func (i Item) names() (out []Name) {
	add := func(kind, name string) {
		if name != "" {
			out = append(out, Name{Kind: kind, Name: name, OfDocument: true})
		}
	}
	add(kindCorrespondent, i.Correspondent)
	add(kindCategory, i.Category)
	for _, t := range i.Tags {
		add(kindTag, t)
	}
	if i.MailTitle || slices.ContainsFunc(i.Pages, func(p Page) bool { return p.Mail }) {
		out = append(out, mailOf(i.ID))
	}
	return out
}

// without leaves out the names that must not be told any more. The document
// may have lost them since.
func (i Item) without(known func(Name) bool) Item {
	i.Tags = slices.DeleteFunc(slices.Clone(i.Tags), func(t string) bool { return !known(Name{Kind: kindTag, Name: t, OfDocument: true}) })
	if !known(Name{Kind: kindCorrespondent, Name: i.Correspondent, OfDocument: true}) {
		i.Correspondent = ""
	}
	if !known(Name{Kind: kindCategory, Name: i.Category, OfDocument: true}) {
		i.Category = ""
	}
	if !known(mailOf(i.ID)) {
		i.Pages = slices.DeleteFunc(slices.Clone(i.Pages), func(p Page) bool { return p.Mail })
		if i.MailTitle {
			i.Title = untitled
		}
	}
	// Marks for us, not for the model.
	i.MailTitle, i.Pages = false, slices.Clone(i.Pages)
	for n := range i.Pages {
		i.Pages[n].Mail = false
	}
	return i
}

// groups lists the names in the rows.
func (o *Output) groups() (out []Name) {
	for _, r := range o.Rows {
		for _, kind := range []string{kindTag, kindCorrespondent, kindCategory} {
			n := Name{Kind: kind, Name: r.Group[kind], OfDocument: true}
			if n.Name != "" && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// Forget removes for good what comes from documents that the person has lost.
// The numbers of citations stay, so that they are not given away again.
func (o *Output) Forget(lost func(model.ID) bool) {
	forget := func(items []Item) {
		for n, i := range items {
			if !lost(i.ID) {
				continue
			}
			stub := Item{ID: i.ID, N: i.N, Gone: true}
			for _, p := range i.Pages {
				stub.Pages = append(stub.Pages, Page{N: p.N, Page: p.Page})
			}
			items[n] = stub
		}
	}
	if slices.ContainsFunc(o.Documents, lost) || slices.ContainsFunc(o.Sources, func(i Item) bool { return lost(i.ID) }) {
		o.Rows, o.Gone = nil, true
	}
	forget(o.Items)
	forget(o.Sources)
	if o.Action != nil && lost(o.Action.Document) {
		o.Action.Summary, o.Action.Tag, o.Action.Note = "", "", ""
	}
}
