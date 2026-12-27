package einvoice

import (
	"strings"

	"aktenfuchs/internal/model"
)

// readUBL reads a UBL 2 Invoice or CreditNote.
func readUBL(root *node) *model.EInvoice {
	sum := root.first("LegalMonetaryTotal")
	inv := &model.EInvoice{
		Number:     root.line("ID"),
		TypeCode:   root.line("InvoiceTypeCode|CreditNoteTypeCode"),
		CreditNote: root.name == "CreditNote",
		IssueDate:  isoDate(root.line("IssueDate")),
		DueDate:    isoDate(root.line("DueDate")),
		Currency:   currency(root.line("DocumentCurrencyCode")),
		Seller:     ublParty(root.first("AccountingSupplierParty/Party")),
		Buyer:      ublParty(root.first("AccountingCustomerParty/Party")),

		LineTotal:      sum.decimal("LineExtensionAmount"),
		AllowanceTotal: sum.decimal("AllowanceTotalAmount"),
		ChargeTotal:    sum.decimal("ChargeTotalAmount"),
		NetTotal:       sum.decimal("TaxExclusiveAmount"),
		GrossTotal:     sum.decimal("TaxInclusiveAmount"),
		Prepaid:        sum.decimal("PrepaidAmount"),
		Rounding:       sum.decimal("PayableRoundingAmount"),
		Payable:        sum.decimal("PayableAmount"),

		PaymentRef:  root.line("PaymentMeans/PaymentID"),
		PaymentNote: strings.Join(appendNew(nil, root.lines("PaymentTerms/Note")...), "\n"),
		Notes:       notes(root.lines("Note")),

		BuyerReference:   root.line("BuyerReference"),
		OrderRef:         root.line("OrderReference/ID"),
		ContractRef:      root.line("ContractDocumentReference/ID"),
		PrecedingInvoice: root.line("BillingReference/InvoiceDocumentReference|CreditNoteDocumentReference/ID"),
		DeliveryDate:     isoDate(root.line("Delivery/ActualDeliveryDate")),
		PeriodStart:      isoDate(root.line("InvoicePeriod/StartDate")),
		PeriodEnd:        isoDate(root.line("InvoicePeriod/EndDate")),
		Allowances:       ublAllowances(root),
	}
	if creditTypes[inv.TypeCode] {
		inv.CreditNote = true
	}
	if inv.DueDate == "" { // the place for it in a credit note
		inv.DueDate = isoDate(root.line("PaymentMeans/PaymentDueDate"))
	}
	for _, means := range root.all("PaymentMeans") {
		addPaymentMeans(inv, means.line("PaymentMeansCode"),
			means.line("PayeeFinancialAccount/ID"), means.line("PayeeFinancialAccount/FinancialInstitutionBranch/ID"))
	}
	if n := inCurrency(root.all("TaxTotal/TaxAmount"), inv.Currency); n != nil {
		inv.TaxTotal = decimal(n.text)
	}
	for _, tax := range root.all("TaxTotal/TaxSubtotal") {
		if inCurrency(tax.all("TaxAmount"), inv.Currency) == nil {
			continue
		}
		inv.Taxes = append(inv.Taxes, model.InvoiceTax{
			Category: tax.line("TaxCategory/ID"),
			Rate:     tax.decimal("TaxCategory/Percent"),
			Base:     tax.decimal("TaxableAmount"),
			Amount:   tax.decimal("TaxAmount"),
		})
		inv.Notes = appendNew(inv.Notes, tax.line("TaxCategory/TaxExemptionReason"))
	}
	for _, item := range root.all("InvoiceLine|CreditNoteLine") {
		inv.Lines = append(inv.Lines, model.InvoiceLine{
			Position:    item.line("ID"),
			Name:        item.line("Item/Name"),
			Description: strings.Join(appendNew(item.lines("Item/Description"), item.lines("Note")...), "\n"),
			Quantity:    item.decimal("InvoicedQuantity|CreditedQuantity"),
			Unit:        item.first("InvoicedQuantity|CreditedQuantity").attr("unitCode"),
			UnitPrice:   unitPrice(item.decimal("Price/PriceAmount"), item.decimal("Price/BaseQuantity")),
			TaxRate:     item.decimal("Item/ClassifiedTaxCategory/Percent"),
			Total:       item.decimal("LineExtensionAmount"),
			PeriodStart: isoDate(item.line("InvoicePeriod/StartDate")),
			PeriodEnd:   isoDate(item.line("InvoicePeriod/EndDate")),
			Allowances:  ublAllowances(item),
		})
	}
	return inv
}

func ublParty(p *node) model.InvoiceParty {
	address := p.first("PostalAddress")
	party := model.InvoiceParty{
		Name:     p.line("PartyLegalEntity/RegistrationName"),
		Street:   joinLines(address, "StreetName", "BuildingNumber", "AdditionalStreetName", "AddressLine/Line"),
		PostCode: address.line("PostalZone"),
		City:     address.line("CityName"),
		Country:  strings.ToUpper(address.line("Country/IdentificationCode")),
		Email:    email(p.line("Contact/ElectronicMail")),
	}
	if party.Name == "" {
		party.Name = p.line("PartyName/Name")
	}
	if party.Email == "" {
		party.Email = email(p.line("EndpointID"))
	}
	for _, scheme := range p.all("PartyTaxScheme") {
		if id := scheme.line("CompanyID"); scheme.line("TaxScheme/ID") == "VAT" {
			party.VATID = id
		} else {
			party.TaxID = id
		}
	}
	return party
}

func ublAllowances(n *node) []model.InvoiceAllowance {
	var out []model.InvoiceAllowance
	for _, a := range n.all("AllowanceCharge") {
		out = append(out, model.InvoiceAllowance{
			Charge:  isTrue(a.line("ChargeIndicator")),
			Reason:  a.line("AllowanceChargeReason"),
			Amount:  a.decimal("Amount"),
			TaxRate: a.decimal("TaxCategory/Percent"),
		})
	}
	return out
}
