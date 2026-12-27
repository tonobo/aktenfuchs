package modules_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

// fixed is what a value of a label may look like: ids, numbers and words of
// ours, routes, versions, names of models.
var fixed = regexp.MustCompile(`^[A-Za-z0-9_.+:/{}$ -]{1,80}$`)

// The way of a document and a question leaves its numbers, and nothing of what
// is in them.
func TestMetricsOfAWholeDay(t *testing.T) {
	t.Parallel()
	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}, Jobs: true, Events: true,
		Config: func(c *config.Config) { fake.Configure(c); c.MetricsUsers = 5 }})
	anna := s.User("Annegret")
	browser := s.As(anna)

	invoice, err := sample.ZUGFeRD(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.App.Services.Ingestor().Ingest(s.Context(anna), model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: model.SourceUpload},
		Files: []model.IngestFile{{Name: "Geheimrechnung.pdf", Data: bytes.NewReader(invoice)}, {Name: "nichts.pdf", Data: bytes.NewReader(nil)}}})
	if err != nil || res.Items[0].DocumentID == "" || res.Items[1].Error == "" {
		t.Fatalf("%+v, %v", res, err)
	}
	s.WaitForJobs()
	doc := res.Items[0].DocumentID
	if status, code := browser.JSON("POST", "/documents/"+string(doc)+"/file", nil, nil); status >= 300 {
		t.Fatal(status, code)
	}
	browser.JSON("GET", "/search?q=Geheimwort", nil, nil)
	browser.JSON("GET", "/search/quick?q=Geheimwort", nil, nil)
	var chat model.Chat
	if status, code := browser.JSON("POST", "/chats", map[string]any{}, &chat); status >= 300 {
		t.Fatal(status, code)
	}
	resp := browser.Request("POST", "/chats/"+string(chat.ID)+"/messages", strings.NewReader(`{"content":"Was kostet die Rechnung im Geheimwort?"}`),
		http.Header{"Content-Type": {"application/json"}})
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	s.WaitForJobs()

	body := ""
	s.Eventually("all groups are read", func() bool {
		w := httptest.NewRecorder()
		s.App.Metrics.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		body = w.Body.String()
		return strings.Count(body, "\naktenfuchs_metrics_group_age_seconds{") >= 7
	})
	if _, err := s.App.Metrics.Registry.Gather(); err != nil {
		t.Error(err)
	}
	for _, want := range []string{
		`aktenfuchs_http_requests_total{method="POST",route="/api/v1/documents/{id}/file"`,
		`aktenfuchs_documents_filed_total{by="person"} 1`,
		`aktenfuchs_document_ready_seconds_count{source="upload"} 1`,
		`aktenfuchs_ingest_refusals_total{reason="empty"} 1`,
		`aktenfuchs_ingest_file_bytes_count{source="upload"} 1`,
		`aktenfuchs_processing_step_duration_seconds_count{step="open"} 1`,
		`aktenfuchs_processing_step_duration_seconds_count{step="files"} 1`,
		`aktenfuchs_processing_step_duration_seconds_count{step="read"} 1`,
		`aktenfuchs_processing_step_duration_seconds_count{step="conclude"} 1`,
		`aktenfuchs_processing_step_duration_seconds_count{step="classify"} 1`,
		`aktenfuchs_processing_step_duration_seconds_count{step="embed"} 1`,
		`aktenfuchs_extraction_confidence_count 1`,
		`aktenfuchs_tool_runs_total{result="ok",tool="qpdf"} `,
		`aktenfuchs_tool_runs_total{result="ok",tool="pdftotext"} 1`,
		`aktenfuchs_job_queue_delay_seconds_count{kind="process"} 1`,
		`aktenfuchs_job_slots{state="total"} 2`,
		`aktenfuchs_job_slots{state="busy"} 0`,
		`aktenfuchs_ai_requests_total{feature="extract",model="extract",provider="hetzner",result="ok"} 1`,
		`aktenfuchs_ai_unpriced_requests_total{model="extract",provider="hetzner"} 1`,
		`aktenfuchs_ai_first_token_seconds_count{model="chat",provider="hetzner"} `,
		`aktenfuchs_ai_requests_in_flight{provider="hetzner"} 0`,
		`aktenfuchs_search_duration_seconds_count `,
		`aktenfuchs_searches_total{kind="page",result="`,
		`aktenfuchs_searches_total{kind="quick",result="empty"} 1`,
		`aktenfuchs_search_phase_duration_seconds_count{phase="text"} `,
		`aktenfuchs_search_vectors_total{result="miss"} `,
		`aktenfuchs_chat_answers_total{again="false",result="done"} 1`,
		`aktenfuchs_chat_first_text_seconds_count 1`,
		`aktenfuchs_chat_running 0`,
		`aktenfuchs_db_query_duration_seconds_count{module="ingest"} `,
		`aktenfuchs_db_transaction_duration_seconds_count{module="documents"} `,
		`aktenfuchs_db_pool_wait_seconds_count `,
	} {
		if !strings.Contains(body, "\n"+want) {
			t.Errorf("missing %s", want)
		}
	}
	series := 0
	for line := range strings.Lines(body) {
		if !strings.HasPrefix(line, "aktenfuchs_") {
			continue
		}
		series++
		for _, m := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(line, -1) {
			if !fixed.MatchString(m[2]) || slices.Contains([]string{"instance", "job", "role"}, m[1]) {
				t.Errorf("label %s=%q", m[1], m[2])
			}
		}
	}
	if series > 4000 {
		t.Errorf("%d series", series)
	}
	t.Logf("%d series, %d bytes", series, len(body))
	for _, secret := range []string{"Geheim", "Annegret", "nichts", string(doc), string(chat.ID)} {
		if strings.Contains(body, secret) {
			t.Errorf("the metrics contain %q", secret)
		}
	}
}
