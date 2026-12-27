package stacks

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/model"
)

var monday = time.Date(2025, 8, 4, 9, 0, 0, 0, time.UTC)

func page(id, name string, minute int, text string) Doc {
	return Doc{ID: model.ID(id), Name: name, Added: monday.Add(time.Duration(minute) * time.Minute), Texts: []string{text}}
}

func from(d Doc, sender, date string) Doc {
	d.Sender, d.Date = sender, model.Date(date)
	return d
}

func show(list []Stack) string {
	var out []string
	for _, s := range list {
		var ids []string
		for _, id := range s.IDs {
			ids = append(ids, string(id))
		}
		x := strings.Join(ids, "")
		if s.Sure {
			x += "!"
		}
		if len(s.Missing) > 0 {
			x += fmt.Sprint(s.Missing)
		}
		out = append(out, x)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// "abc!" is a sure stack of a, b and c, "ab" one to ask about, "[3]" a missing page.
func TestFind(t *testing.T) {
	const filler = "\nDies ist eine Zeile.\nUnd noch eine.\n"
	for name, c := range map[string]struct {
		docs []Doc
		want string
	}{
		"nothing":     {nil, ""},
		"one page":    {[]Doc{page("a", "scan1.pdf", 0, "Seite 1 von 2")}, ""},
		"empty pages": {[]Doc{page("a", "x.pdf", 0, ""), page("b", "y.pdf", 0, "")}, ""},
		"printed numbers, scanned in the wrong order": {[]Doc{
			page("c", "scan1.pdf", 0, "Ende.\nSeite 3 von 3\nKd 4711-88213"),
			page("a", "scan2.pdf", 1, "Sehr geehrte Frau Beispiel,\nSeite 1 von 3\nKd 4711-88213"),
			page("b", "scan3.pdf", 2, "Mitte.\nSeite 2 von 3\nKd 4711-88213"),
		}, "abc!"},
		"a missing page is said": {[]Doc{
			page("a", "scan1.pdf", 0, "Seite 1 von 3\nVertrag V-2210-771"),
			page("b", "scan2.pdf", 1, "Seite 2 von 3\nVertrag V-2210-771"),
		}, "ab[3]"},
		"two letters in one sitting": {[]Doc{
			page("a", "scan1.pdf", 0, "Seite 1 von 2\nRechnung RE-100231"),
			page("b", "scan2.pdf", 1, "Seite 2 von 2\nRechnung RE-100231"),
			page("c", "scan3.pdf", 2, "Seite 1 von 2\nRechnung RE-100555"),
			page("d", "scan4.pdf", 3, "Seite 2 von 2\nRechnung RE-100555"),
		}, "ab! cd!"},
		"the same totals, but all at once": {[]Doc{
			page("a", "x.pdf", 0, "Seite 1 von 2\nRechnung RE-100231"),
			page("c", "y.pdf", 0, "Seite 1 von 2\nRechnung RE-100555"),
			page("d", "z.pdf", 0, "Seite 2 von 2\nRechnung RE-100555"),
			page("b", "w.pdf", 0, "Seite 2 von 2\nRechnung RE-100231"),
		}, "ab! cd!"},
		"a sentence goes on": {[]Doc{
			page("a", "brief 1.jpg", 0, "Sehr geehrte Frau Beispiel,\nwir teilen Ihnen mit, dass die"+filler+"der Beitrag ab dem naechsten Monat und"),
			page("b", "brief 2.jpg", 0, "damit auch die Rate steigt. Das ist so.\nMit freundlichen Gruessen"),
		}, "ab"},
		"names alone are not enough": {[]Doc{
			page("a", "IMG_001.jpg", 0, "Kassenbon Baeckerei\nBrot 3,20"),
			page("b", "IMG_002.jpg", 0, "Kassenbon Drogerie\nSeife 1,10"),
		}, ""},
		"monthly bills": {[]Doc{
			from(page("a", "rechnung_1.pdf", 0, "Sehr geehrte Frau Beispiel,\nKundennummer 88231177\nRechnung RE-100231"), "Stadtwerk", "2025-01-05"),
			from(page("b", "rechnung_2.pdf", 0, "Sehr geehrte Frau Beispiel,\nKundennummer 88231177\nRechnung RE-100232"), "Stadtwerk", "2025-02-05"),
		}, ""},
		"bills without a greeting": {[]Doc{
			page("a", "scan_1.pdf", 0, "Rechnung RE-100231\nKundennummer 88231177"),
			page("b", "scan_2.pdf", 1, "Rechnung RE-100232\nKundennummer 88231177"),
		}, "ab"},
		"bills of three months": {[]Doc{
			from(page("a", "scan_1.pdf", 0, "Rechnung RE-100231\nKundennummer 88231177"), "Stadtwerk", "2025-01-05"),
			from(page("b", "scan_2.pdf", 1, "Rechnung RE-100232\nKundennummer 88231177"), "Stadtwerk", "2025-02-05"),
			from(page("c", "scan_3.pdf", 2, "Rechnung RE-100233\nKundennummer 88231177"), "Stadtwerk", "2025-03-05"),
		}, ""},
		"receipts with a phone number": {[]Doc{
			page("a", "IMG_001.jpg", 0, "Baeckerei Beispiel\nTel 0301234567\nBrot 3,20"),
			page("b", "IMG_002.jpg", 0, "Baeckerei Beispiel\nTel 0301234567\nKuchen 4,10"),
		}, "ab"},
		"page numbers, but other dates": {[]Doc{
			from(page("a", "scan_1.pdf", 0, "Seite 1 von 2\nKundennummer 88231177"), "", "2025-01-05"),
			from(page("b", "scan_2.pdf", 1, "Seite 2 von 2\nKundennummer 88231177"), "", "2025-02-05"),
		}, "ab"},
		"different senders": {[]Doc{
			from(page("a", "scan1.pdf", 0, "- 1 -\nText"), "Stadtwerk", ""),
			from(page("b", "scan2.pdf", 1, "- 2 -\nText"), "Versicherung", ""),
		}, ""},
		"numbers without a total are only proposed": {[]Doc{
			page("a", "x1.pdf", 0, "Seite 1\nText"),
			page("b", "y7.pdf", 1, "Seite 2\nText"),
		}, "ab"},
		"a date is no number of a letter": {[]Doc{
			page("a", "x.pdf", 0, "Zeugnis vom 12.03.2024"),
			page("b", "y.pdf", 1, "Rechnung vom 12.03.2024"),
		}, ""},
		"two letters scanned one through the other": {[]Doc{
			page("a", "scan1.pdf", 0, "Seite 1 von 2\nHallo"),
			page("c", "scan2.pdf", 0, "Seite 1 von 2\nServus"),
			page("b", "scan3.pdf", 1, "Seite 2 von 2\nBis bald"),
			page("d", "scan4.pdf", 1, "Seite 2 von 2\nTschuess"),
		}, "ad cb"},
		"documents with several pages": {[]Doc{
			{ID: "a", Name: "eins.pdf", Added: monday, Texts: []string{"Seite 1 von 4\nVertrag V-2210-771", "Seite 2 von 4"}},
			{ID: "b", Name: "zwei.pdf", Added: monday, Texts: []string{"Seite 3 von 4\nVertrag V-2210-771", "Seite 4 von 4"}},
		}, "ab!"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := show(Find(c.docs)); got != c.want {
				t.Errorf("%q, not %q", got, c.want)
			}
		})
	}
}

// A pile of invented letters as it comes from a scanner. The order in which the
// documents are looked at must not matter, and no sure stack may be wrong.
func TestFindInAPile(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same pile every time
	senders := []string{"Stadtwerk", "Versicherung", "Hausverwaltung", "Bank", "Zahnarzt"}
	var pile []Doc
	letter := map[model.ID]int{}
	pages := map[int]int{}
	minute := 0
	for l := range 300 {
		n, style := 1+r.IntN(4), r.IntN(4)
		number, sender := fmt.Sprintf("RE-%06d", 100000+r.IntN(900000)), senders[r.IntN(len(senders))]
		pages[l] = n
		for p := 1; p <= n; p++ {
			text := "Kundennummer 88231177\nEine Zeile Text steht hier."
			if p == 1 {
				text = sender + "\nSehr geehrte Frau Beispiel,\n" + text
			}
			if p == n {
				text += "\nMit freundlichen Gruessen"
			}
			switch style { // the others print nothing
			case 0:
				text += fmt.Sprintf("\n%s\nSeite %d von %d", number, p, n)
			case 1:
				text += fmt.Sprintf("\nSeite %d von %d", p, n)
			case 2:
				text += "\n" + number
			}
			id := model.ID(fmt.Sprintf("%03d-%d", l, p))
			letter[id] = l
			d := page(string(id), fmt.Sprintf("SCAN_%04d.pdf", len(pile)+1), minute/3, text)
			if p == 1 {
				d.Sender = sender
			}
			pile = append(pile, d)
			minute++
		}
	}
	want := show(Find(pile))
	joined, asked := 0, 0
	for _, s := range Find(pile) {
		right := len(s.IDs) == pages[letter[s.IDs[0]]] && slices.IsSorted(s.IDs) && !slices.ContainsFunc(s.IDs, func(id model.ID) bool { return letter[id] != letter[s.IDs[0]] })
		switch {
		case s.Sure && !right:
			t.Errorf("wrong: %v", s.IDs)
		case s.Sure:
			joined++
		default:
			asked++
		}
	}
	several := 0
	for _, n := range pages {
		if n > 1 {
			several++
		}
	}
	t.Logf("%d letters with several pages: %d joined, %d to ask about", several, joined, asked)
	if joined < several/3 {
		t.Errorf("only %d of %d found", joined, several)
	}
	for range 5 {
		r.Shuffle(len(pile), func(i, j int) { pile[i], pile[j] = pile[j], pile[i] })
		if got := show(Find(pile)); got != want {
			t.Fatal("another order gives other stacks")
		}
	}
}
