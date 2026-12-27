package search_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search"
	"aktenfuchs/internal/search/searchtest"
)

// archive is what a family might have. All names and numbers are invented. The
// key is what the queries below name.
var archive = map[string]searchtest.Doc{
	"strom24": {Title: "Stromrechnung 2024", From: "Stadtwerke Musterstadt", Date: "2024-11-12", Category: "electricity", Gross: "1012.46", Number: "RE-2024-0815", IBAN: "DE02120300000000202051", Tags: []string{"Haus"},
		Pages: []string{"Stadtwerke Musterstadt\nJahresabrechnung Strom\nRechnungsnummer RE-2024-0815\nVerbrauch 3.150 kWh\nRechnungsbetrag 1.012,46 €\nIBAN DE02 1203 0000 0000 2020 51", "Ihr neuer Abschlag beträgt 89,90 € im Monat. Der Zählerstand wurde abgelesen."}},
	"strom25": {Title: "Stromrechnung 2025", From: "Stadtwerke Musterstadt", Date: "2025-11-10", Category: "electricity", Gross: "1100.20", Number: "RE-2025-1177",
		Pages: []string{"Stadtwerke Musterstadt\nJahresabrechnung Strom\nRechnungsnummer RE-2025-1177\nVerbrauch 3.300 kWh\nRechnungsbetrag 1.100,20 €", "Ihr neuer Abschlag beträgt 95,00 € im Monat."}},
	"gas":       {Title: "Gasabrechnung", From: "Erdgas Nord GmbH", Date: "2025-02-03", Category: "heating", Gross: "1890.00", Pages: []string{"Ihre Heizkosten im Jahr 2024. Erdgas 18.000 kWh. Zu zahlen 1.890,00 €."}},
	"wasser":    {Title: "Wassergebühren", From: "Zweckverband Musterland", Date: "2025-01-20", Category: "water", Gross: "312.55", Pages: []string{"Gebührenbescheid für Trinkwasser und Abwasser, 312,55 €."}},
	"handy":     {Title: "Mobilfunkvertrag", From: "Funkel Mobil", Date: "2024-05-02", Category: "telecom", Tags: []string{"Vertrag"}, Pages: []string{"Ihr Vertrag für das Handy hat eine Laufzeit von 24 Monaten. Es gilt eine Kündigungsfrist von drei Monaten.", "Monatlicher Preis 19,99 €."}},
	"internet":  {Title: "Rechnung Glasfaser", From: "Netzwerk Süd", Date: "2025-06-01", Category: "telecom", Gross: "44.95", Number: "77120034", Pages: []string{"Rechnung für Ihren Internetanschluss, 44,95 €. Kundennummer 123 456 789."}},
	"haftpflic": {Title: "Haftpflichtversicherung", From: "Allsicher Versicherung AG", Date: "2025-01-02", Category: "insurance", Gross: "68.50", Pages: []string{"Versicherungsschein zur Privathaftpflicht. Jahresbeitrag 68,50 €. Versicherungsnummer HV 4455-6677."}},
	"kfz":       {Title: "KFZ-Versicherung Beitragsrechnung", From: "Allsicher Versicherung AG", Date: "2025-12-01", Category: "insurance", Gross: "534.10", Pages: []string{"Beitrag für Ihr Auto, Kennzeichen MU-AB 123. Zahlbar bis zum 31.12.2025: 534,10 €."}},
	"miete":     {Title: "Mietvertrag Gartenstraße 5", From: "Hausverwaltung Grün", Date: "2019-08-01", Category: "housing", Tags: []string{"Vertrag", "Haus"}, Pages: []string{"Mietvertrag über Wohnraum in der Gartenstraße 5. Kaltmiete 890,00 €.", "Der Mieter hinterlegt eine Kaution von drei Monatsmieten."}},
	"nebenk":    {Title: "Nebenkostenabrechnung 2024", From: "Hausverwaltung Grün", Date: "2025-07-15", Category: "housing", Gross: "143.20", Pages: []string{"Abrechnung der Betriebskosten für das Jahr 2024. Nachzahlung 143,20 €."}},
	"klempner":  {Title: "Rohrbruch im Bad", From: "Sanitär Müller", Date: "2025-03-18", Category: "craftsmen", Gross: "420.00", Pages: []string{"Reparatur der Wasserleitung. Arbeitszeit 3 Stunden, Material. Gesamt 420,00 €."}},
	"maler":     {Title: "Malerarbeiten Flur", From: "Malerbetrieb Größe & Söhne", Date: "2024-09-09", Category: "craftsmen", Gross: "1250.00", Pages: []string{"Rechnung über Streichen von Flur und Treppenhaus. 1.250,00 €."}},
	"zahn":      {Title: "Zahnarztrechnung", From: "Praxis Dr. Weiß", Date: "2025-04-22", Category: "health", Gross: "89.90", Pages: []string{"Professionelle Zahnreinigung, 89,90 €."}},
	"befund":    {Title: "Laborbefund", From: "Labor Mitte", Date: "2025-04-30", Category: "health", Pages: []string{"Blutbild ohne Auffälligkeiten. Vitamin D zu niedrig."}},
	"steuer":    {Title: "Einkommensteuerbescheid 2024", From: "Finanzamt Musterstadt", Date: "2025-08-05", Category: "tax", Pages: []string{"Bescheid über Einkommensteuer. Es ergibt sich eine Erstattung von 731,00 €."}},
	"wasch":     {Title: "Waschmaschine", From: "Elektro Blitz", Date: "2023-10-10", Category: "shopping", Gross: "649.00", Tags: []string{"Garantie"}, Pages: []string{"Kaufbeleg Waschmaschine WM 9000. Garantie bis 10.10.2028."}},
	"kita":      {Title: "Kitagebühren", From: "Stadt Musterstadt", Date: "2025-09-01", Category: "other", Pages: []string{"Festsetzung der Elternbeiträge für die Betreuung Ihres Kindes im Kindergarten."}},
	"zeugnis":   {Title: "Halbjahreszeugnis", From: "Grundschule am Park", Date: "2025-01-31", Category: "other", Pages: []string{"Zeugnis der Klasse 3b. Deutsch gut, Mathematik sehr gut."}},
	"lohn":      {Title: "Gehaltsabrechnung Oktober", From: "Beispiel AG", Date: "2025-10-28", Category: "other", Pages: []string{"Entgeltabrechnung. Brutto 4.200,00 €, Auszahlung 2.711,83 €."}},
	"kuendig":   {Title: "Kündigungsbestätigung Fitnessstudio", From: "Muskelkater GmbH", Date: "2024-12-20", Category: "other", Pages: []string{"Wir bestätigen die Kündigung Ihrer Mitgliedschaft zum 31.03.2025."}},
	"travel":    {Title: "Travel insurance policy", From: "Safe Trip Ltd", Lang: "en", Date: "2025-05-14", Category: "insurance", Gross: "59.00", Pages: []string{"This policy covers medical expenses abroad and cancelled flights. Premium EUR 59.00."}},
	"laptop":    {Title: "Invoice laptop repair", From: "Fixit Limited", Lang: "en", Date: "2025-02-11", Category: "craftsmen", Gross: "180.00", Number: "INV-7741", Pages: []string{"Invoice INV-7741. Screen replaced, two hours of labour. Amount due EUR 180.00."}},
	"rent":      {Title: "Tenancy agreement London", From: "Green Lettings", Lang: "en", Date: "2016-03-01", Category: "housing", Pages: []string{"The tenant pays a deposit of six weeks rent. Notice period is two months."}},
}

