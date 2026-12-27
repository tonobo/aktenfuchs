package httpx

import (
	"fmt"
	"net/http"

	"aktenfuchs/internal/model"
)

// Stream sends server-sent events. Use it from one goroutine.
type Stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// NewStream starts the answer. After that errors can only be sent as events.
func NewStream(w http.ResponseWriter) *Stream {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx would hold events back
	w.WriteHeader(http.StatusOK)
	s := &Stream{w: w, rc: http.NewResponseController(w)}
	_ = s.rc.Flush()
	return s
}

// Send writes one event with v as JSON. An error means the client is gone.
func (s *Stream) Send(event string, v any) error {
	b, err := model.MarshalJSON(v) // has no raw line breaks
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return err
	}
	return s.rc.Flush()
}
