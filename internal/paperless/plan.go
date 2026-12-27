package paperless

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/model"
)

const maxNote = 180 // bytes, what fits into the value of a fact

var (
	currency = regexp.MustCompile(`^[A-Z]{3}|[A-Z]{3}$`)
	symbols  = strings.NewReplacer("€", "EUR", "$", "USD", "£", "GBP")
)

type tenant struct {
	id   model.ID
	name string
	kind model.TenantKind
}

// item is what becomes of one document.
type item struct {
	doc    *document
	to     tenant
	none   bool
	shares map[tenant]model.Permission

	title         string
	date          model.Date
	tags          []string
	mail          string // the tag that named the mailbox
	correspondent string
	category      string
	facts         []model.Fact
	links         []model.Link
	documents     []int // linked ones
	inbox         bool
	remarks       []string // what does not come over as it was
}

func (it *item) remark(format string, args ...any) {
	if text := fmt.Sprintf(format, args...); !slices.Contains(it.remarks, text) {
		it.remarks = append(it.remarks, text)
	}
}

// plan is the whole import, decided before anything is written.
type plan struct {
	items []*item
	// blocking must be solved first, warnings are only told.
	blocking, warnings []string
	skipped            int
	vocabulary         map[string]named // by new name of the tag
}

type planner struct {
	*source
	m       *mapping
	tenants []tenant
	plan    *plan
	said    map[string]int // problem → documents
	order   []string
	merged  map[string][]string // new name of a tag → names in paperless
}

// newPlan applies the mapping to all documents. It reads no files.
func newPlan(s *source, m *mapping, tenants []tenant) *plan {
	p := &planner{source: s, m: m, tenants: tenants, plan: &plan{vocabulary: map[string]named{}}, said: map[string]int{}, merged: map[string][]string{}}
	noAI, assign := make([]int, len(m.NoAI)), make([]int, len(m.Assign))
	for _, d := range s.documents {
		p.document(d, noAI, assign)
	}
	for _, key := range p.order {
		p.plan.blocking = append(p.plan.blocking, fmt.Sprintf("%s (%d documents)", key, p.said[key]))
	}
	for i, r := range m.NoAI {
		if noAI[i] == 0 { // perhaps a typing error, and then private documents would go to the AI
			p.plan.blocking = append(p.plan.blocking, fmt.Sprintf("noAI, rule %d fits no document: %s", i+1, r))
		}
	}
	for i, r := range m.Assign {
		if assign[i] == 0 {
			p.plan.blocking = append(p.plan.blocking, fmt.Sprintf("assign, rule %d fits no document: %s", i+1, r.rule))
		}
	}
	p.unknown("owners", slices.Collect(maps.Keys(m.Owners)), append(slices.Collect(maps.Values(s.users)), p.missingUsers()...))
	p.unknown("groups", slices.Collect(maps.Keys(m.Groups)), slices.Collect(maps.Values(s.groups)))
	p.unknown("tags", slices.Collect(maps.Keys(m.Tags)), slices.Collect(maps.Values(tagNames(s))))
	p.unknown("correspondents", slices.Collect(maps.Keys(m.Correspondents)), slices.Collect(maps.Values(s.correspondents)))
	p.unknown("documentTypes", slices.Collect(maps.Keys(m.DocumentTypes)), slices.Collect(maps.Values(s.types)))
	p.sameTags()
	p.sameFiles()
	if n := s.paths; n > 0 {
		p.warn("%d documents have a storage path, which has no counterpart and is not taken over", n)
	}
	return p.plan
}

func (p *planner) warn(format string, args ...any) {
	if text := fmt.Sprintf(format, args...); !slices.Contains(p.plan.warnings, text) {
		p.plan.warnings = append(p.plan.warnings, text)
	}
}

// fit shortens a name to what aktenfuchs takes, and says so.
func (p *planner) fit(kind, name string, most int) string {
	short := clean.Line(name, most)
	if strings.HasSuffix(short, "…") && short != clean.Line(name, len(name)+1) {
		p.warn("%s %q is longer than %d characters and becomes %q", kind, name, most, short)
	}
	return short
}

// sameTags tells which tags become one although the mapping does not say so.
func (p *planner) sameTags() {
	for _, key := range slices.Sorted(maps.Keys(p.merged)) {
		names := slices.DeleteFunc(slices.Clone(p.merged[key]), func(name string) bool {
			to, ok := lookup(p.m.Tags, name)
			return ok && !strings.EqualFold(strings.TrimSpace(to), strings.TrimSpace(name))
		})
		if len(names) > 1 {
			slices.Sort(names)
			p.warn("tags: %q become one, give them different names if they are not the same", names)
		}
	}
}

