package fakeai

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aktenfuchs/internal/model"
)

const (
	toolSearch         = "search_documents"
	toolGet            = "get_document"
	toolFacts          = "query_facts"
	toolTags           = "list_tags"
	toolCorrespondents = "list_correspondents"
	toolTag            = "change_documents"
	toolRemind         = "set_reminder"
)

var (
	askSum    = regexp.MustCompile(`(?i)wie ?viel|summe|insgesamt|gesamtkosten|ausgegeben|ausgaben|gekostet|bezahlt|how much|sum of|total|spent|spend|did (?:we|i) pay|cost`)
	askCount  = regexp.MustCompile(`(?i)wie viele|anzahl|how many|number of`)
	askTags   = regexp.MustCompile(`(?i)(?:welche|alle|which|what|list|zeig\w*|show)\b.*\b(?:tags?|schlagw\w+|labels?)\b`)
	askWho    = regexp.MustCompile(`(?i)(?:welche|alle|which|what|list|zeig\w*|show)\b.*\b(?:absender|korrespondent\w*|firmen|senders?|correspondents?|companies)\b`)
	askTag    = regexp.MustCompile(`(?i)\b(?:markier\w*|tagge\w*|verschlagworte\w*|kennzeichne\w*|tag|label|mark)\b`)
	askRemind = regexp.MustCompile(`(?i)\b(?:erinner\w*|remind\w*|erinnerung)\b`)
	askWhen   = regexp.MustCompile(`(?i)\b(?:wann|bis wann|fällig|frist|datum|when|due|deadline|date)\b`)
	askTitle  = regexp.MustCompile(`(?i)\b(?:titel|title|überschrift|heading)\b`)
	askHello  = regexp.MustCompile(`(?i)^\s*(?:hallo|hi|hey|moin|guten (?:tag|morgen|abend)|servus|hello|good (?:morning|evening))\b[^?]{0,20}[!.]?\s*$`)
	askThanks = regexp.MustCompile(`(?i)^\s*(?:danke|vielen dank|thanks|thank you|super|perfekt)\b[^?]{0,30}$`)
	askSelf   = regexp.MustCompile(`(?i)wer bist du|was kannst du|who are you|what can you do`)
	uuidText  = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	aboutText = regexp.MustCompile(`(?i)(?:document|dokument)\w*\W[^\n]{0,40}?(` + uuidText.String() + `)`)
	yearText  = regexp.MustCompile(`\b(?:19|20)\d{2}\b`)
	tagName   = regexp.MustCompile(`(?i)[„"“']([^"“”']+)["“”']|\b(?:mit|als|für(?: die)?|with|as|for(?: the)?)\s+([\pL\pN:_-]+(?:\s\p{Lu}[\pL\pN:_-]+)?)\s*[.!]?\s*$`)
	element   = regexp.MustCompile(`(?s)<([A-Za-z_][\w-]*)\s([^>]*)>(.*?)</`)
	attribute = regexp.MustCompile(`([\w-]+)="([^"]*)"`)
	bracketed = regexp.MustCompile(`\[+[^\[\]\n]{1,80}\]+`)
	idHole    = regexp.MustCompile(`(?i)[<{]?\b(?:document_?id|doc_?id|dokument-?id|uuid|id)\b[>}]?`)
	pageHole  = regexp.MustCompile(`(?i)([:#|, ]\s*(?:p\.?|s\.?|page[ =:]|seite[ =:])?\s*)([<{]?\b(?:page|seite|\d+|n|p)\b[>}]?)`)
	filler    = wordSet(`zeig zeige zeigen finde find suche such search show give gib nach alle alles all mir me uns us dokument dokumente document documents
		letzte letzten letztes letzter last year jahr years jahre monat month diese dieses this dieser steht stehen say says gibt es any etwas something about über
		bezahlt gezahlt ausgegeben ausgaben gekostet kosten paid pay spent spend cost costs insgesamt total summe sum can kann du could würde hat hatte is sind war waren
		im in am an vom aus unter wieviel viele noch eigentlich genau please tell sag denn dann what's whats does doch einmal mal bitte tun tut
		januar februar märz april mai juni juli august september oktober november dezember january february march may june july october december`)
)

// found is a document in a tool result.
type found struct {
	Source
	text string
}

