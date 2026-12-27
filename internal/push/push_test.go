package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/model"
)

// service is a push service with the browsers behind it.
type service struct {
	*httptest.Server
	t  *testing.T
	mu sync.Mutex

	keys   map[string]*ecdh.PrivateKey // path → key of the browser
	status map[string]int              // answer, default 201
	calls  map[string]int
	got    map[string][]model.PushPayload
	key    string // VAPID key of the application
}

var authSecret = []byte("0123456789abcdef")

func newService(t *testing.T) *service {
	s := &service{t: t, keys: map[string]*ecdh.PrivateKey{}, status: map[string]int{}, calls: map[string]int{}, got: map[string][]model.PushPayload{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[r.URL.Path]++
	if c := s.status[r.URL.Path]; c != 0 {
		w.WriteHeader(c)
		return
	}
	c, key, err := verify(r.Header.Get("Authorization"))
	if err != nil || c.Aud != s.URL || c.Sub != "mailto:admin@example.org" {
		s.t.Errorf("authorization: %+v %v", c, err)
	}
	s.key = key
	if r.Header.Get("TTL") == "" || r.Header.Get("Content-Encoding") != "aes128gcm" || len(r.Header.Get("Topic")) != 32 {
		s.t.Errorf("headers: %v", r.Header)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Error(err)
		return
	}
	plain, err := decrypt(s.keys[r.URL.Path], authSecret, body)
	if err != nil {
		s.t.Errorf("%s cannot read the message: %v", r.URL.Path, err)
		return
	}
	var p model.PushPayload
	if err := json.Unmarshal(plain, &p); err != nil {
		s.t.Error(err)
	}
	s.got[r.URL.Path] = append(s.got[r.URL.Path], p)
	w.WriteHeader(http.StatusCreated)
}

// device registers a browser of the user.
func (s *service) device(c *apptest.Client, name string) map[string]any {
	s.t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	s.keys["/"+name] = key
	s.mu.Unlock()
	sub := map[string]any{"endpoint": s.URL + "/" + name, "expirationTime": nil,
		"keys": map[string]string{"p256dh": b64.EncodeToString(key.PublicKey().Bytes()), "auth": b64.EncodeToString(authSecret)}}
	if status, code := c.JSON("POST", "/push/subscriptions", sub, nil); status != http.StatusNoContent {
		s.t.Fatal(status, code)
	}
	return sub
}

// received returns who got something since the last call, and the messages.
func (s *service) received() (devices string, messages []model.PushPayload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for path, m := range s.got {
		names = append(names, path[1:])
		messages = append(messages, m...)
	}
	s.got = map[string][]model.PushPayload{}
	slices.Sort(names)
	return strings.Join(names, " "), messages
}

// local takes the test server for a push service.
func local(a *app.App) error { return register(a, append([]string{"127.0.0.1"}, services...)) }

func setup(t *testing.T) *apptest.Server {
	return apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{local}, Config: func(c *config.Config) {
		c.AllowPrivateHooks = true
		c.VAPIDSubject = "mailto:admin@example.org"
		c.OIDCApprovedGroup = "friends"
	}})
}

func notify(t *testing.T, e *apptest.Server, ctx context.Context, n model.Notification) {
	t.Helper()
	if err := e.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return e.App.Services.Notifier().Notify(ctx, tx, n) }); err != nil {
		t.Fatal(err)
	}
	e.WaitForJobs()
}

