// Package ai talks to the AI providers. Nothing else does.
//
// Chat, extraction and embeddings go to Hetzner Inference, which is compatible
// with OpenAI, and scans to Mistral OCR or to Tesseract on this machine. Every
// request to a provider leaves through service.send, which asks the guard
// first. Prompts, answers and the providers' error texts are never logged or
// put into errors.
package ai

import (
	"log/slog"
	"net/http"
	"time"

	"aktenfuchs/internal/ai/tesseract"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/outbound"
)

type service struct {
	cfg     *config.Config
	db      *db.DB
	metrics *metrics.Metrics
	log     *slog.Logger
	http    *http.Client
	own     *http.Client // for addresses that people have entered
	limits  limiter
	tests   *httpx.Limiter // of own accounts, by person
	local   *tesseract.Reader
	times   timeouts
}

type timeouts struct {
	answer time.Duration // for a whole request; Hetzner stops after 300 s
	idle   time.Duration // between two pieces of a stream
	retry  time.Duration // before the first quick retry
}

// Register adds the module to the application.
func Register(a *app.App) error { return register(a, 500*time.Millisecond) }

// WithRetry is Register with another pause before the first quick retry. Tests
// that let a provider fail for days lower it.
func WithRetry(pause time.Duration) func(*app.App) error {
	return func(a *app.App) error { return register(a, pause) }
}

func register(a *app.App, retry time.Duration) error {
	s := &service{
		cfg: a.Config, db: a.DB, metrics: a.Metrics, log: a.Log.With("module", "ai"),
		http: &http.Client{
			Transport: http.DefaultTransport.(*http.Transport).Clone(),
			// Following a redirect would send the document again, past the guard.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		own:   outbound.Client(a.Config, 0), // send has limits of its own
		tests: httpx.NewLimiter(1, 10),
		local: &tesseract.Reader{TempDir: a.Config.TempDir, Lang: a.Config.TesseractLang, Observe: a.Metrics.Tool},
		times: timeouts{answer: 310 * time.Second, idle: 120 * time.Second, retry: retry},
	}
	a.Services.SetAI(s)
	a.Background(app.RoleWeb, "ai prices", s.checkPrices)
	s.routes(a)
	s.ownRoutes(a)
	return nil
}
