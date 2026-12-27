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
	Action    *Action    `json:"action,omitempty"`
	Gone      bool       `json:"gone,omitzero"`  // Rows were removed for good
	Trash     bool       `json:"trash,omitzero"` // Items lie in the trash, where the person has asked to look

	Invalid  bool   `json:"-"` // the arguments were wrong, Note says how
	Excluded int    `json:"-"` // relevant documents without AI, for the person only
	Summary  string `json:"-"` // for the person only
}

const (
	// untitled takes the place of a title that must not be told.
	untitled = "(no title)"
	// unnamed is somebody whose name must not be told. That a document is shared
	// stays true.
	unnamed = "(somebody)"
)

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
	Status        string   `json:"status,omitempty"`    // inbox, processing, filed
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

	Reminders []Reminder `json:"reminders,omitempty"`

	// Only of a single document, in a chat that may change something.
	SuggestedTags []string  `json:"suggested_tags,omitempty"` // nobody has confirmed them
	SharedWith    []Target  `json:"shared_with,omitempty"`
	OfferedTo     *Target   `json:"offered_to,omitempty"` // who has not accepted yet
	Related       []Related `json:"related,omitempty"`
	Links         []string  `json:"links,omitempty"` // host and path of addresses
}

// Target is somebody who sees a document or shall get it.
type Target struct {
	ID         model.ID         `json:"id,omitempty"`
	Name       string           `json:"name"`
	Permission model.Permission `json:"permission,omitempty"`
	Indirect   bool             `json:"by_shared_tag_or_channel,omitzero"`
}

// Related is another document, and what it is to this one.
type Related struct {
	ID        model.ID `json:"id"`
	Title     string   `json:"title"`
	MailTitle bool     `json:"mail_title,omitzero"`
	As        string   `json:"as"`
	Shared    bool     `json:"shared_by_others,omitzero"`
}

const (
	asLinked    = "linked"
	asPart      = "part of this one"
	asWhole     = "joined document that contains this one"
	asDuplicate = "duplicate behind this one"
	asFront     = "in front, this one is its duplicate"
)

// Reminder is a day that matters for a document.
type Reminder struct {
	ID   model.ID           `json:"id"`
	Kind model.DeadlineKind `json:"kind"`
	Date model.Date         `json:"date"`
	Note string             `json:"note,omitempty"`
	Done bool               `json:"done,omitzero"`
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
	Group      map[string]string `json:"group,omitempty"`
	Value      string            `json:"value"`
	Currency   string            `json:"currency,omitempty"`
	AmountKind string            `json:"amount_kind,omitempty"`
	Count      int               `json:"count,omitzero"`
	Document   model.ID          `json:"document_id,omitempty"`
	Status     string            `json:"status,omitempty"`
	Title      string            `json:"title,omitempty"`
	MailTitle  bool              `json:"mail_title,omitzero"`
	Date       string            `json:"date,omitempty"`
	URL        string            `json:"url,omitempty"`
	Shared     bool              `json:"shared_by_others,omitzero"`
}

// Name is a tag or a correspondent.
type Name struct {
	Kind string `json:"kind"` // tag, correspondent, category, share_target; for our books also mail
	Name string `json:"name"`
	// ID and Own are for a share_target: its tenant, and whether that is the
	// archive of who asks.
	ID   model.ID `json:"id,omitempty"`
	Own  bool     `json:"own,omitzero"`
	Uses int      `json:"documents,omitzero"`
	// OfDocument: it was seen on a document. Then it may belong to somebody
	// else, and the rights to the document decide, see Vocabulary.Knows.
	OfDocument bool `json:"of_document,omitzero"`
}

// Action is a change that was made or proposed. What it is stands in the table
// chat_actions; the model learns only how it stands with it.
type Action struct {
	ID model.ID `json:"id"`
}

// Docs returns every document the output was made from.
func (o *Output) Docs() []model.ID {
	out := slices.Clone(o.Documents)
	for _, i := range slices.Concat(o.Items, o.Sources) {
		out = append(out, i.ID)
		for _, r := range i.Related {
			out = append(out, r.ID)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Render writes the output for a model, without anything that comes from a
// blocked document or a name that must not be told any more. state is that of
// the action. docs and names are what the rest comes from.
func (o *Output) Render(blocked func(model.ID) bool, known func(Name) bool, action string) (text string, docs []model.ID, names []Name) {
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
		i.Related = slices.DeleteFunc(slices.Clone(i.Related), func(r Related) bool { return blocked(r.ID) })
		for _, r := range i.Related {
			docs = append(docs, r.ID)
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
		out.Action = action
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
	for _, t := range i.SuggestedTags {
		add(kindTag, t)
	}
	for _, t := range i.SharedWith {
		out = append(out, target(t.ID, t.Name))
	}
	if i.OfferedTo != nil {
		out = append(out, target(i.OfferedTo.ID, i.OfferedTo.Name))
	}
	for _, r := range i.Related {
		if r.MailTitle {
			out = append(out, mailOf(r.ID))
		}
	}
	if i.MailTitle || slices.ContainsFunc(i.Pages, func(p Page) bool { return p.Mail }) {
		out = append(out, mailOf(i.ID))
	}
	return out
}

// without leaves out the names that must not be told any more. The document
// may have lost them since.
func (i Item) without(known func(Name) bool) Item {
	lost := func(tag string) bool { return !known(Name{Kind: kindTag, Name: tag, OfDocument: true}) }
	i.Tags = slices.DeleteFunc(slices.Clone(i.Tags), lost)
	i.SuggestedTags = slices.DeleteFunc(slices.Clone(i.SuggestedTags), lost)
	i.SharedWith = slices.Clone(i.SharedWith)
	for n, t := range i.SharedWith {
		i.SharedWith[n] = t.without(known)
	}
	if i.OfferedTo != nil {
		t := i.OfferedTo.without(known)
		i.OfferedTo = &t
	}
	i.Related = slices.Clone(i.Related)
	for n, r := range i.Related {
		if r.MailTitle && !known(mailOf(r.ID)) {
			i.Related[n].Title = untitled
		}
		i.Related[n].MailTitle = false
	}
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

func (t Target) without(known func(Name) bool) Target {
	if !known(target(t.ID, t.Name)) {
		t.ID, t.Name = "", unnamed
	}
	return t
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
				items[n].Related = slices.DeleteFunc(i.Related, func(r Related) bool { return lost(r.ID) })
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
}
