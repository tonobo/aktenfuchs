package stats_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const allTime = "?from=2020-01-01&to=2099-12-31"

// file does what the inbox does: files a document that arrived some hours ago.
func (e env) file(doc, tenant, user model.ID, hours int, auto bool) {
	e.t.Helper()
	e.Exec(`update documents set status = 'filed', added_at = now() - make_interval(hours => $2), filed_at = now() where id = $1`, doc, hours)
	e.Exec(`insert into audit_log (tenant_id, document_id, user_id, action, detail) values ($1, $2, $3::uuid, 'filed', jsonb_build_object('auto', $4::boolean))`, tenant, doc, user.Ptr(), auto)
}

func (e env) titles(p dbtest.Person, list, query string) string {
	e.t.Helper()
	page := apptest.Get[model.Page[model.StatsDocument]](e.As(p), "/stats/documents"+query+"&list="+list)
	var out []string
	for _, d := range page.Items {
		out = append(out, d.Title)
	}
	if page.Total != len(out) {
		e.t.Errorf("%s: total %d of %d", list, page.Total, len(out))
	}
	return strings.Join(out, ", ")
}

// manages makes p an admin of the documents of another person, as parents are
// when their child gets a login. Nobody can be added later.
func (e env) manages(p, other dbtest.Person) {
	e.t.Helper()
	e.Exec(`alter table memberships disable trigger user`)
	e.Member(other.Tenant, p.ID, "admin", "active")
	e.Exec(`alter table memberships enable trigger user`)
}

func TestFiling(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	house := e.Tenant("business", "Haus")
	e.Member(house, anna.ID, "admin", "active")
	e.Member(house, ben.ID, "editor", "active")

	doc := func(tenant model.ID, title string) model.ID { return e.Document(tenant, title) }
	extracted := func(id, tenant model.ID) {
		e.Exec(`insert into ai_usage (tenant_id, document_id, provider, model, operation, cost) values ($1, $2, 'hetzner', 'm', 'extract', 0.01)`, tenant, id)
	}
	change := func(id, tenant model.ID, action, detail string) {
		e.Exec(`insert into audit_log (tenant_id, document_id, user_id, action, detail) values ($1, $2, $3, $4, $5::jsonb)`, tenant, id, anna.ID, action, detail)
	}
	right, tagged, wrong, byHand := doc(anna.Tenant, "right"), doc(anna.Tenant, "tagged"), doc(house, "wrong"), doc(anna.Tenant, "by hand")
	for _, id := range []model.ID{right, tagged} {
		extracted(id, anna.Tenant)
	}
	extracted(wrong, house)
	change(tagged, anna.Tenant, "updated", `{"fields": ["tagIds"]}`)
	change(wrong, house, "updated", `{"fields": ["title"]}`)
	change(byHand, anna.Tenant, "facts_changed", `{"keys": ["gross"]}`)
	e.file(right, anna.Tenant, anna.ID, 2, false)
	e.file(tagged, anna.Tenant, anna.ID, 4, false)
	e.file(wrong, house, anna.ID, 6, false)
	e.file(byHand, anna.Tenant, anna.ID, 8, false)
	e.file(doc(anna.Tenant, "alone"), anna.Tenant, "", 100, true)
	theirs := doc(house, "of Ben")
	e.file(theirs, house, ben.ID, 1, false)
	secret := doc(ben.Tenant, "private to Ben")
	e.file(secret, ben.Tenant, ben.ID, 1, false)
	gone := doc(anna.Tenant, "gone")
	e.file(gone, anna.Tenant, anna.ID, 1, false)
	e.Exec(`update documents set status = 'trashed' where id = $1`, gone)

	s := apptest.Get[model.FilingStats](e.As(anna), "/stats/filing"+allTime)
	e.want("Anna", fmt.Sprint(s.Filed, s.Recognized, s.Corrected, s.WaitSeconds/60), "4 3 1 300")
	s = apptest.Get[model.FilingStats](e.As(ben), "/stats/filing"+allTime)
	e.want("Ben sees nothing of what Anna did in the common archive", fmt.Sprint(s.Filed, s.Recognized, s.Corrected), "2 0 0")
	s = apptest.Get[model.FilingStats](e.As(anna), "/stats/filing"+allTime+"&tenant="+string(house))
	e.want("only the house", fmt.Sprint(s.Filed, s.Corrected), "1 1")
	s = apptest.Get[model.FilingStats](e.As(anna), "/stats/filing?from=2020-01-01&to=2020-12-31")
	e.want("another period", fmt.Sprint(s.Filed, s.WaitSeconds), "0 0")
	s = apptest.Get[model.FilingStats](e.As(anna), "/stats/filing"+allTime+"&tenant="+string(ben.Tenant))
	e.want("the archive of Ben", fmt.Sprint(s.Filed, s.Inbox, s.Storage), "0 0 []")

	if got := e.titles(anna, "filed", allTime); strings.Count(got, ",") != 3 || strings.Contains(got, "Ben") {
		t.Errorf("filed: %s", got)
	}
	e.want("corrected", e.titles(anna, "corrected", allTime), "wrong")
	e.want("corrected for Ben", e.titles(ben, "corrected", allTime), "")

	// A share shows the document, not how the owner works.
	e.ShareDocument(anna.Tenant, right, ben.Tenant, "read")
	s = apptest.Get[model.FilingStats](e.As(ben), "/stats/filing"+allTime)
	e.want("with a share", fmt.Sprint(s.Filed, s.Recognized), "2 0")
}

