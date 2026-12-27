// Package ingest takes files in and processes them.
//
// Every way in ends in Ingest, which stores the original and queues the job
// "process": it makes a PDF to look at, finds an e-invoice, reads the text and
// draws a thumbnail. "classify" asks the AI for title, facts and suggestions,
// and "embed" for the vectors of the search. Whatever fails, the document stays
// visible with its original and what is known so far.
package ingest

import (
	"log/slog"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/pdf"
)

const (
	jobProcess  = "process"
	jobClassify = "classify"
	jobEmbed    = "embed"

	// Questions to the AI and vectors together always leave one worker free, so
	// that a queue of them never holds up a new document.
	processAtOnce  = 2
	classifyAtOnce = 16 // AI_REQUESTS_PER_MINUTE is the limit, not this: some answers take more than a minute
	embedAtOnce    = 1

	maxLost = 2 // runs of "process" that ended with the server
)

// service implements app.Ingestor.
type service struct {
	app    *app.App
	log    *slog.Logger
	pdf    *pdf.Tools
	limits limits
	// running has room for the jobs "process" of this server. One that has
	// stopped a server before takes all of it.
	running chan struct{}
	large   chan struct{} // see largeTurn
	alone   chan struct{}
}

// limits protect against files that are made to use up memory or disk.
type limits struct {
	file       int64 // one file; Config.MaxUpload
	mail       int64 // one mail as it was sent; Config.MaxMail
	request    int64 // one upload request
	files      int   // in one upload request
	entries    int   // in an archive or a mail, nested ones included
	unpacked   int64 // all files of an archive or a mail, on disk
	held       int64 // of these in memory, small ones first
	depth      int   // of mails and archives within each other
	ocrBatch   int   // pages sent to text recognition at once
	jobBudget  time.Duration
	mailPages  int // recognized of all documents of a mail, unless a person asks for more
	lookedAt   int // pages of a document from a mail that are drawn to see whether they are a scan
	inkTimeout int // failures to draw a page in time, then the text layer decides
	classified int // characters of the text the AI sees
}

// Register adds the module to the application.
func Register(a *app.App) error {
	s := newService(a)
	a.Services.SetIngestor(s)
	s.routes()
	s.jobs()
	return nil
}

func newService(a *app.App) *service {
	s := newServiceWithLimits(a.Config)
	s.app, s.log, s.pdf = a, a.Log.With("module", "ingest"), &pdf.Tools{TempDir: a.Config.TempDir, Observe: a.Metrics.Tool}
	return s
}

func newServiceWithLimits(c *config.Config) *service {
	return &service{
		running: make(chan struct{}, processAtOnce), alone: make(chan struct{}, 1), large: make(chan struct{}, 1),
		limits: limits{
			file: c.MaxUpload, mail: c.MaxMail(), request: max(10*c.MaxUpload, 1<<30), files: 200,
			entries: 500, unpacked: 5 * c.MaxUpload, held: 32 << 20, depth: 4, ocrBatch: 20, mailPages: 300, lookedAt: 3000,
			jobBudget: 30 * time.Minute, inkTimeout: 3, classified: 30000,
		},
	}
}
