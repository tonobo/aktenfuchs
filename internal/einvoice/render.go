package einvoice

import (
	"bytes"
	_ "embed" // for the template
	"fmt"
	"html/template"
	"regexp"
	"strings"

	"aktenfuchs/internal/model"
)

const (
	nbsp  = "\u00a0"
	minus = "\u2212"
)

var (
	//go:embed page.tmpl
	pageSource string
	pageTmpl   = template.Must(template.New("page").Parse(pageSource))

	// The machine-readable early payment discount of XRechnung.
	discountCode = regexp.MustCompile(`#SKONTO#TAGE=([0-9]+)#PROZENT=([0-9.]+)#(?:BASISBETRAG=([0-9.]+)#)?`)
)

type (
	field struct {
		Label, Value string
		Strong       bool
	}
	partyView struct {
		Role, Name string
		Address    []string
		Fields     []field
	}
	lineView struct {
		Position, Name, Description, Period, Quantity, UnitPrice, TaxRate, Total string
		Allowances                                                               []field
	}
	taxView  struct{ Rate, Category, Base, Amount string }
	pageView struct {
		L              *labels
		Title, Number  string
		HeroLabel      string
		Hero, HeroNote string
		Parties        []partyView
		Details        []field
		Lines          []lineView
		Totals         []field
		Taxes          []taxView
		Payment        []field
		Notes          []string
	}
)

// Render makes an accessible, printable page without scripts, links or
// external resources. Other languages than de give English.
func (*Service) Render(inv *model.EInvoice, lang string) ([]byte, error) {
	l := languages[lang]
	if l == nil {
		l = languages["en"]
	}
	var b bytes.Buffer
	if err := pageTmpl.Execute(&b, view(inv, l)); err != nil {
		return nil, fmt.Errorf("einvoice: render: %w", err)
	}
	return b.Bytes(), nil
}

func view(inv *model.EInvoice, l *labels) pageView {
	money := func(d string) string { return l.money(d, inv.Currency) }
	p := pageView{L: l, Title: l.Titles[inv.TypeCode], Number: inv.Number, Notes: inv.Notes, HeroLabel: l.Payable, Hero: money(inv.Payable)}
	if inv.CreditNote {
		p.Title, p.HeroLabel = l.CreditNote, l.CreditAmount
	} else if inv.DueDate != "" && !isZero(inv.Payable) {
		p.HeroNote = l.DueOn + " " + l.date(inv.DueDate)
	}
	if p.Title == "" {
		p.Title = l.Invoice
	}
	if p.Hero == "" {
		p.HeroLabel, p.Hero = l.Gross, money(inv.GrossTotal)
	}

	domestic := inv.Seller.Country == inv.Buyer.Country || inv.Buyer.Country == ""
	p.Parties = []partyView{l.party(l.Seller, inv.Seller, domestic), l.party(l.Buyer, inv.Buyer, domestic)}
	p.Details = fields(
		field{Label: l.IssueDate, Value: l.date(inv.IssueDate)},
		field{Label: l.DueDate, Value: l.date(inv.DueDate)},
		field{Label: l.Delivery, Value: l.date(inv.DeliveryDate)},
		field{Label: l.Period, Value: l.period(inv.PeriodStart, inv.PeriodEnd)},
		field{Label: l.Preceding, Value: inv.PrecedingInvoice},
		field{Label: l.Order, Value: inv.OrderRef},
		field{Label: l.Contract, Value: inv.ContractRef},
		field{Label: l.BuyerRef, Value: inv.BuyerReference},
	)

	for _, line := range inv.Lines {
		v := lineView{
			Position: line.Position, Name: line.Name, Description: line.Description, Period: l.period(line.PeriodStart, line.PeriodEnd),
			Quantity: l.quantity(line.Quantity, line.Unit), UnitPrice: money(line.UnitPrice), TaxRate: l.percent(line.TaxRate), Total: money(line.Total),
		}
		for _, a := range line.Allowances {
			v.Allowances = append(v.Allowances, l.allowance(a, inv.Currency))
		}
		p.Lines = append(p.Lines, v)
	}

	p.Totals = totals(inv, l)
	for _, t := range inv.Taxes {
		category := l.Categories[t.Category]
		if category == "" {
			category = t.Category
		}
		p.Taxes = append(p.Taxes, taxView{Rate: l.percent(t.Rate), Category: category, Base: money(t.Base), Amount: money(t.Amount)})
	}

	p.Payment = fields(
		field{Label: l.Means, Value: l.MeansNames[inv.PaymentMeans]},
		field{Label: l.IBAN, Value: groupIBAN(inv.IBAN)},
		field{Label: l.BIC, Value: inv.BIC},
		field{Label: l.Reference, Value: inv.PaymentRef},
		field{Label: l.Terms, Value: l.terms(inv.PaymentNote, inv.Currency)},
	)
	return p
}

