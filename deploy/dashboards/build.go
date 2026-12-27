package main

import (
	"maps"
	"slices"
	"strings"
)

type object = map[string]any

const (
	minute = 60.0
	hour   = 60 * minute
	day    = 24 * hour

	count = "locale" // a unit: whole numbers
)

// Colours. The first group tells series apart and was checked for colour
// blindness against Grafana's light and dark panels; the second one means a
// state and is used for nothing else.
const (
	blue    = "#338ced"
	orange  = "#e76624"
	aqua    = "#00a888"
	yellow  = "#d28e05"
	magenta = "#e24d8b"
	green   = "#0aac23"
	violet  = "#8a76ea"
	grey    = "#8e8e8e"

	good     = "#0aac23"
	warning  = "#d28e05"
	critical = "#dc3c3d"
	neutral  = "text" // Grafana's colour of text
)

// palette is the order in which series with a fixed name get their colours.
var palette = []string{blue, orange, aqua, yellow, magenta, green, violet}

// words that always have the same colour, by label. Series with other values
// get one of Grafana's colours, in their order.
var words = map[string]map[string]string{
	"status":    {"processing": yellow, "inbox": orange, "filed": blue, "trashed": grey},
	"result":    {"ok": blue, "done": blue, "taken": blue, "delivered": blue, "retry": yellow, "note": yellow, "stopped": yellow, "rate_limited": yellow, "limited": yellow, "degraded": yellow, "known": aqua, "empty": aqua, "gone": grey, "refused": orange, "dead": critical, "error": critical, "failed": critical, "timeout": magenta, "canceled": grey},
	"state":     {"ok": blue, "failing": critical, "off": grey, "active": orange, "idle": blue, "busy": orange, "total": grey, "waiting": critical, "idle_in_transaction": magenta, "used": orange, "max": critical},
	"class":     {"2xx": blue, "3xx": aqua, "4xx": yellow, "5xx": critical},
	"role":      {"web": blue, "worker": orange, "ingest": aqua, "gotenberg": magenta},
	"source":    {"upload": blue, "camera": orange, "share_target": aqua, "mail": yellow, "smtp": magenta, "watch": green, "escl": violet, "import": grey},
	"feature":   {"chat": orange, "search": aqua, "extract": blue, "embed": violet, "ocr": yellow},
	"direction": {"in": blue, "cached": aqua, "out": orange},
	"provider":  {"mistral": blue, "hetzner": orange, "tesseract": aqua},
	"by":        {"person": blue, "machine": aqua},
	"part":      {"rows": blue, "long_values": orange, "indexes": aqua},
	"step":      {"open": blue, "files": orange, "read": aqua, "ocr": yellow, "conclude": magenta, "classify": green, "embed": violet},
	"target":    {"push": blue, "webhook": orange, "firefly": aqua},
	"tool":      {"qpdf": blue, "pdfinfo": orange, "pdftotext": aqua, "pdftoppm": yellow, "tesseract": magenta, "gotenberg": violet},
	"reason": {
		"rate_limited": yellow, "budget": magenta, "key": critical, "timeout": orange, "outage": violet, "connection": aqua, "refused": green, "answer": blue, "canceled": grey, // of the AI
		"too_large": blue, "empty": grey, "unsupported": orange, "internal": critical, // of files
		"unknown": blue, "not_ready": orange, "login": magenta, "sender": aqua, // of recipients
		"limit": yellow, "provider": violet, "not_configured": grey, // of searches
		"deadlock": critical, "serialization": aqua, "lock_timeout": magenta, "conflict": blue, "permission": yellow, "other": grey, // of the database
	},
	"phase": {"text": blue, "embed": violet, "near": orange, "load": aqua},
}

// widths of columns whose values are much longer or shorter than others.
var widths = map[string]int{"pod": 310, "route": 280, "channel": 310, "model": 260, "user": 330, "method": 80, "status": 80, "role": 90}

