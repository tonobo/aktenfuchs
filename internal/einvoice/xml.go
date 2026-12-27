package einvoice

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	syntaxCII = "cii"
	syntaxUBL = "ubl"

	maxXML    = 32 << 20 // XRechnung may carry attachments of 15 MB in Base64
	maxDepth  = 64       // real invoices need about 12
	maxNodes  = 500_000
	maxText   = 64 << 10 // per element
	maxProlog = 1 << 20  // up to the root element
	maxTag    = 64 << 10 // with all attributes

	nsCIIv1 = "urn:ferd:CrossIndustryDocument:invoice:1p0"
	nsCII   = "urn:un:unece:uncefact:data:standard:CrossIndustryInvoice:100"
	nsUBL   = "urn:oasis:names:specification:ubl:schema:xsd:"
)

var (
	roots = map[xml.Name]string{
		{Space: nsCIIv1, Local: "CrossIndustryDocument"}:     syntaxCII,
		{Space: nsCII, Local: "CrossIndustryInvoice"}:        syntaxCII,
		{Space: nsUBL + "Invoice-2", Local: "Invoice"}:       syntaxUBL,
		{Space: nsUBL + "CreditNote-2", Local: "CreditNote"}: syntaxUBL,
	}
	// Elements of other namespaces are ignored with everything in them.
	namespaces = map[string][]string{
		syntaxCII: {"urn:un:unece:uncefact:", "urn:ferd:"},
		syntaxUBL: {nsUBL},
	}

	declaredEncoding = regexp.MustCompile(`^<\?xml[^>]*?\sencoding\s*=\s*["']([A-Za-z0-9._:-]+)["']`)
	// The upper half of Windows-1252 where it differs from Latin-1.
	windows1252 = [32]rune{
		'€', utf8.RuneError, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', utf8.RuneError, 'Ž', utf8.RuneError,
		utf8.RuneError, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', utf8.RuneError, 'ž', 'Ÿ',
	}
	latin9 = map[byte]rune{0xa4: '€', 0xa6: 'Š', 0xa8: 'š', 0xb4: 'Ž', 0xb8: 'ž', 0xbc: 'Œ', 0xbd: 'œ', 0xbe: 'Ÿ'}
)

// node is an element. All methods work on nil.
type node struct {
	name  string
	attrs []xml.Attr
	text  string
	kids  []*node
}

// parseTree reads an invoice into a tree. Document type declarations are
// refused, so there are no entities besides the five of XML itself.
func parseTree(data []byte) (*node, string, error) {
	if len(data) > maxXML {
		return nil, "", fmt.Errorf("%w: larger than %d MiB", ErrInvalid, maxXML>>20)
	}
	data, err := toUTF8(data)
	if err != nil {
		return nil, "", err
	}
	if hugeTag(data) {
		return nil, "", fmt.Errorf("%w: too many attributes", ErrInvalid)
	}
	type frame struct {
		*node
		text strings.Builder
	}
	var (
		dec    = newDecoder(data)
		root   *node
		syntax string
		stack  []*frame
		count  int
		skip   int // depth inside an ignored element
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", invalidXML(dec)
		}
		switch tok := tok.(type) {
		case xml.Directive:
			return nil, "", fmt.Errorf("%w: document type declarations are not allowed", ErrInvalid)
		case xml.StartElement:
			if count++; count > maxNodes {
				return nil, "", fmt.Errorf("%w: too many elements", ErrInvalid)
			}
			if len(stack)+skip >= maxDepth {
				return nil, "", fmt.Errorf("%w: nested too deeply", ErrInvalid)
			}
			if len(stack) == 0 && skip == 0 {
				if root != nil {
					return nil, "", fmt.Errorf("%w: more than one root element", ErrInvalid)
				}
				if syntax = roots[tok.Name]; syntax == "" {
					return nil, "", fmt.Errorf("%w: unknown root element", ErrInvalid)
				}
			}
			if skip > 0 || !known(syntax, tok.Name.Space) {
				skip++
				continue
			}
			n := &node{name: tok.Name.Local, attrs: tok.Attr}
			if root == nil {
				root = n
			} else {
				parent := stack[len(stack)-1]
				parent.kids = append(parent.kids, n)
			}
			stack = append(stack, &frame{node: n})
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			top := stack[len(stack)-1]
			if len(top.kids) == 0 { // no mixed content in either syntax
				top.node.text = strings.ToValidUTF8(top.text.String(), "")
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 {
				if len(bytes.TrimSpace(tok)) > 0 {
					return nil, "", fmt.Errorf("%w: text outside of the root element", ErrInvalid)
				}
				continue
			}
			top := stack[len(stack)-1]
			if room := maxText - top.text.Len(); skip == 0 && room > 0 && !strings.HasSuffix(top.name, "BinaryObject") {
				top.text.Write(tok[:min(len(tok), room)])
			}
		}
	}
	if root == nil {
		return nil, "", fmt.Errorf("%w: no XML", ErrInvalid)
	}
	return root, syntax, nil
}

