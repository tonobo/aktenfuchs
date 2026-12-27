package mail

import (
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/model"
)

// With the real modules behind it.
func TestTogether(t *testing.T) {
	t.Parallel()
	t.Run("smtp", func(t *testing.T) {
		t.Parallel()
		w := feedtest.Start(t, nil, func(c *config.Config) { withSMTP(t, c) })
		s := serveSMTP(t, w.Server)
		w.Together(t, feedtest.Way{Kind: model.ChannelSMTP, Source: model.SourceSMTP, Password: mailPassword,
			Config: func(mark string) feed.Config {
				return feed.Config{Address: strings.ToLower(mark) + "@scan.example.org"}
			},
			Deliver: func(d feedtest.Delivery) {
				c := s.dial(t, d.Channel.Config.Address, mailPassword)
				defer func() { _ = c.Close() }()
				if err := send(c, printer, d.Mail(), d.Channel.Config.Address); err != nil {
					t.Error(err)
				}
			}})
	})
	t.Run("imap", func(t *testing.T) {
		t.Parallel()
		w := feedtest.Start(t, nil, nil)
		users := map[string]*imapmemserver.User{}
		w.Together(t, feedtest.Way{Kind: model.ChannelIMAP, Source: model.SourceMail, Password: mailPassword,
			Config: func(mark string) (c feed.Config) { users[mark], c = serveIMAP(t); return c },
			Deliver: func(d feedtest.Delivery) {
				x := &imapTest{Server: w.Server, user: users[d.Mark], c: d.Channel}
				x.add(t, d.Mail(), time.Now())
				x.ok(t)
			}})
	})
	t.Run("jmap", func(t *testing.T) {
		t.Parallel()
		w := feedtest.Start(t, nil, nil)
		servers := map[string]*fakeJMAP{}
		w.Together(t, feedtest.Way{Kind: model.ChannelJMAP, Source: model.SourceMail, Password: mailPassword,
			Config: func(mark string) (c feed.Config) { servers[mark], c = serveJMAP(t); return c },
			Deliver: func(d feedtest.Delivery) {
				servers[d.Mark].add("in", d.Mail(), time.Now())
				(&jmapTest{Server: w.Server, c: d.Channel}).drain(t)
			}})
	})
}
