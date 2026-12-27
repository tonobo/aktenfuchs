package mail

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/model"
)

type obj = map[string]any

type fakeMail struct {
	id, box, body string
	at            time.Time
	keywords      []string
	changed       int // state of the last change
}

// fakeJMAP is a small mail server with the folders INBOX and Belege/Fertig.
type fakeJMAP struct {
	t     *testing.T
	mu    sync.Mutex
	mails []*fakeMail
	state int
	first int // changes before this state are forgotten
	calls map[string]int

	broken   string // no answer that has this mail
	searched int
	junk     bool // more folders
}

func (f *fakeJMAP) add(box, body string, at time.Time) *fakeMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state++
	m := &fakeMail{id: fmt.Sprintf("m%d", len(f.mails)), box: box, body: body, at: at, changed: f.state}
	f.mails = append(f.mails, m)
	return m
}

func (f *fakeJMAP) change(m *fakeMail, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
	f.state++
	m.changed = f.state
}

func (f *fakeJMAP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if user, password, _ := r.BasicAuth(); user != "anna" || password != mailPassword {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/jmap/session":
		_ = json.NewEncoder(w).Encode(obj{"apiUrl": "/api", "downloadUrl": "/blob/{accountId}/{blobId}/{name}?accept={type}",
			"primaryAccounts": obj{jmapMail: "acc"}, "accounts": obj{"acc": obj{}}})
	case r.URL.Path == "/api":
		var in struct {
			MethodCalls [][]json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			f.t.Error(err)
			return
		}
		var name string
		var args obj
		_ = json.Unmarshal(in.MethodCalls[0][0], &name)
		_ = json.Unmarshal(in.MethodCalls[0][1], &args)
		f.calls[name]++
		out, problem := f.call(name, args)
		if problem != "" {
			name, out = "error", obj{"type": problem}
		}
		_ = json.NewEncoder(w).Encode(obj{"methodResponses": []any{[]any{name, out, "0"}}})
	case strings.HasPrefix(r.URL.Path, "/blob/acc/"):
		id := strings.TrimPrefix(strings.Split(r.URL.Path, "/")[3], "b-")
		i := slices.IndexFunc(f.mails, func(m *fakeMail) bool { return m.id == id })
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(f.mails[i].body))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeJMAP) call(name string, args obj) (out obj, problem string) {
	switch name {
	case "Mailbox/get":
		list := []obj{{"id": "in", "name": "Posteingang", "role": "inbox"}, {"id": "up", "name": "Belege"}, {"id": "done", "name": "Fertig", "parentId": "up"}}
		if f.junk {
			list = append(list, obj{"id": "junk", "name": "Spam", "role": "junk"}, obj{"id": "old", "name": "Alt", "parentId": "junk"}, obj{"id": "shut", "name": "Zu", "myRights": obj{"mayReadItems": false}})
		}
		return obj{"list": list}, ""
	case "Email/query":
		ids := []string{}
		sorted := slices.Clone(f.mails)
		slices.SortStableFunc(sorted, func(a, b *fakeMail) int { return a.at.Compare(b.at) })
		if by, _ := args["sort"].([]any); len(by) > 0 && by[0].(obj)["isAscending"] == false {
			slices.Reverse(sorted)
		}
		for _, m := range sorted {
			if f.fits(m, args["filter"].(obj)) {
				ids = append(ids, m.id)
			}
		}
		if args["calculateTotal"] == true {
			return obj{"ids": ids[:min(1, len(ids))], "total": len(ids)}, ""
		}
		from := min(int(args["position"].(float64)), len(ids))
		return obj{"ids": ids[from:min(from+int(args["limit"].(float64)), len(ids))]}, ""
	case "Mailbox/set":
		return obj{"created": obj{"new": obj{"id": "made"}}}, ""
	case "Email/get":
		list := []obj{}
		if f.broken != "" && slices.Contains(args["ids"].([]any), any(f.broken)) {
			return nil, "serverFail"
		}
		for _, m := range f.mails {
			if slices.Contains(args["ids"].([]any), any(m.id)) {
				one := obj{"id": m.id, "blobId": "b-" + m.id, "size": len(m.body), "receivedAt": m.at.UTC(), "mailboxIds": obj{m.box: true}}
				if len(args["properties"].([]any)) != 5 { // more than to fetch it
					limit, _ := args["maxBodyValueBytes"].(float64)
					maps.Copy(one, m.head(int(limit)))
				}
				list = append(list, one)
			}
		}
		return obj{"state": strconv.Itoa(f.state), "list": list}, ""
	case "Email/changes":
		since, _ := strconv.Atoi(args["sinceState"].(string))
		if since < f.first {
			return nil, "cannotCalculateChanges"
		}
		ids := []string{}
		for _, m := range f.mails {
			if m.changed > since {
				ids = append(ids, m.id)
			}
		}
		return obj{"newState": strconv.Itoa(f.state), "hasMoreChanges": false, "created": []string{}, "updated": ids}, ""
	case "Email/set":
		if args["destroy"] != nil {
			f.t.Error("a mail is deleted")
		}
		for id, patch := range args["update"].(obj) {
			i := slices.IndexFunc(f.mails, func(m *fakeMail) bool { return m.id == id })
			for k, v := range patch.(obj) {
				if box, ok := strings.CutPrefix(k, "mailboxIds/"); ok && v == true {
					f.mails[i].box = box
				} else if kw, ok := strings.CutPrefix(k, "keywords/"); ok {
					f.mails[i].keywords = append(f.mails[i].keywords, kw)
				}
			}
			f.state++
			f.mails[i].changed = f.state
		}
		return obj{}, ""
	}
	return nil, "unknownMethod"
}

