package ingest

import (
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"aktenfuchs/internal/ingest/clean"
)

// Pages from outside are rebuilt from a list of harmless elements and
// attributes. What is not on the list does not get through, above all nothing
// that runs or that loads something. The API adds a strict policy on top.

const (
	maxHTML     = 10 << 20
	maxRendered = 30 << 20
)

var (
	dropped = map[atom.Atom]bool{ // with everything inside
		atom.Script: true, atom.Style: true, atom.Iframe: true, atom.Frame: true, atom.Frameset: true, atom.Object: true, atom.Embed: true,
		atom.Applet: true, atom.Svg: true, atom.Math: true, atom.Template: true, atom.Noscript: true, atom.Head: true, atom.Title: true,
		atom.Audio: true, atom.Video: true, atom.Canvas: true, atom.Select: true, atom.Textarea: true, atom.Input: true, atom.Link: true, atom.Meta: true, atom.Base: true,
	}
	kept = map[atom.Atom]bool{
		atom.A: true, atom.Abbr: true, atom.Address: true, atom.B: true, atom.Big: true, atom.Blockquote: true, atom.Br: true, atom.Caption: true,
		atom.Center: true, atom.Cite: true, atom.Code: true, atom.Col: true, atom.Colgroup: true, atom.Dd: true, atom.Del: true, atom.Div: true,
		atom.Dl: true, atom.Dt: true, atom.Em: true, atom.Figure: true, atom.Figcaption: true, atom.Font: true, atom.H1: true, atom.H2: true,
		atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Hr: true, atom.I: true, atom.Img: true, atom.Ins: true, atom.Li: true,
		atom.Mark: true, atom.Ol: true, atom.P: true, atom.Pre: true, atom.Q: true, atom.S: true, atom.Small: true, atom.Span: true, atom.Strike: true,
		atom.Strong: true, atom.Sub: true, atom.Sup: true, atom.Table: true, atom.Tbody: true, atom.Td: true, atom.Tfoot: true, atom.Th: true,
		atom.Thead: true, atom.Tr: true, atom.Tt: true, atom.U: true, atom.Ul: true, atom.Section: true, atom.Article: true,
	}
	void       = map[atom.Atom]bool{atom.Br: true, atom.Hr: true, atom.Img: true, atom.Col: true}
	attributes = map[string]bool{
		"align": true, "valign": true, "width": true, "height": true, "border": true, "cellpadding": true, "cellspacing": true, "colspan": true,
		"rowspan": true, "bgcolor": true, "color": true, "size": true, "face": true, "dir": true, "lang": true, "start": true, "type": true, "span": true,
	}
	properties = regexp.MustCompile(`^(?:color|background-color|font(?:-(?:family|size|style|weight|variant))?|text-(?:align|decoration|indent|transform)|` +
		`line-height|letter-spacing|vertical-align|white-space|(?:min-|max-)?(?:width|height)|(?:padding|margin)(?:-(?:top|right|bottom|left))?|` +
		`border(?:-(?:top|right|bottom|left))?(?:-(?:color|style|width|collapse|spacing|radius))?|border-collapse|border-spacing|border-radius|display|list-style-type|word-break)$`)
	propertyValue = regexp.MustCompile(`^[\pL\pN\s#%.,'"!()+-]{1,200}$`)
	functions     = regexp.MustCompile(`(?i)[\pL-]+\s*\(`)
	blocks        = map[atom.Atom]bool{
		atom.P: true, atom.Div: true, atom.Br: true, atom.Tr: true, atom.Li: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true,
		atom.H5: true, atom.H6: true, atom.Table: true, atom.Ul: true, atom.Ol: true, atom.Blockquote: true, atom.Hr: true, atom.Pre: true, atom.Section: true, atom.Article: true,
	}
)

// webLink reports whether s is a complete http or https address.
func webLink(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && len(s) < clean.MaxURL
}

// parseHTML returns nil for what the parser refuses, e.g. extreme nesting.
func parseHTML(s string) *nethtml.Node {
	s, _ = cutHTML(s)
	doc, err := nethtml.Parse(strings.NewReader(s))
	if err != nil {
		return nil
	}
	return doc
}

// sanitize writes the harmless part of a page. image returns the data URL for
// a cid: address, or "".
func sanitize(doc *nethtml.Node, image func(cid string) string) string {
	var b strings.Builder
	var write func(n *nethtml.Node)
	write = func(n *nethtml.Node) {
		if b.Len() > maxRendered {
			return
		}
		switch n.Type {
		case nethtml.TextNode:
			b.WriteString(html.EscapeString(cleanText(n.Data)))
			return
		case nethtml.DocumentNode:
		case nethtml.ElementNode:
			if dropped[n.DataAtom] || n.Namespace != "" {
				return
			}
			if !kept[n.DataAtom] { // unknown elements only lose their tag
				break
			}
			if n.DataAtom == atom.Img {
				writeImage(&b, n, image)
				return
			}
			b.WriteString("<" + n.Data)
			for _, a := range n.Attr {
				writeAttribute(&b, a)
				if n.DataAtom == atom.A && a.Key == "href" && (webLink(a.Val) || strings.HasPrefix(strings.ToLower(a.Val), "mailto:")) {
					b.WriteString(` href="` + html.EscapeString(a.Val) + `" rel="noopener noreferrer nofollow" target="_blank"`)
				}
			}
			b.WriteString(">")
			if void[n.DataAtom] {
				return
			}
			defer b.WriteString("</" + n.Data + ">")
		default:
			return // comments, some with instructions for browsers
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			write(c)
		}
	}
	write(doc)
	return b.String()
}