// converse plays the assistant: it asks tools like the model would, one step
// at a time, and then answers from their results.
func (s *Server) converse(c *completion) (answer string, calls []toolCall) {
	var system string
	last := 0
	for i, m := range c.Messages {
		switch m.Role {
		case "system":
			system += m.text + "\n"
		case "user":
			last = i
		}
	}
	question := c.Messages[last].text
	de := language(question) == "de"
	say := func(german, english string) string {
		if de {
			return german
		}
		return english
	}
	if len(c.Tools) == 0 {
		if askTitle.MatchString(system) || askTitle.MatchString(question) {
			return chatTitle(question), nil
		}
		return say("Dazu brauche ich Zugriff auf deine Dokumente.", "I need access to your documents for that."), nil
	}
	switch {
	case askHello.MatchString(question):
		return say("Hallo! Frag mich etwas zu deinen Dokumenten, zum Beispiel: Was haben wir letztes Jahr für Strom bezahlt?",
			"Hello! Ask me about your documents, for example: What did we pay for electricity last year?"), nil
	case askThanks.MatchString(question):
		return say("Gern geschehen!", "You are welcome!"), nil
	case askSelf.MatchString(question):
		return say("Ich suche in deinen Dokumenten, rechne Beträge zusammen, finde Fristen und sage dir, wo etwas steht.",
			"I search your documents, add up amounts, find deadlines and tell you where something is written."), nil
	}

	// What was asked since the question, and what came back.
	names := map[string]string{}
	results := map[string][]string{}
	var done []string
	for _, m := range c.Messages[last+1:] {
		for _, t := range m.ToolCalls {
			names[t.ID] = t.Function.Name
			done = append(done, t.Function.Name)
		}
		if m.Role == "tool" {
			results[names[m.ToolCallID]] = append(results[names[m.ToolCallID]], m.text)
		}
	}
	q := &query{text: question, now: time.Now(), topic: topicOf(question), de: de}
	call := func(name string, set map[string]any) bool {
		i := slices.IndexFunc(c.Tools, func(t tool) bool { return t.Function.Name == name })
		if i < 0 || slices.Contains(done, name) || len(done) > 6 {
			return false
		}
		q.set = set
		args, _ := q.arguments(c.Tools[i].Function.Parameters).(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		b, _ := json.Marshal(args)
		t := toolCall{ID: fmt.Sprintf("call_%d_%d", last, len(done)+1), Type: "function"}
		t.Function.Name, t.Function.Arguments = name, string(b)
		calls = []toolCall{t}
		return true
	}

	var docs []found
	for _, name := range []string{toolGet, toolSearch, toolFacts} {
		for _, r := range results[name] {
			docs = merge(docs, documentsIn(r))
		}
	}
	about := uuidText.FindString(question) // "ask this document"
	if about == "" {
		if m := aboutText.FindStringSubmatch(bracketed.ReplaceAllString(system, "")); m != nil { // not the example of a citation
			about = m[1]
		}
	}
	cite := s.citer(system)
	target := func() string {
		if about != "" {
			return about
		}
		if len(docs) > 0 {
			return docs[0].ID
		}
		return ""
	}

	switch {
	case askTags.MatchString(question):
		if call(toolTags, nil) {
			return "", calls
		}
		return say("Diese Tags gibt es: ", "These tags exist: ") + strings.Join(namesIn(results[toolTags]), ", ") + ".", nil
	case askWho.MatchString(question):
		if call(toolCorrespondents, nil) {
			return "", calls
		}
		return say("Post kommt von: ", "You have mail from: ") + strings.Join(namesIn(results[toolCorrespondents]), ", ") + ".", nil
	case askRemind.MatchString(question), askTag.MatchString(question):
		if target() == "" && call(toolSearch, nil) {
			return "", calls
		}
		if target() == "" {
			break
		}
		name, set := toolRemind, map[string]any{"id": target(), "date": q.reminderDate(docs)}
		if !askRemind.MatchString(question) {
			name, set = toolTag, map[string]any{"id": target(), "tag": q.tag()}
		}
		if call(name, set) {
			return "", calls
		}
		title := ""
		if len(docs) > 0 {
			title = " „" + docs[0].Title + "“ " + cite(docs[0].Source)
		}
		if name == toolRemind {
			return say("Ich habe eine Erinnerung vorbereitet"+title+". Bitte bestätige sie.", "I have prepared a reminder"+title+". Please confirm it."), nil
		}
		return say("Ich habe das Tag vorbereitet"+title+". Bitte bestätige es.", "I have prepared the tag"+title+". Please confirm it."), nil
	case about == "" && (askSum.MatchString(question) || askCount.MatchString(question)):
		if call(toolFacts, nil) {
			return "", calls
		}
		if a := q.sums(results[toolFacts], docs, cite); a != "" {
			return a, nil
		}
	}

	if about != "" {
		if call(toolGet, map[string]any{"id": about}) {
			return "", calls
		}
	} else {
		if call(toolSearch, nil) {
			return "", calls
		}
		if len(docs) > 0 && call(toolGet, map[string]any{"id": docs[0].ID}) {
			return "", calls
		}
	}
	if len(docs) == 0 {
		return say("Dazu habe ich in deinen Dokumenten nichts gefunden.", "I found nothing about that in your documents."), nil
	}
	return q.passages(docs, cite), nil
}

func chatTitle(question string) string {
	if doc, _ := splitPrompt(question); doc != "" {
		question = doc
	}
	question, _, _ = strings.Cut(strings.TrimSpace(question), "\n")
	return strings.Trim(shorten(question, 48), "?!. ")
}

// query is the question and how to put it to a tool.
type query struct {
	text  string
	now   time.Time
	topic *topic
	de    bool
	set   map[string]any // values that are known already: id, date, tag
}

func (q *query) keywords() string {
	var out []string
	for _, w := range strings.FieldsFunc(q.text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("?!;:()\"„“,", r) }) {
		w = strings.Trim(w, ".'")
		l := strings.ToLower(w)
		if w != "" && !filler[l] && !german[l] && !english[l] && !yearText.MatchString(w) && !uuidText.MatchString(l) &&
			!askRemind.MatchString(w) && !askTag.MatchString(w) {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		return strings.TrimSpace(q.text)
	}
	return strings.Join(out, " ")
}

// period reads "2025", "last year", "this month" and so on.
func (q *query) period() (from, to string) {
	l := strings.ToLower(q.text)
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(l, p) })
	}
	y, m, _ := q.now.Date()
	span := func(y1 int, m1 time.Month, n int) (string, string) {
		start := time.Date(y1, m1, 1, 0, 0, 0, 0, time.UTC)
		return start.Format(isoDate), start.AddDate(0, n, -1).Format(isoDate)
	}
	year := y
	if s := yearText.FindString(l); s != "" {
		year, _ = strconv.Atoi(s)
	}
	for _, w := range words(l) {
		if n := months[w]; n > 0 && len(w) > 3 {
			if year == y && time.Month(n) > m {
				year--
			}
			return span(year, time.Month(n), 1)
		}
	}
	switch {
	case yearText.MatchString(l):
		return span(year, 1, 12)
	case has("letztes jahr", "letzten jahr", "vorjahr", "last year"):
		return span(y-1, 1, 12)
	case has("dieses jahr", "diesem jahr", "this year"):
		return span(y, 1, 12)
	case has("letzten monat", "letzter monat", "last month"):
		return span(y, m-1, 1)
	case has("diesen monat", "diesem monat", "this month"):
		return span(y, m, 1)
	}
	return "", ""
}

