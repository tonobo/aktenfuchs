package tips

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func TestTips(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	e := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		(&service{db: a.DB, now: func() time.Time { return now }}).register(a)
		return nil
	}}})
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	show := func(p dbtest.Person) string {
		t.Helper()
		var out []string
		for _, tip := range apptest.Get[struct{ Items []model.Tip }](e.As(p), "/tips").Items {
			out = append(out, fmt.Sprintf("%s %v %s", tip.Key, tip.Params, tip.Href))
		}
		return strings.Join(out, "; ")
	}
	want := func(name string, p dbtest.Person, want string) {
		t.Helper()
		if got := show(p); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	want("nothing", anna, "")

	bill := func(p dbtest.Person, title, date string) model.ID {
		id := e.Document(p.Tenant, title)
		e.Exec(`insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, $3)`, p.Tenant, id, date)
		return id
	}
	bill(anna, "bald", "2026-03-16")
	bill(anna, "später", "2026-03-17")
	bill(anna, "vorbei", "2026-03-09")
	paid := bill(anna, "bezahlt", "2026-03-12")
	e.Exec(`update deadlines set done_at = now() where document_id = $1`, paid)
	bens := bill(ben, "Bens", "2026-03-11")
	want("a bill", anna, "deadlines_week map[count:1] /deadlines")
	e.ShareDocument(ben.Tenant, bens, anna.Tenant, "read")

	secret := e.Document(ben.Tenant, "Geheim")
	e.Exec(`insert into document_suggestions (document_id, kind, target_tenant) values ($1, 'share', $2)`, secret, anna.Tenant)
	e.Exec(`insert into handovers (document_id, title, from_tenant, to_tenant) values ($1, 'x', $2, $3)`, secret, ben.Tenant, anna.Tenant)
	mine := e.Document(anna.Tenant, "Zeugnis")
	e.Exec(`insert into document_suggestions (document_id, kind, target_tenant) values ($1, 'share', $2)`, mine, ben.Tenant)
	e.Exec(`insert into documents (tenant_id, title, status, missing_attachment, added_at) values ($1, 'Link', 'inbox', true, '2026-03-10 08:00'), ($1, 'neu', 'inbox', false, '2026-03-10 09:00')`, anna.Tenant)
	e.Exec(`insert into channels (tenant_id, kind, name, last_error) values ($1, 'imap', 'Postfach', 'x'), ($2, 'imap', 'Bens Postfach', 'x')`, anna.Tenant, ben.Tenant)
	first := "deadlines_week map[count:2] /deadlines; channel_error map[name:Postfach] /settings/channels; " +
		"handover_waiting map[count:1] /settings/people; missing_attachment map[count:1] /inbox; "
	last := "share_suggested map[name:Ben title:Zeugnis] /documents/" + string(mine)
	want("all", anna, first+last)
	// The tag that would have shared the newest one was refused.
	e.Exec(`insert into document_suggestions (document_id, kind, target_tenant, reason) values ($1, 'share', $2, 'tag_shares')`, e.Document(anna.Tenant, "Abgelehnt"), ben.Tenant)
	want("refused", anna, first+last)
	e.Exec(`update documents set added_at = '2026-03-08' where title = 'Link'`)
	want("waiting since yesterday", anna, first+"inbox_waiting map[count:2] /inbox; "+last)
	// A login that has ended has its own tip, with a way to the button.
	e.Exec(`update channels set last_problem = 'login_expired' where tenant_id = $1 and kind = 'imap'`, anna.Tenant)
	post := string(dbtest.Get[model.ID](e.Env, `select id from channels where tenant_id = $1 and kind = 'imap'`, anna.Tenant))
	if got := show(anna); !strings.Contains(got, "channel_login map[name:Postfach] /settings/channels/"+post) || strings.Contains(got, "channel_error") {
		t.Errorf("ended login: %s", got)
	}
	e.Exec(`update channels set last_problem = null where tenant_id = $1`, anna.Tenant)
	want("Eve", eve, "")

	// People who wait for approval are the first thing an admin hears of.
	e.Waiting("Carl")
	want("no admin", eve, "")
	e.Exec(`update users set is_admin = true where id = $1`, eve.ID)
	want("an admin", eve, "account_waiting map[count:1] /settings/admin")

	e.ShareDocument(anna.Tenant, mine, ben.Tenant, "read")
	for _, key := range []string{"channel_error", "handover_waiting", "missing_attachment", "missing_attachment", "inbox_waiting"} {
		if status, _ := e.As(anna).JSON("POST", "/tips/"+key+"/dismiss", nil, nil); status != http.StatusNoContent {
			t.Errorf("%s: %d", key, status)
		}
	}
	want("dismissed, and shared meanwhile", anna, "deadlines_week map[count:2] /deadlines")
	if !strings.Contains(show(ben), "channel_error") {
		t.Error("Anna has dismissed Ben's tips")
	}
	if status, _ := e.As(anna).JSON("POST", "/tips/nonsense/dismiss", nil, nil); status != http.StatusNotFound {
		t.Errorf("unknown key: %d", status)
	}
}

