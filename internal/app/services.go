package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// Errors that cross module borders. Check them with errors.Is.
var (
	// ErrUnavailable means that a module is missing or not configured.
	ErrUnavailable error = httpx.ErrUnavailable
	// ErrPolicyNone means that a document must not go to an AI provider, or
	// that the actor cannot see it any more. Do not retry.
	ErrPolicyNone = fmt.Errorf("AI policy: %w", httpx.ErrForbidden.With("The document is excluded from AI."))
	// These mean that whoever pays for a request may not use AI now. Nothing
	// was sent. See AIWaits.
	ErrAINotAllowed error = &httpx.Error{Status: http.StatusForbidden, Code: "ai_not_allowed", Message: "An administrator has not switched on AI for this person."}
	ErrAICap        error = &httpx.Error{Status: http.StatusPaymentRequired, Code: "ai_cap", Message: "The monthly limit for AI is reached."}
	ErrAICapTotal   error = &httpx.Error{Status: http.StatusPaymentRequired, Code: "ai_cap_total", Message: "The monthly limit for AI of this installation is reached."}
	// The own AI of a person or tenant cannot be used now. Nothing goes to that
	// of the installation instead.
	ErrAIOwnCap     error = &httpx.Error{Status: http.StatusPaymentRequired, Code: "ai_own_cap", Message: "The limit that was set for the own AI is reached."}
	ErrAIOwnOff     error = &httpx.Error{Status: http.StatusForbidden, Code: "ai_own_off", Message: "An administrator has switched off own AI accounts."}
	ErrAIOwnStopped error = &httpx.Error{Status: http.StatusConflict, Code: "ai_own_stopped", Message: "The own AI account is gone. Somebody has to choose again."}
	// ErrAIOwnFailed means that the provider of an own account does not work.
	ErrAIOwnFailed error = &httpx.Error{Status: http.StatusBadGateway, Code: "ai_own_failed", Message: "The own AI does not answer. Its owner sees why in the settings."}
	// ErrAIClosed means that a document must not go to the AI that would answer,
	// because its owner keeps to another one.
	ErrAIClosed error = &httpx.Error{Status: http.StatusForbidden, Code: "ai_closed", Message: "The owner of this document does not let your AI read it."}
	// ErrAINoMeaning means that the provider has no vectors that fit those of
	// this installation. Texts are found by their words only.
	ErrAINoMeaning error = &httpx.Error{Status: http.StatusConflict, Code: "ai_no_meaning", Message: "The own AI has no search by meaning."}
	// ErrAIUseless means that the model has answered, but twice not as asked. The
	// next answer to the same text would cost as much and hardly be better.
	ErrAIUseless = errors.New("the AI has given no usable answer")
	// ErrAISilent means that the model has ended a chat turn without a word.
	ErrAISilent = errors.New("the AI has said nothing")
	// ErrAIBusy means that there is room below the limit, but requests on their
	// way may need it. It passes within seconds.
	ErrAIBusy error = &httpx.Error{Status: http.StatusTooManyRequests, Code: "ai_busy", Message: "Other requests to the AI have to end first."}
)

// What a document waits for if AI may not be used, as in document_ingest.
const (
	WaitsNotAllowed = "not_allowed"
	WaitsCap        = "cap"
	WaitsCapTotal   = "cap_total"
	WaitsOwnCap     = "own_cap"
	WaitsOwnOff     = "own_off"
	WaitsOwnStopped = "own_stopped"
)

// AIWaits says what has to change before a refused request can go out, or "" if
// err is something else. Do not retry before: what waits goes on by itself.
func AIWaits(err error) string {
	switch {
	case errors.Is(err, ErrAINotAllowed):
		return WaitsNotAllowed
	case errors.Is(err, ErrAICap):
		return WaitsCap
	case errors.Is(err, ErrAICapTotal):
		return WaitsCapTotal
	case errors.Is(err, ErrAIOwnCap):
		return WaitsOwnCap
	case errors.Is(err, ErrAIOwnOff):
		return WaitsOwnOff
	case errors.Is(err, ErrAIOwnStopped):
		return WaitsOwnStopped
	}
	return ""
}

