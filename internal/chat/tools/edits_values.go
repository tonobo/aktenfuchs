package tools

import (
	"cmp"
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

var (
	ibanForm     = regexp.MustCompile(`^[A-Z]{2}[0-9]{2}[A-Z0-9]{8,30}$`)
	currencyForm = regexp.MustCompile(`^[A-Z]{3}$`)

	// factNames are the labels of the user interface.
	factNames = map[string][2]string{
		model.FactGross: {"Betrag", "Amount"}, model.FactNet: {"Netto", "Net"}, model.FactTax: {"Umsatzsteuer", "VAT"},
		model.FactInvoiceNumber: {"Rechnungsnummer", "Invoice number"}, model.FactCustomerNumber: {"Kundennummer", "Customer number"},
		model.FactDueDate: {"Fällig am", "Due on"}, model.FactIBANKey: {"IBAN", "IBAN"}, model.FactContractEnd: {"Vertragsende", "Contract ends"},
		model.FactNoticePeriodDays: {"Kündigungsfrist in Tagen", "Notice period in days"}, model.FactCancelBy: {"Kündigen bis", "Cancel by"},
		model.FactWarrantyUntil: {"Garantie bis", "Warranty until"}, model.FactRecipient: {"Gerichtet an", "Addressed to"}, model.FactAmountKind: {"Zählt als", "Counts as"},
	}
	amountKinds = map[string][2]string{
		model.AmountCost: {"Ausgabe", "Expense"}, model.AmountFinanced: {"Finanzierter Kauf", "Financed purchase"}, model.AmountOffer: {"Angebot", "Offer"},
		model.AmountLoan: {"Kredit", "Loan"}, model.AmountIncome: {"Einnahme", "Income"}, model.AmountOther: {"Nichts davon", "None of these"},
	}
	// timely are the facts that make deadlines. One for a payment also has the amount.
	timely = []string{model.FactDueDate, model.FactCancelBy, model.FactContractEnd, model.FactNoticePeriodDays, model.FactWarrantyUntil}
)

func aboutValues(*Vocabulary, Scope) *model.ToolDef {
	return define(ChangeValues, "Sets or removes values of one document, such as the amount, the due date or a number. All other values stay as they are.", []string{"document_id"}, object{
		"document_id": textArg("id of the document, a UUID from an earlier result"),
		"set": object{"type": "array", "description": "values to enter or to correct", "items": object{
			"type": "object", "additionalProperties": false, "required": []string{"key", "value"}, "properties": object{
				"key": textArg("which value: one of " + strings.Join(slices.Sorted(maps.Keys(model.FactTypes)), ", ") +
					"; gross is the total amount, and amount_kind says what it is: " + strings.Join(model.AmountKinds, ", ") + ". Another name makes a field of the person's own, only if they want one"),
				"value":    textArg("amounts such as 89.90, dates as YYYY-MM-DD"),
				"currency": textArg("of an amount, three letters, default EUR"),
			}}},
		"remove": listArg("keys of values to remove"),
	})
}

// factValue is a fact as the route takes it.
type factValue struct {
	Key      string         `json:"key"`
	Type     model.FactType `json:"type"`
	Value    string         `json:"value"`
	Currency string         `json:"currency,omitempty"`
}

func planValues(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a struct {
		Document string `json:"document_id"`
		Set      []struct {
			Key      string `json:"key"`
			Value    string `json:"value"`
			Currency string `json:"currency"`
		} `json:"set"`
		Remove []string `json:"remove"`
	}
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	docs, note, err := b.targets(ctx, c.Scope, []string{a.Document})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	doc := docs[0]
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		at, err := places(ctx, tx, docs)
		note = closedTo(docs, at, false)
		return err
	}); err != nil || note != "" {
		return Plan{}, note, err
	}
	stored := map[string]factValue{}
	for _, f := range doc.Facts {
		stored[f.Key] = factValue{f.Key, f.Type, f.Value, f.Currency}
	}

	d := draft{Call: c}
	// Only what changes is sent, before and after: the route leaves the rest alone.
	next, was := []factValue{}, []factValue{}
	seen := map[string]bool{}
	d.sentences = []string{c.say("Werte von ", "Values of ") + c.titles(docs)}
	var parts []string
	free := false
	change := func(f factValue) {
		old, known := stored[f.Key]
		if known {
			was = append(was, old)
		}
		if f.Value != "" {
			next = append(next, f)
			// A day has no room for a message, but a number has.
			free = free || model.FactTypes[f.Key] != model.FactDate && f.Key != model.FactAmountKind
		}
		parts = append(parts, c.factChange(f, old))
	}
	for _, s := range a.Set {
		f := factValue{Key: typed(s.Key), Value: typed(s.Value), Currency: strings.ToUpper(strings.TrimSpace(s.Currency))}
		if note := f.clean(stored[f.Key]); note != "" {
			return Plan{}, note, nil
		}
		if seen[f.Key] {
			return Plan{}, "Each key can be named only once.", nil
		}
		seen[f.Key] = true
		if f != stored[f.Key] {
			change(f)
		}
	}
	for _, key := range a.Remove {
		if key = strings.TrimSpace(key); seen[key] {
			return Plan{}, "Each key can be named only once.", nil
		}
		seen[key] = true
		if _, ok := stored[key]; !ok {
			return Plan{}, "The document has no value with this key.", nil
		}
		change(factValue{Key: key})
	}
	if len(parts) == 0 {
		return Plan{}, "", nil
	}
	d.sentences[0] += ": " + strings.Join(parts, "; ")
	_, due := stored[model.FactDueDate]
	if slices.ContainsFunc(timely, func(key string) bool { return seen[key] }) || due && (seen[model.FactGross] || seen[model.FactNet]) {
		d.tell("Die Fristen im Kalender richten sich danach", "The deadlines in the calendar follow")
	}
	if free {
		if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return d.free(ctx, tx, idsOf(docs), nil) }); err != nil {
			return Plan{}, "", err
		}
	}
	path := "/documents/" + string(doc.ID) + "/facts"
	d.do(request("PUT", path, object{"facts": next, "was": was}), func([]byte) ([]app.Request, error) {
		return []app.Request{request("PUT", path, object{"facts": was, "was": next})}, nil
	})
	return d.plan("values", docs), "", nil
}

