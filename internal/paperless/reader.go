package paperless

import (
	"archive/zip"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"aktenfuchs/internal/model"
)

// The format of the exporter of paperless-ngx, as in its documentation and
// source: manifest.json is a list of all rows of its database. With a split
// manifest the documents are in files of their own.
const (
	manifestName  = "manifest.json"
	splitManifest = "-manifest.json"
	metadataName  = "metadata.json"
)

// record is a row in Django's serialization format.
type record struct {
	Model  string          `json:"model"`
	PK     json.RawMessage `json:"pk"`
	Fields json.RawMessage `json:"fields"`
	File   string          `json:"__exported_file_name__"`
	// Archive is the PDF made by paperless.
	Archive string `json:"__exported_archive_name__"`
}

func (r record) id() int {
	n, _ := strconv.Atoi(string(r.PK))
	return n
}

// document is what we keep of each document while planning: everything but its
// text.
type document struct {
	ID            int
	Title         string  `json:"title"`
	Checksum      string  `json:"checksum"`
	Created       string  `json:"created"`
	Added         string  `json:"added"`
	Filename      string  `json:"original_filename"`
	ASN           *int64  `json:"archive_serial_number"`
	OwnerID       *int    `json:"owner"`
	Correspondent *int    `json:"correspondent"`
	Type          *int    `json:"document_type"`
	TagIDs        []int   `json:"tags"`
	Deleted       *string `json:"deleted_at"`
	Root          *int    `json:"root_document"`
	Version       *int    `json:"version_index"`
	Path          *int    `json:"storage_path"`

	File, Archive string `json:"-"`

	fields []fieldValue
	notes  []note
	// newest is the row with the current file and text: this one, or the latest
	// version in paperless 3.
	newest *document
	view   []int // groups
	change []int
	users  int // others with rights of their own
}

type fieldValue struct {
	field int
	value any // string, json.Number, bool or []int
}

type note struct {
	at, text string
}

type named struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	// Inbox marks what paperless puts on every new document.
	Inbox  bool `json:"is_inbox_tag"`
	Parent *int `json:"tn_parent"`
}

type customField struct {
	Name  string `json:"name"`
	Type  string `json:"data_type"`
	Extra struct {
		Options []json.RawMessage `json:"select_options"`
	} `json:"extra_data"`
}

// source is an export that has been read except for the texts and files.
type source struct {
	fs      fs.FS
	version string

	users          map[int]string
	groups         map[int]string
	tags           map[int]named
	correspondents map[int]string
	types          map[int]string
	fields         map[int]customField
	documents      []*document // current ones by id
	byID           map[int]*document
	manifests      []string

	trashed, versions int
	paths             int // documents with a storage path
}

// openExport opens a directory or a zip file.
func openExport(name string) (fs.FS, func(), error) {
	st, err := os.Stat(name)
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		root, err := os.OpenRoot(name) // names in the manifest cannot lead out of it
		if err != nil {
			return nil, nil, err
		}
		return root.FS(), func() { _ = root.Close() }, nil
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		return nil, nil, fmt.Errorf("%s is neither a directory nor a zip file: %w", name, err)
	}
	return z, func() { _ = z.Close() }, nil
}

func readSource(files fs.FS) (*source, error) {
	s := &source{fs: files, users: map[int]string{}, groups: map[int]string{}, tags: map[int]named{}, correspondents: map[int]string{},
		types: map[int]string{}, fields: map[int]customField{}, byID: map[int]*document{}, manifests: []string{manifestName}}
	var meta struct {
		Version string `json:"version"`
	}
	if b, err := fs.ReadFile(files, metadataName); err == nil {
		_ = json.Unmarshal(b, &meta)
	}
	s.version = meta.Version

	c := &collector{source: s, contentTypes: map[int]string{}, permissions: map[int]permission{}}
	if err := s.records(manifestName, c.add); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("there is no manifest.json: this is not an export of paperless-ngx")
		}
		return nil, err
	}
	if len(s.byID) == 0 {
		if err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(name, splitManifest) {
				s.manifests = append(s.manifests, name)
			}
			return err
		}); err != nil {
			return nil, err
		}
		for _, name := range s.manifests[1:] {
			if err := s.records(name, c.add); err != nil {
				return nil, err
			}
		}
	}
	c.finish()
	return s, nil
}

