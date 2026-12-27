package export

import (
	"cmp"
	_ "embed" // the page
	"fmt"
	"html/template"
	"io"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/model"
)

//go:embed assets/index.html
var indexPage string

var indexTemplate = template.Must(template.New("index").Parse(indexPage))

// row is a document in the list of index.html, with short keys because there
// are many.
type row struct {
	Date          model.Date        `json:"d"`
	Title         string            `json:"t"`
	Correspondent string            `json:"c,omitempty"`
	Category      string            `json:"k,omitempty"`
	Tags          []string          `json:"g,omitempty"`
	Amount        string            `json:"m,omitempty"`
	Details       string            `json:"p"` // directory of metadata.json
	Files         map[string]string `json:"f"` // role → path
	NoAI          bool              `json:"n,omitempty"`
	Protection    model.Protection  `json:"l,omitempty"` // of the original, if there is a readable copy
}

func textFile(i int) string { return fmt.Sprintf("search/text-%03d.js", i+1) }

// addedOn returns the day here, as people see it in the app. The database
// returns times in UTC, where the day changes at another hour.
func addedOn(t time.Time) model.Date { return model.DateOf(t.Local()) }

func dated(m *Metadata) model.Date { return cmp.Or(m.DocDate, addedOn(m.AddedAt)) }

// titled says of a part what it belongs to: its pages are there twice.
func titled(m *Metadata) string {
	if m.PartOf == nil {
		return m.Title
	}
	if m.PartOf.Copy {
		return fmt.Sprintf("%s (Duplikat von „%s“)", cmp.Or(m.Title, "Dokument"), m.PartOf.Title)
	}
	return fmt.Sprintf("%s (Teil %d von „%s“)", cmp.Or(m.Title, "Dokument"), m.PartOf.Position, m.PartOf.Title)
}

// indexed returns the JSON of the row and of the text to search in.
func indexed(m *Metadata, details string) (list, text []byte, err error) {
	r := row{Date: dated(m), Title: titled(m), Correspondent: m.Correspondent, Category: m.Category, Details: details, Files: map[string]string{}, NoAI: m.AIPolicy == model.AINone}
	for _, f := range m.Files {
		r.Files[string(f.Role)] = f.Path
	}
	r.Protection = protection(m)
	var words []string
	for _, t := range m.Tags {
		if t.State == "confirmed" {
			r.Tags = append(r.Tags, t.Name)
		}
	}
	for _, f := range m.Facts {
		if f.Key == model.FactGross {
			r.Amount = strings.TrimSpace(f.Value + " " + f.Currency)
		}
		words = append(words, f.Value)
		if f.Type == model.FactMoney {
			words = append(words, strings.Replace(f.Value, ".", ",", 1))
		}
	}
	for _, f := range m.Files {
		if f.Role == model.FileOriginal {
			words = append(words, f.Filename)
		}
	}
	for _, p := range m.Pages {
		words = append(words, strings.Fields(p.Text)...)
	}
	if list, err = model.MarshalJSON(r); err != nil {
		return nil, nil, err
	}
	text, err = model.MarshalJSON(strings.Join(words, " "))
	return list, text, err
}

// protection is that of the original if there is a copy without it.
func protection(m *Metadata) model.Protection {
	of := func(role model.FileRole) int {
		return slices.IndexFunc(m.Files, func(f File) bool { return f.Role == role })
	}
	if i := of(model.FileOriginal); i >= 0 && of(model.FileArchive) >= 0 && m.Files[i].Protection.Protects() {
		return m.Files[i].Protection
	}
	return ""
}

func writeIndex(w io.Writer, m Manifest, texts int) error {
	files := make([]string, texts)
	for i := range files {
		files[i] = textFile(i)
	}
	return indexTemplate.Execute(w, map[string]any{"M": m, "Texts": files, "Since": m.Since != nil})
}

func writeReadme(w io.Writer, m Manifest, documents int) error {
	text := fmt.Sprintf(readme, strings.Join(strings.Fields(m.Tenant.Name), " "), m.CreatedAt.Format("2006-01-02"), m.Volume, m.Volumes, documents)
	_, err := io.WriteString(w, strings.ReplaceAll(text, "\n", "\r\n")) // for old editors on Windows
	return err
}

