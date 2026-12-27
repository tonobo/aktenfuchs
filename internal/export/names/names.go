// Package names gives documents names that people understand and that every file
// system takes: Windows, macOS, Linux, phones and discs.
package names

import (
	"path"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"aktenfuchs/internal/model"
)

const (
	// DetailsDir holds what only programs need.
	DetailsDir = "details"
	// Metadata is the file in Place.Details with everything about a document.
	Metadata = "metadata.json"

	// MaxPath is the length of the longest path. Windows allows 259 characters,
	// and "extract all" puts everything into a folder with the name of the ZIP
	// file, below the folder of the downloads.
	MaxPath = 125

	noSender = "Ohne-Absender"
	untitled = "Dokument"

	maxFileExt = 8
)

// Limits of the parts of a name.
type Limits struct{ Folder, Correspondent, Title int }

var (
	Normal = Limits{Folder: 24, Correspondent: 24, Title: 40}
	// Disc keeps names within the 64 characters of Joliet.
	Disc = Limits{Folder: 24, Correspondent: 14, Title: 22}
)

var (
	spelling = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss", "ẞ", "SS",
		"æ", "ae", "Æ", "Ae", "ø", "o", "Ø", "O", "œ", "oe", "Œ", "Oe", "ł", "l", "Ł", "L", "đ", "d", "Đ", "D", "&", " und ")

	// protected names an original that is not the first choice. Longer names would
	// break MaxPath.
	protected = map[model.Protection]string{model.ProtectionPassword: "original-Passwort", model.ProtectionRestricted: "original-gesperrt"}

	devices = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true}

	extensions = map[string]string{
		"application/pdf": "pdf", "text/html": "html", "image/webp": "webp", "image/jpeg": "jpg", "image/png": "png",
		"message/rfc822": "eml", "application/xml": "xml", "text/xml": "xml", "text/plain": "txt",
	}
)

// Safe reduces s to letters, digits and dashes of ASCII, which every file system
// takes.
func Safe(s string, limit int) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFKD.String(spelling.Replace(norm.NFC.String(s))) {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		case unicode.Is(unicode.Mn, r): // an accent
		default:
			dash = true
		}
	}
	out := b.String()
	return strings.TrimRight(out[:min(len(out), limit)], "-")
}

// Cut is like Safe, but does not end within a word if that costs little.
func Cut(s string, limit int) string {
	out := Safe(s, limit)
	if longer := Safe(s, limit+1); len(longer) > len(out) && longer[len(out)] != '-' {
		if i := strings.LastIndexByte(out, '-'); i >= limit/2 {
			return out[:i]
		}
	}
	return out
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Place is where the files of a document are. What people read is in Dir, a
// folder for year and sender, and has the name Stem. Everything else is in a
// folder of its own, see Details.
type Place struct{ Dir, Stem string }

// Year is the year of the document.
func (p Place) Year() string { return p.Dir[:4] }

// Details is the folder with Metadata and the files nobody opens by hand.
func (p Place) Details() string { return DetailsDir + "/" + p.Year() + "/" + p.Stem }

// Namer hands out the places. They are unique without regard to case.
type Namer struct {
	limits  Limits
	taken   map[string]bool
	folders map[string]string // in lower case → as the first document has it
}

// New returns a Namer. Use one for everything that goes into one export.
func New(l Limits) *Namer {
	return &Namer{limits: l, taken: map[string]bool{}, folders: map[string]string{}}
}

// Place returns the place of a document. date must be complete. The same
// documents in the same order get the same places.
func (n *Namer) Place(id model.ID, date model.Date, correspondent, title string) Place {
	d := string(date)
	folder := or(Cut(correspondent, n.limits.Folder), noSender)
	if device(folder) {
		folder += "-x"
	}
	dir := d[:4] + "/" + folder
	if first, ok := n.folders[strings.ToLower(dir)]; ok {
		dir = first // the same folder on Windows
	} else {
		n.folders[strings.ToLower(dir)] = dir
	}
	name := d + "_"
	if c := Cut(correspondent, n.limits.Correspondent); c != "" {
		name += c + "_"
	}
	name += or(Cut(title, n.limits.Title), untitled)
	// The end of the id is random. In a second export the same document has the
	// same name again, unless an older one was renamed.
	for _, stem := range []string{name, name + "_" + string(id[30:]), name + "_" + string(id[24:30])} {
		if key := strings.ToLower(stem); !n.taken[key] {
			n.taken[key] = true
			return Place{dir, stem}
		}
	}
	return Place{dir, d + "_" + string(id)} // ids are unique
}

// device says whether Windows takes the name for a device.
func device(name string) bool {
	low := strings.ToLower(name)
	return devices[low] || len(low) == 4 && (strings.HasPrefix(low, "com") || strings.HasPrefix(low, "lpt"))
}

// extension of a file. Phones choose the program by it.
func extension(f File) string {
	mime, _, _ := strings.Cut(f.MIME, ";")
	ext := strings.ToLower(Safe(strings.TrimPrefix(path.Ext(f.Filename), "."), maxFileExt))
	if f.Role != model.FileOriginal || ext == "" || mime == "application/pdf" {
		ext = or(extensions[mime], or(ext, "bin"))
	}
	return ext
}

// File is a file of a document.
type File struct {
	Role     model.FileRole
	Filename string
	MIME     string
	SHA256   string // files with the same content get the same path
	// Protection of an original. If there is a readable copy, that is the one to
	// open.
	Protection model.Protection
}

// Paths returns the path of each file. The first one with an extension is
// next to the documents of the same sender, so the original should come first. A
// protected original with a readable copy is in the details, with a name that
// says what it is.
func (p Place) Paths(fs []File) []string {
	bySHA, taken := map[string]string{}, map[string]bool{p.Details() + "/" + Metadata: true}
	paths := make([]string, len(fs))
	copied := slices.ContainsFunc(fs, func(f File) bool { return f.Role == model.FileArchive })
	for i, f := range fs {
		if paths[i] = bySHA[f.SHA256]; paths[i] != "" {
			continue
		}
		ext := extension(f)
		name := p.Dir + "/" + p.Stem + "." + ext
		if copied && f.Role == model.FileOriginal && f.Protection.Protects() {
			name = p.Details() + "/" + protected[f.Protection] + "." + ext
		} else if f.Role == model.FileThumbnail || taken[name] {
			name = p.Details() + "/" + string(f.Role) + "." + ext
		}
		taken[name], bySHA[f.SHA256], paths[i] = true, name, name
	}
	return paths
}
