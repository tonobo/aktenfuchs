package einvoice_test

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/model"
)

func parse(t *testing.T, xml []byte) *model.EInvoice {
	t.Helper()
	inv, err := einvoice.New().Parse(t.Context(), xml)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return inv
}

// edit replaces text in a sample and fails if it is not there exactly once.
func edit(t *testing.T, xml []byte, oldNew ...string) []byte {
	t.Helper()
	s := string(xml)
	for i := 0; i < len(oldNew); i += 2 {
		if n := strings.Count(s, oldNew[i]); n != 1 {
			t.Fatalf("%q occurs %d times", oldNew[i], n)
		}
		s = strings.Replace(s, oldNew[i], oldNew[i+1], 1)
	}
	return []byte(s)
}

func equal[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

func TestParseFacturX(t *testing.T) {
	t.Parallel()
	want := &model.EInvoice{
		Number: "NE-2026-04711", TypeCode: "380", IssueDate: "2026-10-05", DueDate: "2026-10-19", Currency: "EUR",
		Seller: model.InvoiceParty{
			Name: "Nordlicht Energie GmbH", Street: "Leuchtturmweg 7", PostCode: "20099", City: "Hamburg", Country: "DE",
			VATID: "DE123456789", TaxID: "22/123/45678", Email: "service@nordlicht.example.org",
		},
		Buyer: model.InvoiceParty{
			Name: "Jana Sonnenberg", Street: "Birkenallee 12, Hinterhaus", PostCode: "12345", City: "Musterstadt", Country: "DE",
		},
		NetTotal: "171.26", TaxTotal: "29.54", GrossTotal: "200.80", Prepaid: "150.00", Payable: "50.80",
		IBAN: "DE89370400440532013000", BIC: "COBADEFFXXX", PaymentRef: "NE-2026-04711 K-100234",
		PaymentNote: "Zahlbar ohne Abzug bis zum 19.10.2026.",
		Notes: []string{
			"Vielen Dank, dass Sie mit uns auf Ökostrom setzen.\nIhr Zählerstand wurde am 30.09.2026 abgelesen.",
			"Nordlicht Energie GmbH, Geschäftsführung: Ida Falk",
		},
		Lines: []model.InvoiceLine{
			{
				Position: "1", Name: "Ökostrom Tarif Nordwind", Description: "Zähler 1 EXA 00 4711 0815, Arbeitspreis",
				Quantity: "350.5000", Unit: "KWH", UnitPrice: "0.3120", TaxRate: "19.00", Total: "109.36",
				PeriodStart: "2026-07-01", PeriodEnd: "2026-09-30",
			},
			{
				Position: "2", Name: "Grundpreis", Quantity: "3", Unit: "MON", UnitPrice: "9.90", TaxRate: "19.00", Total: "27.00",
				Allowances: []model.InvoiceAllowance{{Reason: "Treuerabatt", Amount: "2.70"}},
			},
			{Position: "3", Name: "Buch „Energie sparen im Alltag“", Quantity: "2", Unit: "H87", UnitPrice: "12.50", TaxRate: "7.00", Total: "25.00"},
			{Position: "4", Name: "Zählermiete", Quantity: "90", Unit: "DAY", UnitPrice: "0.166667", TaxRate: "19.00", Total: "15.00"},
		},
		Taxes: []model.InvoiceTax{
			{Category: "S", Rate: "19.00", Base: "146.26", Amount: "27.79"},
			{Category: "S", Rate: "7.00", Base: "25.00", Amount: "1.75"},
		},
		ContractRef: "V-2024-0099", DeliveryDate: "2026-09-30", PeriodStart: "2026-07-01", PeriodEnd: "2026-09-30",
		PaymentMeans: "58", LineTotal: "176.36", AllowanceTotal: "10.00", ChargeTotal: "4.90",
		Allowances: []model.InvoiceAllowance{
			{Reason: "Neukundenbonus", Amount: "10.00", TaxRate: "19.00"},
			{Charge: true, Reason: "Versand", Amount: "4.90", TaxRate: "19.00"},
		},
	}
	equal(t, "invoice", parse(t, sample.XML(sample.FacturX)), want)
}

func TestParseCIICreditNote(t *testing.T) {
	t.Parallel()
	want := &model.EInvoice{
		Number: "GS-2026-0042", TypeCode: "381", CreditNote: true, IssueDate: "2026-11-12", Currency: "EUR",
		Seller: model.InvoiceParty{
			Name: "Papierhaus Lindgrün GmbH", Street: "Bogenstraße 3", PostCode: "10115", City: "Berlin", Country: "DE",
			VATID: "DE987654321", Email: "rechnung@lindgruen.example.org",
		},
		Buyer: model.InvoiceParty{
			Name: "Sonnenberg Gartenbau", Street: "Birkenallee 14", PostCode: "12345", City: "Musterstadt", Country: "DE",
			Email: "buero@sonnenberg.example.org",
		},
		NetTotal: "62.00", TaxTotal: "11.78", GrossTotal: "73.78", Payable: "73.78", IBAN: "DE02120300000000202051",
		PaymentNote: "Der Betrag wird mit der nächsten Rechnung verrechnet.",
		Notes:       []string{"Gutschrift für eine beschädigte Lieferung."},
		Lines: []model.InvoiceLine{
			{Position: "1", Name: "Kopierpapier A4, 2500 Blatt", Quantity: "5", Unit: "XCT", UnitPrice: "12.40", TaxRate: "19", Total: "62.00"},
		},
		Taxes:          []model.InvoiceTax{{Category: "S", Rate: "19", Base: "62.00", Amount: "11.78"}},
		BuyerReference: "04011000-12345-34", OrderRef: "B-778", PrecedingInvoice: "RE-2026-0815",
		DeliveryDate: "2026-11-03", PaymentMeans: "58", LineTotal: "62.00",
	}
	equal(t, "invoice", parse(t, sample.XML(sample.XRechnungCreditNote)), want)
}

func TestParseUBLInvoice(t *testing.T) {
	t.Parallel()
	want := &model.EInvoice{
		Number: "2026/10-117", TypeCode: "380", IssueDate: "2026-10-31", DueDate: "2026-11-14", Currency: "EUR",
		Seller: model.InvoiceParty{
			Name: "Musikschule Taktvoll gGmbH", Street: "Am Notenschlüssel 5", PostCode: "12345", City: "Musterstadt", Country: "DE",
			VATID: "DE111222333", TaxID: "12/345/67890", Email: "buero@taktvoll.example.org",
		},
		Buyer: model.InvoiceParty{
			Name: "Jana Sonnenberg", Street: "Birkenallee 12", PostCode: "12345", City: "Musterstadt", Country: "DE", Email: "jana@example.org",
		},
		NetTotal: "183.69", TaxTotal: "6.06", GrossTotal: "189.75", Payable: "189.75",
		// The only account in the file is the one of the payer.
		IBAN: "", PaymentRef: "2026/10-117", PaymentMeans: "59",
		PaymentNote: "Wir buchen den Betrag zum Fälligkeitstag ab.\n#SKONTO#TAGE=7#PROZENT=2.00#",
		Notes: []string{
			"In den Herbstferien vom 19. bis 30. Oktober fand kein Unterricht statt.",
			"Umsatzsteuerfrei nach § 4 Nr. 21 UStG",
		},
		Lines: []model.InvoiceLine{
			{Position: "1", Name: "Klavierunterricht", Description: "Einzelunterricht, 1. bis 16. Oktober", Quantity: "4", Unit: "HUR", UnitPrice: "35.00", TaxRate: "0", Total: "140.00"},
			{Position: "2", Name: "Notenheft „Kleine Etüden“", Quantity: "1", Unit: "H87", UnitPrice: "18.69", TaxRate: "7", Total: "18.69"},
			{Position: "3", Name: "Leihinstrument E-Piano", Quantity: "1", Unit: "MON", UnitPrice: "25.00", TaxRate: "19", Total: "25.00"},
		},
		Taxes: []model.InvoiceTax{
			{Category: "E", Rate: "0", Base: "140.00", Amount: "0.00"},
			{Category: "S", Rate: "7", Base: "18.69", Amount: "1.31"},
			{Category: "S", Rate: "19", Base: "25.00", Amount: "4.75"},
		},
		BuyerReference: "SCHUELER-58", ContractRef: "MS-2025-58", PeriodStart: "2026-10-01", PeriodEnd: "2026-10-31", LineTotal: "183.69",
	}
	equal(t, "invoice", parse(t, sample.XML(sample.XRechnungUBL)), want)
}

func TestParseUBLCreditNote(t *testing.T) {
	t.Parallel()
	inv := parse(t, sample.XML(sample.UBLCreditNote))
	equal(t, "credit note", inv.CreditNote, true)
	equal(t, "number", inv.Number, "GU-88")
	equal(t, "due date from the payment means", inv.DueDate, model.Date("2026-09-03"))
	equal(t, "IBAN", inv.IBAN, "AT611904300234573201")
	equal(t, "preceding invoice", inv.PrecedingInvoice, "RE-1201")
	equal(t, "gross", inv.GrossTotal, "96.00")
	equal(t, "allowances", inv.Allowances, []model.InvoiceAllowance{{Reason: "Bearbeitungsgebühr", Amount: "10.00", TaxRate: "20"}})
	equal(t, "lines", inv.Lines, []model.InvoiceLine{
		{Position: "1", Name: "E-Bike Tagesmiete", Quantity: "2", Unit: "DAY", UnitPrice: "45.00", TaxRate: "20", Total: "90.00"},
	})
	// Some senders leave the type out; the root element says enough.
	inv = parse(t, edit(t, sample.XML(sample.UBLCreditNote), "<cbc:CreditNoteTypeCode>381</cbc:CreditNoteTypeCode>", ""))
	equal(t, "credit note without type", inv.CreditNote, true)
}

func TestParseZUGFeRD1(t *testing.T) {
	t.Parallel()
	inv := parse(t, sample.XML(sample.ZUGFeRD1))
	equal(t, "number", inv.Number, "2016-0305")
	equal(t, "dates", []model.Date{inv.IssueDate, inv.DueDate, inv.DeliveryDate}, []model.Date{"2016-05-09", "2016-05-23", "2016-05-06"})
	equal(t, "seller", inv.Seller, model.InvoiceParty{
		Name: "Kontor Ahorn e.K.", Street: "Möbelgasse 9", PostCode: "04109", City: "Leipzig", Country: "DE", VATID: "DE222333444",
	})
	equal(t, "order", inv.OrderRef, "WEB-5521")
	equal(t, "totals", []string{inv.NetTotal, inv.TaxTotal, inv.GrossTotal, inv.Payable}, []string{"229.80", "40.67", "270.47", "270.47"})
	equal(t, "account", []string{inv.IBAN, inv.BIC}, []string{"DE02120300000000202051", "BYLADEM1001"})
	equal(t, "taxes", inv.Taxes, []model.InvoiceTax{
		{Category: "S", Rate: "19.00", Base: "204.90", Amount: "38.93"}, {Category: "S", Rate: "7.00", Base: "24.90", Amount: "1.74"},
	})
	equal(t, "logistics charge", inv.Allowances, []model.InvoiceAllowance{{Charge: true, Reason: "Versandkosten", Amount: "5.90", TaxRate: "19.00"}})
	equal(t, "lines", inv.Lines, []model.InvoiceLine{
		{Position: "1", Name: "Schreibtisch „Ahorn“", Description: "Eiche geölt, 140 x 70 cm", Quantity: "1.0000", Unit: "C62", UnitPrice: "199.0000", TaxRate: "19.00", Total: "199.00"},
		{Position: "2", Name: "Bildband „Alte Kontore“", Quantity: "1.0000", Unit: "C62", UnitPrice: "24.9000", TaxRate: "7.00", Total: "24.90"},
	})
}

func TestParseMinimum(t *testing.T) {
	t.Parallel()
	inv := parse(t, sample.XML(sample.Minimum))
	equal(t, "invoice", inv, &model.EInvoice{
		Number: "FA-2026-17", TypeCode: "380", IssueDate: "2026-03-02", Currency: "EUR",
		Seller:   model.InvoiceParty{Name: "Atelier Exemple SARL", Country: "FR", VATID: "FR11123456782"},
		Buyer:    model.InvoiceParty{Name: "Sonnenberg Gartenbau"},
		NetTotal: "100.00", TaxTotal: "20.00", GrossTotal: "120.00", Payable: "120.00",
	})
}

func TestTaxTotalUsesTheInvoiceCurrency(t *testing.T) {
	t.Parallel()
	const one = `<ram:TaxTotalAmount currencyID="EUR">29.54</ram:TaxTotalAmount>`
	const other = `<ram:TaxTotalAmount currencyID="PLN">126.10</ram:TaxTotalAmount>`
	inv := parse(t, edit(t, sample.XML(sample.FacturX), one, other+one))
	equal(t, "CII tax", inv.TaxTotal, "29.54")

	ubl := edit(t, sample.XML(sample.UBLCreditNote), "<cac:LegalMonetaryTotal>",
		`<cac:TaxTotal><cbc:TaxAmount currencyID="CZK">400.00</cbc:TaxAmount></cac:TaxTotal><cac:LegalMonetaryTotal>`)
	inv = parse(t, ubl)
	equal(t, "UBL tax", inv.TaxTotal, "16.00")
	equal(t, "UBL breakdown", len(inv.Taxes), 1)

	// Only the foreign amount: better the difference than the wrong currency.
	inv = parse(t, edit(t, sample.XML(sample.FacturX), one, other))
	equal(t, "derived tax", inv.TaxTotal, "29.54")
}

func TestUBLPrepaidRoundingAndPriceBase(t *testing.T) {
	t.Parallel()
	inv := parse(t, edit(t, sample.XML(sample.XRechnungUBL),
		`<cbc:PayableAmount currencyID="EUR">189.75</cbc:PayableAmount>`,
		`<cbc:ChargeTotalAmount currencyID="EUR">1.00</cbc:ChargeTotalAmount><cbc:PrepaidAmount currencyID="EUR">100.00</cbc:PrepaidAmount><cbc:PayableRoundingAmount currencyID="EUR">0.05</cbc:PayableRoundingAmount><cbc:PayableAmount currencyID="EUR">89.80</cbc:PayableAmount>`,
		`<cbc:PriceAmount currencyID="EUR">35.00</cbc:PriceAmount>`,
		`<cbc:PriceAmount currencyID="EUR">3500.00</cbc:PriceAmount><cbc:BaseQuantity unitCode="HUR">100</cbc:BaseQuantity>`,
		`<cbc:DueDate>2026-11-14</cbc:DueDate>`, `<cbc:DueDate>2026-11-14+01:00</cbc:DueDate>`,
		`<cbc:LineExtensionAmount currencyID="EUR">140.00</cbc:LineExtensionAmount>`,
		`<cbc:LineExtensionAmount currencyID="EUR">140.00</cbc:LineExtensionAmount><cac:AllowanceCharge><cbc:ChargeIndicator>1</cbc:ChargeIndicator><cbc:AllowanceChargeReason>Anfahrt</cbc:AllowanceChargeReason><cbc:Amount currencyID="EUR">3</cbc:Amount></cac:AllowanceCharge>`,
	))
	equal(t, "amounts", []string{inv.ChargeTotal, inv.Prepaid, inv.Rounding, inv.Payable}, []string{"1.00", "100.00", "0.05", "89.80"})
	equal(t, "unit price", inv.Lines[0].UnitPrice, "35")
	equal(t, "date with time zone", inv.DueDate, model.Date("2026-11-14"))
	equal(t, "line charge", inv.Lines[0].Allowances, []model.InvoiceAllowance{{Charge: true, Reason: "Anfahrt", Amount: "3"}})
}

func TestAmountsStayExact(t *testing.T) {
	t.Parallel()
	const field = "<ram:GrandTotalAmount>200.80</ram:GrandTotalAmount>"
	for in, want := range map[string]string{
		"12345678901234567.89":  "12345678901234567.89", // a float64 would round it
		" 200.80\n":             "200.80",
		"+5.10":                 "5.10",
		".5":                    "0.5",
		"-.50":                  "-0.50",
		"7.":                    "7",
		"0012.30":               "12.30",
		"-0.00":                 "0.00",
		"1.234,56":              "", // not a decimal; guessing could be wrong by a factor of 1000
		"1e3":                   "",
		"NaN":                   "",
		"--1":                   "",
		"":                      "",
		".":                     "",
		strings.Repeat("9", 60): "",
	} {
		inv := parse(t, edit(t, sample.XML(sample.FacturX), field, "<ram:GrandTotalAmount>"+in+"</ram:GrandTotalAmount>"))
		equal(t, "gross for "+in, inv.GrossTotal, want)
	}
}

func TestBadDatesAreLeftOut(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]model.Date{
		`format="102">20261019`:     "2026-10-19",
		`format="102">20261399`:     "",
		`format="102">19.10.2026`:   "",
		`format="203">202610191200`: "2026-10-19",
		`format="610">202610`:       "",
		`format="102">2026-10-19`:   "2026-10-19",
		`format="102">`:             "",
	} {
		inv := parse(t, edit(t, sample.XML(sample.FacturX), `format="102">20261019`, in))
		equal(t, "due date for "+in, inv.DueDate, want)
	}
}