// fixed names with a colour of their own.
var fixed = map[string]string{
	"failed": critical, "deadlocks": critical, "crashed requests": critical,
	// one hue, because they have an order
	"up to a day": "#84b9f3", "up to a week": "#519ced", "up to a month": "#2370cd", "older": "#1757ac",
}

// selectors keep the queries short: metric{@app} instead of the labels.
var selectors = strings.NewReplacer(
	"@app", `namespace=~"$namespace",job=~"$job"`,
	"@pod", `namespace=~"$namespace",pod=~"aktenfuchs-.*",container=~"aktenfuchs|gotenberg"`,
	"@db", `namespace=~"$namespace",pod=~"$cluster-[0-9]+"`,
)

type dashboard struct {
	file, uid, title, about string
	from, refresh           string
	postgres                bool // offers the variable for the database cluster
	window                  bool // offers the variable for the window of numbers from the database
	rows                    []row
}

// pages are all dashboards with what they answer. Their uids are in the links
// and bookmarks of people: never change one.
var pages = []struct{ uid, name, about string }{
	{"aktenfuchs", "Overview", "Is everything fine?"},
	{"aktenfuchs-use", "Use", "Who uses it, and how much?"},
	{"aktenfuchs-fips", "Fips and AI", "What does the AI cost, and does it answer?"},
	{"aktenfuchs-performance", "Performance", "Is it fast, and what does it need?"},
	{"aktenfuchs-database", "Database", "Is Postgres well?"},
	{"aktenfuchs-import", "Import", "Do documents arrive from everywhere?"},
	{"aktenfuchs-backups", "Backups", "Could the documents be brought back?"},
}

type row struct {
	title     string
	collapsed bool
	panels    []*panel
}

type query struct {
	expr, legend string
	step         string // smallest step, for bars
}

type step struct {
	from   float64
	colour string
}

type panel struct {
	kind, title, unit, about string
	w, h                     int
	points                   int // at most so many in a chart, 0 for one each pixel
	queries                  []query
	empty                    string // shown instead of "No data"
	steps                    []step
	defaults, options        object
	overrides, transforms    []any
	link                     string // uid of a dashboard
	first                    string // label of a table with the most room
}

func q(expr, legend string) query { return query{expr: expr, legend: legend} }

// known is a number from the database. Every process reports the same, so the
// maximum counts. by are all labels to keep.
func known(by, metric, selector string) string {
	return `max by (` + by + `) (` + metric + `{` + selector + `})`
}

// total adds up a number from the database over the labels in over.
func total(by, over, metric, selector string) string {
	all := strings.Trim(by+", "+over, ", ")
	if by == "" {
		return "sum(" + known(all, metric, selector) + ")"
	}
	return "sum by (" + by + ") (" + known(all, metric, selector) + ")"
}

// orZero is for numbers of the database that are missing when there is nothing
// to count. Without a result of their group nobody knows, so it stays empty.
func orZero(group, expr string) string {
	return `max(` + expr + `) or 0 * max(aktenfuchs_metrics_group_up{@app,group="` + group + `"} == 1)`
}

// countOrZero is for counters that appear with their first event. It stays
// empty when no process reports.
func countOrZero(expr string) string {
	return expr + ` or 0 * max(aktenfuchs_build_info{@app})`
}

// part95 are the lines of a histogram for each value of a label.
func part95(metric, selector, label, window string) query {
	return query{quantile("0.95", metric, selector, "le, "+label, window), "{{" + label + "}}", "5m"}
}

// quantile estimates from a histogram what a share of all events stays below.
// Without events there is no result instead of NaN.
func quantile(share, metric, selector, by, window string) string {
	return `histogram_quantile(` + share + `, sum by (` + by + `) (rate(` + metric + `_bucket{` + selector + `}[` + window + `]))) >= 0`
}

// quantiles are two lines of one histogram. window is the time each point
// looks back: the rarer something is, the longer, or the lines jump and break.
func quantiles(metric, selector, window string) []query {
	return []query{
		{quantile("0.5", metric, selector, "le", window), "half of them", "5m"},
		{quantile("0.95", metric, selector, "le", window), "95 of 100", "5m"},
	}
}

