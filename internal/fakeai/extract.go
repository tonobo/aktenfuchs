package fakeai

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aktenfuchs/internal/model"
)

// schema is the part of JSON schema that the answers follow.
type schema struct {
	Type       any                `json:"type"` // a name or a list of names
	Enum       []any              `json:"enum"`
	Const      any                `json:"const"`
	Properties map[string]*schema `json:"properties"`
	Required   []string           `json:"required"`
	Items      *schema            `json:"items"`
	AnyOf      []*schema          `json:"anyOf"`
	OneOf      []*schema          `json:"oneOf"`
}

func (s *schema) allows(typ string) bool {
	if s == nil {
		return false
	}
	switch t := s.Type.(type) {
	case string:
		return t == typ
	case []any:
		return slices.Contains(t, any(typ))
	}
	return slices.ContainsFunc(slices.Concat(s.AnyOf, s.OneOf), func(o *schema) bool { return o.allows(typ) })
}

// one returns the alternative of anyOf that has content.
func (s *schema) one() *schema {
	for _, o := range slices.Concat(s.AnyOf, s.OneOf) {
		if !o.allows("null") {
			return o
		}
	}
	return s
}

func (s *schema) options() []string {
	var out []string
	for _, e := range s.Enum {
		if v, ok := e.(string); ok {
			out = append(out, v)
		}
	}
	return out
}

// extraction fills a schema with what a document says.
type extraction struct {
	letter       *letter
	text         string // of the document
	instructions string // the rest of the prompt, with the tenant's vocabulary
}

var (
	block     = regexp.MustCompile(`(?s)<([A-Za-z_][\w-]*)[^>]*>\n?(.*?)\n?</([A-Za-z_][\w-]*)>`)
	textLabel = regexp.MustCompile(`(?im)^[^\n]{0,60}\b(?:document|dokument|text|inhalt|content)\b[^\n]{0,30}:[ \t]*\n`)
	bullet    = regexp.MustCompile(`^\s*[-*•]\s+(.+)$`)
)

// extract answers a request with a JSON schema.
func extract(system, prompt string, sch *schema) string {
	doc, rest := splitPrompt(prompt)
	x := &extraction{letter: understand(doc), text: doc, instructions: system + "\n" + rest}
	b, _ := json.Marshal(x.fill("", sch))
	return string(b)
}

// splitPrompt separates the document from the instructions. The document is the
// longest tagged block, else what follows a line such as "Document:".
func splitPrompt(prompt string) (doc, rest string) {
	var best []int
	for _, m := range block.FindAllStringSubmatchIndex(prompt, -1) {
		if prompt[m[2]:m[3]] == prompt[m[6]:m[7]] && (best == nil || m[5]-m[4] > best[5]-best[4]) {
			best = m
		}
	}
	if best != nil {
		return prompt[best[4]:best[5]], prompt[:best[0]] + "\n" + prompt[best[1]:]
	}
	if m := textLabel.FindStringIndex(prompt); m != nil {
		return prompt[m[1]:], prompt[:m[0]]
	}
	return prompt, ""
}

func simple(name string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(name))
}

func (x *extraction) fill(name string, s *schema) any {
	if s == nil {
		return nil
	}
	if s.Const != nil {
		return s.Const
	}
	nullable := s.allows("null")
	s = s.one()
	if s.allows("object") || s.Properties != nil {
		if f, ok := x.letter.factNamed(name); ok && s.Properties["value"] != nil {
			return x.factObject(f, s)
		}
		out := map[string]any{}
		for key, p := range s.Properties {
			v := x.fill(key, p)
			if v == nil && !p.allows("null") {
				if !slices.Contains(s.Required, key) {
					continue
				}
				v = zero(p.one())
			}
			out[key] = v
		}
		return out
	}
	if s.allows("array") {
		return x.list(name, s.Items)
	}
	v := x.value(name, s)
	if v == nil && !nullable && name == "" {
		return zero(s)
	}
	return v
}

// list fills arrays: facts, tags, persons.
func (x *extraction) list(name string, item *schema) any {
	out := []any{}
	if item == nil {
		return out
	}
	item = item.one()
	n := simple(name)
	if item.Properties != nil {
		switch {
		case item.Properties["key"] != nil || item.Properties["value"] != nil:
			for _, f := range x.letter.facts {
				if k := item.Properties["key"]; k != nil && k.Enum != nil && !slices.Contains(k.options(), f.key) {
					continue
				}
				out = append(out, x.factObject(f, item))
			}
		case strings.Contains(n, "tag") || strings.Contains(n, "person") || strings.Contains(n, "people"):
			for _, v := range x.names(n, nil) {
				o, _ := x.fill("", item).(map[string]any)
				for key := range item.Properties {
					if k := simple(key); k == "name" || k == "tag" || k == "person" {
						o[key] = v
					}
				}
				out = append(out, o)
			}
		}
		return out
	}
	for _, v := range x.names(n, item.options()) {
		out = append(out, v)
	}
	return out
}