const readme = `aktenfuchs: %[1]s, %[2]s, %[3]d/%[4]d

DEUTSCH

Ist das hier noch ein ZIP? Dann entpacke es zuerst ganz (Windows: rechte
Maustaste, "Alle extrahieren"; iPhone und Android: antippen). Erst danach
funktioniert index.html.

ACHTUNG: Dieser Export ist nicht verschluesselt. Wer die Dateien hat, kann
alles lesen, auch Dokumente mit der Einstellung "ohne KI". Bewahre ihn auf wie
die Papiere selbst.

Dieser Teil hat %[5]d Dokumente:

  2025, 2024 ...   die Dokumente, nach Jahr und Absender. Jede Datei heisst
                   nach Datum, Absender und Titel und laesst sich direkt oeffnen.
                   So geht es auch auf dem Handy.
  index.html       suchen und lesen im Browser, ohne Internet und aktenfuchs
  list.html        eine einfache Liste, falls index.html leer bleibt
  details          alle Angaben und Texte, fuer Programme. Zum Lesen unnoetig.
                   Hatte ein Dokument ein Passwort, liegt hier das Original,
                   das es noch hat (original-Passwort.pdf). Die Datei bei den
                   anderen Dokumenten oeffnet sich ohne Passwort.

Pruefen, ob alles unbeschaedigt ist:  sha256sum -c SHA256SUMS
Zurueck in aktenfuchs:                aktenfuchs import --tenant <Name> <Ordner oder ZIP>

ENGLISH

Is this still a ZIP file? Then unpack all of it first (Windows: right click,
"Extract all"; iPhone and Android: tap it). Only then does index.html work.

WARNING: This export is not encrypted. Everybody who has the files can read
everything, including documents set to "no AI". Keep it like the papers
themselves.

This part has %[5]d documents:

  2025, 2024 ...   the documents, by year and sender. Every file is named after
                   its date, sender and title and can be opened directly. This
                   works on a phone, too.
  index.html       search and read in a browser, without internet and aktenfuchs
  list.html        a plain list, in case index.html stays empty
  details          all details and texts, for programs. Not needed for reading.
                   If a document had a password, the original that still has it
                   is here (original-Passwort.pdf). The file next to the other
                   documents opens without a password.

Check that nothing is damaged:  sha256sum -c SHA256SUMS
Back into aktenfuchs:           aktenfuchs import --tenant <name> <folder or ZIP>
`

// line is a document in list.html, a page for browsers that run no scripts.
var (
	lineTemplate = template.Must(template.New("line").Parse(`<li>{{.Date}}{{with .Correspondent}} · {{.}}{{end}}<br><a href="{{.Main}}">{{or .Title "Dokument"}}</a>` +
		`{{range .More}} <a class="more" href="{{.Path}}">{{.Name}}</a>{{end}}</li>
`))
	listTemplate = template.Must(template.New("list").Parse(`<!doctype html>
<html lang="de">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Tenant.Name}} – aktenfuchs</title>
<style>
:root { color-scheme: light dark; }
body { font: 16px/1.5 system-ui, sans-serif; max-width: 50rem; margin: 0 auto; padding: 1rem; }
ul { list-style: none; padding: 0; }
li { padding: .5rem 0; border-bottom: 1px solid #8886; overflow-wrap: anywhere; }
a { color: light-dark(#b45309, #fbbf24); }
.more { font-size: .875rem; margin-left: .5rem; }
</style>
</head>
<body>
<h1>{{.Tenant.Name}}</h1>
<p>{{.CreatedAt.Format "2006-01-02"}}{{if gt .Volumes 1}} · {{.Volume}}/{{.Volumes}}{{end}} · <a href="index.html">Suchen / Search</a></p>
<p>Nicht verschlüsselt. Geht ein Link nicht auf, entpacke zuerst das ganze ZIP.<br>
<span lang="en">Not encrypted. If a link does not open, unpack the whole ZIP file first.</span></p>
`))
)

func writeLine(w io.Writer, m *Metadata) error {
	type link struct{ Name, Path string }
	paths := map[model.FileRole]string{}
	for _, f := range m.Files {
		paths[f.Role] = f.Path
	}
	main := cmp.Or(paths[model.FileRendered], paths[model.FileOriginal])
	made, original := "Version von aktenfuchs (PDF)", "Original"
	if p := protection(m); p != "" {
		main = cmp.Or(paths[model.FileRendered], paths[model.FileArchive])
		made, original = "Version von aktenfuchs (ohne Passwort)", "Original (mit Passwort)"
		if p == model.ProtectionRestricted {
			made, original = "Version von aktenfuchs (ohne Einschränkungen)", "Original (mit Einschränkungen)"
		}
	}
	var more []link
	for _, l := range []link{{made, paths[model.FileArchive]}, {original, paths[model.FileOriginal]}} {
		if l.Path != "" && l.Path != main && (len(more) == 0 || more[0].Path != l.Path) {
			more = append(more, l)
		}
	}
	return lineTemplate.Execute(w, map[string]any{"Date": dated(m), "Correspondent": m.Correspondent, "Title": titled(m), "Main": main, "More": more})
}

// writeList puts the newest document first.
func (p *plan) writeList(w io.Writer, m Manifest, docs []*planned) error {
	if err := listTemplate.Execute(w, m); err != nil {
		return err
	}
	year := ""
	for _, d := range slices.Backward(docs) {
		if d.Year() != year {
			end := "</ul>\n"
			if year == "" {
				end = ""
			}
			year = d.Year()
			if _, err := fmt.Fprintf(w, "%s<h2>%s</h2>\n<ul>\n", end, year); err != nil {
				return err
			}
		}
		r, err := p.spool.reader(d.line)
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, r); err != nil {
			return err
		}
	}
	end := "</body>\n</html>\n"
	if year != "" {
		end = "</ul>\n" + end
	}
	_, err := io.WriteString(w, end)
	return err
}

// sealed files are changed on their way into the export.
func sealed(f File) bool {
	return f.Role == model.FileRendered && strings.HasPrefix(f.MIME, "text/html")
}
