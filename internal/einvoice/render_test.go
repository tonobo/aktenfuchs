package einvoice_test

import (
	"html"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/model"
	xhtml "golang.org/x/net/html"
)

func render(t *testing.T, inv *model.EInvoice, lang string) string {
	t.Helper()
	b, err := einvoice.New().Render(inv, lang)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	return string(b)
}

// text returns the visible text with single spaces.
func text(t *testing.T, page string) string {
	t.Helper()
	root, err := xhtml.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for n := range root.Descendants() {
		if n.Type == xhtml.TextNode && n.Parent.Data != "style" && n.Parent.Data != "title" {
			b.WriteString(n.Data + " ")
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func contains(t *testing.T, page string, want ...string) {
	t.Helper()
	got := text(t, page)
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%q is missing in:\n%s", w, got)
		}
	}
}

func TestRenderGerman(t *testing.T) {
	t.Parallel()
	page := render(t, parse(t, sample.XML(sample.FacturX)), "de")
	contains(t, page, "Rechnung", "NE-2026-04711", "05.10.2026", "19.10.2026", "01.07.2026 – 30.09.2026",
		"Nordlicht Energie GmbH", "20099 Hamburg", "350,5 kWh", "0,312 €", "109,36 €", "19 %", "7 %",
		"Treuerabatt", "−2,70 €", "Neukundenbonus", "−10,00 €", "Versand", "4,90 €", "Bereits gezahlt", "−150,00 €", "50,80 €",
		"DE89 3704 0044 0532 0130 00", "SEPA-Überweisung", "Zahlbar ohne Abzug", "Vielen Dank")
	if !strings.Contains(page, `<html lang="de">`) {
		t.Error("no language")
	}
}

func TestRenderEnglish(t *testing.T) {
	t.Parallel()
	inv := parse(t, sample.XML(sample.FacturX))
	inv.GrossTotal = "1234567.80"
	page := render(t, inv, "en")
	contains(t, page, "Invoice", "5 October 2026", "€1,234,567.80", "Already paid", "−€150.00", "Amount due", "350.5 kWh")
	if !strings.Contains(page, `<html lang="en">`) {
		t.Error("no language")
	}
	if regexp.MustCompile(`Rechnung|Zahlbetrag|Umsatzsteuer`).MatchString(text(t, page)) {
		t.Error("German labels on the English page")
	}
}

func TestRenderCreditNoteAndSpecialCases(t *testing.T) {
	t.Parallel()
	contains(t, render(t, parse(t, sample.XML(sample.UBLCreditNote)), "de"), "Gutschrift", "GU-88", "Gutschriftbetrag", "96,00 €", "RE-1201")
	contains(t, render(t, parse(t, sample.XML(sample.XRechnungUBL)), "de"),
		"SEPA-Lastschrift", "1 Monat ×", "4 Std.", "2 % Skonto bei Zahlung innerhalb von 7 Tagen", "Umsatzsteuerfrei nach § 4 Nr. 21 UStG", "steuerfrei")
	if page := render(t, parse(t, sample.XML(sample.XRechnungUBL)), "en"); strings.Contains(page, "#SKONTO") {
		t.Error("raw discount code on the page")
	}
	page := render(t, parse(t, sample.XML(sample.Minimum)), "de")
	contains(t, page, "120,00 €")
	if strings.Contains(page, `class="lines"`) {
		t.Error("an empty table of lines")
	}
	contains(t, render(t, &model.EInvoice{GrossTotal: "5", Currency: "CHF", Rounding: "-0.02", Lines: []model.InvoiceLine{{Unit: "Q9X", Quantity: "1"}}}, "de"),
		"5,00 CHF", "−0,02 CHF", "1 Q9X")
	render(t, &model.EInvoice{}, "de")
	// ZUGFeRD 1.0 has positions that are only a remark.
	page = render(t, &model.EInvoice{Lines: []model.InvoiceLine{{Description: "Aus Lieferung 12:"}}}, "de")
	contains(t, page, "Aus Lieferung 12:")
	if strings.Contains(page, `<p class="item">`) {
		t.Error("an empty name")
	}
}

// fill puts s into every string of v.
func fill(v reflect.Value, s string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i), s)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), s)
	}
}

func TestRenderEscapesEverything(t *testing.T) {
	t.Parallel()
	for _, evil := range []string{
		`<script>alert(1)</script>`, `"><img src=x onerror=alert(1)>`, `' onload='alert(1)`, `</style><script>alert(1)</script>`,
		`javascript:alert(1)`, `{{.}}`, `<!--`,
	} {
		inv := &model.EInvoice{}
		fill(reflect.ValueOf(inv).Elem(), evil)
		for _, lang := range []string{"de", "en", evil} {
			page := render(t, inv, lang)
			root, err := xhtml.Parse(strings.NewReader(page))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(html.UnescapeString(page), evil) {
				t.Errorf("%q is lost", evil)
			}
			for n := range root.Descendants() {
				if n.Type == xhtml.CommentNode {
					t.Errorf("%q: comment", evil)
				}
				if n.Type != xhtml.ElementNode {
					continue
				}
				switch n.Data {
				case "script", "img", "a", "link", "iframe", "object", "form", "base", "svg":
					t.Errorf("%q: element %s", evil, n.Data)
				}
				for _, a := range n.Attr {
					if strings.HasPrefix(a.Key, "on") || a.Key == "src" || a.Key == "href" || a.Key == "style" || strings.Contains(a.Val, "alert") {
						t.Errorf("%q: attribute %s=%q", evil, a.Key, a.Val)
					}
				}
			}
		}
	}
}

func TestRenderIsSelfContained(t *testing.T) {
	t.Parallel()
	page := render(t, parse(t, sample.XML(sample.FacturX)), "de")
	if m := regexp.MustCompile(`(?i)https?:|url\(|@import|<script`).FindString(page); m != "" {
		t.Errorf("the page contains %q", m)
	}
}
