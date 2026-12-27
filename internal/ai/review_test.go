package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

// account stores an own account without the probe, for providers that misbehave.
func (w *world) account(p dbtest.Person, url string) {
	w.t.Helper()
	plain, _ := json.Marshal(map[string]string{"key": ownKey})
	sealed, err := w.App.Config.Seal("ai account", plain)
	if err != nil {
		w.t.Fatal(err)
	}
	w.Exec(`insert into ai_accounts (user_id, kind, base_url, secret, model_chat, model_extract, model_embed) values ($1, 'other', $2, $3, 'chat', 'extract', 'bge-m3')`, p.ID, url+"/v1", sealed)
	w.Exec(`insert into ai_tenants (tenant_id, own, account_id) select $1, true, id from ai_accounts where user_id = $2`, p.Tenant, p.ID)
}

func (w *world) booked() int {
	return dbtest.Get[int](w.Env, `select count(*) from ai_usage where cost_eur > 0 and tokens_in > 0`)
}

func provider(t *testing.T, f http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f(rw, r)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

// The provider works on a request also if nobody waits for the answer, so the
// cap has to know of it. What never left or was refused costs nothing.
func TestGivenUpRequestsCount(t *testing.T) {
	t.Parallel()
	slow := fakeai.Failure{Delay: 5 * time.Second, Times: -1}
	for name, tt := range map[string]struct {
		fail  fakeai.Failure
		do    func(w *world) error
		books bool
	}{
		"given up": {slow, func(w *world) error {
			ctx, stop := context.WithTimeout(w.Context(w.anna), 500*time.Millisecond)
			defer stop()
			return w.chat(ctx, none())
		}, true},
		"too slow": {slow, func(w *world) error {
			ai.SetTimeouts(w.App, 300*time.Millisecond, 300*time.Millisecond)
			return w.chat(w.Context(w.anna), none())
		}, true},
		"too slow, no stream": {slow, func(w *world) error {
			ai.SetTimeouts(w.App, 300*time.Millisecond, 300*time.Millisecond)
			_, err := w.ai.Embed(w.Context(w.anna), model.EmbedRequest{Scope: none(), Texts: []string{secret}})
			return err
		}, true},
		"broken off":  {fakeai.Failure{Cut: true, Times: -1}, func(w *world) error { return w.chat(w.Context(w.anna), none()) }, true},
		"broken down": {fakeai.Failure{Status: 500, Times: -1}, func(w *world) error { return w.chat(w.Context(w.anna), none()) }, true},
		"refused":     {fakeai.Failure{Status: 400, Times: -1}, func(w *world) error { return w.chat(w.Context(w.anna), none()) }, false},
		"too many":    {fakeai.Failure{Status: 429, Times: -1}, func(w *world) error { return w.chat(w.Context(w.anna), none()) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := setup(t)
			w.fake.Fail(tt.fail)
			if err := tt.do(w); err == nil {
				t.Error("no error")
			}
			if n, sent := w.booked(), len(w.fake.Requests("")); sent == 0 || tt.books != (n > 0) || tt.books && n != sent {
				t.Errorf("%d requests, %d booked", sent, n)
			}
			if w.held() != 0 {
				t.Error("a reservation is left")
			}
		})
	}
	t.Run("never left", func(t *testing.T) {
		t.Parallel()
		w := setup(t, func(c *config.Config) { c.HetznerURL = "http://127.0.0.1:1/v1" })
		if err := w.chat(w.Context(w.anna), none()); err == nil {
			t.Error("no error")
		}
		if n := dbtest.Get[int](w.Env, `select count(*) from ai_usage`); n != 0 || w.held() != 0 {
			t.Errorf("%d booked, %d held", n, w.held())
		}
	})
	t.Run("the cap holds", func(t *testing.T) {
		t.Parallel()
		w := setup(t)
		w.caps("0.000001", nil)
		w.fake.Fail(slow)
		for i := range 3 {
			ctx, stop := context.WithTimeout(w.Context(w.anna), 500*time.Millisecond)
			err := w.chat(ctx, none())
			stop()
			if errors.Is(err, app.ErrAICap) != (i > 0) {
				t.Errorf("request %d: %v", i, err)
			}
		}
		if n := len(w.fake.Requests("")); n != 1 {
			t.Errorf("%d requests", n)
		}
	})
}

// Mail still arrives for somebody who is blocked, but nobody pays for it.
func TestBlockedPeopleSpendNothing(t *testing.T) {
	t.Parallel()
	w := setup(t)
	doc := w.Document(w.anna.Tenant, "Brief")
	job := w.AsTenant(w.anna.Tenant)
	w.Exec(`update users set disabled_at = now() where id = $1`, w.anna.ID)
	if _, err := w.extract(job, docs(doc)); app.AIWaits(err) != app.WaitsNotAllowed {
		t.Errorf("blocked: %v", err)
	}
	if len(w.fake.Requests("")) != 0 {
		t.Error("something went out")
	}
	w.Exec(`update users set disabled_at = null where id = $1`, w.anna.ID)
	if _, err := w.extract(job, docs(doc)); err != nil {
		t.Errorf("not blocked any more: %v", err)
	}
}

// Documents leave a silent provider alone for some minutes. People may try, and
// a new account has a clean slate.
func TestASilentOwnProviderRests(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	var hits atomic.Int32
	w.account(w.anna, provider(t, func(_ http.ResponseWriter, r *http.Request) { hits.Add(1); <-r.Context().Done() }))
	ai.SetTimeouts(w.App, 300*time.Millisecond, 300*time.Millisecond)
	doc := w.Document(w.anna.Tenant, "Brief")
	job := func(name string, want int32) {
		t.Helper()
		hits.Store(0)
		if _, err := w.extract(w.AsTenant(w.anna.Tenant), docs(doc)); !errors.Is(err, app.ErrAIOwnFailed) {
			t.Errorf("%s: %v", name, err)
		}
		if n := hits.Load(); n != want {
			t.Errorf("%s: %d requests, want %d", name, n, want)
		}
	}
	job("the first", 1)
	job("at once", 0)
	since := dbtest.Get[time.Time](w.Env, `select problem_at from ai_accounts`)
	hits.Store(0)
	if err := w.chat(w.Context(w.anna), none()); err == nil || hits.Load() != 1 {
		t.Errorf("a person: %v, %d requests", err, hits.Load())
	}
	w.Exec(`update ai_accounts set rests_until = now() - interval '1 second'`)
	job("after the rest", 1)
	job("and again", 0)
	if got := dbtest.Get[time.Time](w.Env, `select problem_at from ai_accounts`); !got.Equal(since) {
		t.Error("the trouble has not begun again")
	}
	f := other(t, fakeai.Options{})
	w.save(w.anna, f)
	w.allDone("another provider", w.AsTenant(w.anna.Tenant), docs(doc))
}

func TestAnswersOfAnOwnProviderAreLimited(t *testing.T) {
	t.Parallel()
	stream := func(delta string) http.HandlerFunc {
		return func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Type", "text/event-stream")
			for range 80 {
				if _, err := fmt.Fprintf(rw, "data: {\"choices\":[{\"delta\":%s}]}\n\n", delta); err != nil {
					return
				}
			}
			_, _ = fmt.Fprint(rw, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}
	long := strings.Repeat("A", 200<<10)
	endless := func(rw http.ResponseWriter, _ *http.Request) {
		for range 80 {
			if _, err := rw.Write(make([]byte, 1<<20)); err != nil {
				return
			}
		}
	}
	for name, answer := range map[string]http.HandlerFunc{
		"text":      stream(`{"content":"` + long + `"}`),
		"arguments": stream(`{"tool_calls":[{"index":0,"id":"1","function":{"name":"x","arguments":"` + long + `"}}]}`),
		"line":      stream(`{"content":"` + strings.Repeat("A", 5<<20) + `"}`),
		"zeros":     endless,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := setup(t, private)
			var hits atomic.Int32
			w.account(w.anna, provider(t, func(rw http.ResponseWriter, r *http.Request) { hits.Add(1); answer(rw, r) }))
			got := 0
			res, err := w.ai.Chat(w.Context(w.anna), model.ChatRequest{Scope: none(), Messages: []model.ChatTurn{{Role: model.TurnUser, Content: "?"}}}, func(s string) error { got += len(s); return nil })
			if err == nil || got > 2<<20 || len(res.Message.Content) > 2<<20 || hits.Load() != 1 {
				t.Errorf("chat: %v, %d bytes shown, %d kept, %d requests", err, got, len(res.Message.Content), hits.Load())
			}
			if name != "zeros" {
				return
			}
			for op, err := range w.all(w.Context(w.anna), none()) {
				if err == nil {
					t.Errorf("%s: no error", op)
				}
			}
		})
	}
}

