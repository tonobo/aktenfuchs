package mail

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/emersion/go-smtp"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// The module as a process runs it: receiver, poller and cleanup.
func TestRegister(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	x.add(t, mailNo(1), time.Now())
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x.App.Config.SMTPListen = free.Addr().String()
	_ = free.Close()
	ben := x.User("Ben")
	in := feedtest.Channel(t, x.Server, ben, model.ChannelSMTP, feed.Config{Address: "ben@scan.example.org", AllowedSenders: []string{printer}}, "")
	for _, m := range []struct {
		c   feed.Channel
		key string
		age string
	}{{in, smtpKey + "old", "31 days"}, {in, smtpKey + "fresh", "29 days"}, {x.c, "1:1", "90 days"}} {
		x.Exec(`insert into mail_seen (tenant_id, channel_id, mail_key, seen_at) values ($1, $2, $3, now() - $4::interval)`, m.c.Tenant, m.c.ID, m.key, m.age)
	}

	if err := Register(x.App); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- x.App.Serve(ctx, []app.Role{app.RoleIngest, app.RoleWorker}, nil) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	x.Eventually("the mailbox to be fetched", func() bool {
		return dbtest.Get[bool](x.Env, `select last_ok_at is not null from channels where id = $1`, x.c.ID)
	})
	x.Eventually("a mail over SMTP", func() bool {
		c, err := smtp.Dial(x.App.Config.SMTPListen)
		if err != nil {
			return false // not yet listening
		}
		defer func() { _ = c.Close() }()
		return send(c, printer, mailNo(2), "ben@scan.example.org") == nil
	})
	x.Eventually("the cleanup", func() bool {
		return dbtest.Get[int](x.Env, `select count(*) from mail_seen where mail_key = $1`, smtpKey+"old") == 0
	})
	if n := dbtest.Get[int](x.Env, `select count(*) from mail_seen where mail_key in ($1, '1:1')`, smtpKey+"fresh"); n != 2 {
		t.Errorf("%d of 2 rows left", n)
	}
	tenants := map[model.ID]string{}
	for _, g := range x.ing.Taken() {
		tenants[g.Tenant] = g.Source.Subject
	}
	if len(tenants) != 2 || tenants[x.c.Tenant] != "Mail 1" || tenants[ben.Tenant] != "Mail 2" {
		t.Errorf("%v", tenants)
	}
}