func TestEncodings(t *testing.T) {
	t.Parallel()
	src := string(sample.XML(sample.XRechnungCreditNote))
	want := parse(t, []byte(src))
	declared := func(name string) string { return strings.Replace(src, `encoding="UTF-8"`, `encoding="`+name+`"`, 1) }
	latin1 := func(s string) []byte {
		var b []byte
		for _, r := range s {
			if r > 0xff {
				t.Fatalf("%q is not in Latin-1", r)
			}
			b = append(b, byte(r))
		}
		return b
	}
	wide := func(s string, little, bom bool) []byte {
		units := utf16.Encode([]rune(s))
		if bom {
			units = append([]uint16{0xfeff}, units...)
		}
		var b []byte
		for _, u := range units {
			if little {
				b = append(b, byte(u), byte(u>>8))
			} else {
				b = append(b, byte(u>>8), byte(u))
			}
		}
		return b
	}
	for name, xml := range map[string][]byte{
		"utf-8 with BOM":            append([]byte("\xef\xbb\xbf"), src...),
		"space before declaration":  append([]byte("\r\n "), src...),
		"no declaration":            []byte(src[strings.Index(src, "?>")+2:]),
		"iso-8859-1":                latin1(declared("ISO-8859-1")),
		"iso-8859-15":               latin1(declared("iso-8859-15")),
		"windows-1252":              latin1(declared("windows-1252")),
		"latin-1 declared as utf-8": latin1(src),
		"utf-16 LE":                 wide(declared("UTF-16"), true, true),
		"utf-16 BE":                 wide(declared("UTF-16"), false, true),
		"utf-16 LE without BOM":     wide(declared("UTF-16LE"), true, false),
		"utf-16 BE without BOM":     wide(declared("UTF-16BE"), false, false),
		"utf-8 declared as utf-16":  []byte(declared("UTF-16")),
		"padded with zeros":         append([]byte(src), 0, 0, 0),
	} {
		got, err := einvoice.New().Parse(t.Context(), xml)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		equal(t, name, got, want)
	}

	// The euro sign is where the three single-byte encodings differ.
	for enc, euro := range map[string]string{"windows-1252": "\x80", "ISO-8859-15": "\xa4"} {
		xml := latin1(declared(enc))
		xml = bytes.Replace(xml, []byte("besch\xe4digte"), []byte(euro), 1)
		equal(t, enc, parse(t, xml).Notes, []string{"Gutschrift für eine € Lieferung."})
	}
}

