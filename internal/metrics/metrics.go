// Package metrics defines the Prometheus metrics. Alerts and the dashboards in
// deploy/ use these names, and docs/metrics.md explains each of them. Labels
// hold ids and fixed words, never names, titles or addresses.
package metrics

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/outbound"
)

const namespace = "aktenfuchs"

// Results that several metrics share.
const (
	OK       = "ok"
	Error    = "error"
	Failed   = "failed"
	Refused  = "refused"
	Limited  = "limited"
	Timeout  = "timeout"
	Canceled = "canceled"
	Unknown  = "unknown"
)

var (
	quick = []float64{.0005, .002, .005, .02, .05, .2, 1, 5, 30}               // statements
	short = []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}          // what somebody waits for
	tools = []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300}            // programs and requests to other systems
	slow  = []float64{.1, .5, 1, 2, 5, 10, 30, 60, 120, 300, 600}              // jobs and AI
	long  = []float64{1, 5, 15, 30, 60, 120, 300, 900, 3600, 6 * 3600, 86400}  // with all the waiting
	parts = []float64{.3, .5, .6, .7, .8, .85, .9, .95, .98}                   // from 0 to 1
	sizes = []float64{1e4, 1e5, 5e5, 1e6, 5e6, 1e7, 2.5e7, 5e7, 1e8, 5e8, 1e9} // bytes of files
	steps = []float64{1, 2, 3, 4, 5, 6, 7, 8}
)

var descTemp = desc("temp_bytes", "Disk of the directory for temporary files.", "state")

// Options are the settings.
type Options struct {
	Version string
	TempDir string // empty: the one of the system
	Users   int    // people with series of their own, 0: none
}