func (q *query) groupBy(options []string) string {
	l := strings.ToLower(q.text)
	for _, g := range []struct{ key, de, en string }{
		{"month", "monat", "month"}, {"correspondent", "anbieter", "vendor"}, {"correspondent", "absender", "sender"},
		{"category", "kategorie", "categor"}, {"year", "jahre", "years"},
	} {
		if !strings.Contains(l, "pro "+g.de) && !strings.Contains(l, "je "+g.de) && !strings.Contains(l, "nach "+g.de) && !strings.Contains(l, "per "+g.en) && !strings.Contains(l, "by "+g.en) {
			continue
		}
		if options == nil || slices.Contains(options, g.key) {
			return g.key
		}
	}
	return ""
}

// arguments fills the parameters of a tool by their names. Optional ones are
// left out unless the question says something about them.
func (q *query) arguments(s *schema) any {
	out := map[string]any{}
	from, to := q.period()
	for key, p := range s.Properties {
		p := p.one()
		required := slices.Contains(s.Required, key)
		var v any
		text := func(s string) {
			if s != "" {
				v = typed(s, p)
			}
		}
		switch simple(key) {
		case "query", "q", "text", "search", "question":
			text(q.keywords())
		case "id", "documentid", "document", "docid":
			if id, ok := q.set["id"].(string); ok {
				text(id)
			}
		case "ids", "documentids", "documents":
			if id, ok := q.set["id"].(string); ok && p.allows("array") {
				v = []any{id}
			}
		case "date", "remindat", "at", "on":
			if d, ok := q.set["date"].(string); ok {
				text(d)
			}
		case "tag", "name", "tagname":
			if t, ok := q.set["tag"].(string); ok {
				text(t)
			}
		case "tags", "tagnames", "addtags":
			if t, ok := q.set["tag"].(string); ok && p.allows("array") {
				v = []any{t}
			}
		case "note", "comment":
			if q.set["date"] != nil {
				text(shorten(q.text, 120))
			}
		case "from", "datefrom", "since", "start", "after":
			text(from)
		case "to", "dateto", "until", "end", "before":
			text(to)
		case "year":
			if y := yearText.FindString(from); y != "" && from != "" {
				text(y)
			}
		case "key", "fact", "factkey", "field":
			text(model.FactGross)
		case "aggregate", "aggregation", "function", "op":
			switch {
			case askCount.MatchString(q.text):
				v = pick(p, model.AggregateCount)
			case regexp.MustCompile(`(?i)durchschnitt|average|im schnitt`).MatchString(q.text):
				v = pick(p, model.AggregateAvg)
			case regexp.MustCompile(`(?i)höchste|teuerste|größte|highest|most expensive`).MatchString(q.text):
				v = pick(p, model.AggregateMax)
			default:
				v = pick(p, model.AggregateSum)
			}
		case "groupby", "group":
			if p.allows("array") {
				if g := q.groupBy(p.Items.options()); g != "" {
					v = []any{g}
				}
			} else {
				text(q.groupBy(p.options()))
			}
		case "category", "categoryname", "categorykey":
			if q.topic != nil {
				name := q.topic.en
				if q.de {
					name = q.topic.de
				}
				v = pick(p, name, q.topic.key, q.topic.de, q.topic.en)
			}
		default:
			if p.Properties != nil {
				if sub, _ := q.arguments(p).(map[string]any); len(sub) > 0 {
					v = sub
				}
			}
		}
		if v == nil && required {
			v = zero(p)
		}
		if v != nil {
			out[key] = v
		}
	}
	return out
}

