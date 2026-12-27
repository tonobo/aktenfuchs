package names

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/iso9660"
	"aktenfuchs/internal/model"
)

const day = "2025-03-14"

func TestPlaces(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("W", 200)
	for _, c := range []struct{ corr, title, dir, stem string }{
		{"Stadtwerke Beispiel", "Rechnung März", "Stadtwerke-Beispiel", "Stadtwerke-Beispiel_Rechnung-Maerz"},
		{"", "", "Ohne-Absender", "Dokument"},
		{"", "../../etc/passwd", "Ohne-Absender", "etc-passwd"},
		{"Müller & Söhne", "Größe: 5/8\"?", "Mueller-und-Soehne", "Mueller-und-Soehne_Groesse-5-8"},
		{"Cafe\u0301 Ł. ", "a. ", "Cafe-L", "Cafe-L_a"},
		{"Finanzverwaltung der Stadt Beispielhausen", "x", "Finanzverwaltung-der", "Finanzverwaltung-der_x"}, // cut between words
		{"CON", "nul", "CON-x", "CON_nul"},
		{"com¹", "x", "com1-x", "com1_x"},
		{"Счёт", "Счёт", "Ohne-Absender", "Dokument"}, // no Latin letters
		{long, long, long[:24], long[:24] + "_" + long[:40]},
	} {
		p := New(Normal).Place(model.NewID(), day, c.corr, c.title)
		if p.Dir != "2025/"+c.dir || p.Stem != day+"_"+c.stem {
			t.Errorf("%q, %q: %+v", c.corr, c.title, p)
		}
	}
}

// Whatever people call their documents, every path works on Windows and on a
// disc, and none is there twice.
func TestPathsAreSafeAndUnique(t *testing.T) {
	t.Parallel()
	ok := regexp.MustCompile(`^(details/2025/2025-03-14_[A-Za-z0-9_-]+/[a-z]+|2025/[A-Za-z0-9-]*[A-Za-z0-9]/2025-03-14_[A-Za-z0-9_-]+)\.[a-z0-9]{1,8}$`)
	texts := []string{"", "Stadtwerke", "STADTWERKE", "Aux", "lpt9", "prn.txt", strings.Repeat("ü", 200), strings.Repeat("ab ", 90), "a/b\\c:d*e?f\"g<h>i|j", "..", "Ende. ", "🦊", "\x00\n"}
	for name, l := range map[string]Limits{"normal": Normal, "disc": Disc} {
		n := New(l)
		seen, folders := map[string]bool{}, map[string]string{}
		for range 3 {
			for _, corr := range texts {
				for _, title := range texts {
					p := n.Place(model.NewID(), day, corr, title)
					if first, ok := folders[strings.ToLower(p.Dir)]; ok && first != p.Dir {
						t.Fatalf("%s: folders %s and %s", name, first, p.Dir)
					}
					folders[strings.ToLower(p.Dir)] = p.Dir
					locked := p.Paths([]File{{"original", "a.pdf", "application/pdf", "1", "password"}, {"archive", "", "application/pdf", "2", ""}})[0]
					if len(locked) > MaxPath {
						t.Fatalf("%s: %q is too long (%d)", name, locked, len(locked))
					}
					paths := append(p.Paths([]File{{"original", title + ".longextension", "x/y", "1", ""}, {"archive", "", "application/pdf", "2", ""},
						{"rendered", "", "text/html", "3", ""}, {"thumbnail", "", "image/jpeg", "4", ""}}), p.Details()+"/"+Metadata)
					for _, path := range paths {
						if !ok.MatchString(path) || len(path) > MaxPath || seen[strings.ToLower(path)] {
							t.Fatalf("%s: bad or repeated %q (%d)", name, path, len(path))
						}
						seen[strings.ToLower(path)] = true
						for part := range strings.SplitSeq(path, "/") {
							if stem, _, _ := strings.Cut(part, "."); device(stem) || name == "disc" && len(part) > iso9660.MaxName {
								t.Fatalf("%s: %q in %q", name, part, path)
							}
						}
					}
				}
			}
		}
	}
}

func TestPaths(t *testing.T) {
	t.Parallel()
	p := Place{"2025/Bank", "2025-03-14_Bank_Brief"}
	main, details := "2025/Bank/2025-03-14_Bank_Brief.", "details/2025/2025-03-14_Bank_Brief/"
	for name, c := range map[string]struct {
		files []File
		want  []string
	}{
		"scan":           {[]File{{"original", "A.JPG", "image/jpeg", "1", ""}, {"archive", "", "application/pdf", "2", ""}, {"thumbnail", "", "image/jpeg", "3", ""}}, []string{main + "jpg", main + "pdf", details + "thumbnail.jpg"}},
		"PDF":            {[]File{{"original", "a.PDF", "application/pdf", "1", ""}, {"archive", "", "application/pdf", "2", ""}}, []string{main + "pdf", details + "archive.pdf"}},
		"PDF by content": {[]File{{"original", "scan.tmp", "application/pdf; x=y", "1", ""}}, []string{main + "pdf"}},
		"password":       {[]File{{"original", "a.pdf", "application/pdf", "1", "password"}, {"archive", "", "application/pdf", "2", ""}}, []string{details + "original-Passwort.pdf", main + "pdf"}},
		"restricted":     {[]File{{"original", "a.pdf", "application/pdf", "1", "restricted"}, {"archive", "", "application/pdf", "2", ""}}, []string{details + "original-gesperrt.pdf", main + "pdf"}},
		"still locked":   {[]File{{"original", "a.pdf", "application/pdf", "1", "password"}, {"thumbnail", "", "image/jpeg", "3", ""}}, []string{main + "pdf", details + "thumbnail.jpg"}},
		"no name":        {[]File{{"original", "..", "x/y", "1", ""}}, []string{main + "bin"}},
		"mail":           {[]File{{"original", "a.eml", "message/rfc822", "1", ""}, {"rendered", "", "text/html", "2", ""}}, []string{main + "eml", main + "html"}},
		"page":           {[]File{{"original", "a.html", "text/html", "1", ""}, {"rendered", "", "text/html", "2", ""}}, []string{main + "html", details + "rendered.html"}},
		"same content":   {[]File{{"original", "a.pdf", "application/pdf", "1", ""}, {"archive", "", "application/pdf", "1", ""}}, []string{main + "pdf", main + "pdf"}},
	} {
		if got := p.Paths(c.files); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