func writeAttribute(b *strings.Builder, a nethtml.Attribute) {
	switch {
	case a.Key == "style":
		if s := cleanStyle(a.Val); s != "" {
			b.WriteString(` style="` + html.EscapeString(s) + `"`)
		}
	case attributes[a.Key] && a.Namespace == "" && len(a.Val) < 200:
		b.WriteString(" " + a.Key + `="` + html.EscapeString(a.Val) + `"`)
	}
}

// cleanStyle keeps simple declarations. Functions other than colors are gone,
// and with them every url().
func cleanStyle(s string) string {
	var out []string
	for d := range strings.SplitSeq(s, ";") {
		name, value, ok := strings.Cut(d, ":")
		name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		if !ok || !properties.MatchString(name) || !propertyValue.MatchString(value) ||
			slices.ContainsFunc(functions.FindAllString(value, -1), func(f string) bool {
				f = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(f, "(")))
				return !slices.Contains([]string{"rgb", "rgba", "hsl", "hsla"}, f)
			}) {
			continue
		}
		out = append(out, name+":"+value)
	}
	return strings.Join(out, ";")
}

// writeImage keeps pictures that are part of the mail. Of others only the text
// that describes them is left: loading them would tell the sender.
func writeImage(b *strings.Builder, n *nethtml.Node, image func(cid string) string) {
	src, alt := attr(n, "src"), attr(n, "alt")
	data := ""
	switch lower := strings.ToLower(src); {
	case strings.HasPrefix(lower, "cid:"):
		id := src[4:]
		if u, err := url.PathUnescape(id); err == nil {
			id = u
		}
		data = image(id)
	case strings.HasPrefix(lower, "data:image/png;base64,"), strings.HasPrefix(lower, "data:image/jpeg;base64,"),
		strings.HasPrefix(lower, "data:image/gif;base64,"), strings.HasPrefix(lower, "data:image/webp;base64,"):
		data = src
	}
	if data == "" {
		if alt = oneLine(alt, 200); alt != "" {
			b.WriteString("<span>[" + html.EscapeString(alt) + "]</span>")
		}
		return
	}
	b.WriteString(`<img src="` + html.EscapeString(data) + `" alt="` + html.EscapeString(oneLine(alt, 200)) + `"`)
	for _, a := range n.Attr {
		if a.Key == "width" || a.Key == "height" || a.Key == "style" {
			writeAttribute(b, a)
		}
	}
	b.WriteString(">")
}

func attr(n *nethtml.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name && a.Namespace == "" {
			return a.Val
		}
	}
	return ""
}

// htmlText returns what a reader sees, one line per block.
func htmlText(doc *nethtml.Node) string {
	var b strings.Builder
	var walk func(n *nethtml.Node)
	walk = func(n *nethtml.Node) {
		switch n.Type {
		case nethtml.TextNode:
			text := strings.Join(strings.Fields(n.Data), " ")
			if text == "" {
				b.WriteByte(' ')
				return
			}
			if strings.TrimLeft(n.Data, " \t\r\n") != n.Data {
				b.WriteByte(' ')
			}
			b.WriteString(text)
			if strings.TrimRight(n.Data, " \t\r\n") != n.Data {
				b.WriteByte(' ')
			}
			return
		case nethtml.ElementNode:
			if dropped[n.DataAtom] || n.Namespace != "" {
				return
			}
			if blocks[n.DataAtom] {
				b.WriteByte('\n')
			}
			if n.DataAtom == atom.Td || n.DataAtom == atom.Th {
				b.WriteByte(' ')
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == nethtml.ElementNode && blocks[n.DataAtom] && n.DataAtom != atom.Br {
			b.WriteByte('\n')
		}
	}
	walk(doc)
	var lines []string
	for line := range strings.Lines(b.String()) {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" || len(lines) > 0 && lines[len(lines)-1] != "" {
			lines = append(lines, line)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

type anchor struct{ url, text string }

func anchors(doc *nethtml.Node) (out []anchor) {
	var walk func(n *nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.ElementNode && n.DataAtom == atom.A && webLink(attr(n, "href")) && len(out) < 500 {
			text := htmlText(n)
			if text == "" { // a picture as button
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					text += " " + attr(c, "alt")
				}
			}
			out = append(out, anchor{attr(n, "href"), oneLine(text, 200)})
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// page wraps a body into a complete HTML page without anything to load.
func page(lang, title, body string) []byte {
	return []byte(`<!DOCTYPE html><html lang="` + html.EscapeString(lang) + `"><head><meta charset="utf-8">` +
		`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1"><title>` + html.EscapeString(title) + `</title><style>` +
		`body{font:15px/1.5 system-ui,sans-serif;color:#1c1917;background:#fff;margin:0;padding:1.25rem;overflow-wrap:anywhere}` +
		`img{max-width:100%;height:auto}table{max-width:100%}pre.text{white-space:pre-wrap;font:inherit;margin:0}` +
		`.af-head{border-bottom:1px solid #d6d3d1;margin:0 0 1rem;padding:0 0 .75rem}.af-head h1{font-size:1.2rem;margin:0 0 .5rem}` +
		`.af-head dl{display:grid;grid-template-columns:max-content 1fr;gap:.1rem .75rem;margin:0}.af-head dt{color:#57534e}.af-head dd{margin:0}` +
		`</style></head><body>` + body + `</body></html>`)
}
