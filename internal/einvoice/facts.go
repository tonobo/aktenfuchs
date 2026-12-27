package einvoice

import (
	"strings"

	"aktenfuchs/internal/model"
)

const maxNumber = 200 // characters of an invoice number

// Facts returns the fields of the invoice that the archive searches and sums
// up, each key at most once and only with values the database accepts.
//
// The amounts of a credit note are negative, so that sums come out right; the
// invoice itself keeps them as written, which is positive by the standard. A
// due date is given only while there is something to pay.
func (*Service) Facts(inv *model.EInvoice) []model.Fact {
	var out []model.Fact
	add := func(key, value string) {
		if value == "" {
			return
		}
		f := model.Fact{Key: key, Type: model.FactTypes[key], Value: value, Source: model.FactFromEInvoice, Confidence: 1}
		if f.Type == model.FactMoney {
			f.Currency = currency(inv.Currency)
		}
		out = append(out, f)
	}

	turn := inv.CreditNote && !strings.HasPrefix(inv.GrossTotal, "-")
	money := func(d string) string {
		if d = decimal(d); d == "" {
			return ""
		}
		if turn {
			d = negate(d)
		}
		if d = trimZeros(d, 2); !model.ValidAmount(d) {
			return ""
		}
		return d
	}
	add(model.FactGross, money(inv.GrossTotal))
	add(model.FactNet, money(inv.NetTotal))
	add(model.FactTax, money(inv.TaxTotal))
	if number := strings.Join(strings.Fields(inv.Number), " "); len(number) <= maxNumber {
		add(model.FactInvoiceNumber, number)
	}
	if payable := decimal(inv.Payable); !inv.CreditNote && !isZero(payable) && !strings.HasPrefix(payable, "-") {
		add(model.FactDueDate, string(isoDate(string(inv.DueDate))))
	}
	if iban := compact(inv.IBAN); validIBAN(iban) {
		add(model.FactIBANKey, iban)
	}
	return out
}