// Who is close to a cap hears it once a month, and only an admin hears of the
// cap of the installation.
func TestAICapTips(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{func(a *app.App) error {
		(&service{db: a.DB, now: func() time.Time { return now }}).register(a)
		return nil
	}}})
	anna, boss := e.User("Anna"), e.User("Boss")
	e.Exec(`update users set is_admin = true where id = $1`, boss.ID)
	show := func(p dbtest.Person) string {
		t.Helper()
		var out []string
		for _, tip := range apptest.Get[struct{ Items []model.Tip }](e.As(p), "/tips").Items {
			out = append(out, fmt.Sprintf("%s %v %s %v", tip.Key, tip.Params["percent"], tip.Href, tip.Once))
		}
		return strings.Join(out, "; ")
	}
	want := func(name string, p dbtest.Person, want string) {
		t.Helper()
		if got := show(p); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	spend := func(eur string) {
		e.Exec(`insert into ai_usage (tenant_id, provider, model, operation, purpose, payer_id, cost, cost_eur) values ($1, 'hetzner', 'm', 'chat', 'chat', $2, $3::text::numeric, $3::text::numeric)`,
			anna.Tenant, anna.ID, eur)
	}
	dismiss := func(p dbtest.Person, key string) {
		t.Helper()
		if status, _ := e.As(p).JSON("POST", "/tips/"+key+"/dismiss", nil, nil); status != http.StatusNoContent {
			t.Errorf("%s: %d", key, status)
		}
	}
	spend("7.90")
	want("no cap", anna, "")
	e.Exec(`update ai_settings set user_cap = 10, total_cap = 10`)
	want("below", anna, "")
	spend("0.65")
	want("near", anna, "ai_cap_near 85 /settings/ai true")
	want("near, admin", boss, "ai_total_near 85 /settings/admin true")
	dismiss(anna, "ai_cap_near")
	want("closed", anna, "")
	spend("2")
	want("reached is a new tip", anna, "ai_cap_reached 100 /settings/ai true")
	want("reached, admin", boss, "ai_total_reached 100 /settings/admin true")
	dismiss(anna, "ai_cap_reached")
	want("closed again", anna, "")

	// A new month starts from nothing, and may say it again.
	e.Exec(`update ai_usage set at = at - interval '1 month' - interval '1 day'`)
	now = now.AddDate(0, 1, 0)
	want("new month", anna, "")
	spend("9")
	want("near in the new month", anna, "ai_cap_near 90 /settings/ai true")
}

// What another admin decides about the AI of an archive is news each time.
func TestTheAIOfAnArchiveHasMoved(t *testing.T) {
	t.Parallel()
	e := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{Register}})
	anna, ben := e.User("Anna"), e.User("Ben")
	firm := e.Tenant("business", "Firma")
	show := func(p dbtest.Person) string {
		t.Helper()
		var got struct{ Items []model.Tip }
		if status, code := e.As(p).JSON("GET", "/tips", nil, &got); status != http.StatusOK {
			t.Fatal(status, code)
		}
		out := ""
		for _, tip := range got.Items {
			if tip.Key == model.TipAIMoved {
				out += fmt.Sprintf("%v %s %v", tip.Params, tip.Href, tip.Once)
			}
		}
		return out
	}
	moves := func(at string) {
		e.Exec(`insert into ai_tenants (tenant_id, own, set_by, set_at) values ($1, true, $2, `+at+`)
			on conflict (tenant_id) do update set set_at = excluded.set_at`, firm, anna.ID)
	}
	moves(`now() - interval '1 day'`)
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "admin", "active")
	if got := show(ben); got != "" {
		t.Errorf("before Ben was an admin: %s", got)
	}
	moves(`clock_timestamp()`)
	const want = "map[archives:Firma name:Anna] /settings/ai true"
	if got := show(ben); got != want {
		t.Errorf("Ben: %s", got)
	}
	if got := show(anna); got != "" {
		t.Errorf("Anna, who did it: %s", got)
	}
	for range 2 {
		if status, code := e.As(ben).JSON("POST", "/tips/ai_moved/dismiss", nil, nil); status != http.StatusNoContent {
			t.Fatal(status, code)
		}
		if got := show(ben); got != "" {
			t.Errorf("dismissed: %s", got)
		}
		moves(`clock_timestamp()`)
		if got := show(ben); got != want {
			t.Errorf("and again: %s", got)
		}
	}
	e.Exec(`update memberships set role = 'editor' where tenant_id = $1 and user_id = $2`, firm, ben.ID)
	if got := show(ben); got != "" {
		t.Errorf("no admin: %s", got)
	}
}

// A child that gets a login for its archive hears that its parents read there.
func TestWhoElseIsInTheOwnArchive(t *testing.T) {
	t.Parallel()
	e := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{Register}})
	anna, ben, kid := e.User("Anna"), e.User("Ben"), e.User("Kim")
	keys := func(p dbtest.Person) (out []string) {
		for _, tip := range apptest.Get[struct{ Items []model.Tip }](e.As(p), "/tips").Items {
			out = append(out, fmt.Sprint(tip.Key, tip.Params))
		}
		return out
	}
	if got := keys(kid); len(got) != 0 {
		t.Fatal(got)
	}
	e.Exec(`update tenants set user_id = null where id = $1`, kid.Tenant) // as it was before the login
	e.Member(kid.Tenant, anna.ID, "admin", "active")
	e.Member(kid.Tenant, ben.ID, "admin", "pending")
	e.Exec(`update tenants set user_id = $2 where id = $1`, kid.Tenant, kid.ID)
	if got := keys(kid); len(got) != 1 || got[0] != "archive_managedmap[names:Anna]" {
		t.Error(got)
	}
	if got := keys(anna); len(got) != 0 {
		t.Error("told the parent:", got)
	}
}