// grown counts rare events. A counter with labels appears with its first
// event, and increase() does not see that one: a server that restarts often and
// has few documents would lose many. So the first value of a new series counts,
// too. selector and by may be empty, window is a range.
func grown(by, metric, selector, window string) string {
	m := metric + `{` + selector + `}`
	sum := "sum "
	if by != "" {
		sum = "sum by (" + by + ") "
	}
	return sum + `(increase(` + m + `[` + window + `]) or label_replace(min_over_time(` + m + `[` + window + `]) unless last_over_time(` + m + `[1h] offset ` + window + `), "first", "1", "", ""))`
}

// speed is the rate of a counter of CloudNativePG. Their names do not end in
// _total, and Prometheus warns about that in every panel unless the name is
// removed first.
func speed(metric, selector string) string {
	return `rate((` + metric + `{` + selector + `} + 0)[$__rate_interval:30s])`
}

func rise(metric, selector string) string {
	return `increase((` + metric + `{` + selector + `} + 0)[$__interval:1m])`
}

func newPanel(kind, title, unit, about string, w, h int, queries []query) *panel {
	return &panel{kind: kind, title: title, unit: unit, about: about, w: w, h: h, queries: queries,
		defaults: object{}, options: object{}, steps: []step{{0, neutral}}}
}

// stat shows one number, or one for each series.
func stat(title, unit, about string, queries ...query) *panel {
	p := newPanel("stat", title, unit, about, 4, 4, queries)
	p.options = object{
		"colorMode": "value", "graphMode": "none", "justifyMode": "auto", "textMode": "auto", "wideLayout": false,
		"orientation":   "auto",
		"reduceOptions": object{"calcs": []string{"lastNotNull"}, "fields": "", "values": false},
	}
	return p
}

// lines shows how values change.
func lines(title, unit, about string, queries ...query) *panel {
	p := newPanel("timeseries", title, unit, about, 12, 8, queries)
	p.defaults["custom"] = object{
		"drawStyle": "line", "lineWidth": 2, "fillOpacity": 0, "showPoints": "auto", "pointSize": 5,
		"spanNulls": 3600000, "lineInterpolation": "linear", "axisSoftMin": 0,
	}
	p.options = object{
		"legend":  object{"displayMode": "list", "placement": "bottom", "showLegend": len(queries) > 1 || strings.Contains(queries[0].legend, "{{"), "calcs": []string{}},
		"tooltip": object{"mode": "multi", "sort": "desc"},
	}
	return p
}

// bars shows what happened in each hour or day, or in longer steps if the time
// range is long. Use $__interval in the queries, it is the width of a bar.
func bars(title, unit, step, about string, queries ...query) *panel {
	for i := range queries {
		queries[i].step = step
	}
	p := lines(title, unit, about, queries...)
	p.points = 60
	maps.Copy(p.defaults["custom"].(object), object{
		"drawStyle": "bars", "lineWidth": 0, "fillOpacity": 90, "barWidthFactor": 0.7, "showPoints": "never",
		"stacking": object{"mode": "normal", "group": "A"},
	})
	return p
}

// areas shows how a whole is made up.
func areas(title, unit, about string, queries ...query) *panel {
	p := lines(title, unit, about, queries...)
	maps.Copy(p.defaults["custom"].(object), object{"lineWidth": 1, "fillOpacity": 80, "showPoints": "never", "stacking": object{"mode": "normal", "group": "A"}})
	return p
}

// ranking compares things that have a name, the largest one first.
func ranking(title, unit, about string, queries ...query) *panel {
	p := newPanel("bargauge", title, unit, about, 12, 8, queries)
	p.steps = []step{{0, blue}}
	p.defaults["min"] = 0
	p.options = object{
		"displayMode": "basic", "orientation": "horizontal", "showUnfilled": false, "valueMode": "text",
		"namePlacement": "left", "sizing": "manual", "minVizHeight": 18, "minVizWidth": 8, "maxVizHeight": 26,
		"reduceOptions": object{"calcs": []string{"lastNotNull"}, "fields": "", "values": false},
	}
	return p
}