func (q *query) reminderDate(docs []found) string {
	if d := findDate(q.text); d != "" {
		return d
	}
	for _, d := range docs {
		l := understand(d.text)
		for _, key := range []string{model.FactDueDate, model.FactCancelBy, model.FactContractEnd, model.FactWarrantyUntil} {
			if f, ok := l.fact(key); ok && f.value > q.now.Format(isoDate) {
				return f.value
			}
		}
	}
	return q.now.AddDate(0, 0, 7).Format(isoDate)
}

func (q *query) tag() string {
	if m := tagName.FindStringSubmatch(q.text); m != nil {
		return m[1] + m[2]
	}
	return "wichtig"
}

// documentsIn finds the documents in a tool result, whatever its form: JSON
// objects with an id, or elements such as <document id="…" page="2">.
func documentsIn(result string) []found {
	var out []found
	for _, v := range jsonIn(result) {
		out = walk(v, Source{}, out)
	}
	for _, m := range element.FindAllStringSubmatch(result, -1) {
		d := found{text: strings.TrimSpace(m[3])}
		for _, a := range attribute.FindAllStringSubmatch(m[2], -1) {
			switch simple(a[1]) {
			case "id", "documentid", "document", "doc":
				d.ID = uuidText.FindString(a[2])
			case "title", "name":
				d.Title = a[2]
			case "page", "pagefrom", "pages", "seite":
				d.Page, _ = strconv.Atoi(strings.FieldsFunc(a[2]+" ", func(r rune) bool { return !unicode.IsDigit(r) })[0])
			case "n", "ref", "source", "number":
				d.N, _ = strconv.Atoi(a[2])
			}
		}
		if d.ID != "" || d.N > 0 {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		// Plain text: take the ids and what stands between them.
		at := uuidText.FindAllStringIndex(result, -1)
		for i, a := range at {
			end := len(result)
			if i+1 < len(at) {
				end = at[i+1][0]
			}
			out = append(out, found{Source: Source{ID: result[a[0]:a[1]]}, text: strings.TrimSpace(result[a[1]:end])})
		}
	}
	return merge(nil, out)
}

// jsonIn returns the JSON values in a text, which may have words around them.
func jsonIn(text string) []any {
	var out []any
	for i := 0; i < len(text); i++ {
		if text[i] != '{' && text[i] != '[' {
			continue
		}
		d := json.NewDecoder(strings.NewReader(text[i:]))
		d.UseNumber()
		var v any
		if d.Decode(&v) == nil {
			out = append(out, v)
			i += int(d.InputOffset()) - 1
		} else if len(out) == 0 && i > 200 {
			break
		}
	}
	return out
}

// walk collects documents from decoded JSON. Values further in belong to the
// document around them.
func walk(v any, around Source, out []found) []found {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			out = walk(e, around, out)
		}
	case map[string]any:
		here := around
		var text []string
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			str, _ := v[k].(string)
			num, _ := v[k].(json.Number)
			n, _ := num.Int64()
			switch simple(k) {
			case "id", "documentid", "docid":
				if uuidText.MatchString(str) && (here.ID == "" || simple(k) != "id") {
					here.ID = str
				}
			case "title", "documenttitle":
				if str != "" {
					here.Title = str
				}
			case "page", "pagefrom", "pageno":
				here.Page = int(n)
			case "n", "ref", "source", "citation":
				if n > 0 {
					here.N = int(n)
				}
			case "text", "content", "snippet", "html", "passage", "excerpt":
				if str != "" {
					text = append(text, strings.NewReplacer("<mark>", "", "</mark>", "").Replace(str))
				}
			}
		}
		if here.ID != "" && (here != around || len(text) > 0) {
			out = append(out, found{Source: here, text: strings.Join(text, "\n")})
		}
		for _, k := range keys {
			out = walk(v[k], here, out)
		}
	}
	return out
}

