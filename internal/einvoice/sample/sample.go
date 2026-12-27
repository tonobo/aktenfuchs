// Package sample has invoices of invented companies for tests and the demo,
// and builds PDFs that carry them. It needs qpdf.
package sample

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tool"
)

// The invoices, for XML.
const (
	FacturX             = "facturx-en16931.xml"          // CII, two tax rates, discounts, part payment; ZUGFeRD 2 alike
	Minimum             = "facturx-minimum.xml"          // CII without lines
	XRechnungCreditNote = "xrechnung-cii-creditnote.xml" // CII, type 381
	XRechnungUBL        = "xrechnung-ubl.xml"            // UBL, direct debit, partly free of tax
	UBLCreditNote       = "ubl-creditnote.xml"           // UBL CreditNote
	ZUGFeRD1            = "zugferd-1.xml"                // ZUGFeRD 1.0, comfort
)

const (
	left, right = 56, 540
	bottom      = 60
	qpdfTimeout = 30 * time.Second
)

//go:embed xml/*.xml
var files embed.FS

var winAnsi = map[rune]byte{'€': 0x80, '„': 0x84, '“': 0x93, '”': 0x94, '’': 0x92, '–': 0x96}

// XML returns a copy of one of the invoices. It panics for unknown names.
func XML(name string) []byte {
	b, err := files.ReadFile("xml/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

// ZUGFeRD returns a PDF with the FacturX invoice attached as factur-x.xml.
func ZUGFeRD(ctx context.Context) ([]byte, error) {
	return PDF(ctx, "factur-x.xml", XML(FacturX))
}

// PDF returns a PDF with xml attached under the given name. Its pages show the
// content of the invoice as text, so that callers can change names, numbers or
// dates in the XML and get a PDF that agrees with it. Equal input gives equal
// bytes. If xml is not an invoice, the page only says so.
//
// The result opens everywhere and is read by Detect, but it is no PDF/A-3.
func PDF(ctx context.Context, name string, xml []byte) ([]byte, error) {
	if name == "" {
		return nil, errors.New("sample: the attachment needs a name")
	}
	inv, err := einvoice.New().Parse(ctx, xml)
	if errors.Is(err, einvoice.ErrInvalid) {
		inv, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, qpdfTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "sample-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	in, att, out := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "attachment"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(in, assemble(pages(inv)), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(att, xml, 0o600); err != nil {
		return nil, err
	}
	const date = "D:20260101000000Z"
	cmd := tool.Command(ctx, "", "qpdf", "--deterministic-id", in,
		"--add-attachment", att, "--key="+name, "--filename="+name, "--mimetype=text/xml",
		"--creationdate="+date, "--moddate="+date, "--description=Invoice data", "--", out)
	if msg, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("sample: qpdf: %w: %s", err, bytes.TrimSpace(msg))
	}
	return os.ReadFile(out)
}

// page collects drawing operators from top to bottom.
type page struct {
	bytes.Buffer
	y float64
}

func (p *page) text(font string, size, x float64, s string) {
	_, _ = fmt.Fprintf(p, "BT /%s %g Tf %g %g Td (%s) Tj ET\n", font, size, x, p.y, encode(s))
}

// number writes s so that it ends at x.
func (p *page) number(font string, size, x float64, s string) {
	p.text(font, size, x-width(s)*size/1000, s)
}

func (p *page) rule() {
	_, _ = fmt.Fprintf(p, "0.6 w %d %g m %d %g l S\n", left, p.y+12, right, p.y+12)
}

func pages(inv *model.EInvoice) []*page {
	p := &page{y: 780}
	all := []*page{p}
	if inv == nil {
		p.text("F1", 11, left, "Dokument mit Anlage")
		return all
	}
	down := func(d float64) {
		if p.y -= d; p.y < bottom {
			p = &page{y: 780}
			all = append(all, p)
		}
	}
	title := "Rechnung"
	if inv.CreditNote {
		title = "Gutschrift"
	}
	p.text("F2", 15, left, inv.Seller.Name)
	down(16)
	p.text("F1", 9, left, address(inv.Seller))
	down(50)
	for _, s := range []string{inv.Buyer.Name, inv.Buyer.Street, inv.Buyer.PostCode + " " + inv.Buyer.City} {
		p.text("F1", 11, left, s)
		down(15)
	}
	down(35)
	p.text("F2", 17, left, title+" "+inv.Number)
	down(22)
	p.text("F1", 10, left, "Datum: "+germanDate(inv.IssueDate))
	if inv.DueDate != "" {
		p.text("F1", 10, 220, "Fällig am: "+germanDate(inv.DueDate))
	}
	down(40)
	p.text("F2", 10, left, "Leistung")
	p.number("F2", 10, 400, "Menge")
	p.number("F2", 10, right, "Betrag "+inv.Currency)
	down(20)
	p.rule()
	for _, l := range inv.Lines {
		p.text("F1", 10, left, l.Name)
		p.number("F1", 10, 400, comma(l.Quantity))
		p.number("F1", 10, right, comma(l.Total))
		down(17)
	}
	down(8)
	p.rule()
	sum := func(font, label, amount string) {
		if amount == "" {
			return
		}
		p.text(font, 10, 300, label)
		p.number(font, 10, right, comma(amount))
		down(17)
	}
	for _, a := range inv.Allowances {
		sign := "-"
		if a.Charge {
			sign = ""
		}
		sum("F1", a.Reason, sign+a.Amount)
	}
	sum("F1", "Nettobetrag", inv.NetTotal)
	for _, t := range inv.Taxes {
		sum("F1", "Umsatzsteuer "+comma(t.Rate)+" %", t.Amount)
	}
	sum("F2", "Gesamtbetrag", inv.GrossTotal)
	sum("F1", "Bereits gezahlt", inv.Prepaid)
	sum("F2", "Zahlbetrag", inv.Payable)
	down(20)
	for s := range strings.Lines(inv.PaymentNote) {
		if s = strings.TrimSpace(s); s != "" && s[0] != '#' {
			p.text("F1", 10, left, s)
			down(15)
		}
	}
	if inv.IBAN != "" {
		p.text("F1", 10, left, "IBAN: "+inv.IBAN)
		down(15)
	}
	if inv.Seller.VATID != "" {
		p.text("F1", 9, left, "USt-IdNr.: "+inv.Seller.VATID)
	}
	return all
}

func address(p model.InvoiceParty) string {
	return strings.Trim(p.Street+", "+p.PostCode+" "+p.City, ", ")
}

func germanDate(d model.Date) string {
	if d == "" {
		return "-"
	}
	return d.Time().Format("02.01.2006")
}

func comma(s string) string { return strings.Replace(s, ".", ",", 1) }

// encode returns s as the inside of a PDF string in WinAnsiEncoding.
func encode(s string) string {
	var b strings.Builder
	for _, r := range s {
		c, ok := winAnsi[r]
		if !ok {
			if c = '?'; r >= 0x20 && r < 0x7f || r >= 0xa0 && r <= 0xff {
				c = byte(r)
			}
		}
		switch {
		case c == '(' || c == ')' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c >= 0x80:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// width is exact for numbers in Helvetica and close enough for short words.
func width(s string) float64 {
	w := 0.0
	for _, r := range s {
		switch r {
		case ',', '.', ' ', 't', 'l', 'i':
			w += 278
		case '-', 'r':
			w += 333
		case 'E', 'R', 'U', 'B', 'M':
			w += 740
		default:
			w += 556
		}
	}
	return w
}

// assemble writes the PDF file around the pages.
func assemble(pages []*page) []byte {
	var kids []string
	for i := range pages {
		kids = append(kids, fmt.Sprintf("%d 0 R", 5+2*i))
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R /Lang (de) >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>",
	}
	for i, p := range pages {
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R /F2 4 0 R >> >> /Contents %d 0 R >>", 6+2*i),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", p.Len(), p.String()))
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objects))
	for i, o := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}
