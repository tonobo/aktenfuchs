package einvoice_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/model"
)

func detect(t *testing.T, mime string, data []byte) *model.EInvoiceFile {
	t.Helper()
	f, err := einvoice.New().Detect(t.Context(), mime, data)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	return f
}

func pdf(t *testing.T, name string, xml []byte) []byte {
	t.Helper()
	b, err := sample.PDF(t.Context(), name, xml)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// qpdf changes a PDF with the given options.
func qpdf(t *testing.T, in []byte, args ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(src, in, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "qpdf", append(append([]string{src}, args...), dst)...).CombinedOutput(); err != nil {
		t.Fatalf("qpdf: %v %s", err, out)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDetectPlainXML(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][2]string{
		sample.FacturX:             {"cii", "EN 16931"},
		sample.Minimum:             {"cii", "MINIMUM"},
		sample.ZUGFeRD1:            {"cii", "ZUGFeRD 1.0 COMFORT"},
		sample.XRechnungCreditNote: {"cii", "XRechnung"},
		sample.XRechnungUBL:        {"ubl", "XRechnung"},
		sample.UBLCreditNote:       {"ubl", "EN 16931"},
	} {
		for _, mime := range []string{"application/xml", "text/plain", ""} {
			f := detect(t, mime, sample.XML(name))
			if f == nil {
				t.Errorf("%s as %q: not found", name, mime)
				continue
			}
			equal(t, name, [3]string{f.Name, f.Syntax, f.Profile}, [3]string{"", want[0], want[1]})
			equal(t, name+" content", bytes.Equal(f.XML, sample.XML(name)), true)
		}
	}
}

func TestDetectProfiles(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{
		"urn:factur-x.eu:1p0:basicwl":                                                "BASIC WL",
		"urn:cen.eu:en16931:2017#compliant#urn:factur-x.eu:1p0:basic":                "BASIC",
		"urn:cen.eu:en16931:2017#conformant#urn:factur-x.eu:1p0:extended":            "EXTENDED",
		"urn:cen.eu:en16931:2017#conformant#urn:zugferd.de:2p0:extended":             "EXTENDED",
		"urn:cen.eu:en16931:2017#compliant#urn:zugferd.de:2p0:basic":                 "BASIC",
		"urn:cen.eu:en16931:2017#compliant#urn:xoev-de:kosit:standard:xrechnung_2.3": "XRechnung",
		"urn:cen.eu:en16931:2017#compliant#urn:fdc:peppol.eu:2017:poacc:billing:3.0": "Peppol BIS",
		"urn:cen.eu:en16931:2026":                                                    "EN 16931",
		"urn:example:other":                                                          "",
	} {
		f := detect(t, "application/xml", edit(t, sample.XML(sample.FacturX), "<ram:ID>urn:cen.eu:en16931:2017</ram:ID>", "<ram:ID>"+id+"</ram:ID>"))
		if f == nil {
			t.Fatal("not found")
		}
		equal(t, id, f.Profile, want)
	}
}

func TestDetectIgnoresOtherFiles(t *testing.T) {
	t.Parallel()
	plain := qpdf(t, pdf(t, "factur-x.xml", sample.XML(sample.FacturX)), "--remove-attachment=factur-x.xml")
	for name, data := range map[string][]byte{
		"empty": nil, "text": []byte("Hallo"), "html": []byte("<!DOCTYPE html><html><body>Rechnung &uuml;ber</body></html>"),
		"other xml": []byte(`<?xml version="1.0"?><note/>`), "jpeg": []byte("\xff\xd8\xff\xe0abc"),
		"order-x":    []byte(`<rsm:SCRDMCCBDACIOMessageStructure xmlns:rsm="urn:un:unece:uncefact:data:SCRDMCCBDACIOMessageStructure:100"/>`),
		"broken pdf": []byte("%PDF-1.7\ngarbage"), "pdf without attachment": plain,
		"pdf with other attachment": pdf(t, "daten.xml", []byte("<note/>")),
		"locked pdf":                qpdf(t, pdf(t, "factur-x.xml", sample.XML(sample.FacturX)), "--encrypt", "geheim", "geheim", "256", "--"),
	} {
		f, err := einvoice.New().Detect(t.Context(), "application/pdf", data)
		if f != nil || err != nil {
			t.Errorf("%s: %+v, %v", name, f, err)
		}
	}
}

// A damaged invoice is still reported, so that Parse can say what is wrong.
func TestDetectBrokenInvoice(t *testing.T) {
	t.Parallel()
	xml := sample.XML(sample.FacturX)
	f := detect(t, "application/xml", xml[:len(xml)/2])
	if f == nil || f.Syntax != "cii" {
		t.Fatalf("got %+v", f)
	}
}

func TestDetectPDF(t *testing.T) {
	t.Parallel()
	for name, xml := range map[string][]byte{
		"factur-x.xml":        sample.XML(sample.FacturX),
		"ZUGFeRD-invoice.xml": sample.XML(sample.ZUGFeRD1),
		"zugferd-invoice.xml": sample.XML(sample.FacturX),
		"xrechnung.xml":       sample.XML(sample.XRechnungCreditNote),
		"Rechnung Mai.XML":    sample.XML(sample.XRechnungUBL), // not a standard name
		"rechnung-ü.xml":      sample.XML(sample.FacturX),
	} {
		f := detect(t, "application/pdf", pdf(t, name, xml))
		if f == nil {
			t.Errorf("%s: not found", name)
			continue
		}
		equal(t, "name", f.Name, name)
		equal(t, name+" content", bytes.Equal(f.XML, xml), true)
	}
}

func TestDetectPrefersTheStandardName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	add := func(data []byte, name string, content []byte) []byte {
		p := filepath.Join(dir, "content")
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return qpdf(t, data, "--add-attachment", p, "--key="+name, "--filename="+name, "--")
	}
	b := pdf(t, "a-kopie.xml", sample.XML(sample.UBLCreditNote))
	b = add(b, "../../b.txt", []byte("Lieferschein"))
	b = add(b, "Factur-X.xml", sample.XML(sample.FacturX))
	f := detect(t, "application/pdf", b)
	if f == nil || f.Name != "Factur-X.xml" || f.Syntax != "cii" {
		t.Fatalf("got %+v", f)
	}

	// An attachment that unpacks to far more than an invoice is skipped.
	b = add(pdf(t, "z.xml", sample.XML(sample.FacturX)), "factur-x.xml", append(sample.XML(sample.Minimum), make([]byte, 40<<20)...))
	if len(b) > 1<<20 {
		t.Fatal("the test file is not compressed")
	}
	f = detect(t, "application/pdf", b)
	if f == nil || f.Name != "z.xml" {
		t.Fatalf("after a bomb: %+v", f)
	}
}

// Thousands of attachments with long names must not end in an error, which
// would send the document through all retries.
func TestDetectHugeListing(t *testing.T) {
	t.Parallel()
	b := pdf(t, "factur-x.xml", sample.XML(sample.FacturX))
	dir := t.TempDir()
	content := filepath.Join(dir, "content")
	if err := os.WriteFile(content, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var args []string
	for i := range 40 {
		args = append(args, "--add-attachment", content, fmt.Sprintf("--key=k%d", i), "--filename="+strings.Repeat("n", 30_000), "--")
	}
	if f, err := einvoice.New().Detect(t.Context(), "", qpdf(t, b, args...)); f != nil || err != nil {
		t.Fatalf("got %v, %v", f, err)
	}
}

func TestDetectCanceled(t *testing.T) {
	t.Parallel()
	b := pdf(t, "factur-x.xml", sample.XML(sample.FacturX))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if f, err := einvoice.New().Detect(ctx, "application/pdf", b); f != nil || err == nil {
		t.Fatalf("got %v, %v", f, err)
	}
}

func TestDetectUsesTheTemporaryDirectory(t *testing.T) {
	t.Parallel()
	s := &einvoice.Service{TempDir: t.TempDir() + "/missing"}
	if _, err := s.Detect(t.Context(), "application/pdf", []byte("%PDF-1.4")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("got %v", err)
	}
}