// merge joins what is known about the same page of the same document.
func merge(docs, more []found) []found {
	for _, m := range more {
		i := slices.IndexFunc(docs, func(d found) bool {
			return d.ID == m.ID && (d.Page == m.Page || d.text == "" || m.text == "") && (d.N == m.N || d.N == 0 || m.N == 0)
		})
		if i < 0 {
			docs = append(docs, m)
			continue
		}
		d := &docs[i]
		if d.Title == "" {
			d.Title = m.Title
		}
		if d.Page == 0 {
			d.Page = m.Page
		}
		if d.N == 0 {
			d.N = m.N
		}
		if !strings.Contains(d.text, m.text) {
			d.text = strings.TrimSpace(d.text + "\n" + m.text)
		}
	}
	return docs
}

// namesIn lists the names in a result of list_tags or list_correspondents.
func namesIn(results []string) []string {
	var out []string
	var visit func(v any)
	visit = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok {
					out = append(out, s)
				}
				visit(e)
			}
		case map[string]any:
			if s, ok := v["name"].(string); ok {
				out = append(out, s)
			}
			for _, e := range v {
				visit(e)
			}
		}
	}
	for _, r := range results {
		values := jsonIn(r)
		for _, v := range values {
			visit(v)
		}
		if len(values) == 0 {
			for l := range strings.Lines(r) {
				if l = strings.Trim(l, " -*\n"); l != "" {
					out = append(out, l)
				}
			}
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 {
		return []string{"–"}
	}
	return out
}

// citer returns how to write a reference: as in the system prompt's example.
func (s *Server) citer(system string) func(Source) string {
	if s.opts.Cite != nil {
		return s.opts.Cite
	}
	for _, example := range bracketed.FindAllString(system, -1) {
		hole := uuidText.FindString(example)
		if hole == "" {
			hole = idHole.FindString(example)
		}
		if hole == "" {
			continue
		}
		before, after, _ := strings.Cut(example, hole)
		return func(src Source) string {
			rest := pageHole.ReplaceAllString(after, "${1}"+strconv.Itoa(max(1, src.Page)))
			return before + src.ID + rest
		}
	}
	var order []string
	return func(src Source) string {
		if src.N > 0 {
			return fmt.Sprintf("[%d]", src.N)
		}
		key := fmt.Sprint(src.ID, src.Page)
		if !slices.Contains(order, key) {
			order = append(order, key)
		}
		return fmt.Sprintf("[%d]", slices.Index(order, key)+1)
	}
}

// sums phrases the result of query_facts.
func (q *query) sums(results []string, docs []found, cite func(Source) string) string {
	type row struct{ label, value, currency string }
	var rows []row
	var visit func(v any)
	visit = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				visit(e)
			}
		case map[string]any:
			r := row{}
			var labels []string
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				str := ""
				switch e := v[k].(type) {
				case string:
					str = e
				case json.Number:
					str = e.String()
				}
				switch simple(k) {
				case "value", "total", "sum":
					r.value = str
				case "currency":
					r.currency = str
				case "group", "label", "month", "category", "correspondent", "year":
					if group, ok := v[k].(map[string]any); ok {
						for _, g := range group {
							if s, ok := g.(string); ok {
								labels = append(labels, s)
							}
						}
						slices.Sort(labels)
					} else if str != "" {
						labels = append(labels, str)
					}
				}
			}
			r.label = strings.Join(labels, ", ")
			if model.ValidAmount(r.value) {
				rows = append(rows, r)
				return
			}
			for _, k := range keys {
				visit(v[k])
			}
		}
	}
	for _, r := range results {
		for _, v := range jsonIn(r) {
			visit(v)
		}
	}
	if len(rows) == 0 {
		return ""
	}
	refs := ""
	for i, d := range docs {
		if i == 4 {
			break
		}
		if d.ID != "" {
			refs += " " + cite(d.Source)
		}
	}
	if len(rows) == 1 && rows[0].label == "" {
		number := q.format(rows[0].value, rows[0].currency)
		if askCount.MatchString(q.text) && rows[0].currency == "" {
			if q.de {
				return fmt.Sprintf("Das sind **%s** Dokumente%s.", number, refs)
			}
			return fmt.Sprintf("That makes **%s** documents%s.", number, refs)
		}
		if q.de {
			return fmt.Sprintf("Insgesamt sind es **%s**%s.", number, refs)
		}
		return fmt.Sprintf("The total is **%s**%s.", number, refs)
	}
	var b strings.Builder
	if q.de {
		b.WriteString("Das habe ich zusammengerechnet" + refs + ":\n")
	} else {
		b.WriteString("This is what I added up" + refs + ":\n")
	}
	for i, r := range rows {
		if i == 24 {
			break
		}
		label := r.label
		if label == "" {
			label = r.currency
		}
		fmt.Fprintf(&b, "\n- %s: **%s**", label, q.format(r.value, r.currency))
	}
	return b.String()
}