// states shows since when something is good or bad. Grafana shows a strange
// message if there is nothing, so a grey line says why.
func states(title, about, empty, expr, legend string) *panel {
	p := newPanel("state-timeline", title, "none", about, 12, 8, []query{
		q(expr, legend),
		q(`0 * max(aktenfuchs_database_up{@app}) - 1 unless on () (`+expr+`)`, empty),
	})
	p.defaults["custom"] = object{"lineWidth": 0, "fillOpacity": 90}
	p.options = object{
		"mergeValues": true, "showValue": "never", "alignValue": "left", "rowHeight": 0.7,
		"legend":  object{"displayMode": "list", "placement": "bottom", "showLegend": true},
		"tooltip": object{"mode": "single"},
	}
	return p
}

// column is one value of a table.
type column struct {
	title, unit string
	expr        string
	steps       []step
}

// table shows one line for each combination of labels. All queries have to
// return exactly those labels. names maps a label to its heading; the first
// column sorts the table.
func table(title, about string, labels [][2]string, columns ...column) *panel {
	p := newPanel("table", title, "none", about, 24, 8, nil)
	p.first = labels[0][0]
	rename, order, hidden := object{}, object{}, object{"Time": true}
	for i, l := range labels {
		rename[l[0]], order[l[0]] = l[1], i
		if w := widths[l[0]]; w > 0 {
			if w > widths[p.first] {
				p.first = l[0]
			}
			p.overrides = append(p.overrides, override(l[1], property("custom.width", w)))
		}
	}
	if widths[p.first] == 0 { // room for the reason of whenEmpty
		p.overrides = append(p.overrides, override(labels[0][1], property("custom.width", 190)))
	}
	for i, c := range columns {
		ref := string(rune('A' + i))
		field := "Value #" + ref
		if len(columns) == 1 {
			field = "Value"
		}
		p.queries = append(p.queries, q(c.expr, ""))
		rename[field], order[field] = c.title, len(labels)+i
		props := []any{property("unit", c.unit), property("noValue", "-")}
		switch c.unit {
		case count:
			props = append(props, property("decimals", 0))
		case "currencyEUR", "currencyUSD":
			props = append(props, property("decimals", 2))
		}
		if c.steps != nil {
			props = append(props, property("thresholds", thresholds(c.steps)),
				property("custom.cellOptions", object{"type": "color-text"}))
		}
		p.overrides = append(p.overrides, override(c.title, props...))
	}
	p.defaults["custom"] = object{"align": "auto", "filterable": false, "minWidth": 90}
	p.options = object{"showHeader": true, "cellHeight": "sm", "sortBy": []any{object{"displayName": columns[0].title, "desc": true}}}
	p.transforms = []any{
		object{"id": "merge", "options": object{}},
		object{"id": "organize", "options": object{"excludeByName": hidden, "renameByName": rename, "indexByName": order}},
	}
	return p
}

func (p *panel) size(w, h int) *panel          { p.w, p.h = w, h; return p }
func (p *panel) opens(uid string) *panel       { p.link = uid; return p }
func (p *panel) max(v float64) *panel          { p.defaults["max"] = v; return p }
func (p *panel) decimals(n int) *panel         { p.defaults["decimals"] = n; return p }
func (p *panel) option(k string, v any) *panel { p.options[k] = v; return p }

// whenEmpty says why there is nothing. A table of several queries would only
// show its headings then, so it gets a line with the reason.
func (p *panel) whenEmpty(s string) *panel {
	p.empty = s
	if p.kind == "table" && len(p.queries) > 1 {
		expr := p.queries[0].expr
		p.queries[0].expr = expr + ` or (label_replace(vector(0), "` + p.first + `", "` + s + `", "", "") unless on () (` + expr + `))`
	}
	return p
}

