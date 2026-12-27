package export

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/iso9660"
	"aktenfuchs/internal/model"
)

// Formats of an export.
const (
	formatDir = "dir"
	formatZIP = "zip"
	formatTar = "tar"
	formatISO = "iso"
)

const (
	batch     = 50
	textChunk = 4 << 20 // text for the search is loaded in files of about this size

	tarBlock = 512
	// For index.html, the frame of list.html, README.txt, headers and rounding.
	reserve = 140 << 10
)

// errTooSmall means that a document does not fit into a volume. No retry helps.
var errTooSmall = errors.New("the volume size is too small")

// request says what to export.
type request struct {
	tenant     model.ID
	format     string
	volumeSize int64     // 0: one volume
	byYear     bool      // no volume has documents of two years
	since      time.Time // zero: everything
	year       string    // only documents of this year; empty: all
}

// plan is an export that is ready to be written. Close it.
type plan struct {
	request
	owner     Owner
	createdAt time.Time
	volumes   []*volume
	documents int
	spool     *spool
	damaged   []string // paths, filled while writing
}

type volume struct {
	n       int
	entries []entry
	// size of the finished file; for a directory the sum of its files. A ZIP file
	// has at most this size until it is written.
	size     int64
	from, to string // years of the documents

	docs []*planned
}

type planned struct {
	id    model.ID
	title string
	names.Place
	entries         []entry
	row, line, text span
	cost            int64
}

func (p *plan) close() { p.spool.close() }

