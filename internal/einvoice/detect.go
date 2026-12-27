package einvoice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tool"
)

const (
	detachTimeout  = 30 * time.Second
	maxAttachments = 20 // tried per PDF
	maxListing     = 1 << 20
)

var (
	// The names the standards prescribe, in the order of preference.
	standardNames = []string{"factur-x.xml", "xrechnung.xml", "zugferd-invoice.xml"}
	listedFile    = regexp.MustCompile(`^([0-9]+): (.*)$`)

	errTooLarge = errors.New("einvoice: attachment too large")
)

type attachment struct {
	index int
	name  string
}

// Detect finds the invoice XML in a PDF, or recognizes a plain XML file. It
// looks at the content and not at the MIME type. PDFs that cannot be read,
// for instance because of a password, have no invoice. A damaged invoice is
// returned, so that Parse can report it.
func (s *Service) Detect(ctx context.Context, _ string, data []byte) (*model.EInvoiceFile, error) {
	if bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
		return detectPDF(ctx, s.TempDir, data)
	}
	return detectXML("", data), ctx.Err()
}

func detectXML(name string, data []byte) *model.EInvoiceFile {
	syntax := rootSyntax(data)
	if syntax == "" {
		return nil
	}
	f := &model.EInvoiceFile{Name: name, Syntax: syntax, XML: data}
	if root, _, err := parseTree(data); err == nil {
		f.Profile = profile(root)
	}
	return f
}

func detectPDF(ctx context.Context, tempDir string, data []byte) (*model.EInvoiceFile, error) {
	ctx, cancel := context.WithTimeout(ctx, detachTimeout)
	defer cancel()
	dir, err := os.MkdirTemp(tempDir, "einvoice-")
	if err != nil {
		return nil, fmt.Errorf("einvoice: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return nil, fmt.Errorf("einvoice: %w", err)
	}

	listing, err := detach(ctx, dir, maxListing, "-list", "-enc", "UTF-8", file)
	if errors.Is(err, errTooLarge) {
		return nil, nil // no invoice looks like that
	}
	if err != nil {
		return nil, err
	}
	for _, a := range attachments(string(listing)) {
		content, err := detach(ctx, dir, maxXML, "-save", strconv.Itoa(a.index), "-o", "/dev/stdout", file)
		if errors.Is(err, errTooLarge) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if f := detectXML(a.name, content); f != nil {
			return f, nil
		}
	}
	return nil, nil
}

// attachments reads the output of pdfdetach -list, likely invoices first.
func attachments(listing string) []attachment {
	var out []attachment
	for row := range strings.Lines(listing) {
		m := listedFile.FindStringSubmatch(strings.TrimRight(row, "\r\n"))
		if m == nil {
			continue
		}
		if i, err := strconv.Atoi(m[1]); err == nil {
			out = append(out, attachment{index: i, name: safeName(m[2])})
		}
	}
	rank := func(a attachment) int {
		name := strings.ToLower(a.name)
		if i := slices.Index(standardNames, name); i >= 0 {
			return i
		}
		if strings.HasSuffix(name, ".xml") {
			return len(standardNames)
		}
		return len(standardNames) + 1
	}
	slices.SortStableFunc(out, func(a, b attachment) int { return rank(a) - rank(b) })
	return out[:min(len(out), maxAttachments)]
}

// safeName makes a file name out of what the PDF says.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, strings.ReplaceAll(s, `\`, "/"))
	if s = path.Base(s); s == "." || s == ".." || s == "/" {
		return "invoice.xml"
	}
	if r := []rune(s); len(r) > 120 {
		s = string(r[len(r)-120:])
	}
	return s
}

// detach runs pdfdetach and returns its output, nil if it cannot read the
// file, or errTooLarge. Attachments go through a pipe, so that a small file
// cannot fill the disk.
func detach(ctx context.Context, dir string, limit int64, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := tool.Command(ctx, dir, "pdfdetach", args...)
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("einvoice: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("einvoice: start pdfdetach: %w", err)
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	if int64(len(out)) > limit {
		cancel()
		_ = cmd.Wait()
		return nil, errTooLarge
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("einvoice: pdfdetach: %w", ctx.Err())
	case errors.As(err, &exit):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("einvoice: pdfdetach: %w", err)
	case readErr != nil:
		return nil, fmt.Errorf("einvoice: pdfdetach: %w", readErr)
	}
	return out, nil
}

// profile names the guideline that the invoice follows, or returns "".
func profile(root *node) string {
	id := strings.ToLower(root.line("CustomizationID"))
	if id == "" {
		id = strings.ToLower(root.line("ExchangedDocumentContext|SpecifiedExchangedDocumentContext/GuidelineSpecifiedDocumentContextParameter/ID"))
	}
	level := id[strings.LastIndex(id, ":")+1:]
	switch {
	case strings.HasPrefix(id, "urn:ferd:"):
		if slices.Contains([]string{"basic", "comfort", "extended"}, level) {
			return "ZUGFeRD 1.0 " + strings.ToUpper(level)
		}
		return "ZUGFeRD 1.0"
	case strings.Contains(id, "xrechnung"):
		return "XRechnung"
	case strings.Contains(id, "peppol"):
		return "Peppol BIS"
	case strings.HasPrefix(id, "urn:cen.eu:en16931:") && !strings.Contains(id, "#"):
		return "EN 16931"
	}
	return map[string]string{"minimum": "MINIMUM", "basicwl": "BASIC WL", "basic": "BASIC", "extended": "EXTENDED"}[level]
}