// Whoever removes an account decides for their own archive, not for those that
// others manage as well. These hear of it and see where the documents go.
func TestOthersDecideAndHearOfIt(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	f := other(t, fakeai.Options{})
	firm, alone := w.Tenant("business", "Firma"), w.Tenant("business", "Verein")
	for _, tenant := range []model.ID{firm, alone} {
		w.Member(tenant, w.anna.ID, "admin", "active")
	}
	w.Member(firm, w.ben.ID, "admin", "active")
	w.Member(alone, w.ben.ID, "editor", "active")
	row := func(p dbtest.Person, tenant model.ID) (x model.AITenant) {
		t.Helper()
		var out model.MyAI
		if status, code := w.As(p).JSON("GET", "/me/ai", nil, &out); status != http.StatusOK {
			t.Fatal(status, code)
		}
		for _, x := range out.Tenants {
			if x.ID == tenant {
				return x
			}
		}
		return x
	}
	w.save(w.anna, f)
	for _, tenant := range []model.ID{firm, alone} {
		if status, code := w.As(w.anna).JSON("PATCH", "/me/ai/tenants/"+string(tenant), map[string]any{"goes": "mine"}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
	}
	if x := row(w.ben, firm); x.Goes != "other" || x.Owner != "Anna" || x.SetBy != "Anna" || x.SetByMe || x.SetAt == nil || x.Kind != "other" || x.BaseURL != f.URL+"/v1" {
		t.Errorf("Ben sees %+v", x)
	}
	if x := row(w.anna, firm); !x.SetByMe {
		t.Errorf("Anna sees %+v", x)
	}
	if status, code := w.As(w.anna).JSON("DELETE", "/me/ai/own", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	if x := row(w.ben, firm); x.Goes != "stopped" || x.SetBy != "Anna" {
		t.Errorf("Ben sees %+v", x)
	}
	w.refuses("others have to decide", w.AsTenant(firm), docs(w.Document(firm, "Angebot")), app.ErrAIOwnStopped, f)
	w.allDone("nobody else", w.AsTenant(alone), docs(w.Document(alone, "Satzung")))
	w.allDone("her own", w.AsTenant(w.anna.Tenant), docs(w.Document(w.anna.Tenant, "Brief")))
	if status, code := w.As(w.ben).JSON("PATCH", "/me/ai/tenants/"+string(firm), map[string]any{"goes": "installation"}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	w.allDone("decided", w.AsTenant(firm), docs(w.Document(firm, "Rechnung")))
}

// A request that waits for its next try must not go to an address, or with a
// key, that is not wanted any more.
func TestRetriesFollowAnEdit(t *testing.T) {
	t.Parallel()
	w := setup(t, private)
	f := other(t, fakeai.Options{})
	w.save(w.anna, f)
	doc := w.Document(w.anna.Tenant, "Brief")
	f.Fail(fakeai.Failure{Status: 500, Times: -1})
	f.OnRequest(func(fakeai.Request) { w.Exec(`update ai_accounts set revision = revision + 1`) })
	if _, err := w.extract(w.AsTenant(w.anna.Tenant), docs(doc)); !errors.Is(err, app.ErrAIBusy) {
		t.Errorf("a job: %v", err)
	}
	if n := len(f.Requests("")); n != 1 {
		t.Errorf("%d requests", n)
	}
	if p := dbtest.Get[string](w.Env, `select coalesce(problem, '') from ai_accounts`); p != "" {
		t.Errorf("the new address has the problem %s of the old one", p)
	}
	// Many texts go out in several requests.
	f.Reset()
	f.OnRequest(func(fakeai.Request) { w.Exec(`update ai_accounts set revision = revision + 1`) })
	if _, err := w.ai.Embed(w.AsTenant(w.anna.Tenant), model.EmbedRequest{Scope: docs(doc), Texts: strings.Split(strings.Repeat("x ", 400), " ")[:400]}); !errors.Is(err, app.ErrAIBusy) {
		t.Errorf("a batch: %v", err)
	}
	if n := len(f.Requests("")); n != 1 {
		t.Errorf("%d requests of a batch", n)
	}
	// Saving is such an edit.
	before := dbtest.Get[int](w.Env, `select revision from ai_accounts`)
	f.OnRequest(nil)
	w.save(w.anna, f)
	if dbtest.Get[int](w.Env, `select revision from ai_accounts`) != before+1 {
		t.Error("saving makes no new revision")
	}
}

// What came with the same mail closes it: for all that names the mail, and for
// a document that is the mail.
func TestGuardKnowsMails(t *testing.T) {
	t.Parallel()
	w := setup(t)
	bill, private, mail, apart := w.Document(w.anna.Tenant, "Rechnung"), w.Document(w.anna.Tenant, "Befund"), w.Document(w.anna.Tenant, "Mail"), w.Document(w.anna.Tenant, "Andere")
	w.Exec(`update documents set mime = 'message/rfc822' where id = $1`, mail)
	w.Exec(`insert into document_mails (archive, mail, document_id) select $1::uuid, 'key:1', unnest($2::uuid[]) union select $1::uuid, 'key:2', $3::uuid`, w.anna.Tenant, []model.ID{bill, private, mail}, apart)
	along := func(ids ...model.ID) model.AIScope { return model.AIScope{Docs: ids, Mails: ids} }
	w.allDone("open", w.Context(w.anna), along(bill, mail, apart))
	w.none(private)
	w.fake.Reset()
	for name, c := range map[string]struct {
		scope model.AIScope
		want  error
	}{
		"the other one":           {docs(bill), nil},
		"the other one with mail": {along(bill), app.ErrPolicyNone},
		"the mail":                {docs(mail), app.ErrPolicyNone},
		"another mail":            {along(apart), nil},
	} {
		for op, err := range w.all(w.Context(w.anna), c.scope) {
			if !errors.Is(err, c.want) {
				t.Errorf("%s, %s: %v", name, op, err)
			}
		}
	}
	w.Exec(`update documents set ai_policy = 'standard' where id = $1`, private)
	w.allDone("open again", w.Context(w.anna), along(bill, mail))
}
