// Package iso9660 writes ISO 9660 images with Joliet names, for discs that
// every system can read. It is a library, not a module.
//
// An image has two directory trees over the same data: one with short
// upper-case names (interchange level 2) and one with the real names in UCS-2.
// Everything is laid out before the first byte is written, so the image can be
// streamed and its size is known.
package iso9660

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	// SectorSize is the unit of all allocation.
	SectorSize = 2048
	// MaxName is the longest name of a file or directory in UTF-16 units.
	MaxName = 64
	// MaxDepth is how many directories may lie above a file.
	MaxDepth = 7

	systemSectors  = 16
	maxDirs        = 65535 // the path table counts in 16 bits
	recordHeader   = 33
	maxShortFile   = 30 // name and extension without the dot
	maxShortDir    = 31
	maxShortExt    = 8
	flagDirectory  = 2
	jolietLevel3   = "%/E"
	forbiddenRunes = `*/:;?\`

	primary = 0
	joliet  = 1
)

// ErrFileTooLarge means that a file has 4 GiB or more.
var ErrFileTooLarge = errors.New("iso9660: a file must be smaller than 4 GiB")

// File is a file to add. Open is called once, while the image is written, and
// must give exactly Size bytes.
type File struct {
	Path    string // with slashes
	Size    int64
	ModTime time.Time
	Open    func() (io.ReadCloser, error)
}

// Image collects files and writes the image.
type Image struct {
	volume  string
	created time.Time
	root    *node
	dirs    int
}

type node struct {
	name     string
	short    string
	parent   *node
	children []*node
	byFold   map[string]*node // nil for files
	file     File
	extent   uint32
	tree     [2]placement // primary, Joliet; only for directories
}

type placement struct {
	extent, size uint32
	number       int // in the path table, from 1
}

// layout is where everything goes, in sectors.
type layout struct {
	files     []*node
	order     [2][]*node // directories in path table order
	table     [2]tableAt
	total     uint32
	dataStart uint32
}

type tableAt struct{ size, little, big uint32 }

// New starts an image. volume is the label: A to Z, 0 to 9 and _, at most 16.
func New(volume string, created time.Time) *Image {
	v := shorten(volume)
	return &Image{volume: v[:min(len(v), 16)], created: created, dirs: 1, root: &node{byFold: map[string]*node{}}}
}

// Add adds a file and the directories above it. Names that differ only in case
// are the same.
func (im *Image) Add(f File) error {
	if f.Size < 0 || f.Size >= 1<<32 {
		return fmt.Errorf("%s: %w", f.Path, ErrFileTooLarge)
	}
	parts := strings.Split(f.Path, "/")
	if len(parts)-1 > MaxDepth {
		return fmt.Errorf("iso9660: %s: too many directories", f.Path)
	}
	for _, p := range parts {
		if err := checkName(p); err != nil {
			return fmt.Errorf("iso9660: %q: %w", f.Path, err)
		}
	}
	dir := im.root
	for i, p := range parts {
		last := i == len(parts)-1
		next, exists := dir.byFold[strings.ToLower(p)]
		if exists && (last || next.byFold == nil || next.name != p) {
			return fmt.Errorf("iso9660: %s: the name exists already", f.Path)
		}
		if !exists {
			next = &node{name: p, parent: dir}
			if last {
				next.file = f
			} else {
				if im.dirs++; im.dirs > maxDirs {
					return errors.New("iso9660: too many directories")
				}
				next.byFold = map[string]*node{}
			}
			dir.byFold[strings.ToLower(p)] = next
			dir.children = append(dir.children, next)
		}
		dir = next
	}
	return nil
}

func checkName(s string) error {
	if s == "" || s == "." || s == ".." {
		return errors.New("empty or relative name")
	}
	n := 0
	for _, r := range s {
		if r < 0x20 || r > 0xffff || r == 0xfffd || strings.ContainsRune(forbiddenRunes, r) {
			return fmt.Errorf("character %q is not allowed", r)
		}
		n++
	}
	if n > MaxName {
		return errors.New("the name is too long")
	}
	return nil
}

// Size returns the size of the image in bytes.
func (im *Image) Size() int64 { return int64(im.plan().total) * SectorSize }

func (n *node) isDir() bool { return n.byFold != nil }

// id is the file identifier as it is stored.
func (n *node) id(tree int) []byte {
	if tree == primary {
		if n.isDir() {
			return []byte(n.short)
		}
		return []byte(n.short + ";1")
	}
	name := n.name
	if !n.isDir() {
		name += ";1"
	}
	return ucs2(name)
}

func ucs2(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}

func recordSize(idLen int) int { return recordHeader + idLen + (idLen+1)%2 }

// sorted returns the children in the order the standard wants: names filled up
// with spaces, then extensions.
func (n *node) sorted(tree int) []*node {
	type item struct {
		n               *node
		name, stem, ext string
	}
	list := make([]item, len(n.children))
	for i, c := range n.children {
		name := c.name
		if tree == primary {
			name = c.short
		}
		stem, ext := split(name, c.isDir())
		list[i] = item{c, name, stem, ext}
	}
	slices.SortFunc(list, func(a, b item) int {
		return cmp.Or(comparePadded(a.stem, b.stem), comparePadded(a.ext, b.ext), cmp.Compare(a.name, b.name))
	})
	out := make([]*node, len(list))
	for i := range list {
		out[i] = list[i].n
	}
	return out
}

func comparePadded(a, b string) int {
	width := max(len(a), len(b))
	return cmp.Compare(a+strings.Repeat(" ", width-len(a)), b+strings.Repeat(" ", width-len(b)))
}

func split(name string, dir bool) (stem, ext string) {
	if i := strings.LastIndexByte(name, '.'); i >= 0 && !dir {
		return name[:i], name[i+1:]
	}
	return name, ""
}

func sectors(size int64) uint32 { return uint32((size + SectorSize - 1) / SectorSize) }

func (im *Image) plan() *layout {
	l := &layout{}
	im.root.shortenChildren()
	next := uint32(systemSectors + 3) // descriptors: primary, Joliet, end
	for tree := range l.order {
		// Breadth first, parents in order, is the order of the path table.
		l.order[tree] = []*node{im.root}
		size := uint32(0)
		for i := 0; i < len(l.order[tree]); i++ {
			d := l.order[tree][i]
			d.tree[tree].number = i + 1
			idLen := 1
			if d.parent != nil {
				idLen = len(d.id(tree))
			}
			size += uint32(8 + idLen + idLen%2)
			for _, c := range d.sorted(tree) {
				if c.isDir() {
					l.order[tree] = append(l.order[tree], c)
				}
			}
		}
		l.table[tree] = tableAt{size: size, little: next, big: next + sectors(int64(size))}
		next += 2 * sectors(int64(size))
	}
	for tree := range l.order {
		for _, d := range l.order[tree] {
			used := 2 * recordSize(1)
			for _, c := range d.sorted(tree) {
				n := recordSize(len(c.id(tree)))
				if used%SectorSize+n > SectorSize { // records do not cross sectors
					used += SectorSize - used%SectorSize
				}
				used += n
			}
			size := sectors(int64(used))
			d.tree[tree].extent, d.tree[tree].size = next, size*SectorSize
			next += size
		}
	}
	l.dataStart = next
	for _, d := range l.order[joliet] {
		for _, c := range d.sorted(joliet) {
			if !c.isDir() {
				c.extent = next
				next += sectors(c.file.Size)
				l.files = append(l.files, c)
			}
		}
	}
	l.total = next
	return l
}

// shortenChildren gives everything below n a unique name of level 2.
func (n *node) shortenChildren() {
	taken := map[string]bool{}
	for _, c := range n.sorted(joliet) {
		stem, ext := split(c.name, c.isDir())
		stem, ext = shorten(stem), shorten(ext)
		limit := maxShortDir
		if !c.isDir() {
			ext = ext[:min(len(ext), maxShortExt)]
			limit = maxShortFile - len(ext)
		}
		for i := 0; ; i++ {
			suffix := ""
			if i > 0 {
				suffix = fmt.Sprintf("_%d", i)
			}
			c.short = stem[:min(len(stem), limit-len(suffix))] + suffix
			if !c.isDir() {
				c.short += "." + ext
			}
			if !taken[c.short] {
				break
			}
		}
		taken[c.short] = true
		c.shortenChildren()
	}
}

func shorten(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToUpper(s))
}

// WriteTo writes the image. It implements io.WriterTo.
func (im *Image) WriteTo(out io.Writer) (int64, error) {
	l := im.plan()
	w := &sectorWriter{w: bufio.NewWriterSize(out, 256<<10)}
	w.write(make([]byte, systemSectors*SectorSize))
	w.write(im.descriptor(l, primary))
	w.write(im.descriptor(l, joliet))
	w.write(append([]byte{255}, "CD001\x01"...))
	w.pad()
	for tree := range l.order {
		w.write(pathTable(l.order[tree], tree, binary.LittleEndian))
		w.pad()
		w.write(pathTable(l.order[tree], tree, binary.BigEndian))
		w.pad()
	}
	for tree := range l.order {
		for _, d := range l.order[tree] {
			w.write(im.directory(d, tree))
		}
	}
	if w.err == nil && w.n != int64(l.dataStart)*SectorSize {
		return w.n, errors.New("iso9660: internal error: layout does not match")
	}
	for _, f := range l.files {
		if w.err != nil {
			break
		}
		w.copy(f.file)
		w.pad()
	}
	if w.err == nil {
		w.err = w.w.Flush()
	}
	return w.n, w.err
}

type sectorWriter struct {
	w   *bufio.Writer
	n   int64
	err error
}

func (w *sectorWriter) write(b []byte) {
	if w.err == nil {
		var n int
		n, w.err = w.w.Write(b)
		w.n += int64(n)
	}
}

func (w *sectorWriter) pad() {
	if rest := w.n % SectorSize; rest != 0 {
		w.write(make([]byte, SectorSize-rest))
	}
}

func (w *sectorWriter) copy(f File) {
	if f.Size == 0 {
		return
	}
	r, err := f.Open()
	if err != nil {
		w.err = err
		return
	}
	defer func() { _ = r.Close() }()
	n, err := io.Copy(w.w, io.LimitReader(r, f.Size))
	w.n += n
	if err == nil && n == f.Size {
		if m, _ := io.ReadFull(r, make([]byte, 1)); m > 0 {
			n++
		}
	}
	if err == nil && n != f.Size {
		err = errors.New("iso9660: the size of a file has changed")
	}
	if err != nil {
		w.err = err
	}
}

// both32 writes a number in both byte orders, as the standard wants.
func both32(b []byte, v uint32) {
	binary.LittleEndian.PutUint32(b, v)
	binary.BigEndian.PutUint32(b[4:], v)
}

func both16(b []byte, v uint16) {
	binary.LittleEndian.PutUint16(b, v)
	binary.BigEndian.PutUint16(b[2:], v)
}

func (im *Image) descriptor(l *layout, tree int) []byte {
	b := make([]byte, SectorSize)
	text := func(from, to int, s string) {
		if tree == joliet {
			for i := from; i+1 < to; i += 2 {
				b[i], b[i+1] = 0, ' '
			}
			copy(b[from:to], ucs2(s))
			return
		}
		copy(b[from:to], s+strings.Repeat(" ", to-from))
	}
	b[0] = 1
	if tree == joliet {
		b[0] = 2
		copy(b[88:], jolietLevel3)
	}
	copy(b[1:], "CD001\x01")
	text(8, 40, "")
	text(40, 72, im.volume)
	both32(b[80:], l.total)
	both16(b[120:], 1)
	both16(b[124:], 1)
	both16(b[128:], SectorSize)
	both32(b[132:], l.table[tree].size)
	binary.LittleEndian.PutUint32(b[140:], l.table[tree].little)
	binary.BigEndian.PutUint32(b[148:], l.table[tree].big)
	copy(b[156:190], im.record(im.root, tree, []byte{0}))
	text(190, 318, "")
	text(318, 446, "")
	text(446, 574, "")
	text(574, 702, "AKTENFUCHS")
	text(702, 739, "")
	text(739, 776, "")
	text(776, 813, "")
	date := im.created.UTC().Format("20060102150405") + "00\x00"
	copy(b[813:], date)
	copy(b[830:], date)
	copy(b[847:], strings.Repeat("0", 16)+"\x00") // does not expire
	copy(b[864:], strings.Repeat("0", 16)+"\x00")
	b[881] = 1
	return b
}

func (im *Image) record(n *node, tree int, id []byte) []byte {
	b := make([]byte, recordSize(len(id)))
	b[0] = byte(len(b))
	extent, size, at := n.extent, uint32(n.file.Size), n.file.ModTime
	if n.isDir() {
		extent, size, at = n.tree[tree].extent, n.tree[tree].size, im.created
		b[25] = flagDirectory
	}
	if at.IsZero() {
		at = im.created
	}
	at = at.UTC()
	both32(b[2:], extent)
	both32(b[10:], size)
	copy(b[18:], []byte{byte(min(max(at.Year()-1900, 0), 255)), byte(at.Month()), byte(at.Day()), byte(at.Hour()), byte(at.Minute()), byte(at.Second()), 0})
	both16(b[28:], 1)
	b[32] = byte(len(id))
	copy(b[33:], id)
	return b
}

func (im *Image) directory(d *node, tree int) []byte {
	parent := d.parent
	if parent == nil {
		parent = d
	}
	b := append(im.record(d, tree, []byte{0}), im.record(parent, tree, []byte{1})...)
	for _, c := range d.sorted(tree) {
		r := im.record(c, tree, c.id(tree))
		if rest := SectorSize - len(b)%SectorSize; len(r) > rest {
			b = append(b, make([]byte, rest)...)
		}
		b = append(b, r...)
	}
	return append(b, make([]byte, int(d.tree[tree].size)-len(b))...)
}

func pathTable(dirs []*node, tree int, order binary.AppendByteOrder) []byte {
	var b []byte
	for _, d := range dirs {
		id, parent := []byte{0}, 1
		if d.parent != nil {
			id, parent = d.id(tree), d.parent.tree[tree].number
		}
		b = append(b, byte(len(id)), 0)
		b = order.AppendUint32(b, d.tree[tree].extent)
		b = order.AppendUint16(b, uint16(parent))
		b = append(b, id...)
		if len(id)%2 == 1 {
			b = append(b, 0)
		}
	}
	return b
}
