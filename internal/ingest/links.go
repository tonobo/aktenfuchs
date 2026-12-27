package ingest

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// LibreOffice loads what an Office file refers to: pictures, templates, OLE
// links. Whoever sends a file could make it fetch addresses that only our
// server reaches, or files of its container, and read the answer in the PDF. So
// such references are removed before a file goes to Gotenberg, and a file that
// hides them is not converted. In the binary formats of old only the words of
// the fields are recognized; keep Gotenberg off the network as well.

const (
	maxOfficeSize  = 1 << 30 // unpacked
	maxOfficeDepth = 3       // of files within each other
	nowhere        = "about:blank"
)

var (
	errLinks = errors.New("ingest: the file loads something from elsewhere")

	attribute    = regexp.MustCompile(`([^\s=/<>"']+)(\s*=\s*)("[^"]*"|'[^']*')`)
	webFunction  = regexp.MustCompile(`(?i)WEBSERVICE|\bIMAGE\s*\(|\bDDE\s*\(|\bRTD\s*\(|SQL\.REQUEST|['"]\s*(?:https?|ftp|file|smb):|\|\s*'`)
	linkFormula  = regexp.MustCompile(`(?i)HYPERLINK\s*\(\s*"[^"]*"`)
	pictureName  = regexp.MustCompile(`(?i)pib(?:Name|Flags)`)
	drive        = regexp.MustCompile(`^\s*[A-Za-z]:|^[^/\\]*$`)
	styleAddress = regexp.MustCompile(`(?i)@import|url\(\s*['"]?\s*(?:[a-z][a-z0-9+.-]*:|//|\\)`)
	scheme       = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)
	binaryField  = regexp.MustCompile(`(?i)INCLUDE(?:PICTURE|TEXT)|DDEAUTO|WEBSERVICE`)

	binaryStarts = []string{"\x89PNG\r\n\x1A\n", "\xFF\xD8\xFF", "GIF87a", "GIF89a", "II*\x00", "MM\x00*", "II\xBC\x01", "\x00\x00\x01\x00",
		"\xD7\xCD\xC6\x9A", "\x01\x00\x09\x00\x00\x03", "\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1", "%PDF-",
		"\x00\x01\x00\x00", "OTTO", "ttcf", "wOFF", "wOF2", "ID3", "OggS"}
	mimeHeader = regexp.MustCompile(`(?im)^(mime-version|content-(type|location|transfer-encoding))[ \t]*:`)

	// harmlessFields are the first words of the fields in a text that load nothing.
	harmlessFields = []string{"HYPERLINK", "PAGE", "NUMPAGES", "SECTIONPAGES", "SECTION", "NUMWORDS", "NUMCHARS", "DATE", "TIME", "CREATEDATE", "SAVEDATE",
		"PRINTDATE", "EDITTIME", "AUTHOR", "LASTSAVEDBY", "TITLE", "SUBJECT", "KEYWORDS", "COMMENTS", "FILENAME", "FILESIZE", "TOC", "TC", "INDEX", "XE", "REF",
		"PAGEREF", "NOTEREF", "STYLEREF", "SEQ", "SYMBOL", "EQ", "QUOTE", "IF", "MERGEFIELD", "MERGEFORMAT", "DOCPROPERTY", "DOCVARIABLE", "FORMTEXT",
		"FORMCHECKBOX", "FORMDROPDOWN", "LISTNUM", "AUTONUM", "ADVANCE", "GOTOBUTTON", "MACROBUTTON", "ADDRESSBLOCK", "GREETINGLINE", "BIBLIOGRAPHY", "CITATION"}
)