func TestNotify(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	e.Exec(`update users set locale = 'en' where id = $1`, ben.ID)
	parents := e.Tenant("virtual", "Eltern")
	e.Member(parents, anna.ID, "admin", "active")
	e.Member(parents, ben.ID, "viewer", "active")
	s.device(e.As(anna), "anna-phone")
	s.device(e.As(anna), "anna-laptop")
	s.device(e.As(ben), "ben")
	s.device(e.As(eve), "eve")
	doc := e.Document(anna.Tenant, "Geheime Diagnose")

	expect := func(name, want string) []model.PushPayload {
		t.Helper()
		got, m := s.received()
		if got != want {
			t.Errorf("%s: reached %q, want %q", name, got, want)
		}
		return m
	}
	due := model.Notification{Kind: model.NotifyDeadline, Tenant: anna.Tenant, Document: doc, Href: "/documents/" + string(doc),
		Params: map[string]any{"kind": "due", "title": "Geheime Diagnose", "amount": "89.90"}}
	notify(t, e, e.AsTenant(anna.Tenant), due)
	m := expect("deadline", "anna-laptop anna-phone")
	if len(m) != 2 || m[0].Title != "Rechnung bald fällig" || m[0].URL != "/documents/"+string(doc) || m[0].Tag == "" {
		t.Errorf("message: %+v", m)
	}
	if b, _ := json.Marshal(m); strings.Contains(string(b), "Diagnose") || strings.Contains(string(b), "89.90") {
		t.Errorf("tells too much: %s", b)
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from jobs where payload::text ilike '%diagnose%'`); n != 0 {
		t.Error("the title is in a job")
	}
	key, err := e.App.Config.VAPIDKey()
	if err != nil || s.key != b64.EncodeToString(key.PublicKey().Bytes()) {
		t.Errorf("signed with %s, %v", s.key, err)
	}

	// Anna shares with a group: she knows, Ben hears about it in English.
	e.ShareDocument(anna.Tenant, doc, parents, "read")
	notify(t, e, e.Context(anna), model.Notification{Kind: model.NotifyShared, Tenant: parents, Document: doc})
	if m := expect("shared", "ben"); len(m) != 1 || m[0].Title != "Shared with you" || !strings.HasPrefix(m[0].URL, "/archive") {
		t.Errorf("shared: %+v", m)
	}
	// An invitation, and a message to oneself.
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, eve.ID, "editor", "pending")
	notify(t, e, e.Context(anna), model.Notification{Kind: model.NotifyInvitation, User: eve.ID, Href: "https://evil.example.org"})
	if m := expect("invitation", "eve"); len(m) == 1 && m[0].URL != "/settings/people" {
		t.Errorf("link: %s", m[0].URL)
	}
	// Eve has been let in and is removed: the message is on its way when she is
	// no longer a member.
	e.Exec(`update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, firm, eve.ID)
	if err := e.App.DB.Tx(e.Context(anna), func(ctx context.Context, tx pgx.Tx) error {
		if err := events.Audit(ctx, tx, firm, "", "member_removed", map[string]any{"userId": eve.ID}); err != nil {
			return err
		}
		if err := e.App.Services.Notifier().Notify(ctx, tx, model.Notification{Kind: model.NotifyRemoved, User: eve.ID}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from memberships where tenant_id = $1 and user_id = $2`, firm, eve.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.WaitForJobs()
	expect("removed", "eve")
	notify(t, e, e.Context(anna), model.Notification{Kind: model.NotifyDeadline, User: anna.ID, Document: doc, Params: map[string]any{"kind": "reminder"}})
	expect("reminder", "anna-laptop anna-phone")
	// Nobody can write to strangers, and trying breaks nothing.
	notify(t, e, e.Context(eve), model.Notification{Kind: model.NotifyInbox, User: ben.ID})
	notify(t, e, e.Context(eve), model.Notification{Kind: model.NotifyInbox, Tenant: ben.Tenant})
	notify(t, e, e.Context(eve), model.Notification{Kind: "nonsense", User: eve.ID})
	expect("strangers", "")
	// An import is quiet, but not about deadlines.
	e.Exec(`update documents set source_kind = 'import' where id = $1`, doc)
	notify(t, e, e.AsTenant(anna.Tenant), model.Notification{Kind: model.NotifyInbox, Tenant: anna.Tenant, Document: doc})
	expect("import", "")
	notify(t, e, e.AsTenant(anna.Tenant), due)
	expect("deadline of an import", "anna-laptop anna-phone")
}

// The database queues this message by itself, when somebody signs in who has to
// wait for approval.
func TestAccountWaiting(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	boss, anna := e.User("Boss"), e.User("Anna")
	e.Exec(`update users set is_admin = true where id = $1`, boss.ID)
	s.device(e.As(boss), "boss")
	s.device(e.As(anna), "anna")
	e.Waiting("Carl")
	e.WaitForJobs()
	got, m := s.received()
	if got != "boss" || len(m) != 1 || m[0].Title != "Jemand möchte mitmachen" || m[0].URL != "/settings/admin" || m[0].Tag == "" {
		t.Errorf("reached %q: %+v", got, m)
	}
	if b, _ := json.Marshal(m); strings.Contains(string(b), "Carl") {
		t.Errorf("tells too much: %s", b)
	}
}

// Before the approval by a group runs out, people are told once. After that
// nothing with the title of a document reaches them until they sign in again.
func TestSignInAgain(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	s.device(e.As(anna), "anna")
	s.device(e.As(ben), "ben")
	e.ByGroup(anna, false)
	e.ByGroup(ben, false)
	e.Exec(`update users set access_until = now() + interval '6 days' where id = $1`, anna.ID)
	for range 2 {
		if err := e.App.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.WaitForJobs()
	}
	if got, m := s.received(); got != "anna" || len(m) != 1 || m[0].Title != "Melde dich bald neu an" {
		t.Errorf("reached %q: %+v", got, m)
	}
	ctx := e.Context(anna)
	e.ByGroup(anna, true)
	if err := e.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return e.App.Services.Notifier().Notify(ctx, tx, model.Notification{Kind: model.NotifyFailed, User: anna.ID})
	}); err != nil {
		t.Fatal(err)
	}
	e.WaitForJobs()
	if got, m := s.received(); len(m) != 0 {
		t.Errorf("reached %q: %+v", got, m)
	}
}

func TestFailedDevices(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna := e.User("Anna")
	for _, name := range []string{"ok", "gone", "missing", "busy", "refused"} {
		s.device(e.As(anna), name)
	}
	s.status["/gone"], s.status["/missing"], s.status["/busy"], s.status["/refused"] = 410, 404, 503, 400
	n := model.Notification{Kind: model.NotifyInbox, User: anna.ID}
	notify(t, e, e.Context(anna), n)
	if got := dbtest.Get[string](e.Env, `select string_agg(substring(endpoint from '[a-z]+$'), ' ' order by endpoint) from push_subscriptions`); got != "busy ok refused" {
		t.Errorf("left: %s", got)
	}
	e.HasMetrics(`push_messages_total{result="delivered",service="other"} 1`, `push_messages_total{result="gone",service="other"} 2`,
		`push_messages_total{result="retry",service="other"} 1`, `push_messages_total{result="refused",service="other"} 1`,
		`outbound_requests_total{result="5xx",target="push"} 1`, `outbound_request_duration_seconds_count{target="push"} 5`)
	// Only the busy one is tried again, later.
	if got := dbtest.Get[int](e.Env, `select count(*) from jobs where state = 'queued' and run_at > now() + interval '30 seconds'`); got != 1 {
		t.Fatalf("%d jobs wait", got)
	}
	s.mu.Lock()
	delete(s.status, "/busy")
	s.mu.Unlock()
	s.received()
	e.Exec(`update jobs set run_at = now() where state = 'queued'`)
	e.WaitForJobs()
	if got, _ := s.received(); got != "busy" || s.calls["/ok"] != 1 || s.calls["/refused"] != 1 {
		t.Errorf("second round reached %q, calls %v", got, s.calls)
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from jobs where state = 'dead'`); n != 0 {
		t.Errorf("%d dead jobs", n)
	}
}

func TestSubscriptions(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	sub := s.device(e.As(anna), "shared-tablet")
	mine := func(p dbtest.Person) string {
		t.Helper()
		var got struct {
			Items []struct{ Endpoint string }
		}
		if status, body := e.As(p).JSON("GET", "/push/subscriptions", nil, &got); status != http.StatusOK || got.Items == nil {
			t.Errorf("list: %d %v", status, body)
		}
		return fmt.Sprint(got.Items)
	}
	if a, b := mine(anna), mine(ben); a != "[{"+s.URL+"/shared-tablet}]" || b != "[]" {
		t.Errorf("Anna has %s, Ben has %s", a, b)
	}
	owner := func() string {
		return dbtest.Get[string](e.Env, `select coalesce(string_agg(u.name, ' '), '') from push_subscriptions p join users u on u.id = p.user_id`)
	}
	if status, _ := e.As(ben).JSON("DELETE", "/push/subscriptions", sub, nil); status != http.StatusNoContent || owner() != "Anna" {
		t.Errorf("Ben removed Anna's device: %d %s", status, owner())
	}
	if status, _ := e.As(ben).JSON("POST", "/push/subscriptions", sub, nil); status != http.StatusNoContent || owner() != "Ben" {
		t.Errorf("the last login does not get the messages: %d %s", status, owner())
	}
	if a, b := mine(anna), mine(ben); a != "[]" || b != "[{"+s.URL+"/shared-tablet}]" {
		t.Errorf("after Ben's login: Anna has %s, Ben has %s", a, b)
	}
	if status, _ := e.As(anna).JSON("DELETE", "/push/subscriptions", sub, nil); status != http.StatusNoContent || owner() != "Ben" {
		t.Errorf("Anna removed the device that is Ben's now: %d %s", status, owner())
	}
	if status, _ := e.As(ben).JSON("DELETE", "/push/subscriptions", sub, nil); status != http.StatusNoContent || owner() != "" {
		t.Errorf("not removed: %d %s", status, owner())
	}
	keys := sub["keys"].(map[string]string)
	for name, bad := range map[string]map[string]any{
		"address": {"endpoint": "file:///etc/passwd", "keys": keys},
		"key":     {"endpoint": s.URL, "keys": map[string]string{"p256dh": b64.EncodeToString(make([]byte, 65)), "auth": keys["auth"]}},
		"auth":    {"endpoint": s.URL, "keys": map[string]string{"p256dh": keys["p256dh"], "auth": "AAAA"}},
	} {
		if status, _ := e.As(ben).JSON("POST", "/push/subscriptions", bad, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, status)
		}
	}
}

func TestOnlyKnownServices(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna := e.User("Anna")
	sub := s.device(e.As(anna), "phone")
	subscribe := func(endpoint string) int {
		status, _ := e.As(anna).JSON("POST", "/push/subscriptions", map[string]any{"endpoint": endpoint, "keys": sub["keys"]}, nil)
		return status
	}
	for _, good := range []string{"https://fcm.googleapis.com/fcm/send/x", "https://updates.push.services.mozilla.com/wpush/v2/x", "https://web.push.apple.com/x", "https://wns2-am3p.notify.windows.com/w/?token=x"} {
		if status := subscribe(good); status != http.StatusNoContent {
			t.Errorf("%s: %d", good, status)
		}
	}
	for _, bad := range []string{"https://hooks.example.org/x", "https://fcm.googleapis.com.example.org/x", "https://evilpush.apple.com/x", "https://push.apple.com.example.org", "https://notify.windows.com@example.org/x", "https://example.org/fcm.googleapis.com"} {
		if status := subscribe(bad); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", bad, status)
		}
	}
	// One that is stored already.
	e.Exec(`delete from push_subscriptions`)
	s.device(e.As(anna), "old")
	e.Exec(`update push_subscriptions set endpoint = replace(endpoint, '127.0.0.1', 'localhost')`)
	notify(t, e, e.Context(anna), model.Notification{Kind: model.NotifyInbox, User: anna.ID})
	if len(s.calls) != 0 || dbtest.Get[int](e.Env, `select count(*) from push_subscriptions`) != 0 {
		t.Errorf("reached: %v", s.calls)
	}
}