// Metrics holds everything the modules count.
type Metrics struct {
	Registry *prometheus.Registry

	HTTPRequests    *prometheus.CounterVec   // method, route, status
	HTTPDuration    *prometheus.HistogramVec // method, route
	HTTPInFlight    prometheus.Gauge
	HTTPPanics      prometheus.Counter
	RateLimited     *prometheus.CounterVec // limit: user, address, login, chat, search, smtp
	Streams         prometheus.Gauge
	StreamsDropped  prometheus.Counter
	Events          *prometheus.CounterVec // type
	Restarts        *prometheus.CounterVec // name
	Logins          *prometheus.CounterVec // method: password, oidc; result: ok, refused, limited
	LoginFailures   prometheus.Counter
	OutboundResults *prometheus.CounterVec   // target: push, webhook, firefly; result
	OutboundTime    *prometheus.HistogramVec // target

	JobDuration      *prometheus.HistogramVec // kind
	JobResults       *prometheus.CounterVec   // kind, result: ok, retry, dead
	JobDelay         *prometheus.HistogramVec // kind
	JobSlots         *prometheus.GaugeVec     // state: busy, total
	JobLeasesLost    prometheus.Counter
	PeriodicDuration *prometheus.SummaryVec // task

	Ingested             *prometheus.CounterVec // source: a model.SourceKind
	IngestFailures       *prometheus.CounterVec // source
	IngestRefusals       *prometheus.CounterVec // reason: too_large, empty, unsupported, internal
	IngestBytes          *prometheus.HistogramVec
	Duplicates           prometheus.Counter
	Filed                *prometheus.CounterVec   // by: person, machine
	Ready                *prometheus.HistogramVec // source
	StepDuration         *prometheus.HistogramVec // step
	ToolDuration         *prometheus.HistogramVec // tool
	ToolRuns             *prometheus.CounterVec   // tool, result: ok, failed, timeout, canceled
	OCRPages             *prometheus.CounterVec   // provider
	OCRConfidence        *prometheus.HistogramVec // provider
	ExtractionConfidence prometheus.Histogram

	AIRequests     *prometheus.CounterVec   // provider, model, feature, result: ok, error, rate_limited
	AIFailures     *prometheus.CounterVec   // provider, model, reason
	AIDuration     *prometheus.HistogramVec // provider, model, feature
	AIFirstToken   *prometheus.HistogramVec // provider, model
	AIWait         *prometheus.HistogramVec // model
	AIQueueFull    *prometheus.CounterVec   // model
	AIInFlight     *prometheus.GaugeVec     // provider
	AITokens       *prometheus.CounterVec   // provider, model, feature, direction: in, out
	AICachedTokens *prometheus.CounterVec   // provider, model, feature
	AICost         *prometheus.CounterVec   // provider, model, feature, currency
	AIUnpriced     *prometheus.CounterVec   // provider, model
	AIRefusals     *prometheus.CounterVec   // purpose, reason: not_allowed, cap, cap_total

	ChatMessages     prometheus.Counter
	ChatAnswers      *prometheus.CounterVec // result: done, stopped, error; again: true, false
	ChatFirstText    prometheus.Histogram
	ChatDuration     prometheus.Histogram
	ChatSteps        prometheus.Histogram
	ChatRunning      prometheus.Gauge
	ChatToolCalls    *prometheus.CounterVec   // tool, result: ok, note, error
	ChatToolDuration *prometheus.HistogramVec // tool
	MCPCalls         *prometheus.CounterVec   // tool, access: oauth, token; result
	MCPDuration      *prometheus.HistogramVec // tool

	OAuthAuthorizations *prometheus.CounterVec // result: allowed, refused, invalid
	OAuthTokens         *prometheus.CounterVec // grant: code, refresh; result: ok, refused, reused, stale
	OAuthRegistrations  *prometheus.CounterVec // result: ok, refused, limited

	SearchDuration prometheus.Histogram
	SearchPhase    *prometheus.HistogramVec // phase: text, embed, near, load
	Searches       *prometheus.CounterVec   // kind: page, quick, tool; result: ok, empty, degraded, error
	SearchDegraded *prometheus.CounterVec   // reason: timeout, limit, provider, not_configured
	SearchVectors  *prometheus.CounterVec   // result: hit, miss

	ChannelPolls    *prometheus.CounterVec   // kind, result: ok, error
	ChannelDuration *prometheus.HistogramVec // kind
	Mails           *prometheus.CounterVec   // via: imap, jmap, smtp; result: taken, known, refused, failed
	TokenRefreshes  *prometheus.CounterVec   // provider: google, microsoft, server; result: ok, ended, operator, error
	SMTPConnections prometheus.Gauge
	SMTPLogins      *prometheus.CounterVec // result: ok, refused, limited, error
	SMTPRefused     *prometheus.CounterVec // reason: unknown, not_ready, login, sender
	SMTPCertificate *prometheus.GaugeVec   // no labels; missing until there is a certificate
	PushMessages    *prometheus.CounterVec // service; result: delivered, gone, retry, refused

	IntegrityErrors  *prometheus.GaugeVec // check: hash, orphan, missing
	IntegrityLastRun prometheus.Gauge     // unix time

	stop func()
}

