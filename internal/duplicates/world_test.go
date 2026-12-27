package duplicates

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"aktenfuchs/internal/model"
)

// Invented letters for the tests, and a scanner that reads them badly.

var sentences = strings.Split(strings.TrimSpace(`
vielen Dank für Ihr Vertrauen in unser Unternehmen.
Bitte überweisen Sie den offenen Betrag auf das unten genannte Konto.
Der Betrag wird in den nächsten Tagen von Ihrem Konto abgebucht.
Bei Rückfragen steht Ihnen unser Kundendienst gerne zur Verfügung.
Ihren aktuellen Verbrauch finden Sie auf der folgenden Seite.
Die Lieferung erfolgt frei Haus an die angegebene Anschrift.
Bitte geben Sie bei allen Zahlungen Ihre Kundennummer an.
Einwände gegen diese Abrechnung richten Sie bitte schriftlich an uns.
Der Grundpreis enthält alle Leistungen für Wartung und Betrieb der Anlage.
Unsere Geschäftszeiten finden Sie auf der Internetseite.
Die gelieferte Ware bleibt bis zur vollständigen Bezahlung unser Eigentum.
Wir möchten Sie über Änderungen in unserem Leistungsangebot informieren.
Der Versicherungsschutz besteht unverändert fort, solange die Beiträge bezahlt werden.
Mieter und Vermieter vereinbaren die Übergabe der Wohnung in ordentlichem Zustand.
Schönheitsreparaturen übernimmt der Mieter nach Maßgabe der folgenden Regelungen.
Das Halten von Haustieren bedarf der vorherigen Zustimmung des Vermieters.
Die Betriebskosten werden jährlich nach der Wohnfläche abgerechnet.
Der Arbeitnehmer verpflichtet sich zur Verschwiegenheit über betriebliche Vorgänge.
Reisekosten werden gegen Vorlage der Belege in voller Höhe erstattet.
Für Schäden durch unsachgemäße Behandlung wird keine Haftung übernommen.
Gerichtsstand ist der Sitz der Gesellschaft, soweit gesetzlich zulässig.
Mündliche Nebenabreden bestehen nicht und bedürfen der Schriftform.
Die Untersuchung ergab einen unauffälligen Befund, eine Kontrolle wird empfohlen.
Bitte bringen Sie zu Ihrem Termin die Versichertenkarte und frühere Unterlagen mit.
Die Teilnahme am Kurs ist verbindlich, eine Erstattung ist ausgeschlossen.
Wir bitten um Beachtung der beigefügten Hinweise zum Datenschutz.
Der Strom stammt zu einem großen Teil aus erneuerbaren Quellen der Region.
Ihre Zählerstände wurden durch Ablesung vor Ort ermittelt.
Der Beitrag dient der Finanzierung der gemeinsamen Aufgaben des Vereins.
Das Gerät wurde geprüft, gereinigt und mit neuen Dichtungen versehen.
Ersatzteile sind nach Rücksprache mit der Werkstatt kurzfristig lieferbar.
Die Garantie erlischt bei Eingriffen durch fremde Betriebe.
Alle Preise verstehen sich einschließlich der gesetzlichen Umsatzsteuer.
Der Bescheid ergeht unter dem Vorbehalt der Nachprüfung.
Gegen diesen Bescheid kann innerhalb eines Monats Widerspruch eingelegt werden.
Die Festsetzung beruht auf den von Ihnen übermittelten Angaben.
`), "\n")

var places = []string{"Ahornweg", "Birkenallee", "Quellgasse", "Lindenstraße", "Mühlenpfad", "Rosenhang", "Seeufer", "Tannenring"}

// sender writes the same words every month.
type sender struct {
	name, street, iban, phone string
	body                      []string
	customer                  int
	price                     float64
}

