package einvoice

import (
	"strings"

	"aktenfuchs/internal/model"
)

// Document types of UNTDID 1001 that give money back.
var creditTypes = map[string]bool{
	"81": true, "83": true, "261": true, "262": true, "308": true, "381": true, "396": true, "420": true, "458": true, "532": true,
}

// readCII reads UN/CEFACT Cross Industry Invoice. ZUGFeRD 1.0 has other names
// for the outer elements; they stand behind the | in the paths.
func readCII(root *node) *model.EInvoice {
	var (
		doc        = root.first("ExchangedDocument|HeaderExchangedDocument")
		trade      = root.first("SupplyChainTradeTransaction|SpecifiedSupplyChainTradeTransaction")
		agreement  = trade.first("ApplicableHeaderTradeAgreement|ApplicableSupplyChainTradeAgreement")
		delivery   = trade.first("ApplicableHeaderTradeDelivery|ApplicableSupplyChainTradeDelivery")
		settlement = trade.first("ApplicableHeaderTradeSettlement|ApplicableSupplyChainTradeSettlement")
		sum        = settlement.first("SpecifiedTradeSettlementHeaderMonetarySummation|SpecifiedTradeSettlementMonetarySummation")
	)
	inv := &model.EInvoice{
		Number:    doc.line("ID"),
		TypeCode:  doc.line("TypeCode"),
		IssueDate: ciiDate(doc, "IssueDateTime"),
		Currency:  currency(settlement.line("InvoiceCurrencyCode")),
		Seller:    ciiParty(agreement.first("SellerTradeParty")),
		Buyer:     ciiParty(agreement.first("BuyerTradeParty")),

		LineTotal:      sum.decimal("LineTotalAmount"),
		AllowanceTotal: sum.decimal("AllowanceTotalAmount"),
		ChargeTotal:    sum.decimal("ChargeTotalAmount"),
		NetTotal:       sum.decimal("TaxBasisTotalAmount"),
		GrossTotal:     sum.decimal("GrandTotalAmount"),
		Prepaid:        sum.decimal("TotalPrepaidAmount"),
		Rounding:       sum.decimal("RoundingAmount"),
		Payable:        sum.decimal("DuePayableAmount"),

		PaymentRef:  settlement.line("PaymentReference"),
		PaymentNote: strings.Join(appendNew(nil, settlement.lines("SpecifiedTradePaymentTerms/Description")...), "\n"),
		Notes:       notes(doc.lines("IncludedNote/Content")),

		BuyerReference:   agreement.line("BuyerReference"),
		OrderRef:         agreement.line("BuyerOrderReferencedDocument/IssuerAssignedID|ID"),
		ContractRef:      agreement.line("ContractReferencedDocument/IssuerAssignedID|ID"),
		PrecedingInvoice: settlement.line("InvoiceReferencedDocument/IssuerAssignedID|ID"),
		DeliveryDate:     ciiDate(delivery, "ActualDeliverySupplyChainEvent/OccurrenceDateTime"),
		PeriodStart:      ciiDate(settlement, "BillingSpecifiedPeriod/StartDateTime"),
		PeriodEnd:        ciiDate(settlement, "BillingSpecifiedPeriod/EndDateTime"),
		DueDate:          ciiDate(settlement, "SpecifiedTradePaymentTerms/DueDateDateTime"),
	}
	inv.CreditNote = creditTypes[inv.TypeCode]
	if n := inCurrency(sum.all("TaxTotalAmount"), inv.Currency); n != nil {
		inv.TaxTotal = decimal(n.text)
	}
	for _, means := range settlement.all("SpecifiedTradeSettlementPaymentMeans") {
		addPaymentMeans(inv, means.line("TypeCode"),
			means.line("PayeePartyCreditorFinancialAccount/IBANID"), means.line("PayeeSpecifiedCreditorFinancialInstitution/BICID"))
	}
	for _, tax := range settlement.all("ApplicableTradeTax") {
		inv.Taxes = append(inv.Taxes, model.InvoiceTax{
			Category: tax.line("CategoryCode"),
			Rate:     tax.decimal("RateApplicablePercent|ApplicablePercent"),
			Base:     tax.decimal("BasisAmount"),
			Amount:   tax.decimal("CalculatedAmount"),
		})
		inv.Notes = appendNew(inv.Notes, tax.line("ExemptionReason"))
	}
	inv.Allowances = ciiAllowances(settlement)
	for _, item := range trade.all("IncludedSupplyChainTradeLineItem") {
		inv.Lines = append(inv.Lines, ciiLine(item))
	}
	return inv
}