// clean brings a value into the form in which it is stored, or says what is
// wrong. old is what is there now.
func (f *factValue) clean(old factValue) string {
	if f.Key == "" || f.Value == "" {
		return "Each value needs a key and a value. Use remove to take one away."
	}
	if tooLong(f.Key) || len([]rune(f.Value)) > maxNote {
		return "Keys and values may have at most 200 characters."
	}
	f.Type = cmp.Or(model.FactTypes[f.Key], old.Type, model.FactText)
	if f.Type != model.FactMoney {
		f.Currency = ""
	}
	switch f.Type {
	case model.FactMoney, model.FactNumber:
		if !model.ValidAmount(f.Value) {
			return noteAmounts
		}
		if f.Type == model.FactNumber {
			break
		}
		whole, cents, _ := strings.Cut(f.Value, ".")
		f.Value = whole + "." + (cents + "00")[:max(2, len(cents))]
		if f.Currency = cmp.Or(f.Currency, old.Currency, "EUR"); !currencyForm.MatchString(f.Currency) {
			return "The currency must have three letters, such as EUR."
		}
	case model.FactDate:
		if d, err := model.ParseDate(f.Value); err != nil || d < "0001" {
			return noteDates
		}
	case model.FactIBAN:
		if f.Value = strings.ToUpper(strings.ReplaceAll(f.Value, " ", "")); !ibanForm.MatchString(f.Value) {
			return "This is not an IBAN."
		}
	case model.FactText:
		if f.Key == model.FactAmountKind && !slices.Contains(model.AmountKinds, f.Value) {
			return "amount_kind must be one of: " + strings.Join(model.AmountKinds, ", ") + "."
		}
	}
	return ""
}

// factChange tells one value: Betrag 89,90 EUR statt 80,00 EUR.
func (c Call) factChange(f, old factValue) string {
	name := c.quote(f.Key)
	if n, ok := factNames[f.Key]; ok {
		name = c.say(n[0], n[1])
	}
	switch {
	case f.Value == "":
		return name + c.say(" wird entfernt, bisher ", " is removed, until now ") + c.factText(old)
	case old.Value == "":
		return name + c.say(" wird ", " becomes ") + c.factText(f)
	}
	return name + c.say(" wird ", " becomes ") + c.factText(f) + c.say(", bisher ", ", until now ") + c.factText(old)
}

func (c Call) factText(f factValue) string {
	switch f.Type {
	case model.FactMoney:
		return strings.TrimSpace(c.say(strings.Replace(f.Value, ".", ",", 1), f.Value) + " " + f.Currency)
	case model.FactDate:
		if _, err := model.ParseDate(f.Value); err == nil {
			return c.day(model.Date(f.Value))
		}
	case model.FactNumber, model.FactIBAN:
		return oneLine(f.Value, maxNote)
	}
	if n, ok := amountKinds[f.Value]; ok && f.Key == model.FactAmountKind {
		return c.quote(c.say(n[0], n[1]))
	}
	return c.quote(f.Value)
}