func newSender(r *rand.Rand, n int) sender {
	s := sender{name: fmt.Sprintf("%s %s", []string{"Stadtwerke", "Versicherung", "Praxis", "Verein", "Werkstatt", "Hausverwaltung", "Telefonie", "Buchhandel"}[n%8],
		[]string{"Fuchsbau", "Dachsheim", "Eulental", "Hasenberg", "Igelsdorf", "Rehwinkel", "Otterbach"}[n/8%7]),
		street: fmt.Sprintf("%s %d, %05d Musterstadt", places[r.IntN(len(places))], 1+r.IntN(90), 10000+r.IntN(80000)),
		iban:   fmt.Sprintf("DE%02d %04d %04d %04d %04d %02d", 10+r.IntN(80), r.IntN(10000), r.IntN(10000), r.IntN(10000), r.IntN(10000), r.IntN(100)),
		phone:  fmt.Sprintf("%05d/%06d", 1000+r.IntN(8000), r.IntN(1000000)), customer: 1000000 + r.IntN(8000000), price: 10 + float64(r.IntN(9000))/100}
	for _, i := range r.Perm(len(sentences))[:6+r.IntN(10)] {
		s.body = append(s.body, sentences[i])
	}
	return s
}

func euro(v float64) string { return strings.ReplaceAll(fmt.Sprintf("%.2f", v), ".", ",") }

// bill is that of one month. The same sender, month and extra give the same bill.
func (s sender) bill(month int, extra float64) []string {
	net := s.price + extra
	day := fmt.Sprintf("%02d.%02d.%d", 1+month%5, 1+month%12, 2015+month/12)
	return []string{fmt.Sprintf(`%s
%s
Telefon %s
Frau Anna Beispiel
Gartenweg 7
12345 Musterstadt
Rechnung Nr. R-%d-%05d
Kundennummer %d
Rechnungsdatum: %s
Sehr geehrte Frau Beispiel,
%s
Grundpreis 1 Monat %s EUR
Nettobetrag %s EUR
Umsatzsteuer 19 %% %s EUR
Rechnungsbetrag %s EUR
Mit freundlichen Grüßen
%s
IBAN %s
Seite 1 von 1`, s.name, s.street, s.phone, 2015+month/12, s.customer%1000*20+month, s.customer, day, strings.Join(s.body, "\n"),
		euro(net), euro(net), euro(net*0.19), euro(net*1.19), s.name, s.iban)}
}

// contract has long pages.
func contract(r *rand.Rand, n, pages int) (out []string) {
	for p := range pages {
		var b strings.Builder
		if p == 0 {
			fmt.Fprintf(&b, "Mietvertrag Nr. MV-%05d\nzwischen Hausverwaltung Rehwinkel und Anna Beispiel\nvom %02d.%02d.%d\n", n, 1+n%28, 1+n%12, 2000+n%25)
		}
		for i, k := range r.Perm(len(sentences))[:18] {
			fmt.Fprintf(&b, "§ %d.%d %s\n", p+1, i+1, sentences[k])
		}
		fmt.Fprintf(&b, "Seite %d von %d", p+1, pages)
		out = append(out, b.String())
	}
	return out
}

var confused = map[rune]string{'o': "0", '0': "O", 'l': "1I", '1': "lI", 'i': "l", 'I': "l", 's': "5", '5': "S", 'S': "5", 'B': "8", '8': "B", 'e': "c", 'c': "e", 'n': "u", 'u': "n",
	'ü': "u", 'ä': "a", 'ö': "o", 'ß': "B", 'h': "b", 'b': "h", 't': "f", 'f': "t", 'Z': "2", '2': "Z"}

// scan reads a text with that share of wrong characters. Most of them look alike.
func scan(r *rand.Rand, texts []string, rate float64) []string {
	out := make([]string, len(texts))
	for i, s := range texts {
		var b strings.Builder
		for _, c := range s {
			if r.Float64() >= rate {
				b.WriteRune(c)
				continue
			}
			like := []rune(confused[c])
			switch x := r.Float64(); {
			case x < 0.7 && len(like) > 0:
				b.WriteRune(like[r.IntN(len(like))])
			case x < 0.8: // lost
			case x < 0.88 && c != '\n':
				b.WriteRune(c)
				b.WriteRune(' ')
			case x < 0.92:
				b.WriteRune(c)
				b.WriteString([]string{".", "'", ",", "~"}[r.IntN(4)])
			case c >= '0' && c <= '9':
				b.WriteRune(rune('0' + r.IntN(10)))
			case c > ' ' && c != '|':
				b.WriteRune(rune('a' + r.IntN(26)))
			default:
				b.WriteRune(c)
			}
		}
		out[i] = b.String()
	}
	return out
}

func random(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 7)) }

func doc(texts []string) Doc { return Doc{ID: model.NewID(), Pages: len(texts), Texts: texts} }