func (p *planner) missingUsers() (names []string) {
	for _, d := range p.documents {
		if d.OwnerID != nil && p.users[*d.OwnerID] == "" {
			names = append(names, unknownUser(*d.OwnerID))
		}
	}
	return names
}

func (p *planner) unknown(section string, used, known []string) {
	slices.Sort(used)
	for _, name := range used {
		if !slices.ContainsFunc(known, func(k string) bool { return strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(name)) }) {
			p.plan.warnings = append(p.plan.warnings, fmt.Sprintf("%s: there is no %q in the export", section, name))
		}
	}
}

func (p *planner) block(format string, args ...any) {
	key := fmt.Sprintf(format, args...)
	if p.said[key]++; p.said[key] == 1 {
		p.order = append(p.order, key)
	}
}

// tenant finds an owner or a group by id or name.
func (p *planner) tenant(ref, where string, virtual bool) (tenant, bool) {
	if ref == open {
		p.block("%s is not decided yet", where)
		return tenant{}, false
	}
	var found []tenant
	for _, t := range p.tenants {
		if (string(t.id) == strings.ToLower(ref) || strings.EqualFold(t.name, strings.TrimSpace(ref))) && (virtual || t.kind != model.TenantVirtual) {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 0:
		p.block("%s: there is no person or business %q in aktenfuchs", where, ref)
		return tenant{}, false
	case 1:
		return found[0], true
	}
	p.block("%s: %q is the name of several in aktenfuchs, use the id", where, ref)
	return tenant{}, false
}

func (p *planner) document(d *document, noAI, assign []int) {
	t := traits{id: d.ID, title: []string{d.Title}}
	if d.OwnerID != nil {
		t.owner = []string{or(p.users[*d.OwnerID], unknownUser(*d.OwnerID))}
	}
	groups := slices.Compact(slices.Sorted(slices.Values(slices.Concat(d.view, d.change))))
	for _, g := range groups {
		t.groups = append(t.groups, p.groups[g])
	}
	for _, id := range d.TagIDs {
		t.tags = append(t.tags, p.tags[id].Name)
	}
	if d.Correspondent != nil {
		t.correspondent = []string{p.correspondents[*d.Correspondent]}
	}
	if d.Type != nil {
		t.dtype = []string{p.types[*d.Type]}
	}

	it := &item{doc: d, title: d.Title, date: day(d.Created, p.m.zone), shares: map[tenant]model.Permission{}}
	if it.title = clean.Line(d.Title, clean.MaxTitle); it.title != clean.Line(d.Title, len(d.Title)+1) {
		it.remark("The title is shortened to %d characters", clean.MaxTitle)
	}
	if it.date == "" && d.Created != "" {
		it.remark("The date cannot be read and is left empty")
	}
	for i, r := range p.m.NoAI {
		if r.matches(t) {
			noAI[i]++
			it.none = true
		}
	}
	ok := p.owner(it, t, assign)
	p.words(it, t)
	p.values(it)
	if ok {
		p.plan.items = append(p.plan.items, it)
	}
}

// owner decides whose document it is and who else sees it.
func (p *planner) owner(it *item, t traits, assign []int) bool {
	ref, where := "", ""
	for i, a := range p.m.Assign {
		if a.matches(t) {
			assign[i]++
			if ref == "" {
				ref, where = a.To, fmt.Sprintf("assign, rule %d", i+1)
			}
		}
	}
	byGroup := map[string]string{}
	for _, name := range t.groups {
		g, ok := lookup(p.m.Groups, name)
		switch {
		case !ok:
			p.block("group %q is not in the mapping", name)
		case g.Owner == skip || g.Share == skip:
		case g.Owner != "":
			byGroup[g.Owner] = fmt.Sprintf("group %q", name)
		default:
			if with, ok := p.tenant(g.Share, fmt.Sprintf("group %q", name), true); ok {
				if it.shares[with] != model.PermissionEdit {
					it.shares[with] = model.Permission(or(string(g.Permission), string(model.PermissionRead)))
				}
			}
		}
	}
	switch {
	case ref != "":
	case len(byGroup) > 1:
		p.block("groups give the same documents to several owners (%s), decide with assign", strings.Join(slices.Sorted(maps.Keys(byGroup)), ", "))
		return false
	case len(byGroup) == 1:
		for ref, where = range byGroup {
		}
	case len(t.owner) == 0:
		if ref, where = p.m.NoOwner, "noOwner"; ref == "" {
			p.block("noOwner is missing in the mapping")
			return false
		}
	default:
		where = fmt.Sprintf("owner %q", t.owner[0])
		var ok bool
		if ref, ok = lookup(p.m.Owners, t.owner[0]); !ok {
			p.block("%s is not in the mapping", where)
			return false
		}
	}
	if ref == skip {
		p.plan.skipped++
		return false
	}
	to, ok := p.tenant(ref, where, false)
	it.to = to
	delete(it.shares, to)
	return ok
}

// words are tags, correspondent and type.
func (p *planner) words(it *item, t traits) {
	for _, id := range it.doc.TagIDs {
		tag := p.tags[id]
		if tag.Inbox && p.m.KeepInbox {
			it.inbox = true
		}
		if matchAny(p.m.MailTags, tag.Name) {
			it.mail = strings.TrimPrefix(it.mail+", "+tag.Name, ", ")
			continue
		}
		if name := p.tagName(tag); name != "" {
			p.fit("tag", p.renamed(tag), clean.MaxTag)
			it.addTag(name)
			if key := strings.ToLower(name); !slices.Contains(p.merged[key], tag.Name) {
				p.merged[key] = append(p.merged[key], tag.Name)
			}
			if _, ok := p.plan.vocabulary[name]; !ok {
				p.plan.vocabulary[name] = tag
			}
		}
	}
	if len(t.correspondent) > 0 {
		it.correspondent = t.correspondent[0]
		if name, ok := lookup(p.m.Correspondents, it.correspondent); ok {
			it.correspondent = name
			if name == skip {
				it.correspondent = ""
			}
		}
		it.correspondent = p.fit("correspondent", it.correspondent, clean.MaxName)
	}
	if len(t.dtype) > 0 {
		to, ok := lookup(p.m.DocumentTypes, t.dtype[0])
		if !ok || to == open {
			p.block("document type %q is not in the mapping", t.dtype[0])
		}
		if name, ok := strings.CutPrefix(to, tagPrefix); ok {
			it.addTag(p.fit("tag", name, clean.MaxTag))
		}
		if name, ok := strings.CutPrefix(to, catPrefix); ok {
			it.category = p.fit("category", name, clean.MaxCategory)
		}
	}
}

func (it *item) addTag(name string) {
	if name = strings.TrimSpace(name); name != "" && !slices.ContainsFunc(it.tags, func(have string) bool { return strings.EqualFold(have, name) }) {
		it.tags = append(it.tags, name)
	}
}

// tagName is the new name of a tag, empty if it is dropped.
func (p *planner) tagName(t named) string { return clean.Line(p.renamed(t), clean.MaxTag) }

// renamed is what the mapping calls a tag.
func (p *planner) renamed(t named) string {
	if matchAny(p.m.DropTags, t.Name) {
		return ""
	}
	name, ok := lookup(p.m.Tags, t.Name)
	switch {
	case !ok && t.Inbox, name == skip:
		return ""
	case !ok:
		return strings.TrimSpace(t.Name)
	}
	return strings.TrimSpace(name)
}

// values are custom fields, notes and the archive number.
func (p *planner) values(it *item) {
	from := map[string]string{} // fact → custom field
	for _, v := range it.doc.fields {
		f := p.fields[v.field]
		to, ok := lookup(p.m.CustomFields, f.Name)
		if !ok || to == open {
			p.block("custom field %q is not in the mapping", f.Name)
			continue
		}
		if to == skip {
			continue
		}
		text, known := fieldText(f, v.value)
		if text == "" {
			continue
		}
		if !known {
			it.remark("Custom field %q: the choice is not in the list of paperless, its id is taken over", f.Name)
		}
		switch to {
		case toDocuments:
			ids, ok := v.value.([]any)
			if !ok {
				it.keep(f.Name, text)
			}
			for _, id := range ids {
				if n := number(id); n != 0 {
					it.documents = append(it.documents, n)
				}
			}
		case toLink:
			if u, err := url.Parse(text); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && len(text) < clean.MaxURL {
				it.links = append(it.links, model.Link{Kind: model.LinkURL, URL: text, Title: f.Name})
			} else {
				it.keep(f.Name, text)
			}
		case toFirefly:
			for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == ';' || r == '\n' }) {
				l := model.Link{Kind: model.LinkFirefly, TargetID: part, Title: f.Name}
				if u, err := url.Parse(part); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
					l.URL, l.TargetID = part, u.Path[strings.LastIndex(strings.TrimSuffix(u.Path, "/"), "/")+1:]
				}
				it.links = append(it.links, l)
			}
		default:
			key := p.fit("custom field", strings.TrimPrefix(to, factPrefix), clean.MaxKey)
			if other, ok := from[key]; ok {
				p.block("custom fields %q and %q both become %q, give one of them another name", other, f.Name, key)
				continue
			}
			from[key] = f.Name
			it.addFact(key, f, text)
		}
	}
	if p.m.Notes != skip && p.m.Notes != "" {
		for _, n := range it.doc.notes {
			it.addText(p.m.Notes, n.text)
		}
	}
	if p.m.ArchiveNumber != skip && p.m.ArchiveNumber != "" && it.doc.ASN != nil {
		number := fmt.Sprint(*it.doc.ASN)
		it.add("Archive number", number, model.Fact{Key: p.m.ArchiveNumber, Type: model.FactNumber, Value: number})
	}
}

