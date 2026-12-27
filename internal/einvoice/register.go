// Package einvoice reads and renders electronic invoices: CII (ZUGFeRD,
// Factur-X, XRechnung) and UBL (XRechnung, Peppol), as XML files or attached to
// a PDF. The XML stays the authoritative original; everything here is derived.
package einvoice

import (
	"context"
	"errors"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

// ErrInvalid is returned by Parse for everything that is not a readable
// invoice. The messages never quote the document.
var ErrInvalid = errors.New("einvoice: not a readable e-invoice")

// Service implements app.EInvoice. The zero value works.
type Service struct {
	TempDir string // empty: the system's
}

var _ app.EInvoice = (*Service)(nil)

// Register adds the module to the application.
func Register(a *app.App) error {
	a.Services.SetEInvoice(&Service{TempDir: a.Config.TempDir})
	return nil
}

// New returns the service.
func New() *Service { return &Service{} }

// Parse reads the XML of an invoice or credit note. Missing or malformed
// fields stay empty; only a file that is not an invoice at all, is damaged or
// exceeds the limits gives ErrInvalid.
func (*Service) Parse(ctx context.Context, data []byte) (*model.EInvoice, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, syntax, err := parseTree(data)
	if err != nil {
		return nil, err
	}
	var inv *model.EInvoice
	if syntax == syntaxUBL {
		inv = readUBL(root)
	} else {
		inv = readCII(root)
	}
	if inv.TaxTotal == "" {
		inv.TaxTotal = subtract(inv.GrossTotal, inv.NetTotal)
	}
	return inv, nil
}