// New registers all metrics on their own registry. d may be nil; then
// everything about the database is missing. Call Close at the end.
func New(d *db.DB, o Options) *Metrics {
	reg := prometheus.NewRegistry()
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help}, labels)
		reg.MustRegister(c)
		return c
	}
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Name: name, Help: help}, labels)
		reg.MustRegister(g)
		return g
	}
	histogram := func(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
		h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: namespace, Name: name, Help: help, Buckets: buckets}, labels)
		reg.MustRegister(h)
		return h
	}
	summary := func(name, help string, labels ...string) *prometheus.SummaryVec {
		s := prometheus.NewSummaryVec(prometheus.SummaryOpts{Namespace: namespace, Name: name, Help: help}, labels)
		reg.MustRegister(s)
		return s
	}
	one := func(h *prometheus.HistogramVec) prometheus.Histogram {
		return h.WithLabelValues().(prometheus.Histogram)
	}
	m := &Metrics{
		Registry: reg,

		HTTPRequests:    counter("http_requests_total", "HTTP requests.", "method", "route", "status"),
		HTTPDuration:    histogram("http_request_duration_seconds", "Time to answer HTTP requests, without event streams.", prometheus.DefBuckets, "method", "route"),
		HTTPInFlight:    gauge("http_requests_in_flight", "Requests being answered, without event streams.").WithLabelValues(),
		HTTPPanics:      counter("http_panics_total", "Handlers that crashed.").WithLabelValues(),
		RateLimited:     counter("rate_limited_total", "Requests turned down by a limit of our own.", "limit"),
		Streams:         gauge("event_streams", "Browsers that listen for changes.").WithLabelValues(),
		StreamsDropped:  counter("event_streams_dropped_total", "Event streams ended because the browser was too slow.").WithLabelValues(),
		Events:          counter("events_total", "Events that this process has read.", "type"),
		Restarts:        counter("background_restarts_total", "Background work that failed and was started again.", "name"),
		Logins:          counter("logins_total", "Attempts to sign in.", "method", "result"),
		LoginFailures:   counter("login_failures_total", "Failed logins.").WithLabelValues(),
		OutboundResults: counter("outbound_requests_total", "Requests to systems that people have connected.", "target", "result"),
		OutboundTime:    histogram("outbound_request_duration_seconds", "Duration of requests to systems that people have connected.", tools, "target"),

		JobDuration:      histogram("job_duration_seconds", "Run time of background jobs.", slow, "kind"),
		JobResults:       counter("job_results_total", "Finished job runs.", "kind", "result"),
		JobDelay:         histogram("job_queue_delay_seconds", "From the time a job was due to its start.", long, "kind"),
		JobSlots:         gauge("job_slots", "Jobs that run, and that may run at once.", "state"),
		JobLeasesLost:    counter("job_leases_lost_total", "Work stopped because the database did not hear from it in time.").WithLabelValues(),
		PeriodicDuration: summary("periodic_duration_seconds", "Run time of periodic tasks.", "task"),

		Ingested:             counter("ingested_documents_total", "New documents.", "source"),
		IngestFailures:       counter("ingest_failures_total", "Files that could not be taken in.", "source"),
		IngestRefusals:       counter("ingest_refusals_total", "Files that could not be taken in, by reason.", "reason"),
		IngestBytes:          histogram("ingest_file_bytes", "Size of the files that arrive.", sizes, "source"),
		Duplicates:           counter("ingest_duplicates_total", "Files that were already there.").WithLabelValues(),
		Filed:                counter("documents_filed_total", "Documents filed.", "by"),
		Ready:                histogram("document_ready_seconds", "From arrival until a document waits in the inbox or is filed.", long, "source"),
		StepDuration:         histogram("processing_step_duration_seconds", "One step of processing one document.", slow, "step"),
		ToolDuration:         histogram("tool_duration_seconds", "One run of a program that reads or changes files.", tools, "tool"),
		ToolRuns:             counter("tool_runs_total", "Runs of these programs.", "tool", "result"),
		OCRPages:             counter("ocr_pages_total", "Recognized pages.", "provider"),
		OCRConfidence:        histogram("ocr_confidence", "How sure the recognition is of a page.", parts, "provider"),
		ExtractionConfidence: one(histogram("extraction_confidence", "How sure the AI is of title, date and sender of a document.", parts)),

		AIRequests:     counter("ai_requests_total", "Requests to AI providers.", "provider", "model", "feature", "result"),
		AIFailures:     counter("ai_request_failures_total", "Failed requests to AI providers by reason.", "provider", "model", "reason"),
		AIDuration:     histogram("ai_request_duration_seconds", "Duration of requests to AI providers.", slow, "provider", "model", "feature"),
		AIFirstToken:   histogram("ai_first_token_seconds", "From sending a chat request to the first piece of the answer.", tools, "provider", "model"),
		AIWait:         histogram("ai_wait_seconds", "Wait for a free place under our own limit per minute.", short, "model"),
		AIQueueFull:    counter("ai_queue_full_total", "Requests given up because no place was free in time.", "model"),
		AIInFlight:     gauge("ai_requests_in_flight", "Requests to AI providers that run.", "provider"),
		AITokens:       counter("ai_tokens_total", "Tokens used.", "provider", "model", "feature", "direction"),
		AICachedTokens: counter("ai_cached_tokens_total", "The part of the tokens in that was cached.", "provider", "model", "feature"),
		AICost:         counter("ai_cost_total", "Estimated cost.", "provider", "model", "feature", "currency"),
		AIUnpriced:     counter("ai_unpriced_requests_total", "Answers of models whose price is not known.", "provider", "model"),
		AIRefusals:     counter("ai_cap_refusals_total", "Requests that did not go out because of the permission or a cap.", "purpose", "reason"),

		ChatMessages:     counter("chat_messages_total", "Questions asked in the chat.").WithLabelValues(),
		ChatAnswers:      counter("chat_answers_total", "Answers in the chat.", "result", "again"),
		ChatFirstText:    one(histogram("chat_first_text_seconds", "From the question to the first words.", tools)),
		ChatDuration:     one(histogram("chat_answer_duration_seconds", "From the question to the end of the answer.", tools)),
		ChatSteps:        one(histogram("chat_steps", "Requests to the model for one answer.", steps)),
		ChatRunning:      gauge("chat_running", "Answers being written.").WithLabelValues(),
		ChatToolCalls:    counter("chat_tool_calls_total", "Tools used in the chat.", "tool", "result"),
		ChatToolDuration: histogram("chat_tool_duration_seconds", "Run time of tools in the chat.", short, "tool"),
		MCPCalls:         counter("mcp_calls_total", "Tools used by other programs over MCP.", "tool", "access", "result"),
		MCPDuration:      histogram("mcp_call_duration_seconds", "Run time of these tools.", short, "tool"),

		OAuthAuthorizations: counter("oauth_authorizations_total", "Apps that asked a person for access.", "result"),
		OAuthTokens:         counter("oauth_tokens_total", "Connected apps that asked for a token.", "grant", "result"),
		OAuthRegistrations:  counter("oauth_registrations_total", "Apps that introduced themselves.", "result"),

		SearchDuration: one(histogram("search_duration_seconds", "Duration of searches.", prometheus.DefBuckets)),
		SearchPhase:    histogram("search_phase_duration_seconds", "Duration of the parts of a search.", short, "phase"),
		Searches:       counter("searches_total", "Searches.", "kind", "result"),
		SearchDegraded: counter("search_degraded_total", "Searches by words only, by reason.", "reason"),
		SearchVectors:  counter("search_vectors_total", "Vectors of queries that were remembered or not.", "result"),

		ChannelPolls:    counter("channel_polls_total", "Fetches from mailboxes, folders and scanners.", "kind", "result"),
		ChannelDuration: histogram("channel_poll_duration_seconds", "Duration of these fetches.", tools, "kind"),
		Mails:           counter("mails_total", "Mails seen.", "via", "result"),
		TokenRefreshes:  counter("mailbox_token_refreshes_total", "Renewals of the sign-in to mailboxes.", "provider", "result"),
		SMTPConnections: gauge("smtp_connections", "Open connections to the mail receiver.").WithLabelValues(),
		SMTPLogins:      counter("smtp_logins_total", "Sign-ins at the mail receiver.", "result"),
		SMTPRefused:     counter("smtp_recipients_refused_total", "Recipients that the mail receiver did not accept.", "reason"),
		SMTPCertificate: gauge("smtp_certificate_expiry_timestamp_seconds", "End of the certificate for receiving mail."),
		PushMessages:    counter("push_messages_total", "Notifications by device.", "service", "result"),

		IntegrityErrors:  gauge("integrity_errors", "Problems found by the last integrity check.", "check"),
		IntegrityLastRun: gauge("integrity_last_run_timestamp_seconds", "When the last integrity check ended.").WithLabelValues(),

		stop: func() {},
	}
	m.zero()
	gauge("build_info", "Always 1; the labels say what runs.", "version", "goversion").WithLabelValues(o.Version, runtime.Version()).Set(1)
	reg.MustRegister(temp(o.TempDir), collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if d != nil {
		d.Observe(observer{
			query: histogram("db_query_duration_seconds", "One statement, with reading its rows.", quick, "module"),
			tx:    histogram("db_transaction_duration_seconds", "One transaction, without the wait for a connection.", quick, "module"),
			err:   counter("db_errors_total", "Statements that failed.", "module", "reason"),
			wait:  one(histogram("db_pool_wait_seconds", "Wait for a connection.", quick)),
		})
		ctx, cancel := context.WithCancel(context.Background())
		m.stop = cancel
		reg.MustRegister(pool{d}, newCollector(ctx, d, o.Users))
	}
	return m
}

