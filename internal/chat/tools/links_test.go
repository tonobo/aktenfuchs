package tools_test

import (
	"strings"
	"testing"

	"aktenfuchs/internal/chat/tools"
)

const (
	base = "https://archive.example.org"
	doc  = "/documents/01a2b240-c391-79fa-bdd2-0a743e4cc9a6"
)

var links = map[string]string{
	"Nichts Besonderes [1], [2, 3].":                                              "Nichts Besonderes [1], [2, 3].",
	"Siehe [hier](https://evil.example/?d=geheim) nach.":                          "Siehe hier nach.",
	"[1](https://evil.example/geheim)":                                            "1",
	"![Bild](https://evil.example/geheim.png) da":                                 "Bild da",
	"![](https://evil.example/geheim.png)":                                        "",
	"[![x](https://a.example/geheim)](https://b.example/geheim)":                  "x",
	"[Brief](" + doc + ") und [S. 2](" + base + doc + "?page=2)":                  "[Brief](" + doc + ") und [S. 2](" + doc + "?page=2)",
	"[Brief](" + doc + "?q=geheim)":                                               "Brief",
	"![Brief](" + doc + ")":                                                       "Brief",
	"[x](//evil.example/geheim) [y](/api/v1/geheim)":                              "x y",
	"[x](https://archive.example.org.evil.example" + doc + ")":                    "x",
	"Bei https://evil.example/geheim?x=1 steht mehr.":                             "Bei evil.example steht mehr.",
	"_https://evil.example/geheim_ 1https://evil.example/geheim":                  "_evil.example 1evil.example",
	"_mailto:x@evil.example?body=geheim":                                          "_x@evil.example",
	"Daten: ja, Metadata: nein":                                                   "Daten: ja, Metadata: nein",
	"<https://evil.example/geheim>":                                               "evil.example",
	"https://geheim@evil.example/":                                                "evil.example",
	"[a (b) c](https://evil.example/a_(geheim)_c \"Titel\") d":                    "a (b) c d",
	"<a href=\"https://evil.example/geheim\">Text</a> <img src=geheim>":           "Text ",
	"[x][1]\n\n[1]: https://evil.example/geheim":                                  "[x][1]\n\n[1] : evil.example",
	"[x\\](https://evil.example/geheim)":                                          "x\\",
	"[mail](mailto:a@evil.example?body=geheim) mailto:a@b.example?subject=geheim": "mail a@b.example",
	"[x](javascript:alert(1))":                                                    "x",
	"ht<b>tps://evil.example/geheim":                                              "evil.example",
	"[x]<i>(https://evil.example/geheim)":                                         "x",
	"5 < 6 und a<b, 3 > 2, Uhrzeit 12:30, 1:2":                                    "5 < 6 und a<b, 3 > 2, Uhrzeit 12:30, 1:2",
	"| a | b |\n|---|---|\n| [1] | **89,90 €** |":                                 "| a | b |\n|---|---|\n| [1] | **89,90 €** |",
}

func TestStripLinks(t *testing.T) {
	t.Parallel()
	for in, want := range links {
		got := tools.StripLinks(in, base)
		if got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
		if strings.Contains(got, "geheim") {
			t.Errorf("%q still has the data", got)
		}
	}
}

// Whatever the pieces are, nothing of a link is shown in between, and the whole
// is the same.
func TestLiveTextHasNoLinks(t *testing.T) {
	t.Parallel()
	for in, want := range links {
		for size := 1; size <= 9; size++ {
			l := tools.Live{Base: base}
			got := ""
			for rest := []rune(in); len(rest) > 0; rest = rest[min(size, len(rest)):] {
				got += l.Add(string(rest[:min(size, len(rest))]))
				if strings.Contains(got, "geheim") || strings.Contains(got, "evil.example/") {
					t.Fatalf("%q in pieces of %d shows %q", in, size, got)
				}
			}
			if got += l.Rest(); got != want {
				t.Errorf("%q in pieces of %d\n got %q\nwant %q", in, size, got, want)
			}
		}
	}
}
