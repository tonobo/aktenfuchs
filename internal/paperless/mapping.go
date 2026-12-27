package paperless

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the image has no time zones

	"aktenfuchs/internal/model"
)

const (
	skip = "-"
	open = "?" // to be decided

	toLink      = "link"
	toFirefly   = "firefly"
	toDocuments = "documents"
	factPrefix  = "fact:"
	tagPrefix   = "tag:"
	catPrefix   = "category:"
)

// mapping is the file that says what becomes of the things in paperless. Names
// on the left are those of paperless.
type mapping struct {
	Owners         map[string]string `json:"owners"`
	NoOwner        string            `json:"noOwner"`
	Groups         map[string]group  `json:"groups"`
	Assign         []assignment      `json:"assign"`
	NoAI           []rule            `json:"noAI"`
	Tags           map[string]string `json:"tags"`
	DropTags       []string          `json:"dropTags"`
	MailTags       []string          `json:"mailTags"`
	Correspondents map[string]string `json:"correspondents"`
	DocumentTypes  map[string]string `json:"documentTypes"`
	CustomFields   map[string]string `json:"customFields"`
	Notes          string            `json:"notes"`
	ArchiveNumber  string            `json:"archiveNumber"`
	KeepInbox      bool              `json:"keepInbox"`
	Classify       bool              `json:"classify"`
	TimeZone       string            `json:"timeZone"`
	Source         string            `json:"source"`

	zone *time.Location
}

type group struct {
	Owner      string           `json:"owner,omitempty"`
	Share      string           `json:"share,omitempty"`
	Permission model.Permission `json:"permission,omitempty"`
}