// AI talks to the providers. It is the only way to do so. All methods check
// AIScope, record usage and cost, and act with the rights of the actor in ctx.
//
// A passing problem (rate limit, timeout, 5xx) comes back wrapped in
// jobs.RetryAfter, so a job handler can simply return it. An empty API key is
// ErrUnavailable. If the one who pays may not use AI now, see AIWaits.
type AI interface {
	// Chat asks the chat model. onText gets the answer piece by piece and may
	// be nil; an error from it ends the request.
	Chat(ctx context.Context, r model.ChatRequest, onText func(delta string) error) (model.ChatResult, error)
	// Extract fills out, a pointer to a struct, with an answer that follows the
	// schema. After one failed repair it gives up with an error.
	Extract(ctx context.Context, r model.ExtractRequest, out any) (model.AIUsage, error)
	// Embed turns texts into vectors.
	Embed(ctx context.Context, r model.EmbedRequest) (model.EmbedResult, error)
	// OCR reads text from a scan. With Local, or if a document in the scope has
	// policy none, Tesseract does it on this machine; otherwise the configured
	// provider. It never changes the provider because of an error.
	OCR(ctx context.Context, r model.OCRRequest) (model.OCRResult, error)
}

// Ingestor takes files in. Upload, mail, scanner, watch folder and import all
// end here.
type Ingestor interface {
	// Ingest stores the originals and queues their processing. When it returns
	// without error, everything is committed. The actor in ctx must be editor
	// of the tenant; channel workers use tenancy.TenantActor. A problem with one
	// file is reported in its item and does not affect the others.
	Ingest(ctx context.Context, r model.IngestRequest) (model.IngestResult, error)
	// Reprocess queues the processing of an existing document in tx.
	Reprocess(ctx context.Context, tx pgx.Tx, document model.ID, o model.ReprocessOptions) error
	// Join makes one document of several. They stand behind it until
	// Documents.Apart.
	Join(ctx context.Context, r JoinRequest) (model.ID, error)
}

// JoinRequest is for Ingestor.Join. Check and Then may be nil; an error of them
// ends it, and nothing has changed.
type JoinRequest struct {
	IDs   []model.ID                                                 // in this order
	Check func(ctx context.Context, tx pgx.Tx) error                 // when nobody else can change the documents any more
	Then  func(ctx context.Context, tx pgx.Tx, whole model.ID) error // in the same transaction
}

// Documents reads and changes documents with the rights of the actor in ctx.
// Methods without tx open their own transaction: do not call them inside one.
type Documents interface {
	// Get returns one document, or httpx.ErrNotFound.
	Get(ctx context.Context, id model.ID) (model.DocumentDetail, error)
	// ByIDs returns the visible ones of ids, in the order given.
	ByIDs(ctx context.Context, ids []model.ID) ([]model.Document, error)
	// File moves a document from the inbox to the archive, confirms suggested
	// tags, derives deadlines, tells the Notifier and writes history. Tags that
	// would share it with somebody new stay suggested, and a share suggestion is
	// stored. auto says that nobody has looked at it.
	File(ctx context.Context, tx pgx.Tx, id model.ID, auto bool) error
	// SetAIPolicy changes the policy. "none" deletes the embeddings, "standard"
	// queues processing.
	SetAIPolicy(ctx context.Context, tx pgx.Tx, id model.ID, p model.AIPolicy) error
	// WithoutAI is for an owner, or a channel of it, that has just been switched
	// to "none": the documents that wait for a provider are "none" as well, and
	// with existing all others.
	WithoutAI(ctx context.Context, tx pgx.Tx, tenant, channel model.ID, existing bool) error
	// Trash puts a document of the actor into the trash, Restore takes it out.
	// If it is a part of a stack, that is taken apart first.
	Trash(ctx context.Context, tx pgx.Tx, id model.ID) error
	Restore(ctx context.Context, tx pgx.Tx, id model.ID) error
	// Apart brings back the documents that this one was joined from, and puts
	// it into the trash. It returns them in their order.
	Apart(ctx context.Context, tx pgx.Tx, id model.ID) ([]model.ID, error)
	// AddTags confirms tags by name, creating missing ones. On a document
	// shared with the actor they become the actor's own tags.
	AddTags(ctx context.Context, tx pgx.Tx, id model.ID, names []string) error
	// AddLink connects a document with something else; the same target twice is
	// one link.
	AddLink(ctx context.Context, tx pgx.Tx, id model.ID, l model.Link) error
}

// Searcher finds documents with the rights of the actor in ctx.
type Searcher interface {
	Search(ctx context.Context, r model.SearchRequest) (model.SearchResponse, error)
}