// zero makes series that should exist before something happens: without them
// the first event is no increase. Only for few and known labels.
func (m *Metrics) zero() {
	for vec, values := range map[*prometheus.CounterVec][][]string{
		m.RateLimited:         {{"user"}, {"address"}, {"login"}, {"chat"}, {"search"}, {"smtp"}},
		m.Logins:              {{"password", OK}, {"password", Refused}, {"password", Limited}, {"oidc", OK}, {"oidc", Refused}},
		m.IngestRefusals:      {{"too_large"}, {"empty"}, {"unsupported"}, {"internal"}},
		m.Filed:               {{"person"}, {"machine"}},
		m.ChatAnswers:         {{"done", "false"}, {"stopped", "false"}, {"error", "false"}, {"done", "true"}, {"stopped", "true"}, {"error", "true"}},
		m.SearchDegraded:      {{Timeout}, {"limit"}, {"provider"}, {"not_configured"}},
		m.SearchVectors:       {{"hit"}, {"miss"}},
		m.SMTPLogins:          {{OK}, {Refused}, {Limited}, {Error}},
		m.OAuthTokens:         {{"code", OK}, {"code", Refused}, {"code", "reused"}, {"refresh", OK}, {"refresh", Refused}, {"refresh", "reused"}, {"refresh", "stale"}},
		m.OAuthRegistrations:  {{OK}, {Refused}, {Limited}},
		m.OAuthAuthorizations: {{"allowed"}, {Refused}, {"invalid"}},
		m.SMTPRefused:         {{"unknown"}, {"not_ready"}, {"login"}, {"sender"}},
	} {
		for _, v := range values {
			vec.WithLabelValues(v...)
		}
	}
}

