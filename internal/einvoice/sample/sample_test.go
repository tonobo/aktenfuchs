package sample_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aktenfuchs/internal/einvoice/sample"
)

func TestPDFShowsTheInvoice(t *testing.T) {
	t.Parallel()
	b, err := sample.ZUGFeRD(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	again, err := sample.ZUGFeRD(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, again) {
		t.Error("two calls give different files")
	}
	path := filepath.Join(t.TempDir(), "a.pdf")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "qpdf", "--check", path).CombinedOutput(); err != nil {
		t.Errorf("qpdf --check: %v\n%s", err, out)
	}
	out, err := exec.CommandContext(t.Context(), "pdftotext", "-layout", "-enc", "UTF-8", path, "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NE-2026-04711", "Nordlicht Energie GmbH", "Jana Sonnenberg", "Ökostrom Tarif Nordwind", "200,80", "50,80", "DE89"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%q is missing in\n%s", want, out)
		}
	}
}

func TestPDFRejectsNonsense(t *testing.T) {
	t.Parallel()
	if _, err := sample.PDF(t.Context(), "", sample.XML(sample.FacturX)); err == nil {
		t.Error("no name, no error")
	}
}