// EInvoice reads electronic invoices. It needs no actor.
type EInvoice interface {
	// Detect finds the invoice XML in a PDF, or recognizes a plain XML file.
	// It returns nil without error if there is none.
	Detect(ctx context.Context, mime string, data []byte) (*model.EInvoiceFile, error)
	// Parse reads the XML of EInvoiceFile.
	Parse(ctx context.Context, xml []byte) (*model.EInvoice, error)
	// Render makes a self-contained HTML page. lang is de or en.
	Render(inv *model.EInvoice, lang string) ([]byte, error)
	// Facts returns the invoice fields as facts of source einvoice.
	Facts(inv *model.EInvoice) []model.Fact
}

// Notifier tells people and other systems. Everything is queued in tx and sent
// by a job, so it costs nothing in a request.
type Notifier interface {
	Notify(ctx context.Context, tx pgx.Tx, n model.Notification) error
	// DocumentFiled queues the webhooks and the Firefly match. Documents.File
	// calls it. Both are silent about old documents that come in by themselves.
	DocumentFiled(ctx context.Context, tx pgx.Tx, document model.ID) error
}

// Deadlines keeps due dates and reminders.
type Deadlines interface {
	// Derive brings the derived deadlines in line with the facts of the
	// document. Call it after every change of facts.
	Derive(ctx context.Context, tx pgx.Tx, document model.ID) error
	// CreateReminder adds a manual reminder in the actor's own tenant.
	CreateReminder(ctx context.Context, tx pgx.Tx, document model.ID, date model.Date, note string) (model.Deadline, error)
}

// Facts answers questions about amounts and dates, for the statistics and for
// the chat, with the rights of the actor in ctx.
type Facts interface {
	Query(ctx context.Context, q model.FactsQuery) (model.FactsResult, error)
}

// Exporter writes the documents one tenant owns as ZIP files that can be read
// without aktenfuchs.
type Exporter interface {
	// Export calls create for one part after the other, writes a complete ZIP
	// file to it and closes it. The writes are sequential. After an error the
	// last part is incomplete and has to be thrown away. A damaged stored file is
	// no error, it is counted. Export acts for the tenant itself and must not be
	// called inside a transaction.
	Export(ctx context.Context, r model.ExportRequest, create func(name string) (io.WriteCloser, error)) (model.ExportResult, error)
}

// Services connects the modules. A module sets its own service in Register and
// gets others when it needs them, not in Register. A getter never returns nil:
// all methods of a missing service return ErrUnavailable.
type Services struct {
	mu        sync.RWMutex
	ai        AI
	ingestor  Ingestor
	documents Documents
	searcher  Searcher
	einvoice  EInvoice
	notifier  Notifier
	deadlines Deadlines
	facts     Facts
	exporter  Exporter
}

func (s *Services) SetAI(v AI)               { set(s, &s.ai, v) }
func (s *Services) SetIngestor(v Ingestor)   { set(s, &s.ingestor, v) }
func (s *Services) SetDocuments(v Documents) { set(s, &s.documents, v) }
func (s *Services) SetSearcher(v Searcher)   { set(s, &s.searcher, v) }
func (s *Services) SetEInvoice(v EInvoice)   { set(s, &s.einvoice, v) }
func (s *Services) SetNotifier(v Notifier)   { set(s, &s.notifier, v) }
func (s *Services) SetDeadlines(v Deadlines) { set(s, &s.deadlines, v) }
func (s *Services) SetFacts(v Facts)         { set(s, &s.facts, v) }
func (s *Services) SetExporter(v Exporter)   { set(s, &s.exporter, v) }

func (s *Services) AI() AI               { return get[AI](s, &s.ai, unavailable{}) }
func (s *Services) Ingestor() Ingestor   { return get[Ingestor](s, &s.ingestor, unavailable{}) }
func (s *Services) Documents() Documents { return get[Documents](s, &s.documents, unavailable{}) }
func (s *Services) Searcher() Searcher   { return get[Searcher](s, &s.searcher, unavailable{}) }
func (s *Services) EInvoice() EInvoice   { return get[EInvoice](s, &s.einvoice, unavailableEInvoice{}) }
func (s *Services) Notifier() Notifier   { return get[Notifier](s, &s.notifier, unavailable{}) }
func (s *Services) Deadlines() Deadlines { return get[Deadlines](s, &s.deadlines, unavailable{}) }
func (s *Services) Facts() Facts         { return get[Facts](s, &s.facts, unavailable{}) }
func (s *Services) Exporter() Exporter   { return get[Exporter](s, &s.exporter, unavailable{}) }