// totals leads from the sum of the lines to the amount to pay.
func totals(inv *model.EInvoice, l *labels) []field {
	var out []field
	row := func(label, amount string, strong bool) {
		if amount != "" {
			out = append(out, field{Label: label, Value: l.money(amount, inv.Currency), Strong: strong})
		}
	}
	hasAllowance := inv.AllowanceTotal != "" && !isZero(inv.AllowanceTotal)
	hasCharge := inv.ChargeTotal != "" && !isZero(inv.ChargeTotal)
	if len(inv.Allowances) > 0 || hasAllowance || hasCharge {
		row(l.LineTotal, inv.LineTotal, false)
	}
	for _, a := range inv.Allowances {
		out = append(out, l.allowance(a, inv.Currency))
	}
	if len(inv.Allowances) == 0 {
		if hasAllowance {
			row(l.Allowance, negate(inv.AllowanceTotal), false)
		}
		if hasCharge {
			row(l.Charge, inv.ChargeTotal, false)
		}
	}
	row(l.Net, inv.NetTotal, false)
	row(l.Tax, inv.TaxTotal, false)
	row(l.Gross, inv.GrossTotal, true)
	if !isZero(inv.Prepaid) {
		row(l.Prepaid, negate(inv.Prepaid), false)
	}
	if !isZero(inv.Rounding) {
		row(l.Rounding, inv.Rounding, false)
	}
	payable := l.Payable
	if inv.CreditNote {
		payable = l.CreditAmount
	}
	row(payable, inv.Payable, true)
	return out
}

func fields(all ...field) []field {
	var out []field
	for _, f := range all {
		if f.Value != "" {
			out = append(out, f)
		}
	}
	return out
}

func (l *labels) party(role string, p model.InvoiceParty, domestic bool) partyView {
	v := partyView{Role: role, Name: p.Name}
	country := l.Countries[p.Country]
	if country == "" {
		country = p.Country
	}
	if domestic {
		country = ""
	}
	for _, s := range []string{p.Street, strings.TrimSpace(p.PostCode + " " + p.City), country} {
		if s != "" {
			v.Address = append(v.Address, s)
		}
	}
	v.Fields = fields(field{Label: l.VATID, Value: p.VATID}, field{Label: l.TaxID, Value: p.TaxID}, field{Label: l.Email, Value: p.Email})
	return v
}

func (l *labels) allowance(a model.InvoiceAllowance, cur string) field {
	label, amount := l.Charge, a.Amount
	if !a.Charge {
		label, amount = l.Allowance, negate(amount)
	}
	if a.Reason != "" {
		label = a.Reason
	}
	return field{Label: label, Value: l.money(amount, cur)}
}

// terms puts the discount codes of XRechnung into words.
func (l *labels) terms(s, cur string) string {
	return strings.TrimSpace(discountCode.ReplaceAllStringFunc(s, func(code string) string {
		m := discountCode.FindStringSubmatch(code)
		if m[3] != "" {
			return insert(l.DiscountOf, l.number(m[2], 0), l.money(m[3], cur), m[1])
		}
		return insert(l.Discount, l.number(m[2], 0), m[1])
	}))
}

// number formats a decimal with separators. Anything else is returned as is.
func (l *labels) number(s string, places int) string {
	d := decimal(s)
	if d == "" {
		return s
	}
	d = trimZeros(d, places)
	sign := ""
	if d[0] == '-' {
		sign, d = minus, d[1:]
	}
	whole, frac, _ := strings.Cut(d, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + l.Sep + whole[i:]
	}
	if frac != "" {
		frac = l.Point + frac
	}
	return sign + whole + frac
}

func (l *labels) money(s, cur string) string {
	n := l.number(s, 2)
	switch {
	case s == "" || cur == "":
		return n
	case cur == "EUR" && l.SymbolFirst:
		if rest, ok := strings.CutPrefix(n, minus); ok {
			return minus + "€" + rest
		}
		return "€" + n
	case cur == "EUR":
		cur = "€"
	}
	return n + nbsp + cur
}

func (l *labels) percent(s string) string {
	switch {
	case s == "":
		return ""
	case l.SymbolFirst:
		return l.number(s, 0) + "%"
	}
	return l.number(s, 0) + nbsp + "%"
}

func (l *labels) quantity(s, unit string) string {
	name, ok := l.Units[unit]
	if !ok {
		name = unit
	} else if one, many, both := strings.Cut(name, "|"); both {
		if name = many; trimZeros(decimal(s), 0) == "1" {
			name = one
		}
	}
	return strings.Trim(l.number(s, 0)+nbsp+name, nbsp)
}

func (l *labels) date(d model.Date) string {
	if isoDate(string(d)) == "" {
		return string(d)
	}
	t := d.Time()
	if l.Months == nil {
		return t.Format("02.01.2006")
	}
	return fmt.Sprintf("%d %s %d", t.Day(), l.Months[t.Month()-1], t.Year())
}

func (l *labels) period(from, to model.Date) string {
	if from == "" && to == "" || from == to {
		return l.date(from)
	}
	return strings.TrimSpace(l.date(from) + " – " + l.date(to))
}

// groupIBAN writes blocks of four, as on paper.
func groupIBAN(s string) string {
	if !validIBAN(s) {
		return s
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}
