package demo

import (
	"fmt"
	"strings"
	"time"

	"aktenfuchs/internal/model"
)

// The people. All names, companies, addresses and numbers are invented.
const (
	password    = "aktenfuchs-demo"
	watchFolder = "scanner"

	mara   = "Mara Winterfeld"
	jannis = "Jannis Winterfeld"
	lotte  = "Lotte Winterfeld"
	emil   = "Emil Winterfeld"
	studio = "Keramikwerkstatt Winterfeld"
	couple = "Eltern"

	mailInvoices = "rechnungen@post.winterfeld.example"
	mailPrivate  = "privat@post.winterfeld.example"

	tagHome     = "Haushalt"
	tagContract = "Vertrag"
	tagWarranty = "Garantie"
	tagTravel   = "Reise"
	tagSchool   = "Schule"
	tagMaterial = "Material"
	tagCar      = "Auto"
)

// SecretWord is in the document that must never reach an AI provider.
const SecretWord = "Quittengelee"

var (
	logins     = []Login{{mara, "mara@winterfeld.example"}, {jannis, "jannis@winterfeld.example"}}
	home       = []string{"Lindenhof 7", "04999 Lindental"}
	monthNames = []string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"}
)

// arrival is a document on its way in.
type arrival struct {
	key   string // for the steps after it, see seeder.arrange
	owner string // tenant
	by    string // who brings it
	name  string // of the file
	file  func(s *seeder) ([]byte, error)
	age   int // days since it was added
	via   model.SourceKind
	none  bool // without AI

	filed bool
	title string // set by a person
	topic string // key of the category, set by a person
	tags  []string
}

func printed(l letter) func(*seeder) ([]byte, error) {
	return func(*seeder) ([]byte, error) { return l.pdf(), nil }
}

// scan is a letter without a text layer. The fake OCR knows what it says.
func scan(l letter) func(*seeder) ([]byte, error) {
	return func(s *seeder) ([]byte, error) { return s.scanned(l.text(68)) }
}

func german(t time.Time) string { return t.Format("02.01.2006") }

func euro(cents int) string {
	s := fmt.Sprintf("%d,%02d", cents/100, cents%100)
	if i := strings.Index(s, ","); i > 3 {
		s = s[:i-3] + "." + s[i-3:]
	}
	return s + " €"
}

// iban makes a valid number for a bank that does not exist.
func iban(account int) string {
	bban := fmt.Sprintf("99999999%010d", account)
	rest := 0
	for _, c := range bban + "131400" { // DE00
		rest = (rest*10 + int(c-'0')) % 97
	}
	s := fmt.Sprintf("DE%02d%s", 98-rest, bban)
	var groups []string
	for ; len(s) > 4; s = s[4:] {
		groups = append(groups, s[:4])
	}
	return strings.Join(append(groups, s), " ")
}

// Colors of letterheads.
const (
	green = "0.13 0.42 0.33"
	blue  = "0.14 0.33 0.55"
	red   = "0.66 0.2 0.16"
	brown = "0.45 0.3 0.18"
	plum  = "0.42 0.25 0.5"
	slate = "0.25 0.3 0.36"
)

func to(names ...string) []string { return append(names, home...) }

