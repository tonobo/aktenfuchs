package db_test

import (
	"context"
	"fmt"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/migrations"
)

// 0038 and 0039 change the list of a mailbox, but nothing that a person has decided.
func TestUpdateOfTheMailList(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t) // for its server
	ctx := context.Background()
	old := fstest.MapFS{}
	names, err := fs.Glob(migrations.Files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n < "0038" {
			b, err := fs.ReadFile(migrations.Files, n)
			if err != nil {
				t.Fatal(err)
			}
			old[n] = &fstest.MapFile{Data: b}
		}
	}
	name := fmt.Sprintf("aft_%d_mails", time.Now().UnixNano())
	config := e.Super.Config().ConnConfig
	at := func(name string) string {
		return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", config.User, config.Password, config.Host, config.Port, name)
	}
	p, err := db.Provision(ctx, at("postgres"), name, old, db.ProvisionOptions{Owner: "aktenfuchs_test_owner", Login: "aktenfuchs_test_login", Password: "aktenfuchs-test"})
	t.Cleanup(func() { _, _ = e.Super.Exec(ctx, `drop database if exists `+name+` with (force)`) })
	if err != nil {
		t.Fatal(err)
	}
	super, err := pgx.Connect(ctx, at(name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	if _, err := super.Exec(ctx, `do $$
		declare own uuid := gen_random_uuid(); box uuid := gen_random_uuid();
		begin
			insert into tenants (id, kind, name) values (own, 'business', 'Laden');
			insert into channels (id, tenant_id, kind, name, config) values (box, own, 'imap', 'Post', '{"choose": true, "username": "Mara@GoogleMail.com"}');
			insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sender, subject, sent_at, files, sign, verdict, decision, batch, taken_at, unsearched)
			select own, box, x.k, 1, x.sender, x.subject, now(), x.files, x.sign, x.verdict, x.decision, x.batch, x.taken, x.unsearched from (values
				('own', 'mara@googlemail.com', 'Rechnung', '{r.pdf}'::text[], 'likely', null, null, null::uuid, null::timestamptz, false),
				('own answer', 'mara@gmail.com', 'Re: Frage', '{}', 'unclear', null, null, null, null, false),
				('own ordered', 'mara@gmail.com', 'Rechnung', '{r.pdf}', 'likely', null, null, gen_random_uuid(), null, false),
				('own wanted', 'mara@gmail.com', 'Zettel', '{}', 'unclear', null, 'take', null, null, false),
				('news', 'news@shop.example', 'Winterschuhe', '{}', 'unclear', null, null, null, null, false),
				('news bill', 'news@shop.example', 'Ihre RECHNUNG', '{}', 'unclear', null, null, null, null, false),
				('news file', 'news@shop.example', 'Heft', '{heft.pdf}', 'unclear', null, null, null, null, false),
				('news judged', 'news@shop.example', 'Tarif', '{}', 'unclear', 'contract', null, null, null, false),
				('news later', 'news@shop.example', 'Schuhe', '{}', 'unclear', null, null, null, null, true),
				('other', 'info@newsome.example', 'Hallo', '{}', 'unclear', null, null, null, null, false)) x (k, sender, subject, files, sign, verdict, decision, batch, taken, unsearched);
		end $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx, p.MigrateDSN, migrations.Files, "aktenfuchs_test_login"); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"own": "unsure", "own answer": "leave", "own ordered": "take", "own wanted": "take", "news": "leave", "news bill": "unsure", "news file": "unsure", "news judged": "take", "news later": "unsure", "other": "unsure",
	} {
		var got string
		if err := super.QueryRow(ctx, `select choice from mailbox_list where mail_key = $1`, key).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q, want %q, %v", key, got, want, err)
		}
	}
}