type jmapTest struct {
	*apptest.Server
	ing *feedtest.Ingestor
	srv *fakeJMAP
	c   feed.Channel
}

func startJMAP(t *testing.T, change func(*feed.Config)) *jmapTest {
	t.Helper()
	x := &jmapTest{ing: &feedtest.Ingestor{}}
	srv, conf := serveJMAP(t)
	x.srv = srv
	x.Server = apptest.New(t, apptest.Options{Modules: []func(*app.App) error{x.ing.Register}})
	if change != nil {
		change(&conf)
	}
	x.c = feedtest.Channel(t, x.Server, x.User("Anna"), model.ChannelJMAP, conf, mailPassword)
	return x
}

func serveJMAP(t *testing.T) (*fakeJMAP, feed.Config) {
	t.Helper()
	srv := &fakeJMAP{t: t, calls: map[string]int{}}
	web := httptest.NewServer(srv)
	t.Cleanup(web.Close)
	conf, wrong := feed.ParseConfig(model.ChannelJMAP, obj{"url": web.URL, "username": "anna", "allowLocal": true})
	if len(wrong) > 0 {
		t.Fatal(wrong)
	}
	return srv, conf
}

// drain polls until there is nothing more to do.
func (x *jmapTest) drain(t *testing.T) feed.Result {
	t.Helper()
	for range 50 {
		res, err := fetch(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID))
		if err != nil {
			t.Fatal(err)
		}
		if !res.More {
			return res
		}
	}
	t.Fatal("does not come to an end")
	return feed.Result{}
}

func (x *jmapTest) want(t *testing.T, what string, subjects ...string) {
	t.Helper()
	var got []string
	for _, g := range x.ing.Taken() {
		got = append(got, g.Source.Subject)
	}
	if !slices.Equal(got, subjects) {
		t.Errorf("%s: %v, want %v", what, got, subjects)
	}
}

func TestJMAPFetch(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, nil)
	now := time.Now()
	old := x.srv.add("in", mailNo(1), now.AddDate(-1, 0, 0))
	second := x.srv.add("in", mailNo(2), now.AddDate(0, 0, -2))
	x.srv.add("done", mailNo(3), now)
	x.drain(t)
	x.want(t, "start", "Mail 2")
	if !slices.Equal(second.keywords, []string{feed.DefaultKeyword}) || len(old.keywords) != 0 {
		t.Errorf("keywords: %v and %v", second.keywords, old.keywords)
	}
	// Reading an old mail changes it, but does not make it new.
	x.srv.change(old, func() {})
	x.srv.add("in", mailNo(4), now)
	moved := x.srv.add("up", mailNo(5), now.AddDate(-3, 0, 0))
	x.drain(t)
	x.want(t, "new mail", "Mail 2", "Mail 4")
	x.srv.change(moved, func() { moved.box = "in" })
	queries := x.srv.calls["Email/query"]
	x.drain(t)
	x.want(t, "moved into the folder", "Mail 2", "Mail 4", "Mail 5")
	if x.srv.calls["Email/query"] != queries {
		t.Error("the folder is listed again although the server tells the changes")
	}

	// The server has forgotten our state.
	x.srv.add("in", mailNo(6), now)
	x.srv.first = x.srv.state + 1
	x.srv.state += 2
	x.drain(t)
	x.want(t, "after a lost state", "Mail 2", "Mail 4", "Mail 5", "Mail 6")
}

// More days back fetch what was too old before, and nothing twice.
func TestJMAPReachesBack(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, nil)
	now := time.Now()
	x.srv.add("in", mailNo(1), now.AddDate(-1, 0, 0))
	x.srv.add("in", mailNo(2), now.AddDate(0, 0, -2))
	x.drain(t)
	x.want(t, "30 days", "Mail 2")
	x.Exec(`update channels set config = config || '{"sinceDays": 0}' where id = $1`, x.c.ID)
	x.drain(t)
	x.want(t, "all days", "Mail 2", "Mail 1")
	x.drain(t)
	x.want(t, "once more", "Mail 2", "Mail 1")
}

