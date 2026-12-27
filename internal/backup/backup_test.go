package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
)

// Everything comes back with each recovery key alone: several tenants, shares,
// documents without AI, large and empty files, strange characters.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.fillRest()
	want := w.state(w.Super)
	w.must(w.run())
	w.filled()
	if len(w.target.Problems) > 0 || w.target.LastError != "" || w.target.LastOKAt == nil {
		t.Errorf("after a normal run: %+v, %q", w.target.Problems, w.target.LastError)
	}
	for _, k := range w.keys {
		found := w.found(k.Text)
		if len(found.Snapshots) != 1 || len(found.Problems) > 0 {
			t.Fatalf("%+v", found)
		}
		s := found.Snapshots[0]
		c, err := s.Verify(t.Context(), nil)
		if err != nil || len(c.Problems) > 0 {
			t.Fatalf("%v, %v", err, c.Problems)
		}
		if c.Documents != 10 || c.Files != 11 {
			t.Errorf("%d documents and %d files", c.Documents, c.Files)
		}
		d := w.emptyDatabase()
		res, err := w.restore(s, d)
		w.must(err)
		w.same(w.state(d.conn), want)
		if res.SecretKey != base64.StdEncoding.EncodeToString(w.App.Config.SecretKey) {
			t.Error("the secret key did not come back")
		}
		w.must(w.s.prove(t.Context(), " "+strings.ToLower(res.Proof)+"\n"))

		// The server works with it, row level security included, and is paused.
		restored, err := db.Open(t.Context(), d.app, 2)
		w.must(err)
		defer restored.Close()
		ctx := w.AsTenant(w.ben.Tenant)
		w.must(restored.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var titles []string
			rows, err := tx.Query(ctx, `select title from documents order by title`)
			if err != nil {
				return err
			}
			titles, err = pgx.CollectRows(rows, pgx.RowTo[string])
			if want := []string{"Arztbrief", "Die gleiche Rechnung", "Stromrechnung"}; !slices.Equal(titles, want) {
				t.Errorf("Ben sees %q", titles)
			}
			return err
		}))
		for sql, want := range map[string]int{
			`select count(*) from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' and relname <> 'schema_migrations' and not relforcerowsecurity`: 0,
			`select count(*) from pg_trigger where not tgisinternal and tgenabled = 'D'`:                                                                                 0,
			`select count(*) from restore_state where resumed_at is null`:                                                                                                1,
			`select count(*) from sessions`: 0,
			`select (select count(*) from oauth_clients) + (select count(*) from oauth_grants) + (select count(*) from oauth_tokens)`: 0,
			`select count(*) from jobs where kind = 'webhook'`:                                                                        0,
			`select count(*) from exports`: 0,
		} {
			var n int
			if err := d.conn.QueryRow(t.Context(), sql).Scan(&n); err != nil || n != want {
				t.Errorf("%s: %d, %v", sql, n, err)
			}
		}
		if _, err := d.conn.Exec(t.Context(), `insert into events (type) values ('x')`); err != nil {
			t.Errorf("the sequence is wrong: %v", err)
		}
		fks := `select count(*) from pg_constraint where contype = 'f' and convalidated`
		var n int
		if err := d.conn.QueryRow(t.Context(), fks).Scan(&n); err != nil || n != dbtest.Get[int](w.Env, fks) {
			t.Errorf("%d foreign keys, %v", n, err)
		}
		if _, err := w.restore(s, d); !errors.Is(err, ErrNotEmpty) {
			t.Errorf("a second restore into the same database: %v", err)
		}
	}
}