func (x *extraction) factObject(f fact, s *schema) map[string]any {
	out := map[string]any{}
	for key, p := range s.Properties {
		var v any
		switch simple(key) {
		case "key", "name", "field", "kind":
			v = f.key
		case "type":
			v = f.typ
		case "value":
			v = typed(f.value, p)
		case "currency":
			if f.currency != "" {
				v = f.currency
			}
		case "confidence", "score":
			v = confidence(p, 0.95)
		}
		if v == nil && !p.allows("null") {
			if !slices.Contains(s.Required, key) {
				continue
			}
			v = zero(p.one())
		}
		out[key] = v
	}
	return out
}

// value fills a plain field by its name.
func (x *extraction) value(name string, s *schema) any {
	l := x.letter
	str := func(v string) any {
		if v == "" {
			return nil
		}
		return typed(v, s)
	}
	n := simple(name)
	switch n {
	case "title", "titel", "name":
		return str(l.title)
	case "docdate", "date", "documentdate", "issuedate", "datum":
		return str(l.date)
	case "correspondent", "correspondentname", "sender", "vendor", "issuer", "absender", "korrespondent":
		return str(x.knownSender())
	case "lang", "language", "sprache":
		return pick(s, l.lang)
	case "category", "categorykey", "categoryname", "kategorie":
		return x.category(s)
	case "confidence", "score", "konfidenz":
		if len(l.facts) == 0 || l.date == "" || l.sender == "" {
			return confidence(s, 0.62)
		}
		return confidence(s, 0.94)
	case "currency", "currencycode":
		if f, ok := l.fact(model.FactGross); ok {
			return str(f.currency)
		}
		return nil
	case "documenttype", "doctype", "type", "kind":
		if v := pick(s, l.kind.key, l.kind.de, l.kind.en); v != nil || s.Enum != nil {
			return v
		}
		return str(l.kind.key)
	case "summary", "description", "zusammenfassung":
		return str(shorten(l.title+". "+strings.Join(strings.Fields(x.text), " "), 240))
	}
	if f, ok := l.factNamed(name); ok {
		return typed(f.value, s)
	}
	return nil
}

// factNamed finds a fact by common names of its field.
func (l *letter) factNamed(name string) (fact, bool) {
	n := simple(name)
	for key, names := range map[string][]string{
		model.FactGross:            {"gross", "grossamount", "total", "totalamount", "amount", "grandtotal", "betrag"},
		model.FactNet:              {"net", "netamount", "subtotal"},
		model.FactTax:              {"tax", "taxamount", "vat"},
		model.FactInvoiceNumber:    {"invoicenumber", "invoiceno", "reference"},
		model.FactCustomerNumber:   {"customernumber", "customerno", "contractnumber"},
		model.FactDueDate:          {"duedate", "due", "payby"},
		model.FactContractEnd:      {"contractend", "enddate"},
		model.FactCancelBy:         {"cancelby"},
		model.FactWarrantyUntil:    {"warrantyuntil", "warrantyend"},
		model.FactNoticePeriodDays: {"noticeperioddays", "noticeperiod"},
		model.FactIBANKey:          {"iban"},
		model.FactAmountKind:       {"amountkind"},
	} {
		if slices.Contains(names, n) {
			return l.fact(key)
		}
	}
	return fact{}, false
}

// knownSender prefers the spelling of a correspondent named in the prompt.
func (x *extraction) knownSender() string {
	sender := strings.ToLower(x.letter.sender)
	for _, c := range x.vocabulary(`korrespondent\w*|correspondents?|absender|senders?`) {
		if n := strings.ToLower(c); sender != "" && len(n) > 3 && (strings.Contains(sender, n) || strings.Contains(n, sender)) {
			return c
		}
	}
	return x.letter.sender
}

func (x *extraction) category(s *schema) any {
	t := x.letter.topic
	if t == nil {
		t = otherTopic
	}
	names := []string{t.key, t.de, t.en}
	if s.Enum != nil {
		return pick(s, append(names, otherTopic.key, otherTopic.de, otherTopic.en)...)
	}
	for _, c := range x.vocabulary(`kategorie\w*|categor\w+`) {
		for _, n := range names {
			if strings.EqualFold(c, n) {
				return c
			}
		}
	}
	if x.letter.topic == nil {
		return nil
	}
	if x.letter.lang == "en" {
		return t.en
	}
	return t.de
}

