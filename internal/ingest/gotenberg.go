package ingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

const (
	convertTimeout = 3 * time.Minute
	maxConverted   = 300 << 20
)

var officeExtensions = map[string]string{
	"application/msword": ".doc", "application/vnd.ms-excel": ".xls", "application/vnd.ms-powerpoint": ".ppt", "application/rtf": ".rtf",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	"application/vnd.oasis.opendocument.text":                                   ".odt", "application/vnd.oasis.opendocument.text-template": ".ott",
	"application/vnd.oasis.opendocument.spreadsheet": ".ods", "application/vnd.oasis.opendocument.spreadsheet-template": ".ots",
	"application/vnd.oasis.opendocument.presentation": ".odp", "application/vnd.oasis.opendocument.presentation-template": ".otp",
	"application/vnd.oasis.opendocument.graphics": ".odg",
}

// errRefused means that Gotenberg cannot read the file.
var errRefused = errors.New("gotenberg refuses the file")

// convert turns an Office file into a PDF. Gotenberg gets a neutral name with
// the extension that belongs to the content: it chooses the program by it.
func (s *service) convert(ctx context.Context, f *spooled, mimeType string) (made *spooled, err error) {
	defer func(start time.Time) { s.app.Metrics.Tool("gotenberg", start, err) }(time.Now())
	var head bytes.Buffer
	form := multipart.NewWriter(&head)
	if _, err := form.CreateFormFile("files", "document"+officeExtensions[mimeType]); err != nil {
		return nil, err
	}
	tail := "\r\n--" + form.Boundary() + "--\r\n"
	ctx, cancel := context.WithTimeout(ctx, convertTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.app.Config.GotenbergURL+"/forms/libreoffice/convert",
		io.MultiReader(&head, f.reader(), strings.NewReader(tail)))
	if err != nil {
		return nil, err
	}
	r.ContentLength = int64(head.Len()) + f.size + int64(len(tail))
	r.Header.Set("Content-Type", form.FormDataContentType())
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(r)
	if err != nil {
		return nil, fmt.Errorf("gotenberg: %w", err)
	}
	defer closeQuietly(resp.Body)
	switch {
	case resp.StatusCode == http.StatusBadRequest:
		return nil, errRefused
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("gotenberg: status %d", resp.StatusCode)
	}
	out, err := spool(s.app.Config.TempDir, resp.Body, maxConverted)
	if errors.Is(err, errTooLarge) {
		return nil, errRefused
	}
	if err != nil {
		return nil, fmt.Errorf("gotenberg: %w", err)
	}
	return out, nil
}