func TestHostileXML(t *testing.T) {
	t.Parallel()
	src := string(sample.XML(sample.FacturX))
	withDoctype := func(dtd string) string {
		return strings.Replace(src, "?>", "?>"+dtd, 1)
	}
	for name, xml := range map[string]string{
		"external entity": strings.Replace(withDoctype(`<!DOCTYPE x [<!ENTITY e SYSTEM "file:///etc/passwd">]>`), "NE-2026-04711<", "&e;<", 1),
		"entity bomb":     strings.Replace(withDoctype(`<!DOCTYPE x [<!ENTITY a "aaaa"><!ENTITY b "&a;&a;&a;">]>`), "NE-2026-04711<", "&b;<", 1),
		"plain doctype":   withDoctype(`<!DOCTYPE x>`),
		"unknown entity":  strings.Replace(src, "NE-2026-04711<", "&uuml;<", 1),
		"too deep":        strings.Replace(src, "<ram:ApplicableHeaderTradeAgreement>", "<ram:ApplicableHeaderTradeAgreement>"+strings.Repeat("<ram:X>", 200)+strings.Repeat("</ram:X>", 200), 1),
		"deep unknown":    strings.Replace(src, "<ram:ApplicableHeaderTradeAgreement>", "<ram:ApplicableHeaderTradeAgreement>"+strings.Repeat("<x>", 100_000), 1),
		"too many nodes":  strings.Replace(src, "<ram:ApplicableHeaderTradeAgreement>", "<ram:ApplicableHeaderTradeAgreement>"+strings.Repeat("<ram:X/>", 1_100_000), 1),
		"too large":       src + strings.Repeat(" ", 33<<20) + "<!-- -->",
		"huge tag":        strings.Replace(src, "<ram:ApplicableHeaderTradeAgreement>", "<ram:ApplicableHeaderTradeAgreement "+strings.Repeat(`a=">" `, 1<<20)+">", 1),
		"huge root tag":   "<rsm:CrossIndustryInvoice " + strings.Repeat("a='' ", 1<<20) + ">",
		"cut off":         src[:len(src)/2],
		"wrong nesting":   strings.Replace(src, "</ram:SellerTradeParty>", "</ram:BuyerTradeParty>", 1),
		"text after root": src + "x",
		"second root":     src + "<a/>",
		"other root":      `<html xmlns="http://www.w3.org/1999/xhtml"/>`,
		"wrong namespace": `<Invoice xmlns="urn:example"/>`,
		"unknown charset": strings.Replace(src, "UTF-8", "EBCDIC-US", 1),
		"empty":           "",
		"not XML":         "Rechnung",
	} {
		inv, err := einvoice.New().Parse(t.Context(), []byte(xml))
		if !errors.Is(err, einvoice.ErrInvalid) || inv != nil {
			t.Errorf("%s: got %v, %v", name, inv != nil, err)
		}
		if err != nil && (len(err.Error()) > 200 || strings.Contains(err.Error(), "ram:")) {
			t.Errorf("%s: the error quotes the document: %.300s", name, err)
		}
	}
}

