package mail

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// The person forbids the AI while a try is on its way. Nothing goes out after it.
func TestForbidWhileTheAIIsAsked(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		forbid string
		want   int32
	}{
		"allowed":       {`select 1`, 3},
		"judging":       {`update channels set judging_since = null`, 1},
		"channel":       {`update channels set ai_policy = 'none'`, 1},
		"whole archive": {`update tenants set ai_policy_default = 'none'`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := &imapTest{ing: &feedtest.Ingestor{}}
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if b, _ := io.ReadAll(r.Body); !strings.Contains(string(b), "Geheimer Inhalt") {
					t.Errorf("not about the mail: %s", b)
				}
				if asked.Add(1) == 1 {
					x.Exec(tt.forbid)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)
			user, conf := serveIMAP(t)
			x.user = user
			x.Server = apptest.New(t, apptest.Options{Modules: []func(*app.App) error{x.ing.Register, ai.WithRetry(time.Millisecond)}, Config: func(c *config.Config) {
				c.MaxUpload = 1 << 20
				c.HetznerURL, c.HetznerAPIKey = srv.URL+"/v1", "k"
			}})
			conf.Choose, conf.Keyword, conf.SinceDays = true, "", new(int)
			x.c = feedtest.Channel(t, x.Server, x.User("Anna"), model.ChannelIMAP, conf, mailPassword)
			x.add(t, plain("1", "Strom", "Rechnung Geheimer Inhalt"), time.Now())
			x.Exec(`update channels set judging_since = now()`)
			x.ok(t)
			if n := asked.Load(); n != tt.want {
				t.Errorf("%d requests, want %d", n, tt.want)
			}
			if n := dbtest.Get[int](x.Env, `select max(asked) from mailbox_mails`); n != 0 {
				t.Errorf("counted as asked %d times", n)
			}
		})
	}
}