// queries say what a person would type and what should come up, best first.
var queries = []struct {
	q    string
	want string
}{
	{"Stromrechnung", "strom25 strom24"}, {"Strom", "strom25 strom24"}, {"Stromrechnungen", "strom25 strom24"},
	{"Stromrechnung 2024", "strom24"}, {"Strom letztes Jahr", "strom25"}, {"electricity bill", "strom25 strom24"},
	{"Strom Abschlag 89,90", "strom24"}, {"89,90", "zahn strom24"}, {"89.90 €", "zahn strom24"}, {"1.012,46", "strom24"}, {"1012,46 Euro", "strom24"}, {"1,100.20", "strom25"},
	{"RE-2024-0815", "strom24"}, {"RE 2024 0815", "strom24"}, {"0815", "strom24"}, {"INV-7741", "laptop"}, {"77120034", "internet"},
	{"123456789", "internet"}, {"DE02 1203 0000 0000 2020 51", "strom24"}, {"DE02120300000000202051", "strom24"},
	{`"drei Monaten"`, "handy"}, {`"Kaltmiete 890,00 €"`, "miete"}, {`„sehr gut“`, "zeugnis"},
	{"Versicherung", "haftpflic kfz"}, {"Autoversicherung", "kfz"}, {"KFZ Versicherung", "kfz"}, {"Vertrag Handy", "handy"}, {"Handyvertrag", "handy"},
	{"Kündigungsfrist", "handy"}, {"Fitnessstudio", "kuendig"}, {"Kuendigung", "kuendig"}, {"Gartenstrasse", "miete"}, {"Gartenstraße", "miete"},
	{"Mueller", "klempner"}, {"Müller Rechnung", "klempner"}, {"Groesse", "maler"}, {"Maler", "maler"}, {"Zahnarzt", "zahn"}, {"Zahnartz", "zahn"},
	{"Steuerbescheid 2024", "steuer"}, {"Einkommensteuer", "steuer"}, {"Finanzamt", "steuer"}, {"Waschmaschine Garantie", "wasch"}, {"Kaution", "miete"},
	{"Betriebskosten 2024", "nebenk"}, {"Nebenkosten", "nebenk"}, {"Heizung", "gas"}, {"Kindergarten", "kita"}, {"Zeugnis", "zeugnis"}, {"Gehalt Oktober", "lohn"},
	{"Reparatur Wasserleitung", "klempner"}, {"repair", "laptop"}, {"travel insurance", "travel"}, {"deposit rent", "rent"}, {"cancelled flight", "travel"},
	{"Stadtwreke", "strom25 strom24"}, {"Blutbild", "befund"}, {"Bescheid", "steuer wasser"}, {"Rechnung Juni 2025", "internet"},
}