func ciiLine(item *node) model.InvoiceLine {
	var (
		product    = item.first("SpecifiedTradeProduct")
		price      = item.first("SpecifiedLineTradeAgreement|SpecifiedSupplyChainTradeAgreement").first("NetPriceProductTradePrice")
		quantity   = item.first("SpecifiedLineTradeDelivery|SpecifiedSupplyChainTradeDelivery").first("BilledQuantity")
		settlement = item.first("SpecifiedLineTradeSettlement|SpecifiedSupplyChainTradeSettlement")
	)
	line := model.InvoiceLine{
		Position:    item.line("AssociatedDocumentLineDocument/LineID"),
		Name:        product.line("Name"),
		Description: strings.Join(appendNew(product.lines("Description"), item.lines("AssociatedDocumentLineDocument/IncludedNote/Content")...), "\n"),
		Unit:        quantity.attr("unitCode"),
		UnitPrice:   unitPrice(price.decimal("ChargeAmount"), price.decimal("BasisQuantity")),
		TaxRate:     settlement.decimal("ApplicableTradeTax/RateApplicablePercent|ApplicablePercent"),
		Total:       settlement.decimal("SpecifiedTradeSettlementLineMonetarySummation|SpecifiedTradeSettlementMonetarySummation/LineTotalAmount"),
		PeriodStart: ciiDate(settlement, "BillingSpecifiedPeriod/StartDateTime"),
		PeriodEnd:   ciiDate(settlement, "BillingSpecifiedPeriod/EndDateTime"),
		Allowances:  ciiAllowances(settlement),
	}
	if quantity != nil {
		line.Quantity = decimal(quantity.text)
	}
	return line
}

func ciiParty(p *node) model.InvoiceParty {
	address := p.first("PostalTradeAddress")
	party := model.InvoiceParty{
		Name:     p.line("Name"),
		Street:   joinLines(address, "LineOne", "LineTwo", "LineThree"),
		PostCode: address.line("PostcodeCode"),
		City:     address.line("CityName"),
		Country:  strings.ToUpper(address.line("CountryID")),
		Email:    email(p.line("DefinedTradeContact/EmailURIUniversalCommunication/URIID|CompleteNumber")),
	}
	if party.Name == "" {
		party.Name = p.line("SpecifiedLegalOrganization/TradingBusinessName")
	}
	for _, id := range p.all("SpecifiedTaxRegistration/ID") {
		switch value := strings.TrimSpace(id.text); id.attr("schemeID") {
		case "VA":
			party.VATID = value
		case "FC":
			party.TaxID = value
		}
	}
	if party.Email == "" {
		party.Email = email(p.line("URIUniversalCommunication/URIID"))
	}
	return party
}

func ciiAllowances(n *node) []model.InvoiceAllowance {
	var out []model.InvoiceAllowance
	for _, a := range n.all("SpecifiedTradeAllowanceCharge") {
		out = append(out, model.InvoiceAllowance{
			Charge:  isTrue(a.line("ChargeIndicator/Indicator")),
			Reason:  a.line("Reason"),
			Amount:  a.decimal("ActualAmount"),
			TaxRate: a.decimal("CategoryTradeTax/RateApplicablePercent|ApplicablePercent"),
		})
	}
	for _, c := range n.all("SpecifiedLogisticsServiceCharge") {
		out = append(out, model.InvoiceAllowance{
			Charge:  true,
			Reason:  c.line("Description"),
			Amount:  c.decimal("AppliedAmount"),
			TaxRate: c.decimal("AppliedTradeTax/RateApplicablePercent|ApplicablePercent"),
		})
	}
	return out
}

// ciiDate reads the qualifiers 102 (20261005) and 203 (with time), and ISO
// dates, which are wrong but do occur.
func ciiDate(n *node, path string) model.Date {
	for _, d := range n.all(path + "/DateTimeString|DateTime") {
		s := strings.TrimSpace(d.text)
		if len(s) == 8 || len(s) == 12 || len(s) == 14 {
			if date := isoDate(s[:4] + "-" + s[4:6] + "-" + s[6:8]); date != "" {
				return date
			}
		}
		if date := isoDate(s); date != "" {
			return date
		}
	}
	return ""
}

// addPaymentMeans keeps the first means, or the first one with an account of
// the payee. The account of the payer, given for direct debits, is never read:
// it belongs to the user and says nothing about the sender.
func addPaymentMeans(inv *model.EInvoice, code, iban, bic string) {
	if inv.IBAN != "" || inv.PaymentMeans != "" && iban == "" {
		return
	}
	inv.PaymentMeans, inv.IBAN, inv.BIC = code, compact(iban), compact(bic)
}

func isTrue(s string) bool { return s == "true" || s == "1" }

func joinLines(n *node, names ...string) string {
	var out []string
	for _, name := range names {
		if s := n.line(name); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, ", ")
}