// rule matches a document if every list that is given has a match. Names may
// have * and ?, upper and lower case do not matter.
type rule struct {
	Owners         []string `json:"owners,omitempty"`
	Groups         []string `json:"groups,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	Correspondents []string `json:"correspondents,omitempty"`
	DocumentTypes  []string `json:"documentTypes,omitempty"`
	Titles         []string `json:"titles,omitempty"`
	Documents      []int    `json:"documents,omitempty"`
}

type assignment struct {
	To string `json:"to"`
	rule
}

func (r rule) empty() bool {
	return len(r.Owners)+len(r.Groups)+len(r.Tags)+len(r.Correspondents)+len(r.DocumentTypes)+len(r.Titles)+len(r.Documents) == 0
}

func (r rule) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// facts of a document that rules look at, with the names of paperless.
type traits struct {
	id                                               int
	owner, groups, tags, correspondent, dtype, title []string
}

func (r rule) matches(t traits) bool {
	if r.empty() {
		return false
	}
	for _, c := range []struct{ patterns, values []string }{
		{r.Owners, t.owner}, {r.Groups, t.groups}, {r.Tags, t.tags}, {r.Correspondents, t.correspondent}, {r.DocumentTypes, t.dtype}, {r.Titles, t.title},
	} {
		if len(c.patterns) > 0 && !slices.ContainsFunc(c.values, func(v string) bool { return matchAny(c.patterns, v) }) {
			return false
		}
	}
	return len(r.Documents) == 0 || slices.Contains(r.Documents, t.id)
}

// matchAny compares without case. Unlike in path.Match, * includes slashes.
func matchAny(patterns []string, name string) bool {
	normal := strings.NewReplacer("/", "\x01", `\`, "\x02")
	name = normal.Replace(strings.ToLower(strings.TrimSpace(name)))
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, err := path.Match(normal.Replace(strings.ToLower(strings.TrimSpace(p))), name)
		return ok && err == nil
	})
}

func (r rule) check() error {
	for _, list := range [][]string{r.Owners, r.Groups, r.Tags, r.Correspondents, r.DocumentTypes, r.Titles} {
		for _, p := range list {
			if _, err := path.Match(p, ""); err != nil || strings.TrimSpace(p) == "" {
				return fmt.Errorf("bad pattern %q", p)
			}
		}
	}
	return nil
}

func readMapping(name string) (*mapping, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	m, err := parseMapping(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return m, nil
}

func parseMapping(b []byte) (*mapping, error) {
	lines := bytes.Split(b, []byte("\n"))
	for i, l := range lines {
		if bytes.HasPrefix(bytes.TrimSpace(l), []byte("//")) {
			lines[i] = nil // keeps the number of the line
		}
	}
	b = bytes.Join(lines, []byte("\n"))
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields() // a typing error must not drop a rule
	m := &mapping{}
	if err := d.Decode(m); err != nil {
		return nil, fmt.Errorf("line %d: %w", 1+bytes.Count(b[:min(d.InputOffset(), int64(len(b)))], []byte("\n")), err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is something after the end")
	}
	var errs []error
	for i, r := range m.NoAI {
		if r.empty() {
			errs = append(errs, fmt.Errorf("noAI, rule %d is empty", i+1))
		}
		if err := r.check(); err != nil {
			errs = append(errs, fmt.Errorf("noAI, rule %d: %w", i+1, err))
		}
	}
	for i, a := range m.Assign {
		if a.empty() || a.To == "" {
			errs = append(errs, fmt.Errorf("assign, rule %d needs a condition and \"to\"", i+1))
		}
		if err := a.check(); err != nil {
			errs = append(errs, fmt.Errorf("assign, rule %d: %w", i+1, err))
		}
	}
	if err := (rule{Tags: slices.Concat(m.DropTags, m.MailTags)}).check(); err != nil {
		errs = append(errs, fmt.Errorf("dropTags, mailTags: %w", err))
	}
	for name, g := range m.Groups {
		if (g.Owner != "") == (g.Share != "") {
			errs = append(errs, fmt.Errorf("group %q needs either owner or share", name))
		}
		if g.Permission != "" && g.Permission != model.PermissionRead && g.Permission != model.PermissionEdit {
			errs = append(errs, fmt.Errorf("group %q: permission is read or edit", name))
		}
	}
	for name, to := range m.CustomFields {
		if key, isFact := strings.CutPrefix(to, factPrefix); !slices.Contains([]string{skip, open, toLink, toFirefly, toDocuments}, to) && (!isFact || key == "") {
			errs = append(errs, fmt.Errorf("custom field %q: %q is not one of fact:<name>, link, firefly, documents and -", name, to))
		}
	}
	for name, to := range m.DocumentTypes {
		_, isTag := strings.CutPrefix(to, tagPrefix)
		_, isCategory := strings.CutPrefix(to, catPrefix)
		if to != skip && to != open && !isTag && !isCategory {
			errs = append(errs, fmt.Errorf("document type %q: %q is not one of tag:<name>, category:<name> and -", name, to))
		}
	}
	if m.Source == "" {
		m.Source = "paperless"
	}
	var err error
	if m.zone, err = time.LoadLocation(m.TimeZone); err != nil || m.TimeZone == "" {
		errs = append(errs, fmt.Errorf("timeZone %q is unknown, use a name such as Europe/Berlin", m.TimeZone))
	}
	return m, errors.Join(errs...)
}

// lookup finds a name in a part of the mapping without looking at case.
func lookup[T any](m map[string]T, name string) (v T, ok bool) {
	if v, ok = m[name]; ok {
		return v, true
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(name)) {
			return m[k], true
		}
	}
	return v, false
}

// writeTemplate writes a mapping for this export to be filled in. Whatever only
// a person can decide is "?", and an import refuses that.
func writeTemplate(w io.Writer, s *source, owners []tenant, zone string) error {
	count := func(of func(*document) []int) map[int]int {
		n := map[int]int{}
		for _, d := range s.documents {
			for _, id := range slices.Compact(slices.Sorted(slices.Values(of(d)))) {
				n[id]++
			}
		}
		return n
	}
	one := func(p *int) []int {
		if p == nil {
			return nil
		}
		return []int{*p}
	}
	suggest := func(name string, virtual bool) string {
		for _, t := range owners {
			if strings.EqualFold(t.name, name) && (t.kind == model.TenantVirtual) == virtual {
				return t.name
			}
		}
		return open
	}
	var b strings.Builder
	quote := func(s string) string {
		q, _ := model.MarshalJSON(s)
		return string(q)
	}
	section := func(key string, comments []string, names map[int]string, n map[int]int, value func(id int, name string) string) {
		b.WriteByte('\n')
		for _, c := range comments {
			b.WriteString("  // " + c + "\n")
		}
		b.WriteString("  " + quote(key) + ": {")
		ids := slices.SortedFunc(maps.Keys(names), func(x, y int) int { return strings.Compare(strings.ToLower(names[x]), strings.ToLower(names[y])) })
		seen := map[string]bool{}
		first := true
		for _, id := range ids {
			if seen[names[id]] {
				continue
			}
			seen[names[id]] = true
			if !first {
				b.WriteByte(',')
			}
			first = false
			fmt.Fprintf(&b, "\n    // %d documents\n    %s: %s", n[id], quote(names[id]), value(id, names[id]))
		}
		if !first {
			b.WriteString("\n  ")
		}
		b.WriteString("},\n")
	}

	b.WriteString(`// What becomes of an export of paperless-ngx in aktenfuchs.
// Lines that start with // are comments. On the left are names in paperless.
// Replace every "?" and check the result with --dry-run: it changes nothing.
{
  // People and businesses that own the documents, by name or id. "-" leaves the
  // documents of this user behind.
  "owners": {`)
	byOwner := count(func(d *document) []int { return one(d.OwnerID) })
	names := maps.Clone(s.users)
	for id := range byOwner {
		if names[id] == "" {
			names[id] = unknownUser(id)
		}
	}
	var lines []string
	for _, id := range slices.SortedFunc(maps.Keys(names), func(x, y int) int { return strings.Compare(names[x], names[y]) }) {
		if byOwner[id] > 0 {
			lines = append(lines, fmt.Sprintf("\n    // %d documents\n    %s: %s", byOwner[id], quote(names[id]), quote(suggest(names[id], false))))
		}
	}
	b.WriteString(strings.Join(lines, ",") + "\n  },\n")
	none := 0
	for _, d := range s.documents {
		if d.OwnerID == nil {
			none++
		}
	}
	noOwner := open
	if none == 0 {
		noOwner = skip
	}
	fmt.Fprintf(&b, "  // %d documents have no owner. Everybody could see them in paperless.\n  \"noOwner\": %s,\n", none, quote(noOwner))

	section("groups", []string{
		"Documents that a group could see. Either share them with a group, person or",
		`business: {"share": "Parents", "permission": "read"}`,
		`or give them to an owner: {"owner": "Example Shop"}. "permission" is read or edit.`,
	}, s.groups, count(func(d *document) []int { return slices.Concat(d.view, d.change) }), func(_ int, name string) string {
		return `{"share": ` + quote(suggest(name, true)) + `, "permission": "read"}`
	})
	b.WriteString(`
  // Other owners for some documents. The first rule that fits wins over owners
  // and groups. All conditions of a rule must be met; * stands for any text.
  // {"to": "Child", "tags": ["school*"]}, {"to": "Example Shop", "documents": [12, 34]}
  "assign": [],

  // Documents whose content must never go to an AI provider. Decide this before
  // the import, it cannot be taken back. Conditions as above, with the names of
  // paperless: owners, groups, tags, correspondents, documentTypes, titles, documents.
  // {"tags": ["medical*"]}, {"correspondents": ["Dr. *"], "owners": ["anna"]}
  "noAI": [],
`)
	section("tags", []string{`New names for tags. "-" drops a tag, the same name twice merges them. Tags that`, "are not listed stay as they are."},
		tagNames(s), count(func(d *document) []int { return d.TagIDs }), func(id int, name string) string {
			if s.tags[id].Inbox {
				return quote(skip)
			}
			return quote(name)
		})
	b.WriteString(`
  // Tags that only marked a step of processing, * stands for any text, e.g.
  // "paperless-gpt*". aktenfuchs has a status for that.
  "dropTags": [],
  // Tags that say which mailbox a document came from. They become its origin.
  "mailTags": [],

  // New names for correspondents, for example to merge two of them. "-" drops one.
  "correspondents": {},
`)
	section("documentTypes", []string{`"tag:Contract", "category:insurance" (key or name) or "-".`}, s.types, count(func(d *document) []int { return one(d.Type) }),
		func(_ int, name string) string { return quote(tagPrefix + name) })
	fieldNames, fieldTargets, taken := map[int]string{}, map[int]string{}, map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(s.fields)) {
		f := s.fields[id]
		to := suggestField(f)
		if strings.HasPrefix(to, factPrefix) && taken[to] { // two amounts, for example: both would not fit into one
			to = factPrefix + f.Name
		}
		fieldNames[id], fieldTargets[id], taken[to] = f.Name, to, true
	}
	section("customFields", []string{
		`"fact:gross" (also net, tax, due_date, invoice_number, customer_number, iban,`,
		"contract_end, cancel_by, warranty_until) or a name of your own such as",
		`"fact:Mileage"; "link" for addresses, "firefly" for ids of transactions,`,
		`"documents" for links between documents, "-" to drop it.`,
	}, fieldNames, count(func(d *document) (ids []int) {
		for _, f := range d.fields {
			ids = append(ids, f.field)
		}
		return ids
	}), func(id int, _ string) string { return quote(fieldTargets[id]) })
	fmt.Fprintf(&b, `
  // Where notes and archive serial numbers go: a name of a fact, or "-".
  "notes": "Note",
  "archiveNumber": "Archive number",

  // Documents with an inbox tag stay in the inbox. With false all are filed.
  "keepInbox": true,
  // Ask the AI for what paperless does not know, such as category and amounts.
  // Documents without AI are never sent.
  "classify": true,
  // Older versions of paperless store dates as times.
  "timeZone": %s,
  // Name of this installation, if you import from several.
  "source": "paperless"
}
`, quote(zone))
	_, err := io.WriteString(w, b.String())
	return err
}

func unknownUser(id int) string { return fmt.Sprintf("user %d", id) }

func tagNames(s *source) map[int]string {
	names := map[int]string{}
	for id, t := range s.tags {
		names[id] = t.Name
	}
	return names
}

func suggestField(f customField) string {
	name := strings.ToLower(f.Name)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(name, w) })
	}
	switch {
	case has("firefly"):
		return toFirefly
	case f.Type == "documentlink":
		return toDocuments
	case f.Type == "url":
		return toLink
	case f.Type == "monetary" && has("betrag", "amount", "total", "brutto", "gross"):
		return factPrefix + model.FactGross
	case f.Type == "date" && has("fällig", "due"):
		return factPrefix + model.FactDueDate
	case f.Type == "string" && has("rechnungsnummer", "invoice number", "invoice no"):
		return factPrefix + model.FactInvoiceNumber
	}
	return factPrefix + f.Name
}