// fieldText is the value as text; amounts keep their currency in front. known
// is false for a choice that has no name.
func fieldText(f customField, v any) (text string, known bool) {
	if _, isList := v.([]any); f.Type == "select" && !isList {
		if text = f.option(v); text == "" {
			return strings.TrimSpace(fmt.Sprint(v)), false
		}
		return text, true
	}
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v), true
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			parts[i] = fmt.Sprint(x)
		}
		return strings.Join(parts, ", "), true
	}
	return fmt.Sprint(v), true
}

func (it *item) addFact(key string, f customField, text string) {
	fact := model.Fact{Key: key, Value: text, Type: model.FactText}
	switch f.Type {
	case "monetary":
		fact.Type = model.FactMoney
	case "date":
		fact.Type = model.FactDate
	case "integer", "float":
		fact.Type = model.FactNumber
	}
	if t, ok := model.FactTypes[key]; ok {
		fact.Type = t
	} else if fact.Type == model.FactText {
		it.addText(key, text)
		return
	}
	if fact.Type == model.FactMoney {
		fact.Value = strings.ToUpper(symbols.Replace(text))
		fact.Currency = currency.FindString(fact.Value)
		if f.Type != "monetary" && !slices.Contains([]string{"", "EUR", "USD", "GBP", "CHF"}, fact.Currency) {
			it.keep(f.Name, text) // a word, perhaps
			return
		}
	}
	it.add(f.Name, text, fact)
}