// family returns the documents. Later ones are newer among those of the same
// day.
func family(today time.Time) []arrival {
	day := func(n int) time.Time { return today.AddDate(0, 0, n) }
	since := func(t time.Time) int { return max(0, int(today.Sub(t).Hours()/24)) }
	year := today.Year()

	power := func(date time.Time, period, kwh, cents int, note string) letter {
		tax := cents - cents*100/119
		return letter{
			from: "Stadtwerke Lindental GmbH", addr: "Am Wehr 3 · 04999 Lindental · service@stadtwerke-lindental.example", color: green, to: to(mara),
			info:    []string{"Rechnungsnummer: SL-" + date.Format("2006") + "-20417", "Kundennummer: 7720481", "Rechnungsdatum: " + german(date)},
			subject: fmt.Sprintf("Ihre Stromrechnung %d", period),
			body: []string{"Guten Tag Mara Winterfeld,",
				fmt.Sprintf("vielen Dank, dass Sie Ökostrom aus Lindental beziehen. Im Jahr %d haben Sie %d kWh Strom verbraucht.", period, kwh)},
			rows:  [][2]string{{fmt.Sprintf("Arbeitspreis %d kWh", kwh), euro(cents - tax - 14400)}, {"Grundpreis 12 Monate", euro(14400)}, {"Umsatzsteuer 19 %", euro(tax)}},
			total: [2]string{"Rechnungsbetrag", euro(cents)},
			after: []string{note}, foot: "Stadtwerke Lindental GmbH · Am Wehr 3 · 04999 Lindental",
		}
	}
	internet := func(date time.Time) letter {
		return letter{
			from: "Glasfaser Lindental GmbH", addr: "Kabelweg 12 · 04999 Lindental", color: blue, to: to(mara),
			info:    []string{"Rechnungsnummer: GL" + date.Format("200601") + "-318", "Kundennummer: 318-0042", "Rechnungsdatum: " + german(date)},
			subject: "Ihr Internetanschluss im " + monthNames[date.Month()-1] + " " + date.Format("2006"),
			body:    []string{"Guten Tag Mara Winterfeld,", "für Ihren Glasfaseranschluss mit 500 Mbit/s berechnen wir:"},
			rows:    [][2]string{{"Internet 500, Grundgebühr", euro(3773)}, {"Umsatzsteuer 19 %", euro(717)}},
			total:   [2]string{"Rechnungsbetrag", euro(4490)},
			after:   []string{"Wir ziehen den Betrag in den nächsten Tagen von Ihrem Konto ein."}, foot: "Glasfaser Lindental GmbH · Kabelweg 12 · 04999 Lindental",
		}
	}

	// Costs more in winter, so that the statistics have something to show.
	heat := [12]int{23140, 21580, 17820, 12450, 7830, 5210, 4960, 5080, 7240, 11890, 16730, 20480}
	heating := func(date time.Time) letter {
		net := heat[date.Month()-1]
		return letter{
			from: "Fernwärme Lindental GmbH", addr: "Kesselweg 4 · 04999 Lindental", color: brown, to: to(mara),
			info:    []string{"Rechnungsnummer: FW" + date.Format("200601") + "-77", "Kundennummer: 77-1180", "Rechnungsdatum: " + german(date)},
			subject: "Ihre Heizung im " + monthNames[date.Month()-1] + " " + date.Format("2006"),
			body:    []string{"Guten Tag Mara Winterfeld,", "für die Heizung Ihrer Wohnung berechnen wir:"},
			rows:    [][2]string{{"Fernwärme", euro(net)}, {"Umsatzsteuer 7 %", euro((net*7 + 50) / 100)}},
			total:   [2]string{"Rechnungsbetrag", euro(net + (net*7+50)/100)},
			after:   []string{"Wir ziehen den Betrag in den nächsten Tagen von Ihrem Konto ein."}, foot: "Fernwärme Lindental GmbH · Kesselweg 4 · 04999 Lindental",
		}
	}

	lastYear := time.Date(year-1, 3, 14, 0, 0, 0, 0, time.Local)
	thisPower := day(-24)
	list := []arrival{
		{key: "washer", owner: mara, by: mara, name: "waschmaschine.pdf", age: 704, via: model.SourceUpload, filed: true, title: "Waschmaschine Aquilo 8", tags: []string{tagWarranty},
			file: printed(letter{
				from: "Elektrohaus Brandt GmbH", addr: "Marktplatz 4 · 04999 Lindental", color: red, to: to(mara),
				info: []string{"Rechnungsnummer: EB-88213", "Rechnungsdatum: " + german(day(-704))}, subject: "Rechnung zu Ihrer Bestellung",
				body: []string{"Guten Tag Mara Winterfeld,", "vielen Dank für Ihren Einkauf. Bitte bewahren Sie diese Rechnung auf, sie ist Ihr Garantiebeleg."},
				rows: [][2]string{{"Waschmaschine Aquilo 8, Seriennummer AQ8-55190", euro(54538)}, {"Umsatzsteuer 19 %", euro(10362)}}, total: [2]string{"Gesamtbetrag", euro(64900)},
				after: []string{"Garantie bis " + german(day(27)) + ". Der Betrag wurde mit Karte bezahlt."}, foot: "Elektrohaus Brandt GmbH · Marktplatz 4 · 04999 Lindental",
			})},
		{key: "power-last", owner: mara, by: mara, name: "strom-vorjahr.pdf", age: since(lastYear), via: model.SourceUpload, filed: true, title: fmt.Sprintf("Stromrechnung %d", year-2), tags: []string{tagHome},
			file: printed(power(lastYear, year-2, 3120, 108420, "Der Betrag wird von Ihrem Konto abgebucht."))},
		{key: "rent", owner: mara, by: mara, name: "mietvertrag-lindenhof.pdf", age: 340, via: model.SourceUpload, filed: true, title: "Mietvertrag Lindenhof 7", tags: []string{tagContract},
			file: printed(letter{
				from: "Hausverwaltung Lindenhof GmbH", addr: "Lindenhof 1 · 04999 Lindental", color: brown, to: to(mara, jannis),
				info: []string{"Vertragsnummer: LH-7-2", "Datum: " + german(day(-1100))}, subject: "Mietvertrag für die Wohnung Lindenhof 7, 2. Etage",
				body: []string{
					"Zwischen der Hausverwaltung Lindenhof GmbH als Vermieterin und Mara Winterfeld und Jannis Winterfeld als Mietern wird dieser Mietvertrag geschlossen.",
					"§ 1 Mietsache", "Vermietet wird die Wohnung im 2. Obergeschoss mit vier Zimmern, Küche, Bad, Balkon und einem Kellerraum. Die Wohnfläche beträgt 96 Quadratmeter.",
					"§ 2 Miete", "Die Kaltmiete beträgt monatlich 890,00 €. Dazu kommen Vorauszahlungen auf die Nebenkosten von 210,00 € im Monat. Die Miete ist am dritten Werktag eines Monats zu überweisen.",
					"§ 3 Kaution", "Die Mieter zahlen eine Kaution von drei Kaltmieten. Sie wird verzinst angelegt.",
					"\f§ 4 Haustiere", "Kleintiere sind erlaubt. Für einen Hund ist die Zustimmung der Vermieterin nötig.",
					"§ 5 Schönheitsreparaturen", "Kleine Reparaturen bis 80,00 € im Einzelfall tragen die Mieter, höchstens 240,00 € im Jahr.",
					"§ 6 Garten", "Der Garten hinter dem Haus darf von allen Parteien genutzt werden. Gegrillt werden darf bis 22 Uhr.",
					"\f§ 7 Kündigung", "Die Mieter können den Vertrag mit einer Kündigungsfrist von 3 Monaten zum Monatsende kündigen. Die Kündigung braucht die Schriftform und die Unterschrift beider Mieter.",
					"§ 8 Schlüssel", "Übergeben wurden vier Hausschlüssel, vier Wohnungsschlüssel und zwei Briefkastenschlüssel.",
				}, foot: "Hausverwaltung Lindenhof GmbH · Lindenhof 1 · 04999 Lindental",
			})},
		{key: "gym", owner: mara, by: mara, name: "kraftwerk-nord.pdf", age: 250, via: model.SourceUpload, filed: true, title: "Vertrag Fitnessstudio Kraftwerk Nord", tags: []string{tagContract},
			file: printed(letter{
				from: "Kraftwerk Nord Fitness GmbH", addr: "Turbinenstraße 9 · 04999 Lindental", color: slate, to: to(mara),
				info: []string{"Vertragsnummer: KN-20931", "Datum: " + german(day(-250))}, subject: "Mitgliedsvertrag",
				body: []string{"Guten Tag Mara Winterfeld,", "willkommen im Kraftwerk Nord. Mit diesem Vertrag nutzen Sie alle Geräte, die Kurse und die Sauna.",
					"§ 1 Beitrag", "Der Beitrag von 39,90 € wird monatlich eingezogen.",
					"\f§ 2 Laufzeit und Kündigung", "Vertragsende ist der " + german(day(75)) + ". Der Vertrag verlängert sich danach auf unbestimmte Zeit.",
					"Im Kraftwerk Nord beträgt die Kündigungsfrist 1 Monat zum Ende der Laufzeit. Es genügt eine Nachricht an kuendigung@kraftwerk-nord.example."},
				foot: "Kraftwerk Nord Fitness GmbH · Turbinenstraße 9 · 04999 Lindental",
			})},
		{key: "lab", owner: mara, by: mara, name: "laborbefund.pdf", age: 60, via: model.SourceUpload, none: true, filed: true, title: "Laborbefund Praxis Quittenbaum",
			file: printed(letter{
				from: "Praxis Dr. Quittenbaum", addr: "Rosengasse 2 · 04999 Lindental", color: plum, to: to(mara),
				info: []string{"Datum: " + german(day(-61))}, subject: "Laborbefund",
				body: []string{"Guten Tag Mara Winterfeld,", "die Werte Ihrer Blutuntersuchung liegen im normalen Bereich. Nur der Vitamin-D-Wert ist mit 18 ng/ml etwas niedrig.",
					"Kennwort für die Auskunft am Telefon: " + SecretWord + "."},
				foot: "Praxis Dr. Quittenbaum · Rosengasse 2 · 04999 Lindental",
			})},
		{key: "guesthouse", owner: mara, by: mara, name: "seaview-invoice.pdf", age: 118, via: model.SourceShareTarget, filed: true, tags: []string{tagTravel},
			file: printed(letter{
				from: "Seaview Guesthouse Ltd", addr: "4 Harbour Lane · Little Wickham", color: blue, to: []string{mara, home[0], home[1], "Germany"},
				info: []string{"Invoice number: SG-1180", "Invoice date: " + day(-119).Format("2 January 2006")}, subject: "Invoice for your stay",
				body: []string{"Dear Mara Winterfeld,", "Thank you for staying with us. We hope you enjoyed the sea and the breakfast."},
				rows: [][2]string{{"4 nights, family room", "£392.00"}, {"Breakfast", "£64.00"}}, total: [2]string{"Total due", "£456.00"},
				after: []string{"The amount was paid by card. We look forward to seeing you again."}, foot: "Seaview Guesthouse Ltd · 4 Harbour Lane · Little Wickham",
			})},
		{key: "power-now", owner: mara, by: mara, name: "stromrechnung.pdf", age: 22, via: model.SourceUpload, filed: true, title: fmt.Sprintf("Stromrechnung %d", thisPower.Year()-1), tags: []string{tagHome},
			file: printed(power(thisPower, thisPower.Year()-1, 3265, 113275, "Der Betrag wird von Ihrem Konto abgebucht. Ihr neuer Abschlag beträgt 95,00 € im Monat."))},
		{key: "plumber", owner: mara, by: mara, name: "bergmann-rechnung.pdf", age: 8, via: model.SourceUpload, filed: true, title: "Reparatur Thermostatventil", tags: []string{tagHome},
			file: printed(letter{
				from: "Bergmann Sanitär GmbH", addr: "Handwerkerhof 5 · 04999 Lindental", color: red, to: to(mara),
				info: []string{"Rechnungsnummer: 2210-B", "Rechnungsdatum: " + german(day(-9))}, subject: "Rechnung für die Reparatur vom " + german(day(-13)),
				body: []string{"Guten Tag Mara Winterfeld,", "für die Reparatur des Ventils im Bad berechnen wir Ihnen:"},
				rows: [][2]string{{"Monteur, 3,5 Stunden Arbeitszeit", euro(24150)}, {"Thermostatventil und Dichtungen", euro(8615)}, {"Umsatzsteuer 19 %", euro(6225)}}, total: [2]string{"Rechnungsbetrag", euro(38990)},
				after: []string{"Zahlbar bis " + german(day(4)) + " ohne Abzug auf das Konto " + iban(551200) + "."}, foot: "Bergmann Sanitär GmbH · Handwerkerhof 5 · 04999 Lindental",
			})},
		{key: "flyer", owner: mara, by: mara, name: "gartencenter.pdf", age: 40, via: model.SourceUpload,
			file: printed(letter{
				from: "Gartencenter Moosbach KG", addr: "Moosweg 1 · 04999 Lindental", color: green, to: to("An alle Haushalte"),
				info: []string{"Datum: " + german(day(-41))}, subject: "Blumenzwiebeln zum halben Preis",
				body: []string{"Liebe Gartenfreunde,", "nur in dieser Woche gibt es alle Blumenzwiebeln zum halben Preis."}, foot: "Gartencenter Moosbach KG",
			})},

		{key: "salary", owner: jannis, by: jannis, name: "gehalt.pdf", age: 26, via: model.SourceUpload, filed: true,
			file: printed(letter{
				from: "Holzbau Eschenbach GmbH", addr: "Sägewerk 8 · 04999 Lindental", color: brown, to: to(jannis),
				info: []string{"Personalnummer 118", "Datum: " + german(day(-27))}, subject: "Gehaltsabrechnung",
				rows: [][2]string{{"Bruttolohn", euro(385000)}, {"Steuern und Abgaben", "-" + euro(137210)}}, total: [2]string{"Auszahlung", euro(247790)},
				after: []string{"Die Auszahlung erfolgt zum Monatsende."}, foot: "Holzbau Eschenbach GmbH · Sägewerk 8 · 04999 Lindental",
			})},
		{key: "car", owner: jannis, by: jannis, name: "autoversicherung.pdf", age: 33, via: model.SourceUpload, filed: true, title: "Autoversicherung Familienkombi", tags: []string{tagCar},
			file: printed(letter{
				from: "Wagenschutz Versicherung AG", addr: "Radweg 77 · 04998 Großlinden", color: blue, to: to(jannis),
				info: []string{"Versicherungsnummer: WS-440-981", "Datum: " + german(day(-34))}, subject: "Versicherungsschein für Ihr Auto",
				body: []string{"Guten Tag Jannis Winterfeld,", "Ihr Auto ist bei uns mit Haftpflicht und Teilkasko versichert. Die Selbstbeteiligung beträgt 150,00 €."},
				rows: [][2]string{{"Haftpflicht", euro(28460)}, {"Teilkasko", euro(9380)}}, total: [2]string{"Jahresbeitrag", euro(37840)},
				after: []string{"Der Jahresbeitrag wird im Januar abgebucht."}, foot: "Wagenschutz Versicherung AG · Radweg 77 · 04998 Großlinden",
			})},
		{key: "holiday", owner: jannis, by: jannis, name: "ferienhof.pdf", age: 15, via: model.SourceUpload, filed: true, title: "Buchung Ferienhof Dünenblick", tags: []string{tagTravel},
			file: printed(letter{
				from: "Ferienhof Dünenblick GbR", addr: "Deichstraße 30 · 25999 Sandhörn", color: green, to: to(jannis),
				info: []string{"Datum: " + german(day(-16))}, subject: "Bestätigung Ihrer Buchung",
				body: []string{"Guten Tag Jannis Winterfeld,", "wir freuen uns auf Sie und Ihre Familie. Die Ferienwohnung Möwe ist für sieben Nächte für Sie reserviert.",
					"Bettwäsche und Handtücher sind enthalten. Den Schlüssel bekommen Sie im Hofladen."},
				rows: [][2]string{{"Ferienwohnung Möwe, 7 Nächte", euro(68600)}, {"Endreinigung", euro(6000)}}, total: [2]string{"Gesamtbetrag", euro(74600)},
				after: []string{"Sie können bis 14 Tage vor der Anreise kostenlos stornieren."}, foot: "Ferienhof Dünenblick GbR · Deichstraße 30 · 25999 Sandhörn",
			})},
		{key: "library", owner: jannis, by: jannis, name: "bibliothek.pdf", age: 1, via: model.SourceUpload,
			file: printed(letter{
				from: "Stadt Lindental", addr: "Stadtbibliothek · Rathausplatz 2 · 04999 Lindental", color: slate, to: to(jannis),
				info: []string{"Kundennummer: 55123", "Datum: " + german(day(-2))}, subject: "Mahnung: zwei Bücher sind überfällig",
				body:  []string{"Guten Tag Jannis Winterfeld,", "bitte geben Sie die Bücher „Dächer aus Holz“ und „Der kleine Dachs“ zurück."},
				total: [2]string{"Gesamtbetrag", euro(350)}, after: []string{"Zahlbar bis " + german(day(6)) + "."}, foot: "Stadt Lindental · Rathausplatz 2",
			})},

		{key: "report", owner: lotte, by: mara, name: "zeugnis-lotte.pdf", age: 160, via: model.SourceUpload, filed: true, title: "Zeugnis Klasse 3, Lotte", tags: []string{tagSchool},
			file: printed(letter{
				from: "Grundschule am Lindenpark", addr: "Parkallee 1 · 04999 Lindental", color: plum, to: []string{lotte},
				info: []string{"Datum: " + german(day(-162))}, subject: "Zeugnis der Klasse 3b",
				body: []string{"Lotte arbeitet neugierig mit und hilft anderen gern. In Mathematik löst sie auch schwere Aufgaben selbstständig.",
					"Deutsch: gut. Mathematik: sehr gut. Sachunterricht: sehr gut. Kunst: sehr gut. Sport: gut.", "Lotte wird in die Klasse 4 versetzt."},
				foot: "Grundschule am Lindenpark · Parkallee 1 · 04999 Lindental",
			})},
		{key: "piano", owner: lotte, by: mara, name: "musikschule-xrechnung.xml", age: 20, via: model.SourceUpload, filed: true, title: "Klavierunterricht Lotte", topic: "other",
			file: func(s *seeder) ([]byte, error) { return s.pianoInvoice(), nil }},
		{key: "trip", owner: lotte, by: jannis, name: "elternbrief.pdf", age: 2, via: model.SourceCamera,
			file: scan(letter{
				from: "Grundschule am Lindenpark", addr: "Parkallee 1, 04999 Lindental", to: []string{"An die Eltern der Klasse 4b"},
				info: []string{"Datum: " + german(day(-3))}, subject: "Klassenfahrt an den Waldsee",
				body: []string{"Liebe Eltern,", "im Frühling fahren wir mit der Klasse 4b für drei Tage in die Jugendherberge am Waldsee. Bitte geben Sie Lotte die unterschriebene Einwilligung und eine Kopie des Impfpasses mit.",
					"Die Kosten von 96,00 Euro sammeln wir im neuen Halbjahr ein."}, foot: "Grundschule am Lindenpark",
			})},
		{key: "kita", owner: emil, by: jannis, name: "kitavertrag-emil.pdf", age: 200, via: model.SourceUpload, filed: true, title: "Betreuungsvertrag Emil", tags: []string{tagContract},
			file: printed(letter{
				from: "Kindergarten Wurzelzwerge e. V.", addr: "Waldrand 3 · 04999 Lindental", color: green, to: []string{mara, jannis},
				info: []string{"Datum: " + german(day(-201))}, subject: "Betreuungsvertrag für Emil Winterfeld",
				body: []string{"Emil wird von Montag bis Freitag zwischen 8 und 15 Uhr in der Gruppe Dachsbau betreut.", "Der Elternbeitrag beträgt monatlich 142,00 €. Dazu kommen 60,00 € für das Mittagessen.",
					"Der Vertrag endet mit der Einschulung."}, foot: "Kindergarten Wurzelzwerge e. V. · Waldrand 3 · 04999 Lindental",
			})},

		{key: "clay", owner: studio, by: mara, name: "tonhandel.pdf", age: 47, via: model.SourceUpload, filed: true, title: "Ton und Glasuren", tags: []string{tagMaterial},
			file: printed(letter{
				from: "Tonhandel Krugmann GmbH", addr: "Töpferring 21 · 04997 Altlinden", color: brown, to: to(studio),
				info: []string{"Rechnungsnummer: TK-5520", "Rechnungsdatum: " + german(day(-48))}, subject: "Rechnung",
				body: []string{"Guten Tag,", "wir haben Ihre Bestellung geliefert und berechnen:"},
				rows: [][2]string{{"Steinzeugton, 200 kg", euro(23800)}, {"Glasur Seegrün, 5 kg", euro(9450)}, {"Umsatzsteuer 19 %", euro(6318)}}, total: [2]string{"Rechnungsbetrag", euro(39568)},
				after: []string{"Wir ziehen den Betrag von Ihrem Konto ein."}, foot: "Tonhandel Krugmann GmbH · Töpferring 21 · 04997 Altlinden",
			})},
		{key: "course", owner: studio, by: mara, name: "angebot-keramikkurs.docx", age: 12, via: model.SourceUpload, filed: true, title: "Angebot Keramikkurs für Café Morgenrot",
			file: func(*seeder) ([]byte, error) {
				return docx("Angebot: Keramikkurs für das Café Morgenrot", studio+", Lindenhof 7, 04999 Lindental", "Datum: "+german(day(-12)),
					"Liebes Team vom Café Morgenrot,", "gern biete ich euch einen Abendkurs für acht Personen an. Wir drehen Becher und Schalen und glasieren sie eine Woche später.",
					"Kurs mit Material und zwei Bränden: 520,00 €.", "Das Angebot gilt vier Wochen.", "Viele Grüße", mara)
			}},
		{key: "energy", owner: studio, by: mara, name: "nordlicht-zugferd.pdf", age: 1, via: model.SourceUpload,
			file: func(s *seeder) ([]byte, error) { return s.energyInvoice() }},

		{key: "charges", owner: mara, by: mara, name: "scan-0001.pdf", age: 1, via: model.SourceWatch,
			file: scan(letter{
				from: "Hausverwaltung Lindenhof GmbH", addr: "Lindenhof 1, 04999 Lindental", to: to(mara),
				info: []string{"Datum: " + german(day(-4))}, subject: fmt.Sprintf("Nebenkostenabrechnung %d", year-1),
				body: []string{"Guten Tag Mara Winterfeld,", "nach der Abrechnung der Nebenkosten für Ihre Wohnung bleibt eine Nachzahlung."},
				rows: [][2]string{{"Kosten für Wasser, Müll und Hausreinigung", euro(266837)}, {"Ihre Vorauszahlungen", euro(252000)}}, total: [2]string{"Offener Betrag", euro(14837)},
				after: []string{"Zahlbar bis " + german(day(18)) + "."}, foot: "Hausverwaltung Lindenhof GmbH",
			})},
		{key: "tax", owner: mara, by: mara, name: "steuerbescheid.pdf", age: 1, via: model.SourceUpload,
			file: printed(letter{
				from: "Finanzamt Lindental", addr: "Amtshof 1 · 04999 Lindental", color: slate, to: to(mara, jannis),
				info: []string{"Steuernummer 999/123/04567", "Datum: " + german(day(-5))}, subject: fmt.Sprintf("Bescheid über die Einkommensteuer %d", year-1),
				body: []string{"Sehr geehrte Frau Winterfeld, sehr geehrter Herr Winterfeld,", "die Einkommensteuer für Mara und Jannis Winterfeld wurde festgesetzt. Sie haben zu viel gezahlt. Die Erstattung überweisen wir in den nächsten Tagen."},
				rows: [][2]string{{"Festgesetzte Einkommensteuer", euro(684200)}, {"Bereits gezahlt", euro(725380)}}, total: [2]string{"Erstattung", euro(41180)},
				after: []string{"Gegen diesen Bescheid können Sie innerhalb eines Monats Einspruch einlegen."}, foot: "Finanzamt Lindental · Amtshof 1 · 04999 Lindental",
			})},
		{key: "receipt", owner: mara, by: mara, name: "foto.jpg", via: model.SourceCamera,
			file: func(s *seeder) ([]byte, error) {
				return s.photographed(strings.Join([]string{"Drogerie Kamille GmbH", "Marktplatz 11, 04999 Lindental", "", "Kassenbon Nr. 48213", "Datum: " + german(today), "",
					"Handseife 2 Stück       3,90 €", "Sonnencreme             8,95 €", "Kindershampoo           2,45 €", "Taschentücher           1,99 €", "",
					"Summe                  17,29 €", "Bezahlt mit Karte", "", "Vielen Dank für Ihren Einkauf"}, "\n"))
			}},
	}
	for i := range 8 {
		date := time.Date(year, today.Month()-time.Month(i), 1, 0, 0, 0, 0, time.Local)
		list = append(list, arrival{key: "internet", owner: mara, by: mara, name: "internet-" + date.Format("2006-01") + ".pdf", file: printed(internet(date)),
			age: since(date), via: model.SourceUpload, filed: true, title: "Internetrechnung " + monthNames[date.Month()-1] + " " + date.Format("2006"), tags: []string{tagHome}})
	}
	for i := range 11 {
		date := time.Date(year, today.Month()-time.Month(i+1), 4, 0, 0, 0, 0, time.Local)
		list = append(list, arrival{key: "heating", owner: mara, by: mara, name: "heizung-" + date.Format("2006-01") + ".pdf", file: printed(heating(date)),
			age: since(date), via: model.SourceUpload, filed: true, title: "Heizung " + monthNames[date.Month()-1] + " " + date.Format("2006")})
	}
	return list
}