// TestRelevance measures the ranking. The limits are a little below the values
// of 2026-12-26, so that a change for the worse does not go unnoticed:
//
//	              first right   MRR     recall@5   nDCG@10
//	with vectors  0.983         0.989   1.000      0.992
//	words only    0.966         0.966   0.966      0.966
//
// The vectors are those of the fake, hashed words and topics. They say nothing
// about how well the real model or minSimilarity work.
func TestRelevance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		vectors                 bool
		first, mrr, recall, dcg float64
	}{
		{"with vectors", true, 0.94, 0.96, 0.98, 0.96},
		{"words only", false, 0.93, 0.94, 0.95, 0.94},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := searchtest.New(t, func(c *config.Config) {
				if !tc.vectors {
					c.HetznerAPIKey = ""
				}
			})
			search.SetNow(w.App, time.Date(2026, 3, 18, 12, 0, 0, 0, time.UTC))
			search.SetPatience(w.App, 20*time.Second)
			anna := w.User("Anna")
			ids := fill(w, anna)
			var first, mrr, recall, dcg float64
			for _, q := range queries {
				want := strings.Fields(q.want)
				w.Exec(`delete from search_usage`) // more than a person may ask in a minute
				r, err := w.App.Services.Searcher().Search(w.Context(anna), model.SearchRequest{Query: q.q, Limit: 10})
				if err != nil {
					t.Fatalf("%s: %v", q.q, err)
				}
				if r.Degraded == tc.vectors && len(r.Items) > 0 && !strings.ContainsAny(q.q, "0123456789\"„") {
					t.Fatalf("%s: degraded %v", q.q, r.Degraded)
				}
				got := make([]string, len(r.Items))
				for i, h := range r.Items {
					got[i] = ids[h.Document.ID]
				}
				gain, ideal, found := 0.0, 0.0, 0
				at := 0
				for i, g := range got {
					if slices.Contains(want, g) {
						gain += 1 / math.Log2(float64(i+2))
						if at == 0 {
							at = i + 1
						}
						if i < 5 {
							found++
						}
					}
				}
				for i := range want {
					ideal += 1 / math.Log2(float64(i+2))
				}
				if at == 1 {
					first++
				} else {
					t.Logf("%q: want %s, got %s", q.q, q.want, strings.Join(got[:min(5, len(got))], " "))
				}
				if at > 0 {
					mrr += 1 / float64(at)
				}
				recall += float64(found) / float64(len(want))
				dcg += gain / ideal
			}
			n := float64(len(queries))
			first, mrr, recall, dcg = first/n, mrr/n, recall/n, dcg/n
			t.Logf("%d documents, %d queries: first right %.3f, MRR %.3f, recall@5 %.3f, nDCG@10 %.3f", len(archive), len(queries), first, mrr, recall, dcg)
			if first < tc.first || mrr < tc.mrr || recall < tc.recall || dcg < tc.dcg {
				t.Errorf("the ranking got worse, want at least %.2f, %.2f, %.2f, %.2f", tc.first, tc.mrr, tc.recall, tc.dcg)
			}
		})
	}
}

func fill(w *searchtest.World, p dbtest.Person) map[model.ID]string {
	ids := map[model.ID]string{}
	for key, d := range archive {
		ids[w.Add(p.Tenant, d)] = key
	}
	return ids
}