// add adds a fact if the ingest takes it as it is. Otherwise its value is kept
// as text under the name of the field.
func (it *item) add(field, text string, f model.Fact) {
	f.Source, f.Confidence = model.FactFromImport, 1
	if c, ok := clean.Fact(f, ""); ok && !it.has(c.Key) && (c.Type != model.FactText || c.Value == clean.Line(f.Value, len(f.Value)+1)) {
		it.facts = append(it.facts, c)
		return
	}
	it.keep(field, text)
}

// keep saves a value that does not fit where the mapping wants it.
func (it *item) keep(field, text string) {
	it.remark("Custom field %q: the value does not fit and is kept as text", field)
	it.addText(field, text)
}

func (it *item) has(key string) bool {
	return slices.ContainsFunc(it.facts, func(f model.Fact) bool { return f.Key == key })
}

// addText adds a text of any length, in as many facts as it takes.
func (it *item) addText(key, text string) {
	key = clean.Line(key, clean.MaxKey-6)
	if t, ok := model.FactTypes[key]; ok && t != model.FactText {
		key += " (paperless)"
	}
	name := key
	for text = clean.Line(text, len(text)+1); text != ""; {
		part := text
		if len(text) > maxNote {
			cut := strings.LastIndexByte(text[:maxNote+1], ' ')
			if cut <= 0 { // a single long word
				cut = len(strings.ToValidUTF8(text[:maxNote], ""))
			}
			part = text[:cut]
		}
		text = strings.TrimSpace(text[len(part):])
		for n := 2; it.has(name); n++ {
			name = fmt.Sprintf("%s %d", key, n)
		}
		it.facts = append(it.facts, model.Fact{Key: name, Type: model.FactText, Value: part, Source: model.FactFromImport, Confidence: 1})
	}
}

// sameFiles makes a file private everywhere if one of its copies is: the first
// copy would otherwise be on its way to the AI before the second one is seen.
func (p *planner) sameFiles() {
	type file struct {
		to  model.ID
		sum string
	}
	none := map[file]bool{}
	for _, it := range p.plan.items {
		if it.none {
			none[file{it.to.id, it.doc.newest.Checksum}] = true
		}
	}
	for _, it := range p.plan.items {
		if it.doc.newest.Checksum != "" && none[file{it.to.id, it.doc.newest.Checksum}] {
			it.none = true
		}
	}
}

func or(s, other string) string {
	if s != "" {
		return s
	}
	return other
}
