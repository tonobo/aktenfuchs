package einvoice

import "strings"

// labels are the texts of the page in one language.
type labels struct {
	Lang, Kicker, Number, Seller, Buyer, Details, Origin string

	IssueDate, DueDate, Delivery, Period, Order, Contract, BuyerRef, Preceding, VATID, TaxID, Email string

	Lines, Position, Item, Quantity, UnitPrice, TaxRate, Amount string

	Totals, LineTotal, Allowance, Charge, Net, Tax, Gross, Prepaid, Rounding, Payable, CreditAmount string

	Taxes, Category, Base, TaxAmount string

	Payment, Means, IBAN, BIC, Reference, Terms, Notes string

	DueOn       string // before the date
	Discount    string // rate, days
	DiscountOf  string // rate, days, amount
	Invoice     string // title for unknown types
	CreditNote  string
	Titles      map[string]string // UNTDID 1001
	MeansNames  map[string]string // UNTDID 4461
	Categories  map[string]string // UNTDID 5305
	Units       map[string]string // UN/ECE Rec 20 and 21, one|many
	Countries   map[string]string
	Months      []string // nil: numeric dates
	Point, Sep  string   // of numbers
	SymbolFirst bool
}

var languages = map[string]*labels{
	"de": {
		Lang: "de", Kicker: "E-Rechnung", Number: "Nummer", Seller: "Rechnungssteller", Buyer: "Empfänger", Details: "Angaben",
		Origin: "Diese Ansicht wurde aus den Rechnungsdaten erzeugt. Maßgeblich ist die originale Datei.",

		IssueDate: "Datum", DueDate: "Fällig am", Delivery: "Lieferung oder Leistung", Period: "Abrechnungszeitraum", Order: "Bestellung",
		Contract: "Vertrag", BuyerRef: "Referenz des Empfängers", Preceding: "Bezug auf Rechnung", VATID: "USt-IdNr.", TaxID: "Steuernummer", Email: "E-Mail",

		Lines: "Positionen", Position: "Pos.", Item: "Bezeichnung", Quantity: "Menge", UnitPrice: "Einzelpreis", TaxRate: "USt.", Amount: "Betrag",

		Totals: "Summen", LineTotal: "Summe der Positionen", Allowance: "Nachlass", Charge: "Zuschlag", Net: "Nettobetrag", Tax: "Umsatzsteuer",
		Gross: "Gesamtbetrag", Prepaid: "Bereits gezahlt", Rounding: "Rundung", Payable: "Zahlbetrag", CreditAmount: "Gutschriftbetrag",

		Taxes: "Umsatzsteuer nach Sätzen", Category: "Art", Base: "Netto", TaxAmount: "Steuer",

		Payment: "Zahlung", Means: "Zahlungsart", IBAN: "IBAN", BIC: "BIC", Reference: "Verwendungszweck", Terms: "Bedingungen", Notes: "Hinweise",

		DueOn: "fällig am", Discount: "%s % Skonto bei Zahlung innerhalb von %s Tagen", DiscountOf: "%s % Skonto auf %s bei Zahlung innerhalb von %s Tagen",
		Invoice: "Rechnung", CreditNote: "Gutschrift",
		Titles: map[string]string{
			"326": "Teilrechnung", "384": "Rechnungskorrektur", "386": "Vorauszahlungsrechnung", "389": "Gutschrift (Selbstfakturierung)",
			"393": "Factoring-Rechnung", "875": "Abschlagsrechnung (Bau)", "876": "Teilschlussrechnung (Bau)", "877": "Schlussrechnung (Bau)",
		},
		MeansNames: map[string]string{
			"10": "Barzahlung", "20": "Scheck", "30": "Überweisung", "31": "Überweisung", "42": "Überweisung", "48": "Kartenzahlung", "49": "Lastschrift",
			"54": "Kreditkarte", "55": "Debitkarte", "57": "Dauerauftrag", "58": "SEPA-Überweisung", "59": "SEPA-Lastschrift", "68": "Online-Zahlung", "97": "Verrechnung",
		},
		Categories: map[string]string{
			"S": "steuerpflichtig", "Z": "Nullsatz", "E": "steuerfrei", "AE": "Umkehr der Steuerschuld", "K": "innergemeinschaftliche Lieferung",
			"G": "Ausfuhr", "O": "nicht steuerbar", "L": "Kanarische Inseln (IGIC)", "M": "Ceuta und Melilla (IPSI)",
		},
		Units: map[string]string{
			"C62": "Stk.", "H87": "Stk.", "EA": "Stk.", "XPP": "Stk.", "PCE": "Stk.", "HUR": "Std.", "MIN": "Min.", "DAY": "Tag|Tage", "WEE": "Woche|Wochen", "MON": "Monat|Monate", "ANN": "Jahr|Jahre",
			"KWH": "kWh", "MWH": "MWh", "KGM": "kg", "GRM": "g", "TNE": "t", "MTR": "m", "CMT": "cm", "KMT": "km", "MTK": "m²", "MTQ": "m³", "LTR": "l",
			"LS": "pauschal", "SET": "Set", "PR": "Paar", "XPK": "Pack.", "XBX": "Kiste|Kisten", "XCT": "Karton|Kartons", "P1": "%", "E48": "Leistung", "ZZ": "",
		},
		Countries: map[string]string{
			"DE": "Deutschland", "AT": "Österreich", "CH": "Schweiz", "LI": "Liechtenstein", "FR": "Frankreich", "NL": "Niederlande", "BE": "Belgien", "LU": "Luxemburg",
			"IT": "Italien", "ES": "Spanien", "PL": "Polen", "CZ": "Tschechien", "DK": "Dänemark", "SE": "Schweden", "IE": "Irland", "GB": "Vereinigtes Königreich", "US": "USA",
		},
		Point: ",", Sep: ".",
	},
	"en": {
		Lang: "en", Kicker: "E-invoice", Number: "Number", Seller: "From", Buyer: "To", Details: "Details",
		Origin: "This view was made from the invoice data. The original file is authoritative.",

		IssueDate: "Date", DueDate: "Due on", Delivery: "Delivery or service", Period: "Billing period", Order: "Order",
		Contract: "Contract", BuyerRef: "Buyer reference", Preceding: "Refers to invoice", VATID: "VAT ID", TaxID: "Tax number", Email: "Email",

		Lines: "Items", Position: "No.", Item: "Description", Quantity: "Quantity", UnitPrice: "Unit price", TaxRate: "VAT", Amount: "Amount",

		Totals: "Totals", LineTotal: "Sum of items", Allowance: "Discount", Charge: "Surcharge", Net: "Net amount", Tax: "VAT",
		Gross: "Total", Prepaid: "Already paid", Rounding: "Rounding", Payable: "Amount due", CreditAmount: "Amount credited",

		Taxes: "VAT by rate", Category: "Type", Base: "Net", TaxAmount: "VAT",

		Payment: "Payment", Means: "Method", IBAN: "IBAN", BIC: "BIC", Reference: "Reference", Terms: "Terms", Notes: "Notes",

		DueOn: "due on", Discount: "%s% discount if paid within %s days", DiscountOf: "%s% discount on %s if paid within %s days",
		Invoice: "Invoice", CreditNote: "Credit note",
		Titles: map[string]string{
			"326": "Partial invoice", "384": "Corrected invoice", "386": "Prepayment invoice", "389": "Self-billed invoice",
			"393": "Factored invoice", "875": "Partial construction invoice", "876": "Partial final construction invoice", "877": "Final construction invoice",
		},
		MeansNames: map[string]string{
			"10": "Cash", "20": "Cheque", "30": "Bank transfer", "31": "Bank transfer", "42": "Bank transfer", "48": "Card", "49": "Direct debit",
			"54": "Credit card", "55": "Debit card", "57": "Standing order", "58": "SEPA transfer", "59": "SEPA direct debit", "68": "Online payment", "97": "Clearing",
		},
		Categories: map[string]string{
			"S": "taxable", "Z": "zero rated", "E": "exempt", "AE": "reverse charge", "K": "intra-community supply",
			"G": "export", "O": "outside the scope of VAT", "L": "Canary Islands (IGIC)", "M": "Ceuta and Melilla (IPSI)",
		},
		Units: map[string]string{
			"C62": "pc|pcs", "H87": "pc|pcs", "EA": "pc|pcs", "XPP": "pc|pcs", "PCE": "pc|pcs", "HUR": "h", "MIN": "min", "DAY": "day|days", "WEE": "week|weeks", "MON": "month|months", "ANN": "year|years",
			"KWH": "kWh", "MWH": "MWh", "KGM": "kg", "GRM": "g", "TNE": "t", "MTR": "m", "CMT": "cm", "KMT": "km", "MTK": "m²", "MTQ": "m³", "LTR": "l",
			"LS": "lump sum", "SET": "set|sets", "PR": "pair|pairs", "XPK": "pack|packs", "XBX": "box|boxes", "XCT": "carton|cartons", "P1": "%", "E48": "service", "ZZ": "",
		},
		Countries: map[string]string{
			"DE": "Germany", "AT": "Austria", "CH": "Switzerland", "LI": "Liechtenstein", "FR": "France", "NL": "Netherlands", "BE": "Belgium", "LU": "Luxembourg",
			"IT": "Italy", "ES": "Spain", "PL": "Poland", "CZ": "Czechia", "DK": "Denmark", "SE": "Sweden", "IE": "Ireland", "GB": "United Kingdom", "US": "USA",
		},
		Months: []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		Point:  ".", Sep: ",", SymbolFirst: true,
	},
}

// insert replaces each %s in turn. The texts contain bare percent signs.
func insert(text string, values ...string) string {
	for _, v := range values {
		text = strings.Replace(text, "%s", v, 1)
	}
	return text
}