// newPlan reads all metadata and decides which document goes on which volume.
func newPlan(ctx context.Context, a *app.App, r request) (_ *plan, err error) {
	l := &loader{db: a.DB, tenant: r.tenant}
	p := &plan{request: r, createdAt: time.Now().UTC().Truncate(time.Second)}
	owner, vocabulary, err := l.owner(ctx)
	if err != nil {
		return nil, err
	}
	p.owner = owner
	limits := names.Normal
	if r.format == formatISO {
		limits = names.Disc
	}
	heads, err := l.heads(ctx, r.since, names.New(limits))
	if err != nil {
		return nil, err
	}
	if r.year != "" {
		heads = slices.DeleteFunc(heads, func(h head) bool { return h.Year() != r.year })
	}
	if p.spool, err = newSpool(a.Config.TempDir); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			p.close()
		}
	}()

	words, err := model.MarshalJSON(vocabulary)
	if err != nil {
		return nil, err
	}
	s := &splitter{plan: p, fixed: reserve + 2*int64(len(words))}
	var existing []model.ID
	places := map[model.ID]names.Place{}
	var ids []model.ID
	flush := func() error {
		found, err := l.documents(ctx, ids)
		if err != nil {
			return err
		}
		for _, m := range found {
			d, err := p.document(ctx, a.Blobs, m, places[m.ID])
			if err != nil {
				return err
			}
			if err := s.add(d); err != nil {
				return err
			}
			p.documents++
		}
		ids = ids[:0]
		return nil
	}
	for _, h := range heads {
		if !r.since.IsZero() {
			existing = append(existing, h.id)
			s.fixed += 45
		}
	}
	for _, h := range heads {
		if !h.changed {
			continue
		}
		places[h.id] = h.Place
		if ids = append(ids, h.id); len(ids) == batch {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(p.volumes) == 0 {
		p.volumes = []*volume{{n: 1}}
	}
	for _, v := range p.volumes {
		if err := p.finish(v, vocabulary, existing); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *plan) document(ctx context.Context, store blob.Store, m *Metadata, at names.Place) (*planned, error) {
	d := &planned{id: m.ID, title: m.Title, Place: at}
	slices.SortStableFunc(m.Files, func(a, b File) int { return cmp.Compare(rank(a.Role), rank(b.Role)) })
	named := make([]names.File, len(m.Files))
	for i, f := range m.Files {
		named[i] = names.File{Role: f.Role, Filename: f.Filename, MIME: f.MIME, SHA256: f.SHA256, Protection: f.Protection}
	}
	done := map[string]bool{}
	for i, path := range at.Paths(named) {
		m.Files[i].Path = path
		if done[path] {
			continue // the same content once more
		}
		done[path] = true
		f := m.Files[i]
		e := blobEntry(store, p.tenant, f, path, m.AddedAt, func(path string) {
			if !slices.Contains(p.damaged, path) { // some files are read twice
				p.damaged = append(p.damaged, path)
			}
		})
		if sealed(f) {
			switch html, err := blob.ReadAll(ctx, store, p.tenant, f.SHA256, files.MaxHTML); {
			case err == nil:
				content, err := p.spool.bytes(files.Seal(html))
				if err != nil {
					return nil, err
				}
				e = p.spool.entry(e.path, content, e.at)
			case ctx.Err() != nil:
				return nil, err
			}
		}
		d.entries = append(d.entries, e)
	}
	b, err := model.MarshalJSON(m)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	content, err := p.spool.bytes(b)
	if err != nil {
		return nil, err
	}
	d.entries = append(d.entries, p.spool.entry(at.Details()+"/"+metadataName, content, m.UpdatedAt))
	row, text, err := indexed(m, at.Details())
	if err != nil {
		return nil, err
	}
	if d.row, err = p.spool.bytes(row); err != nil {
		return nil, err
	}
	if d.line, err = p.spool.add(func(w io.Writer) error { return writeLine(w, m) }); err != nil {
		return nil, err
	}
	if d.text, err = p.spool.bytes(text); err != nil {
		return nil, err
	}
	d.cost = p.costOf(d)
	return d, nil
}

// rank puts the original first, so that a copy with the same content is found
// under its name.
func rank(r model.FileRole) int {
	return slices.Index([]model.FileRole{model.FileOriginal, model.FileArchive, model.FileRendered, model.FileThumbnail}, r)
}

func roundUp(n, unit int64) int64 { return (n + unit - 1) / unit * unit }

// room is what a file takes in a volume.
func (p *plan) room(e entry) int64 {
	size := e.size
	switch p.format {
	case formatZIP:
		return size + zipOverhead + 2*int64(len(e.path))
	case formatTar:
		return tarBlock + roundUp(size, tarBlock)
	case formatISO:
		return roundUp(size, iso9660.SectorSize)
	}
	return size
}

// costOf is an upper bound for what a document adds to a volume: its files and
// its lines in the manifest, the checksums and the search index.
func (p *plan) costOf(d *planned) int64 {
	const line = 300 // path, size and checksum with their JSON around
	cost := d.row.size + d.line.size + d.text.size + d.text.size/1024 + 8
	for _, e := range d.entries {
		cost += p.room(e) + 2*line
	}
	cost += 200 + int64(len(d.Details())) + 6*int64(len(d.title))
	if p.format == formatISO {
		// The folder of its details in both trees, all entries above and in the
		// path tables.
		cost += 4*iso9660.SectorSize + 4096
	}
	return cost
}

// splitter fills one volume after the other, oldest documents first.
type splitter struct {
	*plan
	fixed   int64
	used    int64
	folders map[string]bool
}

func (s *splitter) add(d *planned) error {
	cost := func() int64 {
		if s.format != formatISO || s.folders[d.Dir] {
			return d.cost
		}
		return d.cost + 10*iso9660.SectorSize // with the folders above it, in both trees
	}
	if len(s.volumes) == 0 || (s.volumeSize > 0 && s.used+cost() > s.volumeSize) || (s.byYear && s.volumes[len(s.volumes)-1].to != d.Year()) {
		s.volumes = append(s.volumes, &volume{n: len(s.volumes) + 1, from: d.Year()})
		s.used, s.folders = s.fixed, map[string]bool{}
	}
	s.used += cost()
	s.folders[d.Dir] = true
	if s.volumeSize > 0 && s.used > s.volumeSize {
		return fmt.Errorf("%w: document %s needs a volume of at least %d bytes", errTooSmall, d.id, s.used)
	}
	v := s.volumes[len(s.volumes)-1]
	v.docs, v.to = append(v.docs, d), d.Year()
	return nil
}

// finish adds the files that make a volume readable alone.
func (p *plan) finish(v *volume, words Vocabulary, existing []model.ID) error {
	m := Manifest{Format: formatName, Version: formatVersion, Warning: warning, App: app.Version, CreatedAt: p.createdAt, Tenant: p.owner,
		Volume: v.n, Volumes: len(p.volumes), Existing: existing, Vocabulary: words}
	if !p.since.IsZero() {
		m.Since = &p.since
	}
	add := func(name string, write func(w io.Writer) error) error {
		at, err := p.spool.add(write)
		if err != nil {
			return err
		}
		v.entries = append(v.entries, p.spool.entry(name, at, p.createdAt))
		return nil
	}
	if err := add("README.txt", func(w io.Writer) error { return writeReadme(w, m, len(v.docs)) }); err != nil {
		return err
	}
	// The search index: the list at once, the texts in pieces.
	var pieces [][]span
	var size int64
	for _, d := range v.docs {
		if len(pieces) == 0 || size > textChunk {
			pieces, size = append(pieces, nil), 0
		}
		pieces[len(pieces)-1] = append(pieces[len(pieces)-1], d.text)
		size += d.text.size
	}
	if err := add("index.html", func(w io.Writer) error { return writeIndex(w, m, len(pieces)) }); err != nil {
		return err
	}
	rows := make([]span, len(v.docs))
	for i, d := range v.docs {
		rows[i] = d.row
	}
	if err := add("list.html", func(w io.Writer) error { return p.writeList(w, m, v.docs) }); err != nil {
		return err
	}
	if err := p.script(v, "search/documents.js", "documents", rows); err != nil {
		return err
	}
	for i, texts := range pieces {
		if err := p.script(v, textFile(i), "texts", texts); err != nil {
			return err
		}
	}
	for _, d := range v.docs {
		v.entries = append(v.entries, d.entries...)
		m.Documents = append(m.Documents, ManifestDocument{ID: d.id, Path: d.Details(), Title: d.title})
	}
	for _, e := range v.entries {
		m.Files = append(m.Files, ManifestFile{Path: e.path, Size: e.size, SHA256: e.sha256})
	}
	b, err := model.MarshalJSON(m)
	if err != nil {
		return err
	}
	if err := add(manifestName, func(w io.Writer) error { _, err := w.Write(append(b, '\n')); return err }); err != nil {
		return err
	}
	if err := add(checksumsName, func(w io.Writer) error {
		var b bytes.Buffer
		for _, e := range v.entries {
			fmt.Fprintf(&b, "%s  %s\n", e.sha256, e.path)
		}
		_, err := w.Write(b.Bytes())
		return err
	}); err != nil {
		return err
	}
	if v.size, err = p.measure(v); err != nil {
		return err
	}
	if p.volumeSize > 0 && v.size > p.volumeSize {
		return fmt.Errorf("export: volume %d has %d bytes, more than %d", v.n, v.size, p.volumeSize)
	}
	return nil
}

// script writes parts, JSON values in the spool, as the arguments of a call: a
// page opened from a disc may load scripts, but not fetch files.
func (p *plan) script(v *volume, name, fn string, parts []span) error {
	at, err := p.spool.add(func(w io.Writer) error {
		if _, err := fmt.Fprintf(w, "AF.%s([\n", fn); err != nil {
			return err
		}
		for i, part := range parts {
			if i > 0 {
				if _, err := io.WriteString(w, ",\n"); err != nil {
					return err
				}
			}
			r, err := p.spool.reader(part)
			if err != nil {
				return err
			}
			if _, err := io.Copy(w, r); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "\n]);\n")
		return err
	})
	if err != nil {
		return err
	}
	v.entries = append(v.entries, p.spool.entry(name, at, p.createdAt))
	return nil
}

func (p *plan) measure(v *volume) (int64, error) {
	switch p.format {
	case formatTar, formatZIP:
		total := int64(2 * tarBlock) // the end of a ZIP file is shorter
		for _, e := range v.entries {
			total += p.room(e)
		}
		return total, nil
	case formatISO:
		im, err := p.image(context.Background(), v)
		if err != nil {
			return 0, err
		}
		return im.Size(), nil
	}
	total := int64(0)
	for _, e := range v.entries {
		total += e.size
	}
	return total, nil
}
