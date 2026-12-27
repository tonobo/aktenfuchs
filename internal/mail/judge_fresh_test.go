package mail

import (
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
)

// TestFreshMails asks the real provider, in a pace below its limit. The answers
// differ from run to run.
func TestFreshMails(t *testing.T) {
	if os.Getenv("AKTENFUCHS_MODELS") != "1" {
		t.Skip("asks the real provider")
	}
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{ai.Register}, Config: func(c *config.Config) {
		c.HetznerURL, c.HetznerAPIKey = "https://inference.hetzner.com/v1", os.Getenv("HETZNER_API_KEY")
		c.ModelSort, c.EffortSort = "Qwen/Qwen4-35B-A3B", "none"
	}})
	anna := s.User("Anna")
	var mu sync.Mutex
	var missed, extra []string
	var wg sync.WaitGroup
	for part := range slices.Chunk(freshMails, (len(freshMails)+judgeAtOnce-1)/judgeAtOnce) {
		wg.Go(func() {
			for _, m := range part {
				if err := lists.wait(t.Context(), listsEvery(100)); err != nil {
					t.Error(err)
					return
				}
				q := question{Sender: m.from + " <x@example.org>", Subject: m.subject, Files: []string{}, text: m.text}
				if m.files != "" {
					q.Files = strings.Split(m.files, "|")
				}
				r, err := q.request(anna.Tenant, "")
				var got verdict
				if err == nil {
					_, err = s.App.Services.AI().Extract(s.AsTenant(anna.Tenant), r, &got)
				}
				keep := got.Kind != "nothing" && got.Kind != "unsure"
				mu.Lock()
				switch {
				case err != nil:
					t.Errorf("%s: %v", m.subject, err)
				case m.keep && !keep:
					missed = append(missed, m.subject)
				case !m.keep && keep:
					extra = append(extra, m.subject)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	t.Logf("missed %q, too many %q", missed, extra)
	if len(missed) > 4 || len(extra) > 1 {
		t.Errorf("%d are missed and %d too many of %d", len(missed), len(extra), len(freshMails))
	}
}

// freshMails are from other parts of life than the cases above. They tell whether
// the question works in general, so do not fit it to them.
var freshMails = []struct {
	from, subject, files, text string
	keep                       bool
}{
	{"Tierklinik Beispiel", "Unterlagen zu Bello", "Laborwerte_Bello.pdf", "Guten Tag, wie besprochen die Werte.", true},
	{"Musikschule Test", "Anmeldung Geigenunterricht", "", "Wir bestätigen die Anmeldung ab September. Die Gebühr beträgt 62 Euro im Monat, kündbar zum Halbjahr.", true},
	{"Notariat Muster", "Entwurf", "Entwurf_UR_301.pdf", "Bitte prüfen Sie den Entwurf bis zum Termin.", true},
	{"Kita Sonnenschein", "Elternabend am Dienstag", "", "Wir freuen uns auf Sie. Bitte bringen Sie Hausschuhe mit.", false},
	{"Finanzamt Beispiel", "Nachricht zu Ihrer Steuernummer", "", "Zu Ihrem Einspruch vom 4.3. fehlt uns noch der Nachweis der Fahrtkosten. Bitte reichen Sie ihn bis 30.4. nach.", true},
	{"Streaming Eins", "Neue Folgen warten auf dich", "", "Deine Lieblingsserie geht weiter.", false},
	{"Hotel Seeblick", "Reservation confirmed", "", "Dear guest, your room is booked from 3 to 5 May. Total 240 EUR, paid by card.", true},
	{"Garage Smith", "Your car", "MOT_certificate.pdf", "All done, certificate attached. Cheers", true},
	{"Bibliothek Beispiel", "Ihre Medien sind morgen fällig", "", "Bitte denken Sie an die Rückgabe.", false},
	{"Airline Test", "Check-in is open", "", "Check in now and choose your seat.", false},
	{"Airline Test", "Refund processed", "", "We have refunded 189.00 EUR to your card for the cancelled flight.", true},
	{"Rentenversicherung Beispiel", "Ihre Renteninformation", "Renteninformation.pdf", "Anbei Ihre jährliche Information.", true},
	{"Vermieterin Beate", "Schlüssel", "", "Hallo, ich bin am Samstag ab 10 Uhr da. LG Beate", false},
	{"Schornsteinfeger Test", "Feuerstättenbescheid", "scan_0007.pdf", "", true},
	{"Paketshop", "Abholcode 4471", "", "Ihre Sendung liegt bereit.", false},
	{"Fahrschule Blitz", "Ausbildungsvertrag", "fahrschule_unterschrieben.jpg", "Hier das Foto vom unterschriebenen Vertrag", true},
	{"Webshop Lampe", "Wo bleibt deine Bewertung?", "", "Erzähl anderen von deiner Lampe.", false},
	{"Bernd Beispiel", "Re: Umzug", "", "Ich bring den Transporter mit, du zahlst die Pizza.", false},
	{"Bernd Beispiel", "Untermiete", "Untermietvertrag_unterschrieben.pdf", "Hi, hier zurück mit Unterschrift.", true},
	{"Energieberater Test", "Ergebnis der Begehung", "Bericht_Begehung.docx", "Den Bericht finden Sie im Anhang.", true},
	{"Handyshop", "Garantieverlängerung für alle Geräte", "Infoblatt.pdf", "Sichern Sie sich jetzt den Rundumschutz.", false},
	{"Bank Muster", "Ihre Kontonummer ändert sich", "", "Ab 1.7. lautet Ihre neue IBAN DE00 1234. Der Vertrag bleibt sonst gleich.", true},
	{"Bank Muster", "Neue App", "", "Banking wird noch einfacher.", false},
	{"Gericht Beispiel", "Terminsladung", "Ladung.pdf", "In der Sache 4 C 12/26", true},
	{"Zeitung Morgen", "Ihr Abo läuft weiter", "", "Ihr Probeabo geht zum 1.5. in ein Jahresabo zu 29,90 Euro im Monat über.", true},
	{"Forum Garten", "Neue Antwort: Vertrag mit Gärtner?", "", "Jemand hat auf dein Thema geantwortet.", false},
	{"Apotheke Test", "Quittung", "", "Vielen Dank. Betrag 14,95 Euro, bar bezahlt, Beleg 5521.", true},
	{"Spendenverein", "Zuwendungsbestätigung 2025", "Bestaetigung_2025.pdf", "Danke für Ihre Hilfe!", true},
	{"Spendenverein", "Helfen Sie jetzt", "", "Mit 30 Euro schenken Sie Hoffnung.", false},
	{"Software Demo", "Your trial ends soon", "", "Upgrade now to keep your projects.", false},
	{"Software Demo", "Licence key", "", "Thank you for your purchase (49 USD). Your licence key: ABCD-1234", true},
	{"Uni Beispiel", "Immatrikulationsbescheinigung", "", "Ihre Bescheinigung steht im Portal zum Herunterladen bereit.", true},
	{"Abwesenheit", "Automatische Antwort: Rechnung 12", "", "Ich bin bis Montag nicht im Büro.", false},
	{"Kurier Express", "Zustellung verzögert sich", "", "Ihre Sendung kommt einen Tag später.", false},
	{"Tischler Holz", "Küche", "", "Guten Tag, für die Arbeitsplatte mit Einbau würde ich 1.150 Euro nehmen, Termin Ende Mai. Passt das?", true},
	{"Sicherheit Konto", "Ihr Paket wurde beschlagnahmt", "zoll.zip", "Zahlen Sie sofort 2 Euro unter diesem Link.", false},
}