func TestDeadlinesOfThePeriod(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	e.manages(anna, ben)
	add := func(tenant model.ID, title, kind, date, done string) model.ID {
		id := e.Document(tenant, title)
		e.Exec(`insert into deadlines (tenant_id, document_id, kind, derived, date, done_at, created_at)
			select $1, $2, $3, $3 <> 'reminder', $4::date, nullif($5, '')::timestamptz, '2025-01-01'`, tenant, id, kind, date, done)
		return id
	}
	add(anna.Tenant, "in time", "due", "2025-03-10", "2025-03-10 09:00")
	shared := add(anna.Tenant, "too late", "cancel_by", "2025-03-10", "2025-03-14 09:00")
	add(anna.Tenant, "forgotten", "reminder", "2025-04-10", "")
	add(anna.Tenant, "imported", "due", "2024-04-10", "2025-01-01")
	add(anna.Tenant, "to come", "due", "2098-04-10", "")
	add(anna.Tenant, "warranty", "warranty", "2025-04-10", "")
	add(ben.Tenant, "Ben late", "due", "2025-03-10", "2025-05-10 09:00")
	e.ShareDocument(anna.Tenant, shared, ben.Tenant, "read")

	show := func(p dbtest.Person, query string) string {
		s := apptest.Get[model.FilingStats](e.As(p), "/stats/filing"+query)
		return fmt.Sprint(s.DeadlinesMet, s.DeadlinesLate, s.DeadlinesOpen)
	}
	e.want("Anna", show(anna, allTime), "1 1 1")
	e.want("Anna in March", show(anna, "?from=2025-03-01&to=2025-03-31"), "1 1 0")
	e.want("Ben", show(ben, allTime), "0 1 0")
	e.want("a manager and the habits of Ben", show(anna, allTime+"&tenant="+string(ben.Tenant)), "0 0 0")
	e.want("late", e.titles(anna, "late", allTime), "too late")
	e.want("open", e.titles(anna, "open", allTime), "forgotten")
	e.want("late for Ben", e.titles(ben, "late", allTime), "Ben late")
}

