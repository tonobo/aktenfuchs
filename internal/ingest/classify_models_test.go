package ingest

import (
	"cmp"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/model"
)

// TestClassifyModels asks the real model for the date of invented letters and
// for whom they are. It costs less than a cent. Run it by hand after a change
// of the prompt or the model, with AKTENFUCHS_MODELS=1 and HETZNER_API_KEY.
func TestClassifyModels(t *testing.T) {
	if os.Getenv("AKTENFUCHS_MODELS") != "1" {
		t.Skip("asks the real provider")
	}
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{ai.Register}, Config: func(c *config.Config) {
		c.HetznerURL, c.HetznerAPIKey = "https://inference.hetzner.com/v1", os.Getenv("HETZNER_API_KEY")
		c.ModelExtract, c.EffortExtract = cmp.Or(os.Getenv("MODEL_EXTRACT"), "zai-org/GLM-5.3-Flash"), cmp.Or(os.Getenv("MODEL_EXTRACT_EFFORT"), "low")
	}})
	anna := s.User("Anna")
	v := vocabulary{people: []person{{anna.Tenant, "Anna Beispiel"}, {"b", "Ben Beispiel"}, {"c", "Mia Beispiel"}}, categories: []string{"invoice", "contract", "letter"}}
	wrong := 0
	for _, c := range []struct{ name, text, date, persons, stranger string }{
		{"a bill with many dates", "Stadtwerk Beispiel\nFrau Anna Beispiel, Weg 1, 12345 Musterstadt\nRechnungsdatum: 14.03.2025\nLieferzeitraum 01.02.2024 - 31.01.2025\nZahlbar bis 28.03.2025\nKunde seit 01.05.2011\nBetrag 412,20 EUR", "2025-03-14", "Anna Beispiel", ""},
		{"a letter with the date in words", "Versicherung Muster\nHerrn Ben Beispiel\nMusterstadt, den 3. Juli 2024\nSehr geehrter Herr Beispiel,\nIhr Vertrag beginnt am 1. August 2024 und endet am 31. Juli 2025.", "2024-07-03", "Ben Beispiel", ""},
		{"a payslip", "Muster GmbH Entgeltabrechnung\nAbrechnungsmonat Februar 2025\nAnna Beispiel geb. 12.04.1985 Eintritt 01.10.2015\nDruckdatum 26.02.2025\nNetto 2.410,00", "2025-02-26", "Anna Beispiel", ""},
		{"a two-digit year", "Autohaus Test\nRechnung Nr. 88 vom 05.11.23\nHerr Ben Beispiel\nErstzulassung 02.03.18  naechste HU 11/25\nSumme 320,00 EUR", "2023-11-05", "Ben Beispiel", ""},
		{"English", "Cloud Demo Ltd\nInvoice date: March 4, 2025\nDue: April 3, 2025\nBill to: Anna Beispiel\nPeriod Feb 1 - Feb 28, 2025\nTotal $20.00", "2025-03-04", "Anna Beispiel", ""},
		{"a letter for a child", "Grundschule Test\n09.09.2025\nAn die Eltern von Mia Beispiel, Klasse 2b\nDer Ausflug ist am 02.10.2025. Bitte zahlen Sie 12 Euro bis zum 25.09.2025.", "2025-09-09", "Mia Beispiel", ""},
		{"for somebody unknown", "Stadtwerk Beispiel\nHerrn Karl Fremd\nWeg 9, 54321 Anderswo\nRechnung vom 10.01.2025\nZaehlerstand abgelesen 31.12.2024\nBetrag 90,00 EUR", "2025-01-10", "", "Karl Fremd"},
		{"for somebody with the same surname", "Zahnarzt Test\nHerrn Otto Beispiel\nRechnung 12.05.2025\nBehandlung am 28.04.2025\nBetrag 80,00 EUR", "2025-05-12", "", "Otto Beispiel"},
		{"no date of its own", "Hausordnung\nRuhezeiten 22 bis 6 Uhr. Gueltig ab 01.01.2020.\nDas Treppenhaus ist freizuhalten.", "", "", ""},
		{"no date, only a birthday", "Mitgliedskarte Sportverein Test\nName Mia Beispiel\ngeb. 03.06.2017\nMitgliedsnummer 4711", "", "Mia Beispiel", ""},
		{"a copy sent later", "Zweitschrift, erstellt am 20.06.2025\nFinanzamt Musterstadt\nBescheid fuer 2022 ueber Einkommensteuer vom 17.08.2023\nFrau Anna Beispiel", "2023-08-17", "Anna Beispiel", ""},
		{"an answer that quotes a date", "Bank Beispiel\n21.02.2025\nIhr Schreiben vom 11.02.2025\nSehr geehrte Frau Anna Beispiel,\nwir bestaetigen die Kuendigung zum 31.03.2025.", "2025-02-21", "Anna Beispiel", ""},
	} {
		d := &document{id: s.Document(anna.Tenant, c.name), tenant: anna.Tenant, lang: "de", filename: "scan_0001.pdf"}
		schema, err := v.schema()
		if err != nil {
			t.Fatal(err)
		}
		system, prompt := v.prompt(d, c.text)
		var a answer
		start := time.Now()
		if _, err := s.App.Services.AI().Extract(s.AsTenant(anna.Tenant), model.ExtractRequest{Scope: model.AIScope{Docs: []model.ID{d.id}, Tenant: anna.Tenant},
			System: system, Prompt: prompt, SchemaName: "document", Schema: schema}, &a); err != nil {
			t.Fatal(c.name, err)
		}
		date := ""
		if a.DocDate != nil {
			date = *a.DocDate
		}
		slices.Sort(a.Persons)
		if got := strings.Join(a.Persons, ","); date != c.date || got != c.persons || stranger(&a, []string{"Anna Beispiel", "Ben Beispiel", "Mia Beispiel"}, c.text) != c.stranger {
			wrong++
			t.Logf("%s: date %q, want %q; for %q, want %q; stranger %q; confidence %.2f, %s", c.name, date, c.date, got, c.persons, stranger(&a, []string{"Anna Beispiel", "Ben Beispiel", "Mia Beispiel"}, c.text), a.Confidence, time.Since(start).Round(100*time.Millisecond))
		}
	}
	if wrong > 2 {
		t.Errorf("%d are wrong", wrong)
	}
}
