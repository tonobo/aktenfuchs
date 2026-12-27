package channels_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
)

// Rules of companies: one address can have many, and one company many addresses.
func TestCompanyRules(t *testing.T) {
	t.Parallel()
	p := feedtest.NewProvider(t, false, annaMail)
	s := feedtest.Start(t, func(a *app.App) error {
		if err := mail.Register(a); err != nil {
			return err
		}
		return channels.Register(a)
	}, func(c *config.Config) { c.Google = p.Client })
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.App.Serve(ctx, []app.Role{app.RoleIngest}, nil) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	anna := s.User("Anna")
	a := s.As(anna)
	login := browser(t, a, object{"auth": "google", "address": annaMail}, nil).Query().Get("login")
	var made struct{ ID model.ID }
	if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "imap", "name": "Mail", "login": login, "config": object{"folder": "INBOX", "choose": true, "sinceDays": 0}}, &made); status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, code)
	}
	base := "/channels/" + string(made.ID) + "/mails"
	listed := func() bool { return apptest.Get[choiceSummary](a, base+"/summary").Listed }
	for range 200 {
		if listed() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.Exec(`update channel_polls set next_at = now() + interval '1 day'`)

	n := 0
	add := func(name, address string, company any) {
		t.Helper()
		n++
		s.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sender, sender_name, subject, sent_at, sign, company) values ($1, $2, $3, $4, $5, $6, 'Rechnung', now(), 'likely', $7)`,
			anna.Tenant, made.ID, fmt.Sprint("k", n), n, address, name, company)
	}
	read := func(name, company string) {
		t.Helper()
		s.Exec(`update mailbox_mails set company = $2 where sender_name = $1 and company is null`, name, company)
	}
	rule := func(who string, action any, more, fewer int) {
		t.Helper()
		var got struct{ More, Fewer int }
		if status, code := a.JSON("POST", base+"/rule", object{"sender": who, "action": action}, &got); status != http.StatusOK || got.More != more || got.Fewer != fewer {
			t.Errorf("rule %v for %s: %d %s %+v, want %d and %d", action, who, status, code, got, more, fewer)
		}
	}
	is := func(name, want string) {
		t.Helper()
		if got := dbtest.Get[string](s.Env, `select choice || ' ' || case when held then 'held' else coalesce(rule, '-') end from mailbox_list where sender_name = $1 limit 1`, name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}

	// A rule for one shop is none for the others that write through the same service.
	add("Strom", "service@pay.example.org", "Strom")
	add("Shop", "service@pay.example.org", "Shop")
	rule("strom", "never", 0, 1)
	add("Dritter", "service@pay.example.org", nil)
	is("Strom", "leave never")
	is("Shop", "take -")
	is("Dritter", "unsure held") // until somebody has read whose it is
	read("Dritter", "Dritter")
	is("Dritter", "take -")
	rule("strom", "always", 1, 0)
	add("Vierter", "service@pay.example.org", nil)
	is("Vierter", "take -")

	// "Never" holds for a new address of the company, "always" does not.
	rule("strom", "never", 0, 2) // and Vierter, which is held
	add("Strom neu", "x@strom.example.org", "Strom")
	is("Strom neu", "leave never")
	rule("strom", nil, 3, 0)
	is("Strom", "take -")

	// The rule of a company comes before that of the address, which goes on for all others.
	add("Kraft", "rechnung@kraft.example.org", nil)
	rule("rechnung@kraft.example.org", "always", 0, 0)
	read("Kraft", "Kraft")
	add("Kraft Info", "rechnung@kraft.example.org", nil)
	s.Exec(`update mailbox_mails set sign = 'nothing' where sender_name = 'Kraft Info'`)
	is("Kraft", "take always")
	is("Kraft Info", "take always")
	rule("kraft", "never", 0, 2)
	is("Kraft Info", "unsure held")
	read("Kraft Info", "Info")
	is("Kraft Info", "take always")
	rule("kraft", nil, 1, 0)
	is("Kraft", "take -")
	is("Kraft Info", "take always")

	// The page still shows the address, but the AI has read the company meanwhile.
	add("Neu", "neu@example.org", nil)
	read("Neu", "Neuco")
	rule("neu@example.org", "never", 0, 1)
	is("Neu", "leave never")
	rule("neu@example.org", nil, 1, 0)
	is("Neu", "take -")

	// That changes nothing for a company with a rule of its own, and nothing elsewhere.
	rule("strom", "never", 0, 3)
	rule("service@pay.example.org", "always", 0, 0)
	is("Strom", "leave never")
	rule("service@pay.example.org", "never", 0, 0) // Shop and Dritter have an entry of their own
	is("Vierter", "leave never")
	is("Shop", "take -")
	rule("strom", nil, 2, 0)
	is("Strom", "take -")
	is("Strom neu", "take -")
	rule("service@pay.example.org", nil, 1, 0)
	is("Vierter", "take -")
	if n := dbtest.Get[int](s.Env, `select count(*) from mailbox_rules where sender = 'service@pay.example.org'`); n != 0 {
		t.Errorf("%d rules are left that nobody sees", n)
	}

	// What is ordered does not wait for the AI.
	rule("neuco", "never", 0, 1)
	add("Bestellt", "neu@example.org", nil)
	is("Bestellt", "unsure held")
	s.Exec(`update mailbox_mails set batch = gen_random_uuid() where sender_name = 'Bestellt'`)
	is("Bestellt", "take -")

	if status, _ := a.JSON("POST", base+"/rule", object{"sender": "niemand", "action": "never"}, nil); status != http.StatusConflict {
		t.Errorf("a company without mails: %d", status)
	}
}