func TestJMAPMoveAndLargeFolder(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, func(c *feed.Config) { c.MoveTo = "Belege/Fertig" })
	for i := range 1200 {
		x.srv.add("in", mailNo(i), time.Now().AddDate(-1, 0, 0))
	}
	for i := range 300 {
		x.srv.add("in", mailNo(5000+i), time.Now())
	}
	x.drain(t)
	if n := len(x.ing.Taken()); n != 300 {
		t.Errorf("%d mails, want 300", n)
	}
	in, done := 0, 0
	for _, m := range x.srv.mails {
		switch m.box {
		case "in":
			in++
		case "done":
			done++
		}
	}
	if in != 1200 || done != 300 {
		t.Errorf("%d in the inbox, %d moved", in, done)
	}
}

func TestJMAPContinuesAfterErrors(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, nil)
	for i := range 3 {
		x.srv.add("in", mailNo(i), time.Now().Add(time.Duration(i)*time.Second))
	}
	bad := true
	x.ing.Answer = func(tk feedtest.Taken) (string, error) {
		if tk.Source.Subject == "Mail 1" && bad {
			return "", errors.New("does not work")
		}
		return "", nil
	}
	if _, err := fetch(t.Context(), x.App, x.c); err == nil {
		t.Error("the failure is not reported")
	}
	x.want(t, "one bad mail", "Mail 0", "Mail 2")
	bad = false
	x.drain(t)
	x.want(t, "made up for", "Mail 0", "Mail 2", "Mail 1")
}

func TestJMAPProblems(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, nil)
	redirect := httptest.NewServer(http.RedirectHandler("https://other.example.org/jmap", http.StatusTemporaryRedirect))
	defer redirect.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer page.Close()
	for name, tt := range map[string]struct {
		change func(*feed.Channel)
		want   string
	}{
		"password": {func(c *feed.Channel) { c.Password = "falsch" }, "refused user name or password"},
		"folder":   {func(c *feed.Channel) { c.Config.Folder = "Fertig" }, "does not exist"},
		"redirect": {func(c *feed.Channel) { c.Config.URL = redirect.URL }, "https://other.example.org/jmap"},
		"web page": {func(c *feed.Channel) { c.Config.URL = page.URL }, "no JMAP"},
		"nothing":  {func(c *feed.Channel) { c.Config.URL += "/mail" }, "no JMAP"},
		"local":    {func(c *feed.Channel) { c.Config.AllowLocal = false }, "administrator"},
	} {
		c := x.c
		tt.change(&c)
		_, err := Check(t.Context(), x.App, c)
		text, known := feed.Explain(err)
		if err == nil || !known || !strings.Contains(text, tt.want) {
			t.Errorf("%s: %q (%v)", name, text, err)
		}
	}
	if detail, err := Check(t.Context(), x.App, x.c); err != nil {
		t.Errorf("%q, %v", detail, err)
	}
}

// The session may name other hosts, but none without encryption or inside this
// machine.
func TestJMAPOtherHosts(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer other.Close()
	otherTLS := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer otherTLS.Close()
	j := &jmapClient{c: feed.Channel{Password: mailPassword, Config: feed.Config{URL: "https://mail.example.org", Username: "anna"}}}
	j.Client = j.c.Config.HTTP()
	base, err := url.Parse(j.c.Config.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{other.URL + "/api", "http://api.example.org/", "ftp://api.example.org/", "https://a:b@api.example.org/", ""} {
		if got, err := j.resolve(base, u); err == nil {
			t.Errorf("%q is accepted as %q", u, got)
		}
	}
	for in, want := range map[string]string{
		"/api?x={accountId}": "https://mail.example.org/api?x={accountId}", "https://api.example.org/jmap": "https://api.example.org/jmap",
	} {
		if got, err := j.resolve(base, in); err != nil || got != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	// With encryption, but on this machine or at the metadata address.
	for _, u := range []string{otherTLS.URL, "https://169.254.169.254/"} {
		if j.apiURL, err = j.resolve(base, u); err != nil {
			t.Fatal(err)
		}
		err := j.call(t.Context(), "Mailbox/get", map[string]any{}, &struct{}{})
		if text, _ := feed.Explain(err); err == nil || !strings.Contains(text, "administrator") {
			t.Errorf("%s: %v", u, err)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests arrived", n)
	}
}

func (f *fakeJMAP) fits(m *fakeMail, filter obj) bool {
	one := func(c any) bool { return f.fits(m, c.(obj)) }
	if of, ok := filter["conditions"].([]any); ok {
		if filter["operator"] == "OR" {
			return slices.ContainsFunc(of, one)
		}
		return !slices.ContainsFunc(of, func(c any) bool { return !one(c) })
	}
	at := func(name string) time.Time {
		t, _ := time.Parse(time.RFC3339, fmt.Sprint(filter[name]))
		return t
	}
	if word, ok := filter["body"].(string); ok {
		f.searched++
		return strings.Contains(m.body, word)
	}
	return filter["hasAttachment"] != true && (filter["inMailbox"] == nil || filter["inMailbox"] == m.box) && (filter["before"] == nil || m.at.Before(at("before"))) && (filter["after"] == nil || m.at.After(at("after")))
}