// Close ends reading from the database.
func (m *Metrics) Close() { m.stop() }

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{Registry: m.Registry, ErrorHandling: promhttp.ContinueOnError})
}

// Tool counts one run of a program that began at start.
func (m *Metrics) Tool(name string, start time.Time, err error) {
	result := Failed
	switch {
	case err == nil:
		result = OK
	case errors.Is(err, context.DeadlineExceeded):
		result = Timeout
	case errors.Is(err, context.Canceled):
		result = Canceled
	}
	m.ToolRuns.WithLabelValues(name, result).Inc()
	Since(m.ToolDuration.WithLabelValues(name), start)
}

// Client counts the requests of c to systems of a kind. It changes c.
func (m *Metrics) Client(target string, c *http.Client) *http.Client {
	c.Transport = transport{c.Transport, m, target}
	return c
}

type transport struct {
	http.RoundTripper
	m      *Metrics
	target string
}

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.RoundTripper.RoundTrip(r)
	result := Error
	switch {
	case err == nil:
		result = strconv.Itoa(resp.StatusCode/100) + "xx"
	case outbound.Refused(err):
		result = "blocked"
	}
	t.m.OutboundResults.WithLabelValues(t.target, result).Inc()
	Since(t.m.OutboundTime.WithLabelValues(t.target), start)
	return resp, err
}

// Since notes the time from start until now. Use it with defer.
func Since(o prometheus.Observer, start time.Time) { o.Observe(time.Since(start).Seconds()) }

// observer notes what package db tells.
type observer struct {
	query, tx *prometheus.HistogramVec
	err       *prometheus.CounterVec
	wait      prometheus.Observer
}

func (o observer) Query(module string, d time.Duration, err error) {
	o.query.WithLabelValues(module).Observe(d.Seconds())
	if err != nil {
		o.err.WithLabelValues(module, db.Reason(err)).Inc()
	}
}

func (o observer) Tx(module string, d time.Duration) {
	o.tx.WithLabelValues(module).Observe(d.Seconds())
}

func (o observer) Acquired(d time.Duration) { o.wait.Observe(d.Seconds()) }

// temp is the directory for temporary files.
type temp string

func (t temp) Describe(ch chan<- *prometheus.Desc) { ch <- descTemp }

func (t temp) Collect(ch chan<- prometheus.Metric) {
	dir := string(t)
	if dir == "" {
		dir = os.TempDir()
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) != nil {
		return
	}
	size := float64(fs.Bsize)
	ch <- prometheus.MustNewConstMetric(descTemp, prometheus.GaugeValue, float64(fs.Bavail)*size, "free")
	ch <- prometheus.MustNewConstMetric(descTemp, prometheus.GaugeValue, float64(fs.Blocks)*size, "total")
}