func TestSharedAndStored(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	blob := func(tenant, doc model.ID, file string, size int) {
		e.Exec(`insert into blobs (tenant_id, sha256, size) values ($1, $2, $3)`, tenant, sha(file), size)
		e.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'original', $3, 'application/pdf', $4)`, tenant, doc, sha(file), size)
		e.Exec(`update documents set size = $2 where id = $1`, doc, size)
	}
	one, two, trash := e.Document(anna.Tenant, "one"), e.Document(anna.Tenant, "two"), e.Document(anna.Tenant, "trash")
	mine := e.Document(ben.Tenant, "mine")
	blob(anna.Tenant, one, "a", 1000)
	// Not of a document, such as an export: nobody is to notice that a member made one.
	e.Exec(`insert into blobs (tenant_id, sha256, size) values ($1, $2, 5000)`, anna.Tenant, sha("export"))
	blob(anna.Tenant, two, "b", 50)
	blob(ben.Tenant, mine, "c", 7)
	e.ShareDocument(anna.Tenant, one, ben.Tenant, "read")
	e.ShareDocument(anna.Tenant, two, ben.Tenant, "read")
	e.ShareDocument(anna.Tenant, two, eve.Tenant, "read")
	e.ShareDocument(anna.Tenant, trash, ben.Tenant, "read")
	e.Exec(`update documents set status = 'trashed' where id = $1`, trash)

	show := func(p dbtest.Person, query string) string {
		s := apptest.Get[model.FilingStats](e.As(p), "/stats/filing"+query)
		count := func(rows []model.SharedCount) (out string) {
			for _, r := range rows {
				out += fmt.Sprintf("%s %d;", r.Name, r.Count)
			}
			return out
		}
		var bytes []int64
		for _, x := range s.Storage {
			bytes = append(bytes, x.Bytes)
		}
		return fmt.Sprintf("with me: %s by me: %d, %s %v", count(s.SharedWithMe), s.SharedByMe, count(s.SharedTo), bytes)
	}
	e.want("Anna", show(anna, "?"), "with me:  by me: 2, Ben 2;Eve 1; [1050]")
	e.want("Ben", show(ben, "?"), "with me: Anna 2; by me: 0,  [7]")
	e.want("Eve is not told of Ben", show(eve, "?"), "with me: Anna 1; by me: 0,  []")
	e.want("only own", show(ben, "?own=1"), "with me:  by me: 0,  [7]")
	e.want("largest", e.titles(anna, "largest", "?"), "one, two")
	e.want("largest for Ben", e.titles(ben, "largest", "?"), "mine")
}

func TestFipsIsPrivate(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	admin := e.User("Admin")
	e.Exec(`update users set is_admin = true where id = $1`, admin.ID)
	e.manages(anna, ben)
	kept, lost := e.Document(ben.Tenant, "kept"), e.Document(anna.Tenant, "lost")
	e.ShareDocument(anna.Tenant, lost, ben.Tenant, "read")
	ask := func(user model.ID, at string, docs ...model.ID) {
		chat := dbtest.Get[model.ID](e.Env, `insert into chats (user_id) values ($1) returning id`, user)
		e.Exec(`insert into chat_messages (chat_id, role, content, created_at) values ($1, 'user', 'secret', $2::timestamptz)`, chat, at)
		e.Exec(`insert into chat_messages (chat_id, role, source_documents, created_at) values ($1, 'assistant', $2::uuid[], $3::timestamptz)`, chat, docs, at)
	}
	ask(ben.ID, "2025-02-10", kept, lost)
	ask(ben.ID, "2025-03-10", kept)
	e.Exec(`insert into ai_usage (tenant_id, user_id, provider, model, operation, tokens_in, cost_eur, at) values
		($1, $2, 'hetzner', 'm', 'chat', 10, 0.5, '2025-02-10'), ($1, $2, 'hetzner', 'm', 'embed', 10, 0.25, '2025-02-10'), ($1, null, 'hetzner', 'm', 'extract', 10, 3, '2025-02-10')`, ben.Tenant, ben.ID)

	show := func(p dbtest.Person, query string) string {
		s := apptest.Get[model.FipsStats](e.As(p), "/stats/fips"+query)
		return fmt.Sprintf("%d %d %d %s", s.Questions, s.Chats, s.Documents, s.Cost)
	}
	e.want("Ben", show(ben, allTime), "2 2 2 0.7500")
	e.want("Ben in March", show(ben, "?from=2025-03-01&to=2025-03-31"), "1 1 1 0.0000")
	for name, p := range map[string]dbtest.Person{"manager": anna, "admin of the server": admin} {
		e.want(name, show(p, allTime+"&tenant="+string(ben.Tenant)), "0 0 0 0.0000")
		e.want(name+": documents", e.titles(p, "read", allTime), "")
	}
	// The sums for managers hold the documents, not the questions.
	cost := func(p dbtest.Person) string {
		var out []string
		for _, u := range apptest.Get[model.Stats](e.As(p), "/stats"+allTime).AI {
			out = append(out, u.Cost)
		}
		return strings.Join(out, " ")
	}
	e.want("cost for the manager", cost(anna), "3.0000")
	e.want("cost for Ben", cost(ben), "3.7500")

	e.want("read", e.titles(ben, "read", allTime), "kept, lost")
	e.Exec(`update shares set revoked_at = now() where document_id = $1`, lost)
	e.want("read, no longer shared", e.titles(ben, "read", allTime), "kept")
	e.want("counted, no longer shared", show(ben, allTime), "2 2 1 0.7500")
}

func TestSpendingBefore(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	e.bill(anna.Tenant, bill{title: "a", date: "2025-02-10", correspondent: "Stadtwerke", category: "electricity", gross: "10", currency: "EUR"})
	shared := e.bill(anna.Tenant, bill{title: "b", date: "2024-02-10", correspondent: "Stadtwerke", category: "electricity", gross: "8.50", currency: "EUR"})
	e.bill(anna.Tenant, bill{title: "c", date: "2024-03-10", correspondent: "Gärtnerei", category: "shopping", gross: "20", currency: "EUR"})
	e.bill(anna.Tenant, bill{title: "abroad", date: "2025-03-10", correspondent: "Hotel", gross: "99", currency: "CHF"})
	e.bill(anna.Tenant, bill{title: "too old", date: "2023-03-10", correspondent: "Hotel", gross: "999", currency: "EUR"})
	secret := e.bill(anna.Tenant, bill{title: "no AI", date: "2024-02-11", correspondent: "Praxis", category: "health", gross: "1", currency: "EUR"})
	e.Exec(`update documents set ai_policy = 'none' where id = $1`, secret)

	show := func(p dbtest.Person, query string) string {
		s := apptest.Get[model.SpendingStats](e.As(p), "/stats/spending"+query)
		var out []string
		for _, x := range s.Totals {
			out = append(out, fmt.Sprintf("%s %s/%s (%d/%d)", x.Currency, x.Total, x.Before, x.Count, x.BeforeCount))
		}
		for _, rows := range [][]model.SpendChange{s.Months, s.Categories, s.Correspondents} {
			var part []string
			for _, x := range rows {
				part = append(part, fmt.Sprintf("%s %s/%s %s", x.Name, x.Total, x.Before, x.Currency))
			}
			out = append(out, strings.Join(part, ", "))
		}
		return strings.Join(out, "\n")
	}
	const year = "?from=2025-01-01&to=2025-12-31"
	e.want("Anna", show(anna, year), `CHF 99.00/0.00 (1/0)
EUR 10.00/29.50 (1/3)
2025-02 10.00/9.50 EUR, 2025-03 99.00/0.00 CHF, 2025-03 0.00/20.00 EUR
– 99.00/0.00 CHF, Strom 10.00/8.50 EUR, Einkauf 0.00/20.00 EUR, Gesundheit 0.00/1.00 EUR
Hotel 99.00/0.00 CHF, Stadtwerke 10.00/8.50 EUR, Gärtnerei 0.00/20.00 EUR, Praxis 0.00/1.00 EUR`)
	e.want("Ben", show(ben, year), "\n\n")
	e.want("Ben asks for Anna", show(ben, year+"&tenant="+string(anna.Tenant)), "\n\n")
	e.ShareDocument(anna.Tenant, shared, ben.Tenant, "read")
	e.want("Ben with one share", show(ben, year), "EUR 0.00/8.50 (0/1)\n2025-02 0.00/8.50 EUR\nStrom 0.00/8.50 EUR\nStadtwerke 0.00/8.50 EUR")
	e.want("Ben, only own", show(ben, year+"&own=1"), "\n\n")
	if s := apptest.Get[model.SpendingStats](e.As(anna), "/stats/spending?from=2023-01-01&to=2025-12-31"); s.Compared != nil || s.Totals == nil {
		t.Errorf("three years: %+v", s)
	}
}

func TestRecurringCostsOfOthers(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	for i := range 4 {
		id := e.bill(anna.Tenant, bill{title: "phone", date: string(model.DateOf(time.Now().AddDate(0, 0, -10-30*i))), correspondent: "Funk", category: "internet", gross: "20", currency: "EUR"})
		if i == 0 {
			e.ShareDocument(anna.Tenant, id, ben.Tenant, "read")
		}
	}
	get := func(p dbtest.Person) []model.RecurringCost {
		return apptest.Get[model.SpendingStats](e.As(p), "/stats/spending?").Recurring
	}
	if r := get(anna); len(r) != 1 || r[0].Every != "month" || r[0].PerYear != "240.00" || r[0].CorrespondentID == nil || r[0].Count != 4 {
		t.Errorf("Anna: %+v", r)
	}
	if r := get(ben); len(r) != 0 {
		t.Errorf("one shared bill tells of a contract: %+v", r)
	}
}

func TestStatsNeedALogin(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	for _, path := range []string{"/stats/spending", "/stats/filing", "/stats/fips", "/stats/documents?list=filed"} {
		if status, _ := e.Anonymous().JSON("GET", path, nil, nil); status != http.StatusUnauthorized {
			t.Errorf("%s: %d", path, status)
		}
	}
	for _, path := range []string{"/stats/spending?from=x", "/stats/documents", "/stats/documents?list=searches"} {
		if status, _ := e.As(anna).JSON("GET", path, nil, nil); status != http.StatusBadRequest {
			t.Errorf("%s: %d", path, status)
		}
	}
}
