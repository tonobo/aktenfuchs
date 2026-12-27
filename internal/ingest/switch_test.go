package ingest_test

import (
	"bytes"
	"io"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenants"
)

// during calls fn when the first byte is read.
type during struct {
	io.Reader
	fn func()
}

func (d *during) Read(p []byte) (int, error) {
	if d.fn != nil {
		d.fn()
		d.fn = nil
	}
	return d.Reader.Read(p)
}

func withSwitches(o *apptest.Options) {
	o.Modules = append(o.Modules, tenants.Register, channels.Register)
}

// Whoever says "without AI", also for what is there, means what is just coming
// in as well.
func TestSwitchToWithoutAIDuringTheIntake(t *testing.T) {
	t.Parallel()
	pdf := textPDF(letter)
	for name, tt := range map[string]struct {
		channel, stored, chosen bool // stored: it is being stored and not read
		want                    model.AIPolicy
	}{
		"archive, reading":     {want: model.AINone},
		"channel, reading":     {channel: true, want: model.AINone},
		"archive, storing":     {stored: true, want: model.AINone},
		"channel, storing":     {channel: true, stored: true, want: model.AINone},
		"a person has decided": {chosen: true, want: model.AIStandard},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t, withSwitches)
			anna := e.User("Anna")
			upload := dbtest.Get[model.ID](e.Env, `select id from channels where tenant_id = $1 and kind = 'upload'`, anna.Tenant)
			path, in := "/tenants/"+string(anna.Tenant), map[string]any{"aiPolicyDefault": "none", "aiExisting": true}
			if tt.channel {
				path, in = "/channels/"+string(upload), map[string]any{"aiPolicy": "none", "aiExisting": true}
			}
			turnOff := func() {
				if status, code := e.As(anna).JSON("PATCH", path, in, nil); status != 200 {
					t.Error(status, code)
				}
			}
			r := model.IngestRequest{Tenant: anna.Tenant, Files: []model.IngestFile{{Name: "a.pdf", Data: &during{bytes.NewReader(pdf), turnOff}}}}
			if tt.chosen {
				r.AIPolicy = model.AIStandard
			}
			done := make(chan struct{})
			if tt.stored {
				// Somebody holds the tag of the channel, so the intake stops right after it has read the policy.
				e.Exec(`with t as (insert into tags (tenant_id, name) values ($1, 'Post') returning id) update channels set default_tag_ids = array(select id from t) where id = $2`, anna.Tenant, upload)
				tx, err := e.Super.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), `select 1 from tags for update`); err != nil {
					t.Fatal(err)
				}
				waiting := func(n int) {
					t.Helper()
					for end := time.Now().Add(10 * time.Second); e.count(`select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`) < n; {
						if time.Now().After(end) {
							t.Errorf("no %d wait", n)
							return
						}
						time.Sleep(5 * time.Millisecond)
					}
				}
				r.Files[0].Data = bytes.NewReader(pdf)
				go func() {
					defer close(done)
					waiting(1)
					off := make(chan struct{})
					go func() { defer close(off); turnOff() }()
					waiting(2)
					if err := tx.Commit(t.Context()); err != nil {
						t.Error(err)
					}
					<-off
				}()
			} else {
				close(done)
			}
			res := e.ingest(anna.Tenant, r)
			<-done
			e.WaitForJobs()
			if got := e.get(anna, res.Items[0].DocumentID); got.AIPolicy != tt.want {
				t.Errorf("the document is %q, want %q", got.AIPolicy, tt.want)
			}
			if n := len(e.fake.Requests("chat")); !tt.stored && (n > 0) != tt.chosen {
				t.Errorf("%d requests", n)
			}
		})
	}
}
