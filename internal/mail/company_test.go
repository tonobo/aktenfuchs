package mail

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/dbtest"
)

func TestCompanies(t *testing.T) {
	t.Parallel()
	x := startList(t)
	down := false
	ai := &judgeAI{say: func(string) (string, error) { return "nothing", nil }, company: func(p string) (string, error) {
		switch {
		case down:
			return "", fmt.Errorf("no answer: %w", app.ErrUnavailable)
		case strings.Contains(p, "strom"):
			return "Strom & Gas", nil
		case strings.Contains(p, "defekt"):
			return "", errors.New("no valid answer")
		case strings.Contains(p, "adresse"):
			return "x@example.org", nil
		}
		return "", nil
	}}
	x.App.Services.SetAI(ai)
	bill := func(n int, name, address string) {
		x.add(t, strings.Replace(withFile(fmt.Sprint(n), "Rechnung", "Hallo", "application/pdf", "rechnung.pdf"), "From: ", fmt.Sprintf("From: %s <%s>\r\nX-Old: ", name, address), 1), time.Now())
	}
	bill(1, "Strom GmbH", "a@strom.example.org")
	bill(2, "Strom Service", "b@strom-neu.example.org")
	bill(3, "Kai", "kai@example.org")
	bill(4, "Defekt", "defekt@example.org")
	bill(5, "Adresse", "adresse@example.org")
	x.add(t, plain("6", "Privat", "Hallo"), time.Now())
	x.all(t)
	if len(ai.senders) != 0 {
		t.Fatalf("senders went to the AI without permission: %q", ai.senders)
	}
	// The rule of an address goes on for its companies.
	x.Exec(`insert into mailbox_rules (tenant_id, channel_id, sender, action) values ($1, $2, 'b@strom-neu.example.org', 'always'), ($1, $2, 'kai@example.org', 'never')`, x.c.Tenant, x.c.ID)
	x.Exec(`update channels set judging_since = now() where id = $1`, x.c.ID)
	down = true
	x.all(t)
	names := func() string {
		return dbtest.Get[string](x.Env, `select string_agg(split_part(sender, '@', 1) || '=' || coalesce(company, '?') || ':' || coalesce(rule, '-') || ':' || choice, ' ' order by uid) from mailbox_list where sign = 'likely'`)
	}
	if got := names(); strings.Count(got, "=?:") != 5 {
		t.Errorf("after an outage: %s", got)
	}
	down = false
	x.all(t)
	if got, want := names(), "a=Strom & Gas:-:take b=Strom & Gas:always:take kai=?:never:leave defekt=:-:take adresse=:-:take"; got != want {
		t.Errorf("%s\nnot %s", got, want)
	}
	for _, p := range ai.senders {
		if strings.Contains(p, "kai@") || strings.Contains(p, "Privat") {
			t.Errorf("asked about a mail that does not fit: %s", p)
		}
	}

	// A useless answer is paid for once.
	ai.company = func(string) (string, error) { return "", app.ErrAIUseless }
	bill(9, "Wirr", "wirr@example.org")
	x.all(t)
	x.all(t)
	if got := names(); !strings.HasSuffix(got, "wirr=:-:take") {
		t.Errorf("useless: %s", got)
	}
	ai.company = func(string) (string, error) { return "Strom & Gas", nil }

	// Another mail of a known sender asks nobody. A stranger with the name gets no rule.
	n := len(ai.senders)
	bill(7, "Strom Service", "b@strom-neu.example.org")
	x.all(t)
	if len(ai.senders) != n || !strings.HasSuffix(names(), "b=Strom & Gas:always:take") {
		t.Errorf("%d more questions, %s", len(ai.senders)-n, names())
	}
	bill(8, "Strom GmbH", "strom@fremd.example.org")
	x.all(t)
	if got := names(); !strings.HasSuffix(got, "strom=Strom & Gas:-:take") {
		t.Errorf("a stranger: %s", got)
	}

	// The rule of a company comes before that of its address, so somebody has to read whose a new name is.
	x.Exec(`update mailbox_rules set action = 'never' where company = ''`)
	x.Exec(`insert into mailbox_rules (tenant_id, channel_id, sender, company, action) values ($1, $2, 'b@strom-neu.example.org', 'stromgas', 'always')`, x.c.Tenant, x.c.ID)
	bill(10, "Strom Info", "b@strom-neu.example.org")
	x.all(t)
	if got := names(); !strings.HasSuffix(got, "b=Strom & Gas:always:take") {
		t.Errorf("a new name of a company that always comes: %s", got)
	}
}