// rootSyntax returns the syntax of an invoice by its root element, and "" for
// everything else. The rest of the file may be damaged.
func rootSyntax(data []byte) string {
	data, err := toUTF8(data[:min(len(data), maxProlog)])
	if err != nil || !bytes.HasPrefix(data, []byte("<")) || hugeTag(data) {
		return ""
	}
	dec := newDecoder(data)
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if start, ok := tok.(xml.StartElement); ok {
			return roots[start.Name]
		}
	}
}

func known(syntax, space string) bool {
	for _, prefix := range namespaces[syntax] {
		if strings.HasPrefix(space, prefix) {
			return true
		}
	}
	return false
}

// hugeTag looks for tags longer than maxTag. The decoder reads a tag with all
// its attributes into memory before it returns, at many times the size.
func hugeTag(data []byte) bool {
	for {
		i := bytes.IndexByte(data, '<')
		if i < 0 {
			return false
		}
		data = data[i:]
		end := ""
		switch {
		case bytes.HasPrefix(data, []byte("<!--")):
			end = "-->"
		case bytes.HasPrefix(data, []byte("<![CDATA[")):
			end = "]]>"
		}
		if end != "" {
			if i = bytes.Index(data, []byte(end)); i < 0 {
				return false // the decoder will complain
			}
			data = data[i+len(end):]
			continue
		}
		var quote byte
		n := 1
		for ; n < len(data) && (quote != 0 || data[n] != '>'); n++ {
			switch c := data[n]; {
			case n > maxTag:
				return true
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
			case c == quote:
				quote = 0
			}
		}
		data = data[n:]
	}
}

func newDecoder(utf8 []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(utf8))
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil } // toUTF8 did it
	return dec
}

// invalidXML keeps the line and drops the message, which quotes the document.
func invalidXML(dec *xml.Decoder) error {
	line, _ := dec.InputPos()
	return fmt.Errorf("%w: damaged XML in line %d", ErrInvalid, line)
}

// toUTF8 converts the encodings that invoices come in, and removes byte order
// mark and padding. Files that claim UTF-8 but are not are read as
// Windows-1252, the usual reason.
func toUTF8(data []byte) ([]byte, error) {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}):
		data = data[3:]
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		data, order = data[2:], binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		data, order = data[2:], binary.BigEndian
	case bytes.HasPrefix(data, []byte{'<', 0}):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0, '<'}):
		order = binary.BigEndian
	}
	if order != nil {
		units := make([]uint16, len(data)/2)
		for i := range units {
			units[i] = order.Uint16(data[2*i:])
		}
		data = []byte(string(utf16.Decode(units)))
	}
	data = bytes.Trim(data, "\x00 \t\r\n")
	if order != nil {
		return data, nil
	}

	encoding := "utf-8"
	if m := declaredEncoding.FindSubmatch(data[:min(len(data), 512)]); m != nil {
		encoding = strings.ToLower(string(m[1]))
	}
	var high map[byte]rune
	switch encoding {
	case "utf-8", "utf8", "us-ascii", "ascii", "utf-16", "utf-16le", "utf-16be":
		if utf8.Valid(data) {
			return data, nil
		}
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
		// Windows-1252 only adds characters where Latin-1 has none.
	case "iso-8859-15", "iso8859-15", "latin9", "latin-9":
		high = latin9
	default:
		return nil, fmt.Errorf("%w: unsupported character encoding", ErrInvalid)
	}
	out := make([]byte, 0, len(data)+len(data)/8)
	for _, c := range data {
		r := rune(c)
		if c >= 0x80 && c < 0xa0 {
			r = windows1252[c-0x80]
		} else if special, ok := high[c]; ok {
			r = special
		}
		out = utf8.AppendRune(out, r)
	}
	return out, nil
}

// all returns the elements at a path such as "Party/Contact|Person/Name".
func (n *node) all(path string) []*node {
	if n == nil {
		return nil
	}
	found := []*node{n}
	for step := range strings.SplitSeq(path, "/") {
		var next []*node
		for _, f := range found {
			for _, k := range f.kids {
				for name := range strings.SplitSeq(step, "|") {
					if k.name == name {
						next = append(next, k)
						break
					}
				}
			}
		}
		found = next
	}
	return found
}

// first returns the first element at the path, or nil.
func (n *node) first(path string) *node {
	if all := n.all(path); len(all) > 0 {
		return all[0]
	}
	return nil
}

// line returns the first text at the path as a single line.
func (n *node) line(path string) string {
	for _, f := range n.all(path) {
		if s := strings.Join(strings.Fields(f.text), " "); s != "" {
			return s
		}
	}
	return ""
}

// lines returns the texts at the path, with their line breaks.
func (n *node) lines(path string) []string {
	var out []string
	for _, f := range n.all(path) {
		if s := cleanText(f.text); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (n *node) decimal(path string) string { return decimal(n.line(path)) }

func (n *node) attr(name string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.attrs {
		if a.Name.Local == name && a.Name.Space == "" {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	rows := strings.Split(s, "\n")
	for i := range rows {
		rows[i] = strings.Join(strings.Fields(rows[i]), " ")
	}
	return strings.TrimSpace(strings.Join(rows, "\n"))
}