// format writes a decimal the way the language of the question does.
func (q *query) format(value, currency string) string {
	whole, frac, _ := strings.Cut(value, ".")
	sign := ""
	if strings.HasPrefix(whole, "-") {
		sign, whole = "-", whole[1:]
	}
	group, point := ",", "."
	if q.de {
		group, point = ".", ","
	}
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + group + whole[i:]
	}
	if currency != "" {
		frac = (frac + "00")[:2]
	}
	out := sign + whole
	if frac != "" {
		out += point + frac
	}
	symbol := map[string]string{"EUR": "€", "USD": "$", "GBP": "£"}[currency]
	if symbol == "" {
		symbol = currency
	}
	switch {
	case symbol == "":
		return out
	case q.de || len([]rune(symbol)) > 1:
		return out + " " + symbol
	}
	return symbol + out
}

func (q *query) date(iso string) string {
	t, err := time.Parse(isoDate, iso)
	if err != nil {
		return iso
	}
	if q.de {
		return t.Format("02.01.2006")
	}
	return t.Format("2 January 2006")
}

// passages answers from the text: known facts first, then the lines that have
// most in common with the question.
func (q *query) passages(docs []found, cite func(Source) string) string {
	say := func(german, english string) string {
		if q.de {
			return german
		}
		return english
	}
	wanted := map[string]bool{}
	for _, w := range words(q.keywords()) {
		wanted[stem(w)] = true
	}
	overlap := func(text string) int {
		n := 0
		for w := range wanted {
			if slices.ContainsFunc(words(text), func(x string) bool {
				x = stem(x)
				return x == w || len(w) > 4 && strings.Contains(x, w) || len(x) > 4 && strings.Contains(w, x)
			}) {
				n++
			}
		}
		return n
	}
	best := docs[0]
	most := -1
	for _, d := range docs {
		if n := overlap(d.Title + "\n" + d.text); n > most && d.text != "" {
			best, most = d, n
		}
	}
	if best.text == "" {
		return say("Das passt am besten: ", "This fits best: ") + best.Title + " " + cite(best.Source) + "."
	}

	l := understand(best.text)
	name := best.Title
	if name == "" {
		name = l.title
	}
	var facts []string
	add := func(key, german, english string, format func(fact) string) {
		if f, ok := l.fact(key); ok {
			facts = append(facts, say(german, english)+" **"+format(f)+"**")
		}
	}
	day := func(f fact) string { return q.date(f.value) }
	plain := func(f fact) string { return f.value }
	sum := func(f fact) string { return q.format(f.value, f.currency) }
	lower := strings.ToLower(q.text)
	about := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(lower, p) })
	}
	if askWhen.MatchString(q.text) || about("kündig", "cancel", "garantie", "warranty", "vertrag", "contract") {
		if !about("garantie", "warranty") {
			add(model.FactDueDate, "fällig am", "due on", day)
			add(model.FactCancelBy, "kündbar bis", "cancel by", day)
			add(model.FactContractEnd, "Vertragsende", "contract end", day)
			add(model.FactNoticePeriodDays, "Kündigungsfrist in Tagen:", "notice period in days:", plain)
		}
		add(model.FactWarrantyUntil, "Garantie bis", "warranty until", day)
	}
	if askSum.MatchString(q.text) || about("betrag", "amount", "rechnung", "invoice", "preis", "price") {
		add(model.FactGross, "Betrag", "amount", sum)
	}
	if about("iban", "konto", "account") {
		add(model.FactIBANKey, "IBAN", "IBAN", plain)
	}
	if about("nummer", "number") {
		add(model.FactInvoiceNumber, "Rechnungsnummer", "invoice number", plain)
		add(model.FactCustomerNumber, "Kundennummer", "customer number", plain)
	}

	linesOf := func(text string) (lines []string) {
		for line := range strings.Lines(text) {
			if line = strings.Trim(line, " \t\r\n#*|"); len([]rune(line)) > 12 {
				lines = append(lines, line)
			}
		}
		return lines
	}
	// A passage of the search can span pages. The quote comes from the shortest
	// piece that has it, so that the reference names the right page.
	lines, quote, hits, size := linesOf(best.text), "", 0, 0
	for _, d := range docs {
		if d.ID != best.ID {
			continue
		}
		for _, line := range linesOf(d.text) {
			if n := overlap(line); n > hits || n > 0 && n == hits && len(d.text) < size && strings.HasPrefix(quote, shorten(line, 200)) {
				quote, hits, size = shorten(line, 220), n, len(d.text)
				best.Source = d.Source
			}
		}
	}
	if quote == "" && len(facts) == 0 && len(lines) > 0 {
		quote = shorten(strings.Join(lines[:min(3, len(lines))], " "), 220)
	}

	var b strings.Builder
	b.WriteString(say("Das steht in ", "This is in ") + "**" + name + "** " + cite(best.Source))
	if len(facts) > 0 {
		b.WriteString(": " + strings.Join(facts, ", "))
	}
	b.WriteString(".")
	if quote != "" {
		b.WriteString("\n\n> " + quote)
	}
	var others []string
	for _, d := range docs {
		if d.ID != best.ID && d.Title != "" && len(others) < 3 {
			if ref := d.Title + " " + cite(d.Source); !slices.Contains(others, ref) {
				others = append(others, ref)
			}
		}
	}
	if len(others) > 0 {
		b.WriteString("\n\n" + say("Dazu passt auch: ", "Also related: ") + strings.Join(others, ", ") + ".")
	}
	return b.String()
}