// marks colours values from a limit on. first is the colour below all limits.
func (p *panel) marks(first string, steps ...step) *panel {
	p.steps = append([]step{{0, first}}, steps...)
	return p
}

// line draws the limits of marks into a chart.
func (p *panel) line() *panel {
	p.defaults["custom"].(object)["thresholdsStyle"] = object{"mode": "dashed"}
	return p
}

// says shows text instead of numbers.
func (p *panel) says(texts map[string]string, colours map[string]string) *panel {
	m := object{}
	for i, k := range slices.Sorted(maps.Keys(texts)) {
		m[k] = object{"text": texts[k], "color": colours[k], "index": i}
	}
	p.defaults["mappings"] = []any{object{"type": "value", "options": m}}
	return p
}

// yesNo is for values that are 1 or 0. states adds a -1.
func (p *panel) yesNo(one, oneColour, zero, zeroColour string) *panel {
	return p.says(map[string]string{"1": one, "0": zero, "-1": "No data"}, map[string]string{"1": oneColour, "0": zeroColour, "-1": grey})
}

func property(id string, value any) object { return object{"id": id, "value": value} }

func override(name string, properties ...any) object {
	return object{"matcher": object{"id": "byName", "options": name}, "properties": properties}
}

func seriesColours(queries []query) []any {
	var out []any
	paint := func(name, colour string) {
		out = append(out, override(name, property("color", object{"mode": "fixed", "fixedColor": colour})))
	}
	for i, q := range queries {
		label, isLabel := strings.CutPrefix(q.legend, "{{")
		switch {
		case isLabel:
			known := words[strings.TrimSuffix(label, "}}")]
			for _, name := range slices.Sorted(maps.Keys(known)) {
				paint(name, known[name])
			}
		case q.legend == "limit":
			out = append(out, override(q.legend, property("color", object{"mode": "fixed", "fixedColor": critical}),
				property("custom.lineStyle", object{"fill": "dash", "dash": []int{6, 6}}), property("custom.lineWidth", 1)))
		case fixed[q.legend] != "":
			paint(q.legend, fixed[q.legend])
		default:
			paint(q.legend, palette[i%len(palette)])
		}
	}
	return out
}

func thresholds(steps []step) object {
	out := []any{}
	for i, s := range steps {
		o := object{"color": s.colour, "value": s.from}
		if i == 0 {
			o["value"] = nil
		}
		out = append(out, o)
	}
	return object{"mode": "absolute", "steps": out}
}

func (p *panel) model(id, x, y int) object {
	source := object{"type": "prometheus", "uid": "${datasource}"}
	defaults := maps.Clone(p.defaults)
	defaults["unit"] = p.unit
	defaults["thresholds"] = thresholds(p.steps)
	if p.empty != "" {
		defaults["noValue"] = p.empty
	}
	overrides := slices.Clone(p.overrides)
	switch p.kind {
	case "timeseries":
		defaults["color"] = object{"mode": "palette-classic"}
		if len(p.queries) == 1 && !strings.Contains(p.queries[0].legend, "{{") {
			defaults["color"] = object{"mode": "fixed", "fixedColor": blue}
			break
		}
		overrides = append(overrides, seriesColours(p.queries)...)
	case "state-timeline":
		defaults["color"] = object{"mode": "fixed", "fixedColor": grey}
	default:
		defaults["color"] = object{"mode": "thresholds"}
	}
	if p.link != "" {
		defaults["links"] = []any{object{"title": "Open the dashboard with the details", "url": "/d/" + p.link + "?${__all_variables}&${__url_time_range}"}}
	}
	targets := []any{}
	for i, q := range p.queries {
		t := object{"refId": string(rune('A' + i)), "datasource": source, "editorMode": "code", "expr": selectors.Replace(q.expr)}
		switch p.kind {
		case "table":
			t["format"], t["instant"], t["range"] = "table", true, false
		case "bargauge", "stat":
			t["instant"], t["range"] = true, false
		default:
			t["instant"], t["range"] = false, true
		}
		if q.legend != "" {
			t["legendFormat"] = q.legend
		}
		if q.step != "" {
			t["interval"] = q.step
		}
		targets = append(targets, t)
	}
	if overrides == nil {
		overrides = []any{}
	}
	out := object{
		"id": id, "type": p.kind, "title": p.title, "description": p.about, "datasource": source,
		"gridPos": object{"x": x, "y": y, "w": p.w, "h": p.h},
		"targets": targets, "options": p.options,
		"fieldConfig": object{"defaults": defaults, "overrides": overrides},
	}
	if p.points > 0 {
		out["maxDataPoints"] = p.points
	}
	if p.transforms != nil {
		out["transformations"] = p.transforms
	}
	return out
}

