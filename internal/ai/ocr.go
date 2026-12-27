package ai

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/ai/tesseract"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	sourceMistral   = "mistral_ocr"
	sourceTesseract = "tesseract"
	mimePDF         = "application/pdf"
	maxScan         = 50 << 20 // Mistral's limit for a document
)

var (
	// Mistral marks pictures as ![img-0.jpeg](img-0.jpeg). We do not fetch them.
	picture = regexp.MustCompile(`!\[img-[^\]]*\]\(img-[^)]*\)[ \t]*\n?`)

	errScanTooLarge = fmt.Errorf("the scan is too large for the OCR provider: %w", httpx.ErrTooLarge)
)

// OCR reads a scan. Policy none means Tesseract; an error of the provider never
// does.
func (s *service) OCR(ctx context.Context, r model.OCRRequest) (model.OCRResult, error) {
	to, routeErr := s.routeTo(ctx, r.Scope, "ocr")
	err := s.guard(ctx, r.Scope, to.account)
	none := errors.Is(err, errNone)
	if errors.Is(err, errClosed) && (r.Local || routeErr != nil) {
		err = nil // nothing goes out, or not before the owner has decided
	}
	if err != nil && !none {
		return model.OCRResult{}, err
	}
	if none || r.Local {
		return s.tesseract(ctx, r)
	}
	if routeErr != nil && !errors.Is(routeErr, app.ErrUnavailable) {
		return model.OCRResult{}, routeErr
	}
	if to.scanKey == "" {
		return s.tesseract(ctx, r)
	}
	res, err := s.mistral(ctx, to, r)
	if errors.Is(err, errNone) { // switched while we waited or tried again
		return s.tesseract(ctx, r)
	}
	return res, err
}

func (s *service) mistral(ctx context.Context, to route, r model.OCRRequest) (model.OCRResult, error) {
	if len(r.Data) > maxScan {
		return model.OCRResult{}, jobs.Permanent(errScanTooLarge)
	}
	kind := "document_url"
	mime := r.MIME
	if strings.HasPrefix(mime, "image/") {
		kind = "image_url"
	} else {
		mime = mimePDF
	}
	// The file goes inside the request: zero data retention covers /v1/ocr, but
	// not uploads to /v1/files. The name of the file stays here.
	body := map[string]any{
		"model":                         s.cfg.ModelOCR,
		"document":                      map[string]string{"type": kind, kind: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(r.Data)},
		"confidence_scores_granularity": "page",
		"include_blocks":                false,
		"include_image_base64":          false,
	}
	out := model.OCRResult{Source: sourceMistral}
	usage, err := s.send(ctx, call{
		to: to, provider: mistral, path: "/ocr", model: s.cfg.ModelOCR, operation: "ocr", scope: r.Scope, body: body, pages: cmp.Or(r.Pages, 1),
		read: func(answer io.Reader, _ time.Time) (used tokens, err error) {
			out.Pages, used, err = readPages(answer)
			return used, err
		},
	})
	out.Usage = usage
	if err != nil {
		out.Pages = nil
		return out, err
	}
	s.countPages(mistral, out.Pages)
	return out, nil
}

func readPages(answer io.Reader) ([]model.OCRPage, tokens, error) {
	var a struct {
		Pages []struct {
			Index      int    `json:"index"`
			Markdown   string `json:"markdown"`
			Confidence *struct {
				Average *float64 `json:"average_page_confidence_score"`
			} `json:"confidence_scores"`
		} `json:"pages"`
		Usage struct {
			Pages int `json:"pages_processed"`
		} `json:"usage_info"`
	}
	if err := decode(answer, &a); err != nil {
		return nil, tokens{}, err
	}
	used := tokens{pages: a.Usage.Pages}
	if len(a.Pages) == 0 {
		return nil, used, badAnswer("the answer has no pages")
	}
	pages := make([]model.OCRPage, len(a.Pages))
	for i, p := range a.Pages {
		pages[i] = model.OCRPage{N: p.Index + 1, Text: strings.TrimSpace(picture.ReplaceAllString(p.Markdown, ""))}
		if p.Confidence != nil {
			pages[i].Confidence = p.Confidence.Average
		}
	}
	slices.SortStableFunc(pages, func(a, b model.OCRPage) int { return a.N - b.N })
	return pages, used, nil
}

func (s *service) tesseract(ctx context.Context, r model.OCRRequest) (model.OCRResult, error) {
	out := model.OCRResult{Source: sourceTesseract, Usage: model.AIUsage{Provider: sourceTesseract, Model: sourceTesseract, Cost: "0", Currency: "EUR"}}
	pages, err := s.local.Read(ctx, r.Data, r.MIME, r.Lang)
	switch {
	case errors.Is(err, tesseract.ErrMissing):
		s.log.ErrorContext(ctx, "local text recognition does not work", "err", err)
		return out, fmt.Errorf("%w: %w", app.ErrUnavailable, err)
	case errors.Is(err, tesseract.ErrBroken):
		return out, jobs.Permanent(err)
	case err != nil:
		return out, fmt.Errorf("local text recognition: %w", err)
	}
	failed := 0
	for _, p := range pages {
		page := model.OCRPage{N: p.N, Text: p.Text, Confidence: p.Confidence}
		if p.Failed {
			failed++
			page.Confidence = new(float64) // 0: unreadable, not just empty
		}
		out.Pages = append(out.Pages, page)
	}
	if failed > 0 {
		s.log.WarnContext(ctx, "some pages could not be read", "pages", len(pages), "failed", failed)
	}
	out.Usage.Pages = len(pages)
	s.countPages(sourceTesseract, out.Pages)
	return out, nil
}

func (s *service) countPages(provider string, pages []model.OCRPage) {
	s.metrics.OCRPages.WithLabelValues(provider).Add(float64(len(pages)))
	for _, p := range pages {
		if p.Confidence != nil {
			s.metrics.OCRConfidence.WithLabelValues(provider).Observe(*p.Confidence)
		}
	}
}