func set[T any](s *Services, field *T, v T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*field = v
}

func get[T any](s *Services, field *T, missing T) T {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if any(*field) == nil {
		return missing
	}
	return *field
}

// unavailable stands in for every missing service. EInvoice has its own type,
// because its Facts is a method and not a query.
type unavailable struct{}

func (unavailable) Chat(context.Context, model.ChatRequest, func(string) error) (model.ChatResult, error) {
	return model.ChatResult{}, ErrUnavailable
}

func (unavailable) Extract(context.Context, model.ExtractRequest, any) (model.AIUsage, error) {
	return model.AIUsage{}, ErrUnavailable
}

func (unavailable) Embed(context.Context, model.EmbedRequest) (model.EmbedResult, error) {
	return model.EmbedResult{}, ErrUnavailable
}

func (unavailable) OCR(context.Context, model.OCRRequest) (model.OCRResult, error) {
	return model.OCRResult{}, ErrUnavailable
}

func (unavailable) Ingest(context.Context, model.IngestRequest) (model.IngestResult, error) {
	return model.IngestResult{}, ErrUnavailable
}

func (unavailable) Reprocess(context.Context, pgx.Tx, model.ID, model.ReprocessOptions) error {
	return ErrUnavailable
}
func (unavailable) Join(context.Context, JoinRequest) (model.ID, error) {
	return "", ErrUnavailable
}

func (unavailable) Get(context.Context, model.ID) (model.DocumentDetail, error) {
	return model.DocumentDetail{}, ErrUnavailable
}

func (unavailable) ByIDs(context.Context, []model.ID) ([]model.Document, error) {
	return nil, ErrUnavailable
}

func (unavailable) File(context.Context, pgx.Tx, model.ID, bool) error { return ErrUnavailable }
func (unavailable) Trash(context.Context, pgx.Tx, model.ID) error      { return ErrUnavailable }
func (unavailable) Restore(context.Context, pgx.Tx, model.ID) error    { return ErrUnavailable }
func (unavailable) Apart(context.Context, pgx.Tx, model.ID) ([]model.ID, error) {
	return nil, ErrUnavailable
}

func (unavailable) SetAIPolicy(context.Context, pgx.Tx, model.ID, model.AIPolicy) error {
	return ErrUnavailable
}

func (unavailable) WithoutAI(context.Context, pgx.Tx, model.ID, model.ID, bool) error {
	return ErrUnavailable
}

func (unavailable) AddTags(context.Context, pgx.Tx, model.ID, []string) error { return ErrUnavailable }

func (unavailable) AddLink(context.Context, pgx.Tx, model.ID, model.Link) error {
	return ErrUnavailable
}

func (unavailable) Search(context.Context, model.SearchRequest) (model.SearchResponse, error) {
	return model.SearchResponse{}, ErrUnavailable
}

func (unavailable) Notify(context.Context, pgx.Tx, model.Notification) error { return ErrUnavailable }

func (unavailable) DocumentFiled(context.Context, pgx.Tx, model.ID) error { return ErrUnavailable }

func (unavailable) Derive(context.Context, pgx.Tx, model.ID) error { return ErrUnavailable }

func (unavailable) CreateReminder(context.Context, pgx.Tx, model.ID, model.Date, string) (model.Deadline, error) {
	return model.Deadline{}, ErrUnavailable
}

func (unavailable) Query(context.Context, model.FactsQuery) (model.FactsResult, error) {
	return model.FactsResult{}, ErrUnavailable
}

func (unavailable) Export(context.Context, model.ExportRequest, func(string) (io.WriteCloser, error)) (model.ExportResult, error) {
	return model.ExportResult{}, ErrUnavailable
}

type unavailableEInvoice struct{}

func (unavailableEInvoice) Detect(context.Context, string, []byte) (*model.EInvoiceFile, error) {
	return nil, ErrUnavailable
}

func (unavailableEInvoice) Parse(context.Context, []byte) (*model.EInvoice, error) {
	return nil, ErrUnavailable
}

func (unavailableEInvoice) Render(*model.EInvoice, string) ([]byte, error) {
	return nil, ErrUnavailable
}

func (unavailableEInvoice) Facts(*model.EInvoice) []model.Fact { return nil }