// names chooses tags or persons, from the options, the vocabulary in the
// prompt, or, for tags, freely.
func (x *extraction) names(list string, options []string) []string {
	seen := wordSet(x.text)
	if !strings.Contains(list, "tag") && !strings.Contains(list, "schlagw") {
		if options == nil {
			options = x.vocabulary(`person\w*|people|famil\w+|mitglied\w*|members?|namen|names`)
		}
		// Everybody whose first name is in the text.
		return slices.DeleteFunc(slices.Clone(options), func(p string) bool {
			w := words(p)
			return len(w) == 0 || !seen[w[0]]
		})
	}
	hints := slices.Clone(x.letter.kind.tags)
	if t := x.letter.topic; t != nil {
		hints = append(hints, words(t.de)...)
		hints = append(hints, words(t.en)...)
		hints = append(hints, t.tags...)
	}
	if options == nil {
		options = x.vocabulary(`tags?|schlagw\w+|labels?`)
	}
	var out []string
	for _, tag := range options {
		if slices.ContainsFunc(words(tag), func(w string) bool {
			return len([]rune(w)) > 3 && (seen[w] || slices.Contains(hints, w))
		}) && len(out) < 4 {
			out = append(out, tag)
		}
	}
	if len(out) == 0 && len(options) == 0 {
		name, subject := x.letter.kind.de, func(t *topic) string { return t.de }
		if x.letter.lang == "en" {
			name, subject = x.letter.kind.en, func(t *topic) string { return t.en }
		}
		out = append(out, name)
		if x.letter.topic != nil {
			out = append(out, subject(x.letter.topic))
		}
	}
	return out
}

// vocabulary reads a list from the instructions: "Tags: a, b", a JSON array
// after the word, or bullets below it. Text after " – " or " (" explains.
func (x *extraction) vocabulary(name string) []string {
	head := regexp.MustCompile(`(?i)^[^:\n]{0,80}\b(?:` + name + `)\b[^:\n]{0,80}:\s*(.*)$`)
	lines := strings.Split(x.instructions, "\n")
	clean := func(s string) string {
		for _, sep := range []string{" – ", " — ", " - ", " (", ": "} {
			s, _, _ = strings.Cut(s, sep)
		}
		return strings.Trim(s, " \t\"'`.;[]")
	}
	for i, line := range lines {
		m := head.FindStringSubmatch(strings.Trim(line, " \t#*"))
		if m == nil {
			continue
		}
		var out []string
		var list []string
		if at := strings.Index(m[1], "["); at >= 0 && json.Unmarshal([]byte(strings.TrimRight(strings.TrimSpace(m[1][at:]), ",")), &list) == nil {
			return list
		}
		if m[1] != "" {
			for _, v := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ';' }) {
				if v = clean(v); v != "" {
					out = append(out, v)
				}
			}
		} else {
			for _, l := range lines[i+1:] {
				b := bullet.FindStringSubmatch(l)
				if b == nil {
					break
				}
				if v := clean(b[1]); v != "" {
					out = append(out, v)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// pick returns the first wanted value that the schema allows.
func pick(s *schema, wanted ...string) any {
	if s.Enum == nil {
		if len(wanted) > 0 && wanted[0] != "" {
			return wanted[0]
		}
		return nil
	}
	for _, w := range wanted {
		for _, o := range s.options() {
			if strings.EqualFold(o, w) {
				return o
			}
		}
	}
	return nil
}

// typed gives a value the type the schema wants.
func typed(v string, s *schema) any {
	s = s.one()
	if s.Enum != nil {
		return pick(s, v)
	}
	if s.allows("string") || s.Type == nil {
		return v
	}
	if s.allows("integer") {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		return nil
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil && s.allows("number") {
		return json.Number(strconv.FormatFloat(f, 'f', -1, 64))
	}
	return nil
}

func confidence(s *schema, c float64) any {
	if s = s.one(); s.allows("number") {
		return c
	}
	return pick(s, "high", "hoch")
}

// zero is the emptiest value of a type.
func zero(s *schema) any {
	switch {
	case s == nil || s.allows("null"):
		return nil
	case len(s.Enum) > 0:
		return s.Enum[len(s.Enum)-1]
	case s.allows("object"):
		out := map[string]any{}
		for _, key := range s.Required {
			if p := s.Properties[key]; p != nil {
				out[key] = zero(p)
			}
		}
		return out
	case s.allows("array"):
		return []any{}
	case s.allows("number"), s.allows("integer"):
		return 0
	case s.allows("boolean"):
		return false
	}
	return ""
}
