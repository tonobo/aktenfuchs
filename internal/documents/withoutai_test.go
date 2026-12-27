package documents_test

import (
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenants"
)

// Who switches an archive or a channel to "without AI" means what waits for a
// provider, too, and can mean everything that is there.
func TestSwitchToWithoutAI(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{documents.Register, tenants.Register, channels.Register}})
	anna := s.User("Anna")
	a := s.As(anna)
	open := func() int {
		s.WaitForJobs()
		return dbtest.Get[int](s.Env, `select count(*) from documents where tenant_id = $1 and ai_policy <> 'none'`, anna.Tenant)
	}
	const waiting = 450 // more than what is done at once
	reset := func() {
		s.Exec(`delete from documents where tenant_id = $1`, anna.Tenant)
		s.Exec(`update tenants set ai_policy_default = 'standard' where id = $1`, anna.Tenant)
		s.Exec(`insert into documents (tenant_id, title, status, channel_id) select $1, 'Rechnung ' || n, 'inbox', (select id from channels where tenant_id = $1 and kind = 'upload')
			from generate_series(1, $2::int) n`, anna.Tenant, waiting)
		s.Exec(`insert into document_ingest (document_id, waits_since, waits_for) select id, now(), 'cap' from documents where tenant_id = $1`, anna.Tenant)
		s.Document(anna.Tenant, "Fertig")
	}
	upload := "/channels/" + string(dbtest.Get[model.ID](s.Env, `select id from channels where tenant_id = $1 and kind = 'upload'`, anna.Tenant))
	for _, tc := range []struct {
		name, path string
		in         body
		want       int
	}{
		{"what waits", "/tenants/" + string(anna.Tenant), body{"aiPolicyDefault": "none"}, 1},
		{"everything", "/tenants/" + string(anna.Tenant), body{"aiPolicyDefault": "none", "aiExisting": true}, 0},
		{"what waits of the channel", upload, body{"aiPolicy": "none"}, 1},
		{"everything of the channel", upload, body{"aiPolicy": "none", "aiExisting": true}, 1},
		{"with AI", "/tenants/" + string(anna.Tenant), body{"aiPolicyDefault": "standard", "aiExisting": true}, waiting + 1},
	} {
		reset()
		expect(t, a, "PATCH", tc.path, tc.in, 200, "")
		if n := open(); n != tc.want {
			t.Errorf("%s: %d documents are open to AI, want %d", tc.name, n, tc.want)
		}
	}
}