func TestTwentyDevices(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	s.device(e.As(ben), "ben")
	s.device(e.As(anna), "used")
	s.device(e.As(anna), "unused")
	e.Exec(`update push_subscriptions set created_at = now() - interval '1 year'`)
	notified := func(name string) bool {
		return dbtest.Get[bool](e.Env, `select exists (select 1 from push_subscriptions where endpoint like '%/' || $1)`, name)
	}
	e.Exec(`update push_subscriptions set created_at = now() - interval '2 years' where endpoint like '%/used'`)
	s.status["/unused"] = 400
	notify(t, e, e.Context(anna), model.Notification{Kind: model.NotifyInbox, User: anna.ID})
	var wg sync.WaitGroup
	for i := range 19 {
		wg.Go(func() { s.device(e.As(anna), fmt.Sprint("new", i)) })
	}
	wg.Wait()
	if n := dbtest.Get[int](e.Env, `select count(*) from push_subscriptions where user_id = $1`, anna.ID); n != 20 || notified("unused") || !notified("used") || !notified("ben") {
		t.Errorf("%d devices, the unused one: %v, the used one: %v", n, notified("unused"), notified("used"))
	}
	for i := range 20 {
		s.device(e.As(anna), fmt.Sprint("more", i))
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from push_subscriptions where endpoint like '%/more%'`); n != 20 {
		t.Errorf("%d of the newest devices are left", n)
	}
}

// The database queues this message, see app_check_hooks.
func TestIntegrationOff(t *testing.T) {
	t.Parallel()
	e, s := setup(t), newService(t)
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "admin", "active")
	e.Member(firm, eve.ID, "editor", "active")
	for name, p := range map[string]dbtest.Person{"anna": anna, "ben": ben, "eve": eve} {
		s.device(e.As(p), name)
	}
	e.Exec(`insert into webhooks (tenant_id, url, secret, created_by) values ($1, 'https://hooks.example.org/token', '', $2)`, firm, anna.ID)
	e.Exec(`update memberships set role = 'editor' where tenant_id = $1 and user_id = $2`, firm, anna.ID)
	e.WaitForJobs()
	who, m := s.received()
	if who != "ben" || len(m) != 1 || m[0].Title != "Verknüpfung ausgeschaltet" || m[0].URL != "/settings/integrations" || strings.Contains(fmt.Sprint(m), "token") {
		t.Errorf("reached %q: %+v", who, m)
	}
}

func TestPrivateEndpointsAreNotReached(t *testing.T) {
	t.Parallel()
	s := newService(t)
	e := apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{local}})
	anna := e.User("Anna")
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{"p256dh": b64.EncodeToString(key.PublicKey().Bytes()), "auth": b64.EncodeToString(authSecret)}
	if status, _ := e.As(anna).JSON("POST", "/push/subscriptions", map[string]any{"endpoint": s.URL, "keys": keys}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("accepted: %d", status)
	}
	e.Exec(`insert into push_subscriptions (user_id, endpoint, p256dh, auth) values ($1, $2, $3, $4)`, anna.ID, s.URL+"/x", keys["p256dh"], keys["auth"])
	notify(t, e, e.Context(anna), model.Notification{Kind: model.NotifyInbox, User: anna.ID})
	if len(s.calls) != 0 {
		t.Errorf("reached: %v", s.calls)
	}
}

func TestDocumentFiled(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc, old := e.Document(anna.Tenant, "a"), e.Document(anna.Tenant, "b")
	e.Exec(`update documents set source_kind = 'import' where id = $1`, old)
	lay, later, open := e.Document(anna.Tenant, "c"), e.Document(anna.Tenant, "d"), e.Document(anna.Tenant, "e")
	e.Exec(`insert into channels (tenant_id, kind, name) values ($1, 'imap', 'Mail')`, anna.Tenant)
	for i, m := range []struct {
		doc            model.ID
		later, ordered bool
	}{{lay, false, true}, {later, true, true}, {open, false, false}} {
		e.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, sign, later, batch, documents)
			select tenant_id, id, $2::text, 1, now(), 'likely', $3, case when $4 then gen_random_uuid() end, array[$5::uuid] from channels where tenant_id = $1 and kind = 'imap'`,
			anna.Tenant, strconv.Itoa(i), m.later, m.ordered, m.doc)
	}
	e.Exec(`update documents d set channel_id = m.channel_id from mailbox_mails m where m.documents @> array[d.id]`) // as the mailbox stores them
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	filed := func(ctx context.Context, id model.ID) int {
		t.Helper()
		e.Exec(`delete from jobs`)
		if err := e.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return e.App.Services.Notifier().DocumentFiled(ctx, tx, id)
		}); err != nil {
			t.Fatal(err)
		}
		return dbtest.Get[int](e.Env, `select count(*) from jobs`)
	}
	if n := filed(e.Context(anna), doc); n != 0 {
		t.Errorf("nothing configured: %d jobs", n)
	}
	for _, p := range []dbtest.Person{anna, ben} {
		e.Exec(`insert into webhooks (tenant_id, url, secret, enabled, created_by) values ($1, 'x', '', true, $2), ($1, 'y', '', false, $2)`, p.Tenant, p.ID)
		e.Exec(`insert into integrations (tenant_id, kind, config, created_by) values ($1, 'firefly', '{"enabled": true}', $2)`, p.Tenant, p.ID)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		doc  model.ID
		want int
	}{
		"owner": {e.Context(anna), doc, 2}, "automatic": {e.AsTenant(anna.Tenant), doc, 2}, "only shared with": {e.Context(ben), doc, 0},
		"import": {e.AsTenant(anna.Tenant), old, 0}, "imported, filed by hand": {e.Context(anna), old, 2},
		"ordered from an old mailbox": {e.AsTenant(anna.Tenant), lay, 0}, "ordered, filed by hand": {e.Context(anna), lay, 2},
		"ordered, but it came later": {e.AsTenant(anna.Tenant), later, 2}, "not ordered": {e.AsTenant(anna.Tenant), open, 2},
	} {
		if n := filed(c.ctx, c.doc); n != c.want {
			t.Errorf("%s: %d jobs, want %d", name, n, c.want)
		}
	}
}

func TestTexts(t *testing.T) {
	t.Parallel()
	for lang, l := range texts {
		for key := range texts["de"] {
			if x := l[key]; x.title == "" || x.body == "" {
				t.Errorf("%s: no text for %s", lang, key)
			}
		}
		if len(l) != len(texts["de"]) {
			t.Errorf("%s has %d texts", lang, len(l))
		}
	}
}
