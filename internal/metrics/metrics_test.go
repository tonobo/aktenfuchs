package metrics_test

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/metrics"
)

var groupTimes = regexp.MustCompile(`(?m)^aktenfuchs_metrics_group_duration_seconds.*`)

// scrape returns the metrics as soon as all groups have been read.
func scrape(t *testing.T, m *metrics.Metrics) string {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		body := w.Body.String()
		if _, err := m.Registry.Gather(); err != nil {
			t.Fatal(err)
		}
		if strings.Count(body, "\naktenfuchs_metrics_group_age_seconds{") == 8 && strings.Contains(body, "\naktenfuchs_database_up 1") {
			return body
		}
		if time.Now().After(end) {
			t.Fatalf("not all groups can be read:\n%s", strings.Join(regexp.MustCompile(`(?m)^aktenfuchs_(metrics_group|database_up).*`).FindAllString(body, -1), "\n"))
		}
	}
}

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, "\n"+w) {
			name, _, _ := strings.Cut(w, "{")
			t.Errorf("missing %s, have\n%s", w, strings.Join(regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(name)+`\b.*`).FindAllString(body, -1), "\n"))
		}
	}
}

func TestScrape(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Document(anna.Tenant, "Geheimer Titel")
	e.Exec(`insert into jobs (kind, tenant_id, run_at) values ('process', $1, now() - interval '1 hour')`, anna.Tenant)
	e.Exec(`insert into channels (tenant_id, kind, name, last_error, last_problem) values ($1, 'imap', 'Postfach', 'timeout', 'login_expired')`, anna.Tenant)
	e.Exec(`insert into periodic (name, last_run_at) values ('core.cleanup', to_timestamp(1800000000)) on conflict (name) do update set last_run_at = excluded.last_run_at`)

	e.Exec(`insert into backup_targets (name, config, secret, test, last_ok_at, problems) values ('Geheimer Ort', '{}', '', '{"holds": true}', to_timestamp(1800000000), '[{"check": "lock", "detail": "Anna"}]')`)

	m := metrics.New(e.DB, metrics.Options{Version: "v1", Users: 20})
	t.Cleanup(m.Close)
	m.Duplicates.Inc()
	scrape(t, m) // its own queries appear in the next one
	body := scrape(t, m)
	contains(t, body,
		`aktenfuchs_database_up 1`,
		`aktenfuchs_jobs{kind="process",state="queued"} 1`,
		`aktenfuchs_job_oldest_queued_seconds{kind="process"} 36`,
		`aktenfuchs_documents{status="filed"} 1`,
		`aktenfuchs_ingest_duplicates_total 1`,
		`aktenfuchs_blob_bytes 0`,
		`aktenfuchs_backup_targets 1`,
		`aktenfuchs_channels{kind="imap",state="failing"} 1`,
		`aktenfuchs_periodic_last_run_timestamp_seconds{task="core.cleanup"} 1.8e+09`,
		`aktenfuchs_build_info{goversion="go`,
		`aktenfuchs_temp_bytes{state="free"} `,
		`aktenfuchs_metrics_group_up{group="ai"} 1`,
		`aktenfuchs_db_pool_connections{state="max"} `,
		`aktenfuchs_db_query_duration_seconds_count{module="metrics"} `,
		`aktenfuchs_table_bytes{part="rows",table="documents"} `,
		`aktenfuchs_table_bytes{part="rows",table="other"} `,
		`aktenfuchs_index_scans_total{index="`,
		`aktenfuchs_database_connections{state="idle_in_transaction"} `,
		`aktenfuchs_database_transactions_total{result="commit"} `,
		`aktenfuchs_active_users{activity="upload",window="30d"} 0`,
	)
	for _, want := range []string{`kind="imap",problem="login_expired"} 1`, `kind="imap"} 1`, `"} 1.8e+09`, `check="lock",target="`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if n := strings.Count(body, "\naktenfuchs_backup_problem{"); n != 6 {
		t.Errorf("%d checks of the backup", n)
	}
	if strings.Contains(body, `aktenfuchs_database_bytes 0`) {
		t.Error("the size of the database is not known")
	}
	for _, secret := range []string{"Geheimer", "Postfach", "Anna"} {
		if strings.Contains(body, secret) {
			t.Errorf("metrics contain %q", secret)
		}
	}
}

func TestPeople(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cora := e.User("Anna"), e.User("Ben"), e.User("Cora")
	firm := e.Tenant("business", "Firma")
	doc := e.Document(anna.Tenant, "Brief")
	e.Document(firm, "Bilanz")
	usage := func(tenant, user any, operation string, cost float64, age string) {
		e.Exec(`insert into ai_usage (tenant_id, user_id, provider, model, operation, tokens_in, tokens_cached, tokens_out, pages, cost, currency, at)
			values ($1, $2, 'hetzner', 'm', $3, 100, 40, 10, 0, $4, 'EUR', now() - $5::interval)`, tenant, user, operation, cost, age)
	}
	usage(anna.Tenant, anna.ID, "chat", 5, "1 hour")
	usage(anna.Tenant, nil, "extract", 2, "3 days")
	usage(anna.Tenant, anna.ID, "embed", 1, "1 hour")
	usage(ben.Tenant, ben.ID, "chat", 4, "1 hour")
	usage(cora.Tenant, cora.ID, "chat", 3, "1 hour")
	usage(firm, nil, "ocr", 7, "100 days")
	for _, a := range []string{"created", "filed", "facts_changed", "facts_changed"} {
		e.Exec(`insert into audit_log (tenant_id, document_id, user_id, action) values ($1, $2, $3, $4)`, anna.Tenant, doc, anna.ID, a)
	}
	e.Exec(`insert into sessions (token_hash, user_id, expires_at, last_seen_at) values ('h', $1, now() + interval '1 day', now() - interval '2 days')`, ben.ID)
	e.Exec(`insert into document_ingest (document_id, auto) values ($1, '{"fields": {"title": {"value": "brief", "by": 2}, "date": {"value": "2026-01-02", "by": 2}}}')`, doc)
	e.Exec(`update documents set correspondent_name = 'Amt' where id = $1`, doc)
	e.Exec(`update documents set added_at = filed_at - interval '1 hour'`)

	m := metrics.New(e.DB, metrics.Options{Users: 2})
	t.Cleanup(m.Close)
	body := scrape(t, m)
	id := func(p dbtest.Person) string { return `user="` + string(p.ID) + `"` }
	contains(t, body,
		`aktenfuchs_ai_usage_cost{currency="EUR",feature="chat",model="m",provider="hetzner",window="1d"} 12`,
		`aktenfuchs_ai_usage_cost{currency="EUR",feature="search",model="m",provider="hetzner",window="7d"} 1`,
		`aktenfuchs_ai_usage_cost{currency="EUR",feature="ocr",model="m",provider="hetzner",window="total"} 7`,
		`aktenfuchs_ai_usage_tokens{direction="cached",feature="chat",model="m",provider="hetzner",window="1d"} 120`,
		`aktenfuchs_user_ai_cost{currency="EUR",feature="chat",`+id(anna)+`,window="total"} 5`,
		`aktenfuchs_user_ai_cost{currency="EUR",feature="extract",`+id(anna)+`,window="7d"} 2`,
		`aktenfuchs_user_ai_cost{currency="EUR",feature="chat",`+id(ben)+`,window="total"} 4`,
		`aktenfuchs_user_ai_cost{currency="EUR",feature="chat",user="other",window="total"} 3`,
		`aktenfuchs_user_ai_cost{currency="EUR",feature="ocr",user="none",window="total"} 7`,
		`aktenfuchs_user_documents{`+id(anna)+`} 1`,
		`aktenfuchs_user_documents{user="none"} 1`,
		`aktenfuchs_user_actions{action="edit",`+id(anna)+`,window="1d"} 2`,
		`aktenfuchs_active_users{activity="any",window="1d"} 1`,
		`aktenfuchs_active_users{activity="any",window="7d"} 2`,
		`aktenfuchs_active_users{activity="file",window="30d"} 1`,
		`aktenfuchs_actions{action="facts_changed",by="person",window="1d"} 2`,
		`aktenfuchs_recognized_documents{result="changed"} 1`,
		`aktenfuchs_recognized_fields{field="title",result="kept"} 1`,
		`aktenfuchs_recognized_fields{field="date",result="changed"} 1`,
		`aktenfuchs_recognized_fields{field="correspondent",result="added"} 1`,
		`aktenfuchs_recognized_fields{field="category",result="missing"} 1`,
		`aktenfuchs_time_to_file_seconds{quantile="0.5"} 3600`,
		`aktenfuchs_users{state="active"} 3`,
	)
	if strings.Contains(body, string(cora.ID)) {
		t.Error("more people than the limit")
	}

	// Who is deleted vanishes, and what they used belongs to nobody.
	e.Exec(`delete from documents where tenant_id = $1`, anna.Tenant)
	e.Exec(`delete from tenants where user_id = $1`, anna.ID)
	e.Exec(`delete from users where id = $1`, anna.ID)
	again := metrics.New(e.DB, metrics.Options{Users: 2})
	t.Cleanup(again.Close)
	if body = scrape(t, again); strings.Contains(body, string(anna.ID)) {
		t.Error("a deleted person is still there")
	}
	nobody := metrics.New(e.DB, metrics.Options{})
	t.Cleanup(nobody.Close)
	if body = scrape(t, nobody); strings.Contains(body, "\naktenfuchs_user_") {
		t.Error("series of people although they are switched off")
	}
}

func TestCaps(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Exec(`update ai_settings set user_cap = 5, total_cap = 20`)
	for _, payer := range []any{anna.ID, nil} {
		e.Exec(`insert into ai_usage (tenant_id, provider, model, operation, purpose, payer_id, cost, cost_eur) values ($1, 'mistral', 'm', 'ocr', 'document', $2, 1.6, 1.5)`, anna.Tenant, payer)
	}
	m := metrics.New(e.DB, metrics.Options{Version: "v1", Users: 20})
	t.Cleanup(m.Close)
	contains(t, scrape(t, m),
		`aktenfuchs_ai_cap_cost 3`,
		`aktenfuchs_ai_cap 20`,
		`aktenfuchs_backup_targets 0`, // an alert needs them also where nobody has set up a backup
		`aktenfuchs_backup_expected 0`,
		`aktenfuchs_backup_ended 0`,
		`aktenfuchs_ai_cap_unassigned_cost 1.5`,
		`aktenfuchs_ai_cap_reserved 0`,
		`aktenfuchs_ai_cap_waiting_documents 0`,
		`aktenfuchs_user_ai_cap_cost{user="`+string(anna.ID)+`"} 1.5`,
		`aktenfuchs_user_ai_cap{user="`+string(anna.ID)+`"} 5`,
	)
}
