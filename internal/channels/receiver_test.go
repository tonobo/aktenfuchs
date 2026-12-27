package channels_test

import (
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// Without a receiver nobody gets an address at which nothing would arrive.
func TestNoAddressWithoutReceiver(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*config.Config){
		"nothing": func(*config.Config) {},
		"listen":  func(c *config.Config) { c.SMTPListen = "127.0.0.1:2525" },
		"tls":     func(c *config.Config) { c.SMTPTLSListen = "127.0.0.1:2465" },
		"public":  func(c *config.Config) { c.SMTPPublic = "tls://scan.example.org:465" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, func(c *config.Config) { c.SMTPPublic = ""; set(c) })
			anna := s.User("Anna")
			a := s.As(anna)
			receives := name != "nothing"
			if me := apptest.Get[model.Me](a, "/me"); me.Features.Mail != receives {
				t.Errorf("features.mail = %v", me.Features.Mail)
			}
			body := smtpBody(anna.Tenant, "a@scan.example.org")
			if receives {
				if status, code := a.JSON("POST", "/channels", body, nil); status != http.StatusCreated {
					t.Errorf("%d %s", status, code)
				}
				return
			}
			if fields := invalidFields(t, a, "POST", "/channels", body); fields["kind"] != "no_receiver" {
				t.Errorf("%v", fields)
			}
			// One from before stays, can be managed, and its test says what is wrong.
			s.Exec(`insert into channels (tenant_id, kind, name, address, config) values ($1, 'smtp', 'Alt', 'alt@scan.example.org', '{"allowedSenders": ["b@example.org"]}')`, anna.Tenant)
			one := "/channels/" + dbtest.Get[string](s.Env, `select id::text from channels where name = 'Alt'`)
			var out struct {
				OK     bool
				Detail string
			}
			if a.JSON("POST", one+"/test", nil, &out); out.OK || !strings.Contains(out.Detail, "AKTENFUCHS_SMTP_LISTEN") {
				t.Errorf("test: %+v", out)
			}
			if status, code := a.JSON("PATCH", one, object{"name": "Neu"}, nil); status != http.StatusOK {
				t.Errorf("rename: %d %s", status, code)
			}
			if status, code := a.JSON("DELETE", one, nil, nil); status != http.StatusNoContent {
				t.Errorf("delete: %d %s", status, code)
			}
		})
	}
}