// withoutLinks returns a file that loads nothing from elsewhere: f itself, or a
// copy that the caller closes. Files that cannot be made safe give errLinks.
func withoutLinks(tempDir string, f *spooled, k kind, mimeType string) (*spooled, error) {
	if k == kindOffice {
		return produce(tempDir, func(w io.Writer) error { return cleanPackage(w, f, f.size, 1, new(int64)) })
	}
	data, err := f.bytes()
	if err != nil {
		return nil, err
	}
	if mimeType == "application/rtf" {
		if rtfLoads(data) {
			return nil, errLinks
		}
		return f, nil
	}
	// Text in these files is in one or two bytes per character.
	if binaryField.Match(data) || binaryField.Match(bytes.ReplaceAll(data, []byte{0}, nil)) {
		return nil, errLinks
	}
	return f, nil
}

// cleanPackage copies an OOXML or ODF file and empties the references in it.
// total counts what was written of it and of the files around it.
func cleanPackage(w io.Writer, r io.ReaderAt, size int64, depth int, total *int64) error {
	z, err := openZip(r, size)
	if err != nil || depth > maxOfficeDepth {
		return errLinks
	}
	out := zip.NewWriter(w)
	seen := map[string]bool{}
	for _, e := range z.File {
		name := strings.ToLower(strings.ReplaceAll(e.Name, `\`, "/"))
		if e.Flags&1 != 0 || seen[name] { // which one counts depends on the program
			return errLinks
		}
		seen[name] = true
		in, err := e.Open()
		if err != nil {
			return errLinks
		}
		var head [512]byte
		n, err := io.ReadFull(in, head[:])
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			closeQuietly(in)
			return errLinks
		}
		start := bytes.TrimLeft(bytes.TrimPrefix(head[:n], []byte("\xEF\xBB\xBF")), " \t\r\n")
		markup := strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".rels")
		pack := bytes.HasPrefix(head[:n], []byte("PK\x03\x04"))
		legacy := bytes.HasPrefix(start, []byte(`{\rt`))
		if n == 0 || !markup && binaryPart(head[:n]) {
			closeQuietly(in)
			// Many names can stand for the same bytes.
			if e.CompressedSize64 > maxOfficeSize {
				return errLinks
			}
			if *total += int64(e.CompressedSize64); *total > maxOfficeSize {
				return errLinks
			}
			if err := out.Copy(e); err != nil {
				return err
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(io.MultiReader(bytes.NewReader(head[:n]), in), maxOfficePart+1))
		closeQuietly(in)
		if *total += int64(len(data)); err != nil || len(data) > maxOfficePart || *total > maxOfficeSize || legacy {
			return errLinks
		}
		if !pack && len(bytes.TrimSpace(data)) > 0 {
			clean, err := cleanXML(data, strings.HasSuffix(name, ".rels"))
			switch {
			case err == nil && !markup && mimeHeader.Match(data): // web pages saved as a mail
				clean = nil
			case err == nil && bytes.Equal(clean, data): // as it was: ODF wants its type uncompressed
				if err := out.Copy(e); err != nil {
					return err
				}
				continue
			case err == nil:
			case markup || bytes.HasPrefix(bytes.TrimLeft(bytes.ReplaceAll(data, []byte{0}, nil), "\xEF\xBB\xBF\xFF\xFE \t\r\n"), []byte("<")):
				return err
			default: // settings of a printer or a font; the program can do without
				clean = nil
			}
			data = clean
		}
		to, err := out.CreateHeader(&zip.FileHeader{Name: e.Name, Method: zip.Deflate, Modified: e.Modified})
		if err != nil {
			return err
		}
		if pack {
			err = cleanPackage(to, bytes.NewReader(data), int64(len(data)), depth+1, total)
		} else {
			_, err = to.Write(data)
		}
		if err != nil {
			return err
		}
	}
	return out.Close()
}

// binaryPart recognizes pictures, fonts, sounds, films and embedded objects.
// Whatever else is in a file could be text in some encoding.
func binaryPart(head []byte) bool {
	if slices.ContainsFunc(binaryStarts, func(s string) bool { return bytes.HasPrefix(head, []byte(s)) }) {
		return true
	}
	at := func(i int, s string) bool { return len(head) >= i+len(s) && string(head[i:i+len(s)]) == s }
	return at(0, "BM") && at(6, "\x00\x00\x00\x00") || at(0, "\x01\x00\x00\x00") && at(40, " EMF") || at(0, "RIFF") && (at(8, "WEBP") || at(8, "WAVE") || at(8, "AVI ")) || at(4, "ftyp")
}

// cleanXML empties attributes with addresses outside the file, except those of
// links that somebody has to click. The rest keeps its bytes.
func cleanXML(data []byte, relations bool) ([]byte, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	var out bytes.Buffer
	var formula, style strings.Builder
	fields := []string{""}
	copied := int64(0)
	var path []string
	within := func(names ...string) bool {
		return slices.ContainsFunc(path, func(n string) bool { return slices.Contains(names, n) })
	}
	for {
		begin := d.InputOffset()
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil { // also another encoding, or an entity
			return nil, errLinks
		}
		switch t := t.(type) {
		case xml.Directive: // a document type can define entities
			return nil, errLinks
		case xml.ProcInst:
			if t.Target != "xml" && t.Target != "mso-application" {
				return nil, errLinks
			}
		case xml.CharData:
			switch {
			case within("instrText"):
				fields[len(fields)-1] += string(t)
			case within("f", "formula", "definedName", "formula1", "formula2"):
				formula.Write(t)
			case within("style"):
				style.Write(t)
			}
		case xml.EndElement:
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
			formula.WriteByte('\n')
		case xml.StartElement:
			path = append(path, t.Name.Local)
			if t.Name.Local == "fldChar" && slices.ContainsFunc(t.Attr, func(a xml.Attr) bool { return a.Name.Local == "fldCharType" && a.Value == "begin" }) {
				fields = append(fields, "")
			}
			bad, err := badAttributes(t, relations)
			if err != nil {
				return nil, err
			}
			if len(bad) == 0 {
				continue
			}
			end := d.InputOffset()
			out.Write(data[copied:begin])
			out.Write(attribute.ReplaceAllFunc(data[begin:end], func(m []byte) []byte {
				p := attribute.FindSubmatch(m)
				if !slices.Contains(bad, string(p[1])) {
					return m
				}
				return slices.Concat(p[1], p[2], []byte(`"`+nowhere+`"`))
			}))
			copied = end
		}
	}
	if slices.ContainsFunc(fields, fieldLoads) || formulaLoads(formula.String()) || styleAddress.MatchString(style.String()) {
		return nil, errLinks
	}
	out.Write(data[copied:])
	return out.Bytes(), nil
}

// fieldLoads reports whether the instruction of a field in a text is not one of
// the harmless ones.
func fieldLoads(instruction string) bool {
	instruction = strings.TrimSpace(instruction)
	if instruction == "" || strings.HasPrefix(instruction, "=") {
		return false
	}
	words := strings.FieldsFunc(strings.ToUpper(instruction), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return len(words) == 0 || !slices.Contains(harmlessFields, words[0])
}

func formulaLoads(s string) bool { return webFunction.MatchString(linkFormula.ReplaceAllString(s, "")) }

// badAttributes returns the names of attributes that load something.
func badAttributes(e xml.StartElement, relations bool) (bad []string, err error) {
	name := strings.ToLower(e.Name.Local)
	get := func(want string) string {
		for _, a := range e.Attr {
			if strings.EqualFold(a.Name.Local, want) {
				return a.Value
			}
		}
		return ""
	}
	click := name == "a" || strings.HasPrefix(name, "hlink") || name == "hyperlink"
	outside := false
	if name == "relationship" {
		kind := strings.ToLower(get("Type"))
		click = strings.HasSuffix(kind, "/hyperlink")
		outside = strings.EqualFold(strings.TrimSpace(get("TargetMode")), "external")
		if strings.HasSuffix(kind, "/afchunk") { // a whole page in another format
			return nil, errLinks
		}
	}
	if name == "dde-source" || name == "dde-link" || name == "script" {
		return nil, errLinks
	}
	for _, a := range e.Attr {
		full := a.Name.Local
		if a.Name.Space != "" {
			full = a.Name.Space + ":" + full
		}
		switch strings.ToLower(a.Name.Local) {
		case "href", "src", "target", "url", "background", "sourcefile":
			if !click && (outside && strings.EqualFold(a.Name.Local, "target") || leaves(a.Value, relations)) {
				bad = append(bad, full)
			}
		case "instr":
			if fieldLoads(a.Value) {
				return nil, errLinks
			}
		case "formula", "condition", "expression":
			if formulaLoads(a.Value) {
				return nil, errLinks
			}
		case "style", "fill", "filter", "mask", "clip-path":
			if styleAddress.MatchString(a.Value) {
				return nil, errLinks
			}
		}
	}
	return bad, nil
}

// leaves reports whether an address points out of the file. In OOXML ../ leads
// to another part, in ODF out of the package.
func leaves(address string, relations bool) bool {
	address = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, address)
	if strings.HasPrefix(strings.ToLower(address), "data:") {
		return false
	}
	return scheme.MatchString(address) || strings.HasPrefix(address, "//") || strings.Contains(address, `\`) ||
		!relations && (strings.HasPrefix(address, "/") || strings.Contains(address, ".."))
}

// rtfLoads reports whether an RTF file has fields other than the harmless ones,
// or objects.
func rtfLoads(data []byte) bool {
	if pictureName.Match(data) {
		return true
	}
	var field strings.Builder
	depth, open := 0, 0 // open: depth of the field that is read
	put := func(b byte) {
		if open > 0 {
			field.WriteByte(b)
		}
	}
	for i := 0; i < len(data); i++ {
		switch c := data[i]; c {
		case '{':
			depth++
		case '}':
			if open > 0 && open == depth {
				if fieldLoads(field.String()) {
					return true
				}
				field.Reset()
				open = 0
			}
			depth--
		case '\r', '\n':
		case '\\':
			if i++; i >= len(data) {
				return false
			}
			if data[i] == '\'' {
				if i+2 < len(data) {
					if b, err := strconv.ParseUint(string(data[i+1:i+3]), 16, 8); err == nil {
						put(byte(b))
					}
				}
				i += 2
				continue
			}
			from := i
			for i < len(data) && (data[i] >= 'a' && data[i] <= 'z' || data[i] >= 'A' && data[i] <= 'Z') {
				i++
			}
			if from == i { // a control symbol
				if strings.IndexByte(`\{}`, data[i]) >= 0 {
					put(data[i])
				}
				continue
			}
			word := string(data[from:i])
			number := i
			if i < len(data) && data[i] == '-' {
				i++
			}
			for i < len(data) && data[i] >= '0' && data[i] <= '9' {
				i++
			}
			value, _ := strconv.Atoi(string(data[number:i]))
			if i >= len(data) || data[i] != ' ' {
				i-- // a space belongs to the word
			}
			switch word {
			case "object", "objdata", "objlink", "objautlink", "objupdate", "objemb", "filetbl", "subdocument", "datafield":
				return true
			case "bin": // raw bytes
				i += max(value, 0)
			case "u":
				if value < 0 {
					value += 1 << 16
				}
				if value < 128 {
					put(byte(value))
				} else {
					put('?')
				}
			case "fldinst":
				if open > 0 { // a field within a field can make up its text
					return true
				}
				open = depth
			case "template":
				name, _, _ := bytes.Cut(data[min(i+1, len(data)):], []byte("}"))
				if !drive.Match(name) { // else it is of the writer's own computer
					return true
				}
			}
		default:
			put(c)
		}
	}
	return open > 0 && fieldLoads(field.String())
}
