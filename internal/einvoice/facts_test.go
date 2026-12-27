package einvoice_test

import (
	"testing"

	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/model"
)

func facts(inv *model.EInvoice) map[string]string {
	m := map[string]string{}
	for _, f := range einvoice.New().Facts(inv) {
		if _, ok := m[f.Key]; ok {
			m[f.Key] = "DUPLICATE"
			continue
		}
		m[f.Key] = f.Value + " " + f.Currency
	}
	return m
}

func TestFacts(t *testing.T) {
	t.Parallel()
	inv := parse(t, sample.XML(sample.FacturX))
	equal(t, "facts", facts(inv), map[string]string{
		"gross": "200.80 EUR", "net": "171.26 EUR", "tax": "29.54 EUR",
		"invoice_number": "NE-2026-04711 ", "due_date": "2026-10-19 ", "iban": "DE89370400440532013000 ",
	})
	for _, f := range einvoice.New().Facts(inv) {
		if f.Source != model.FactFromEInvoice || f.Confidence != 1 || f.Type != model.FactTypes[f.Key] {
			t.Errorf("%+v", f)
		}
	}
}

func TestFactsOfCreditNotesAreNegative(t *testing.T) {
	t.Parallel()
	for _, name := range []string{sample.XRechnungCreditNote, sample.UBLCreditNote} {
		inv := parse(t, sample.XML(name))
		got := facts(inv)
		for key, amount := range map[string]string{"gross": inv.GrossTotal, "net": inv.NetTotal, "tax": inv.TaxTotal} {
			equal(t, name+" "+key, got[key], "-"+amount+" EUR")
		}
		if _, ok := got["due_date"]; ok {
			t.Errorf("%s: a credit note is nothing to pay", name)
		}
	}

	// Already negative amounts are not turned around again.
	for _, credit := range []bool{true, false} {
		got := facts(&model.EInvoice{CreditNote: credit, Currency: "EUR", NetTotal: "-10.00", TaxTotal: "-1.90", GrossTotal: "-11.90"})
		equal(t, "negative", got, map[string]string{"net": "-10.00 EUR", "tax": "-1.90 EUR", "gross": "-11.90 EUR"})
	}
	got := facts(&model.EInvoice{CreditNote: true, NetTotal: "5.00", TaxTotal: "0.00", GrossTotal: "5.00"})
	equal(t, "zero has no sign", got, map[string]string{"net": "-5.00 ", "tax": "0.00 ", "gross": "-5.00 "})
}

func TestFactsAreCanonicalOrMissing(t *testing.T) {
	t.Parallel()
	got := facts(&model.EInvoice{
		Number: " 4711\n A ", GrossTotal: "89.9", NetTotal: "75.5462180000", TaxTotal: "1234567890123456789.00",
		IBAN: "de89 3704 0044 0532 0130 00", DueDate: "2026-02-31", Currency: "EUR",
	})
	equal(t, "facts", got, map[string]string{
		"gross": "89.90 EUR", "net": "75.546218 EUR", "invoice_number": "4711 A ", "iban": "DE89370400440532013000 ",
	})
	equal(t, "wrong check digits", facts(&model.EInvoice{IBAN: "DE88370400440532013000"}), map[string]string{})
	equal(t, "nothing left to pay", facts(&model.EInvoice{DueDate: "2026-01-01", Payable: "0.00"}), map[string]string{})
	equal(t, "empty", len(einvoice.New().Facts(&model.EInvoice{})), 0)
}