func TestForeignElementsAndAttachmentsAreIgnored(t *testing.T) {
	t.Parallel()
	inv := parse(t, edit(t, sample.XML(sample.XRechnungUBL),
		"<cbc:ID>2026/10-117</cbc:ID>", `<x:ID xmlns:x="urn:example">WRONG</x:ID><cbc:ID>2026/10-<!-- c --><![CDATA[117]]></cbc:ID>`,
		"<cac:AccountingSupplierParty>", `<cac:AdditionalDocumentReference><cbc:ID>a</cbc:ID><cac:Attachment><cbc:EmbeddedDocumentBinaryObject mimeCode="application/pdf" filename="a.pdf">`+
			strings.Repeat("QUFB", 1<<20)+`</cbc:EmbeddedDocumentBinaryObject></cac:Attachment></cac:AdditionalDocumentReference><cac:AccountingSupplierParty>`))
	equal(t, "number", inv.Number, "2026/10-117")
}

func TestSampleIBANsAreValid(t *testing.T) {
	t.Parallel()
	for _, name := range []string{sample.FacturX, sample.XRechnungCreditNote, sample.UBLCreditNote, sample.ZUGFeRD1} {
		inv := parse(t, sample.XML(name))
		var found bool
		for _, f := range einvoice.New().Facts(inv) {
			found = found || f.Key == model.FactIBANKey && f.Value == inv.IBAN
		}
		if !found {
			t.Errorf("%s: IBAN %q is not valid", name, inv.IBAN)
		}
	}
}

// FuzzParse looks for panics and for facts that the database would refuse.
func FuzzParse(f *testing.F) {
	for _, name := range []string{sample.FacturX, sample.Minimum, sample.XRechnungCreditNote, sample.XRechnungUBL, sample.UBLCreditNote, sample.ZUGFeRD1} {
		f.Add(sample.XML(name))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		s := einvoice.New()
		inv, err := s.Parse(t.Context(), data)
		if err != nil {
			return
		}
		if file, err := s.Detect(t.Context(), "", data); err != nil || file == nil {
			t.Errorf("Parse reads what Detect does not see: %v", err)
		}
		if _, err := s.Render(inv, "de"); err != nil {
			t.Error(err)
		}
		for _, fact := range s.Facts(inv) {
			_, dateErr := model.ParseDate(fact.Value)
			if fact.Value == "" || fact.Type == model.FactMoney && !model.ValidAmount(fact.Value) || fact.Type == model.FactDate && dateErr != nil {
				t.Errorf("bad fact %+v", fact)
			}
		}
	})
}