func (d dashboard) model() object {
	panels := []any{}
	id, y := 0, 0
	next := func() int { id++; return id }
	for _, r := range d.rows {
		head := object{"id": next(), "type": "row", "title": r.title, "collapsed": r.collapsed, "panels": []any{},
			"gridPos": object{"x": 0, "y": y, "w": 24, "h": 1}}
		y++
		x, height := 0, 0
		inside := []any{}
		for _, p := range r.panels {
			if x+p.w > 24 {
				x, y, height = 0, y+height, 0
			}
			inside = append(inside, p.model(next(), x, y))
			x, height = x+p.w, max(height, p.h)
		}
		if r.collapsed {
			head["panels"] = inside
			panels = append(panels, head)
			continue
		}
		panels = append(append(panels, head), inside...)
		y += height
	}
	variables := []any{
		object{"name": "datasource", "label": "Data source", "type": "datasource", "query": "prometheus", "current": object{}, "refresh": 1},
		// Without Kubernetes there is no such label, the variable stays empty
		// and the queries match metrics without it.
		variable("namespace", "Namespace", `label_values(aktenfuchs_database_up, namespace)`, ""),
		variable("job", "Job", `label_values(aktenfuchs_database_up{namespace=~"$namespace"}, job)`, ""),
	}
	if d.postgres {
		variables = append(variables, variable("cluster", "Database cluster (CloudNativePG)",
			`label_values(cnpg_collector_up{namespace=~"$namespace"}, cluster)`, "aktenfuchs-db"))
	}
	if d.window {
		variables = append(variables, object{"name": "window", "label": "Sums of the last", "type": "custom", "query": "1d,7d,30d",
			"current": object{"text": "30d", "value": "30d"}, "multi": false, "includeAll": false})
	}
	return object{
		"uid": d.uid, "title": d.title, "description": d.about, "tags": []string{"aktenfuchs"},
		"schemaVersion": 41, "version": 1, "editable": true, "graphTooltip": 1,
		"refresh": d.refresh, "time": object{"from": d.from, "to": "now"}, "timezone": "",
		"annotations": object{"list": []any{}},
		"links":       links(d.uid),
		"templating":  object{"list": variables},
		"panels":      panels,
	}
}

// links leads to the other dashboards, always in the same order.
func links(self string) []any {
	out := []any{}
	for _, l := range pages {
		if l.uid != self {
			out = append(out, object{"type": "link", "title": l.name, "url": "/d/" + l.uid, "icon": "dashboard",
				"includeVars": true, "keepTime": false, "targetBlank": false, "asDropdown": false, "tags": []string{}, "tooltip": l.about})
		}
	}
	return out
}

// variable offers the values of a label. Grafana takes the first one if there
// is none with the default.
func variable(name, label, query, value string) object {
	current := object{}
	if value != "" {
		current = object{"text": value, "value": value}
	}
	return object{
		"name": name, "label": label, "type": "query", "datasource": object{"type": "prometheus", "uid": "${datasource}"},
		"definition": query, "query": object{"query": query, "refId": "variable"},
		"current": current, "refresh": 2, "sort": 1, "multi": false, "includeAll": false,
	}
}
