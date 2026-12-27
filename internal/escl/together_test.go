package escl

import (
	"bytes"
	"context"
	"image/jpeg"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

// With the real modules behind it.
func TestTogether(t *testing.T) {
	t.Parallel()
	s := feedtest.Start(t, Register, nil)
	devices := map[string]*scanner{}
	device := func(mark string) feed.Config {
		dev := &scanner{state: "Idle", adf: "ScannerAdfLoaded", formats: []string{mimePDF}, location: jobPath}
		web := httptest.NewServer(dev)
		t.Cleanup(web.Close)
		devices[mark] = dev
		return feed.Config{URL: web.URL, AllowLocal: true}
	}
	scanNow := func(c feed.Channel) {
		if err := s.App.DB.Tx(s.AsTenant(c.Tenant), func(ctx context.Context, tx pgx.Tx) error { return Start(ctx, tx, c, Options{Source: adf}) }); err != nil {
			t.Fatal(err)
		}
		s.WaitForJobs()
	}
	s.Together(t, feedtest.Way{Kind: model.ChannelESCL, Source: model.SourceESCL, Config: device,
		Deliver: func(d feedtest.Delivery) {
			devices[d.Mark].pages = [][]byte{d.PDF}
			scanNow(d.Channel)
		}})

	// Pictures have no text of their own: it is read here, or by the provider.
	for name, tt := range map[string]struct {
		policy model.AIPolicy
		word   string
	}{"with": {model.AIStandard, "Kirschbaum"}, "without": {model.AINone, "Apfelbaum"}} {
		c := feedtest.Channel(t, s.Server, s.User("Clara"+name), model.ChannelESCL, device(name), "")
		s.Exec(`update channels set ai_policy = $2 where id = $1`, c.ID, string(tt.policy))
		devices[name].formats = []string{mimeJPEG}
		for _, text := range []string{"Ein Brief über den " + tt.word + " im Garten", "Die zweite Seite über den " + tt.word} {
			img, err := fakeai.ScanImage(text, 0)
			if err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			if err := jpeg.Encode(&b, img, nil); err != nil {
				t.Fatal(err)
			}
			devices[name].pages = append(devices[name].pages, b.Bytes())
		}
		scanNow(c)
		if got := dbtest.Get[string](s.Env, `select concat_ws(' ', count(*), string_agg(p.text, ' ' order by p.n)) from pages p join documents d on d.id = p.document_id
			where d.channel_id = $1 and d.page_count = 2`, c.ID); !strings.HasPrefix(got, "2 ") || strings.Count(got, tt.word) != 2 {
			t.Errorf("%s AI: %q", name, got)
		}
		if saw := s.AI.Saw(tt.word); saw != (tt.policy == model.AIStandard) {
			t.Errorf("%s AI: the provider saw it: %v", name, saw)
		}
	}
}