// records reads one manifest row by row: it can have hundreds of megabytes.
func (s *source) records(name string, use func(record) error) error {
	f, err := s.fs.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	d := json.NewDecoder(f)
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return errors.Join(fmt.Errorf("%s is not a manifest of paperless-ngx", name), err)
	}
	for d.More() {
		var r record
		if err := d.Decode(&r); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := use(r); err != nil {
			return fmt.Errorf("%s: %s %s: %w", name, r.Model, r.PK, err)
		}
	}
	if _, err := d.Token(); err != nil { // cut off in the middle
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

type permission struct {
	Codename    string `json:"codename"`
	ContentType int    `json:"content_type"`
}

type objectPermission struct {
	Permission  int             `json:"permission"`
	ContentType int             `json:"content_type"`
	Object      json.RawMessage `json:"object_pk"`
	Group       int             `json:"group"`
	User        int             `json:"user"`
}

// collector gathers rows in any order and connects them at the end.
type collector struct {
	*source
	contentTypes map[int]string
	permissions  map[int]permission
	rights       []objectPermission
	fieldRows    map[int][]fieldValue
	noteRows     map[int][]note
}

func (c *collector) add(r record) error {
	id := r.id()
	read := func(v any) error {
		d := json.NewDecoder(strings.NewReader(string(r.Fields)))
		d.UseNumber()
		return d.Decode(v)
	}
	switch strings.ToLower(r.Model) {
	case "auth.user":
		var v struct {
			Name string `json:"username"`
		}
		err := read(&v)
		c.users[id] = v.Name
		return err
	case "auth.group":
		var v named
		err := read(&v)
		c.groups[id] = v.Name
		return err
	case "documents.tag":
		var v named
		err := read(&v)
		c.tags[id] = v
		return err
	case "documents.correspondent":
		var v named
		err := read(&v)
		c.correspondents[id] = v.Name
		return err
	case "documents.documenttype":
		var v named
		err := read(&v)
		c.types[id] = v.Name
		return err
	case "documents.customfield":
		var v customField
		err := read(&v)
		c.fields[id] = v
		return err
	case "contenttypes.contenttype":
		var v struct {
			App   string `json:"app_label"`
			Model string `json:"model"`
		}
		err := read(&v)
		c.contentTypes[id] = v.App + "." + v.Model
		return err
	case "auth.permission":
		var v permission
		err := read(&v)
		c.permissions[id] = v
		return err
	case "guardian.groupobjectpermission", "guardian.userobjectpermission":
		var v objectPermission
		err := read(&v)
		c.rights = append(c.rights, v)
		return err
	case "documents.customfieldinstance":
		var v map[string]any
		if err := read(&v); err != nil || v["deleted_at"] != nil {
			return err
		}
		if c.fieldRows == nil {
			c.fieldRows = map[int][]fieldValue{}
		}
		doc, field := number(v["document"]), number(v["field"])
		for key, value := range v {
			// value_monetary_amount and the like are derived from the others.
			if strings.HasPrefix(key, "value_") && key != "value_monetary_amount" && value != nil {
				c.fieldRows[doc] = append(c.fieldRows[doc], fieldValue{field, value})
				break
			}
		}
	case "documents.note":
		var v struct {
			Note     string  `json:"note"`
			Created  string  `json:"created"`
			Document int     `json:"document"`
			Deleted  *string `json:"deleted_at"`
		}
		if err := read(&v); err != nil || v.Deleted != nil {
			return err
		}
		if c.noteRows == nil {
			c.noteRows = map[int][]note{}
		}
		c.noteRows[v.Document] = append(c.noteRows[v.Document], note{v.Created, v.Note})
	case "documents.document":
		d := &document{}
		if err := read(d); err != nil {
			return err
		}
		if id == 0 {
			return errors.New("a document without id")
		}
		d.ID, d.File, d.Archive, d.newest = id, r.File, r.Archive, d
		c.byID[id] = d
	}
	return nil
}

func number(v any) int {
	n, _ := v.(json.Number)
	i, _ := strconv.Atoi(n.String())
	return i
}

func (c *collector) finish() {
	for _, r := range c.rights {
		p := c.permissions[r.Permission]
		id, _ := strconv.Atoi(strings.Trim(string(r.Object), `"`))
		d := c.byID[id]
		if d == nil || c.contentTypes[r.ContentType] != "documents.document" {
			continue
		}
		change := p.Codename == "change_document"
		switch {
		case !change && p.Codename != "view_document":
		case r.Group == 0:
			d.users++
		case change:
			d.change = append(d.change, r.Group)
		default:
			d.view = append(d.view, r.Group)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(c.byID)) {
		d := c.byID[id]
		d.fields, d.notes = c.fieldRows[id], c.noteRows[id]
		slices.SortFunc(d.fields, func(a, b fieldValue) int { return cmp.Compare(a.field, b.field) })
		slices.SortFunc(d.notes, func(a, b note) int { return cmp.Compare(a.at, b.at) })
		switch {
		case d.Deleted != nil:
			c.trashed++
		case d.Root == nil || c.byID[*d.Root] == nil: // a version of nothing must not get lost
			c.documents = append(c.documents, d)
			if d.Path != nil {
				c.paths++
			}
		default:
			c.versions++
			// The version with the highest number counts, then the last row.
			if root := c.byID[*d.Root]; root.newest == root || version(d) >= version(root.newest) {
				root.newest = d
			}
		}
	}
}

func version(d *document) int {
	if d.Version == nil {
		return -1
	}
	return *d.Version
}

// texts calls use for every current document with the text of its newest
// version.
func (s *source) texts(use func(d *document, text string) error) error {
	owner := make(map[int]*document, len(s.documents))
	for _, d := range s.documents {
		owner[d.newest.ID] = d
	}
	for _, name := range s.manifests {
		err := s.records(name, func(r record) error {
			d := owner[r.id()]
			if r.Model != "documents.document" || d == nil {
				return nil
			}
			var v struct {
				Content string `json:"content"`
			}
			if err := json.Unmarshal(r.Fields, &v); err != nil {
				return err
			}
			return use(d, v.Content)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// path of a file in the export. Windows exports have backslashes.
func (s *source) open(name string) (fs.File, error) {
	name = path.Clean(strings.ReplaceAll(name, `\`, "/"))
	if name == "." || !fs.ValidPath(name) {
		return nil, fs.ErrNotExist
	}
	return s.fs.Open(name)
}

func (s *source) reader(name string) (io.ReadCloser, error) {
	f, err := s.open(name)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || st.IsDir() {
		_ = f.Close()
		return nil, errors.Join(fs.ErrNotExist, err)
	}
	return f, nil
}

// parseTime reads a time or a day. ok is false for anything else.
func parseTime(s string, zone *time.Location) (at time.Time, ok bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02"} {
		if at, err := time.ParseInLocation(layout, s, zone); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// day is the date of a document. Older versions of paperless store midnight of
// their time zone in UTC, which is the day before.
func day(s string, zone *time.Location) model.Date {
	at, ok := parseTime(s, zone)
	if !ok {
		return ""
	}
	return model.Date(at.In(zone).Format("2006-01-02"))
}

// option is the label of a choice. Older versions store its position.
func (f customField) option(v any) string {
	for i, raw := range f.Extra.Options {
		var o struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		}
		if json.Unmarshal(raw, &o) != nil {
			_ = json.Unmarshal(raw, &o.Label) // a plain text
		}
		if fmt.Sprint(v) == o.ID && o.ID != "" || fmt.Sprint(v) == strconv.Itoa(i) {
			return o.Label
		}
	}
	return ""
}
