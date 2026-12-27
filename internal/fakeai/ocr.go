package fakeai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

const minLikeness = 0.5 // share of words a scan must have in common with a known page

type scanned struct {
	pages  []string
	size   int
	status int // 0 if it could be read
	reason string
}

// readScan checks an OCR request like Mistral does and reads the file.
func (s *Server) readScan(ctx context.Context, body []byte) *scanned {
	refuse := func(status int, reason string) *scanned { return &scanned{status: status, reason: reason} }
	var r struct {
		Model    string `json:"model"`
		Document struct {
			Type        string `json:"type"`
			DocumentURL string `json:"document_url"`
			ImageURL    string `json:"image_url"`
		} `json:"document"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return refuse(http.StatusUnprocessableEntity, "invalid request")
	}
	if !slices.Contains(ocrModels, r.Model) {
		return refuse(http.StatusBadRequest, "Invalid model: "+r.Model)
	}
	url := r.Document.DocumentURL
	if r.Document.Type == "image_url" {
		url = r.Document.ImageURL
	}
	kind, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
	if !strings.HasPrefix(url, "data:") || !ok {
		return refuse(http.StatusBadRequest, "the fake reads only data URLs")
	}
	if strings.HasPrefix(kind, "image/") != (r.Document.Type == "image_url") {
		return refuse(http.StatusBadRequest, "wrong document type for "+kind)
	}
	file, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return refuse(http.StatusBadRequest, "invalid base64")
	}
	pages, err := s.ocr.Read(ctx, file, kind, "")
	if err != nil {
		return refuse(http.StatusBadRequest, "the file cannot be read")
	}
	out := &scanned{size: len(file)}
	for _, p := range pages {
		out.pages = append(out.pages, s.trueText(p.Text))
	}
	return out
}

// trueText returns the known page that the scan shows, or else the text as read.
func (s *Server) trueText(read string) string {
	s.mu.Lock()
	known := slices.Clone(s.known)
	s.mu.Unlock()
	seen := wordSet(read)
	best, likeness := read, minLikeness
	for _, page := range known {
		words := wordSet(page)
		common := 0
		for w := range words {
			if seen[w] {
				common++
			}
		}
		if total := len(seen) + len(words) - common; total > 0 {
			if l := float64(common) / float64(total); l > likeness {
				best, likeness = page, l
			}
		}
	}
	return best
}

func wordSet(text string) map[string]bool {
	set := map[string]bool{}
	for _, w := range words(text) {
		set[w] = true
	}
	return set
}

func (s *Server) answerScan(w http.ResponseWriter, model string, scan *scanned, f Failure) {
	if scan.status != 0 {
		fail(w, scan.status, scan.reason)
		return
	}
	pages := make([]map[string]any, len(scan.pages))
	for i, text := range scan.pages {
		pages[i] = map[string]any{
			"index": i, "markdown": text, "images": []any{}, "tables": []any{}, "hyperlinks": []any{}, "header": nil, "footer": nil,
			"dimensions":        map[string]int{"dpi": 200, "height": scanHeight, "width": scanWidth},
			"confidence_scores": map[string]any{"average_page_confidence_score": 0.97, "minimum_page_confidence_score": 0.81},
		}
	}
	if f.Garbage {
		writeJSON(w, map[string]any{"object": "nonsense"})
		return
	}
	if f.Cut {
		breakOff(w, []byte(`{"pages":[{"index":0,"mark`))
	}
	writeJSON(w, map[string]any{"model": model, "pages": pages, "document_annotation": nil,
		"usage_info": map[string]int{"pages_processed": len(pages), "doc_size_bytes": scan.size}})
}