// What the server has is not enough to read a backup: neither the database with
// the secret key nor the objects.
func TestServerCannotRead(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	s := w.newest(w.keys[0].Text)
	object, err := w.remote().Get(t.Context(), s.Manifest.Contents.Name, "")
	w.must(err)
	defer func() { _ = object.Close() }()

	// Everything the server could use as a key.
	var candidates [][]byte
	rows, err := w.Super.Query(t.Context(), `select b from (select public_key b from backup_pairs union all select signing_key from backup_pairs
		union all select signing_secret from backup_pairs union all select sealed from backup_slots union all select public_key from backup_recovery_keys) x`)
	w.must(err)
	candidates, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	w.must(err)
	_, sign, err := w.s.currentPair(t.Context())
	w.must(err)
	candidates = append(candidates, w.App.Config.SecretKey, sign.Seed(), sign)
	opened := 0
	for _, c := range candidates {
		for at := 0; at+32 <= len(c); at++ {
			k, err := keys.KEM().NewPrivateKey(c[at : at+32])
			if err != nil {
				continue
			}
			for _, p := range []string{"backup_pairs", "backup_recovery_keys"} {
				var hit bool
				w.must(w.Super.QueryRow(t.Context(), `select exists (select 1 from `+p+` where public_key = $1)`, k.PublicKey().Bytes()).Scan(&hit))
				if hit {
					opened++
				}
			}
		}
	}
	if opened > 0 {
		t.Error("the server has a private key")
	}
	// The real keys are in no row of any table, in no usual form.
	recovery, err := keys.ParseRecovery(w.keys[0].Text)
	w.must(err)
	raw, err := reader.Small(t.Context(), w.remote(), target.Version{Name: format.SlotName(s.Pair, w.keys[0].ID)})
	w.must(err)
	slot, public, err := keys.ParseSlot(raw)
	w.must(err)
	pair, err := public.Open(recovery, slot.Sealed)
	w.must(err)
	private, err := pair.Private().Bytes()
	w.must(err)
	tables, err := w.Super.Query(t.Context(), `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r'`)
	w.must(err)
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	w.must(err)
	for _, table := range names {
		for _, secret := range []string{hex.EncodeToString(private), base64.StdEncoding.EncodeToString(private), w.keys[0].Text, w.keys[1].Text} {
			if n := dbtest.Get[int](w.Env, `select count(*) from `+table+` x where x::text like '%' || $1 || '%'`, secret); n > 0 {
				t.Errorf("table %s has a key that opens the backup", table)
			}
		}
	}

	// And no text of the database or of the files is at the target.
	// Only long ones: four letters are in 50 MB of random bytes now and then.
	for _, v := range w.store.All() {
		for _, text := range []string{"Stromrechnung", "anna@example.org", "Stadtwerke", base64.StdEncoding.EncodeToString(w.App.Config.SecretKey), w.keys[0].Text} {
			if bytes.Contains(v.Body, []byte(text)) {
				t.Errorf("%s shows %q", v.Name, text)
			}
		}
		if bytes.Contains(v.Body, random(1, 300_000)[:64]) {
			t.Errorf("%s has a file in plain", v.Name)
		}
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_snapshots s where s::text like '%' || $1 || '%'`, contents(t, s).Proof); n != 0 {
		t.Error("the server knows the code that proves a restore")
	}
}

func TestWrongKey(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	if _, err := reader.Open(t.Context(), w.remote(), keys.NewRecovery()); !errors.Is(err, keys.ErrWrongKey) {
		t.Errorf("%v", err)
	}
	if _, err := w.s.addKeys(t.Context(), addition{names: []string{"Dritter"}, existing: keys.NewRecovery().Text()}); err == nil {
		t.Error("a key was added with a foreign key")
	}
	if err := w.s.confirmKey(t.Context(), w.keys[0].ID, w.keys[1].Text); err == nil {
		t.Error("a key was confirmed with another one")
	}
}

// A key that is added later opens the older snapshots too. A removed one opens
// nothing that is made afterwards.
func TestKeysComeAndGo(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	late, err := w.s.addKeys(t.Context(), addition{names: []string{"Später"}, existing: w.keys[1].Text})
	w.must(err)
	if err := w.s.removeKey(t.Context(), w.keys[0].ID); err == nil {
		t.Error("only one confirmed key is left")
	}
	w.must(w.s.confirmKey(t.Context(), late[0].ID, late[0].Text))
	w.later(24 * 3600e9)
	w.must(w.run())
	if n := len(w.found(late[0].Text).Snapshots); n != 2 {
		t.Errorf("the new key opens %d of 2 snapshots", n)
	}
	w.must(w.s.removeKey(t.Context(), w.keys[0].ID))
	w.doc(w.anna.Tenant, "Danach", random(50, 1000))
	w.later(24 * 3600e9)
	w.must(w.run())
	if f := w.found(w.keys[0].Text); len(f.Snapshots) != 2 || len(f.Problems) != 1 {
		t.Errorf("the removed key opens %d snapshots, %v", len(f.Snapshots), f.Problems)
	}
	// There are two key pairs now. Another new key opens both.
	last, err := w.s.addKeys(t.Context(), addition{names: []string{"Noch einer"}, existing: late[0].Text})
	w.must(err)
	w.later(w.now().Truncate(24 * time.Hour).Add(36 * time.Hour).Sub(w.now())) // noon, so that the next one is on the same day
	w.must(w.run())
	w.later(3600e9)
	w.must(w.run()) // the second one of the day replaces the first
	for _, k := range []string{w.keys[1].Text, late[0].Text, last[0].Text} {
		f := w.found(k)
		if len(f.Snapshots) != 5 || !f.Snapshots[3].Hidden || len(f.Problems) > 0 {
			t.Fatalf("%d snapshots, %v", len(f.Snapshots), f.Problems)
		}
		for _, s := range f.Snapshots {
			if c, err := s.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
				t.Errorf("%v %v", err, c.Problems)
			}
		}
	}
}

func TestNotWithoutTwoConfirmedKeys(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if _, err := w.s.addKeys(t.Context(), addition{names: []string{"Einer"}, existing: ""}); err == nil {
		t.Error("one key is enough")
	}
	w.setup()
	w.Exec(`update backup_recovery_keys set confirmed_at = null where name = 'Tresor'`)
	if err := w.run(); !errors.Is(err, errNotReady) {
		t.Errorf("%v", err)
	}
	if len(w.store.Names("fuchs/")) > 0 {
		for _, n := range w.store.Names("fuchs/") {
			if !strings.Contains(n, "/"+format.TestDir) {
				t.Errorf("%s was stored", n)
			}
		}
	}
}

// The yearly archive has a ZIP file for every tenant that needs no aktenfuchs.
func TestYearlyArchive(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	s := w.newest(w.keys[0].Text)
	if !s.Yearly {
		t.Fatal("the first snapshot is no yearly archive")
	}
	m := memory{}
	res, err := s.Archives(t.Context(), contents(t, s), "", m.create)
	w.must(err)
	if len(m) != 3 || len(res.Problems) > 0 {
		t.Errorf("%d archives, %v", len(m), res.Problems)
	}
	found := map[string]bool{}
	for name, b := range m {
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, f := range z.File {
			in, err := f.Open()
			w.must(err)
			var buf bytes.Buffer
			_, err = buf.ReadFrom(in)
			w.must(err)
			found[format.Checksum(buf.Bytes())] = true
		}
	}
	for _, b := range [][]byte{random(1, 300_000), random(4, 21<<20), random(6, 1<<20+1)} {
		if !found[format.Checksum(b)] {
			t.Error("a file is not in the archives")
		}
	}
	w.later(24 * 3600e9)
	w.must(w.run())
	if s := w.newest(w.keys[0].Text); s.Yearly != (w.now().Year() != s.CreatedAt.Year()) && w.now().AddDate(0, 0, -1).Year() == w.now().Year() {
		t.Error("the second snapshot of the year is a yearly archive, too")
	}
}

func TestExtract(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	locked := w.doc(w.anna.Tenant, "Gehalt", random(70, 3000))
	w.Exec(`update documents set doc_date = '2025-04-01' where id = $1`, locked)
	w.Exec(`update document_files set protection = 'password' where document_id = $1`, locked)
	w.file(w.anna.Tenant, locked, "archive", random(71, 3000))
	// Both name a document without a date by the day here, whatever day it is in UTC.
	for i, at := range []string{"2026-06-01T00:30:00Z", "2026-06-01T23:30:00Z"} {
		w.Exec(`update documents set added_at = $2 where id = $1`, w.doc(w.anna.Tenant, fmt.Sprintf("Nachts %d", i), random(72+i, 3000)), at)
	}
	w.must(w.run())
	s := w.newest(w.keys[1].Text)
	c := contents(t, s)
	all := memory{}
	res, err := s.Extract(t.Context(), c, reader.Filter{}, all.create)
	w.must(err)
	if res.Documents != 9 || len(res.Problems) > 0 {
		t.Errorf("%+v", res)
	}
	want := "Anna/2025/Stadtwerke-Beispiel/2025-03-14_Stadtwerke-Beispiel_Stromrechnung.pdf"
	if !bytes.Equal(all[want], random(1, 300_000)) {
		t.Errorf("%s is wrong or missing", want)
	}
	place := "Anna/2025/Ohne-Absender/2025-04-01_Gehalt.pdf"
	if !bytes.Equal(all[place], random(71, 3000)) || !bytes.Equal(all["Anna/details/2025/2025-04-01_Gehalt/original-Passwort.pdf"], random(70, 3000)) {
		t.Error("the file without a password is not the one that people find first")
	}
	// The names are those of the readable export.
	exported := memory{}
	archives := memory{}
	_, err = s.Archives(t.Context(), c, "Anna", archives.create)
	w.must(err)
	for _, b := range archives {
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		w.must(err)
		for _, f := range z.File {
			exported["Anna/"+f.Name] = []byte{}
		}
	}
	for name := range all {
		if _, ok := exported[name]; strings.HasPrefix(name, "Anna/") && !ok {
			t.Errorf("the export has no %s", name)
		}
	}
	for _, f := range []struct {
		filter reader.Filter
		want   int
	}{{reader.Filter{Tenant: "ben"}, 2}, {reader.Filter{Year: "2025"}, 2}, {reader.Filter{Text: "STADTWERKE"}, 1}, {reader.Filter{Trash: true}, 10},
		{reader.Filter{Document: string(w.docs["Weg damit"])}, 1}, {reader.Filter{Text: "gibt es nicht"}, 0}} {
		if res, err := s.Extract(t.Context(), c, f.filter, memory{}.create); err != nil || res.Documents != f.want {
			t.Errorf("%+v: %d documents, %v", f.filter, res.Documents, err)
		}
	}
}
