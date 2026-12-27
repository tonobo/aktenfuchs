package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/dbtest"
)

const day24 = 24 * time.Hour

// small leaves out the large file, for tests that read everything many times.
func (w *world) small() *world {
	w.Exec(`delete from documents where title = 'Großer Scan'`)
	w.Exec(`delete from blobs b where size > 20000000`) // as the sweep does
	w.Exec(`delete from chunks where idx > 2`)
	return w
}

func (w *world) checks() (list []string) {
	for _, p := range w.target.Problems {
		list = append(list, p.Check)
	}
	return list
}

// recheck runs only the check of the target.
func (w *world) recheck() {
	w.t.Helper()
	t, err := w.s.target(w.t.Context(), w.target.ID)
	w.must(err)
	r := &run{service: w.s, t: t, log: func(string, ...any) {}}
	r.store, err = w.s.open(w.t.Context(), t)
	w.must(err)
	w.must(r.check(w.t.Context()))
	w.target, err = w.s.target(w.t.Context(), t.ID)
	w.must(err)
}

func (w *world) stored(dir string) []string { return w.store.Names(w.target.Place.Prefix + dir) }

// Whatever happens to any single object is noticed, by a reader with a key and
// by the check of the server.
func TestEveryObjectCounts(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	problems := func() []string {
		f, err := w.open(w.keys[0].Text).Snapshots(t.Context(), time.Time{})
		if err != nil {
			return []string{err.Error()}
		}
		if len(f.Snapshots) == 0 || len(f.Problems) > 0 {
			return f.Problems
		}
		c, err := f.Snapshots[0].Verify(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return c.Problems
	}
	if p := problems(); len(p) > 0 {
		t.Fatalf("problems without a reason: %v", p)
	}
	names := append(w.stored(format.ObjectDir), w.stored(format.SnapshotDir)...)
	if len(names) < 30 {
		t.Fatalf("only %d objects", len(names))
	}
	bodies := map[string][]byte{}
	for _, v := range w.store.All() {
		bodies[v.Name] = v.Body
	}
	// A swap with an object of nearly the same size, or any other.
	other := func(name string) []byte {
		best := names[0]
		for _, n := range names {
			if n != name && (best == name || abs(len(bodies[n])-len(bodies[name])) < abs(len(bodies[best])-len(bodies[name]))) {
				best = n
			}
		}
		return bodies[best]
	}
	for _, name := range names {
		for what, change := range map[string]func(b []byte) []byte{
			"changed at the start": func(b []byte) []byte { b[len(b)/7] ^= 1; return b },
			"changed at the end":   func(b []byte) []byte { b[len(b)-1] ^= 1; return b },
			"cut":                  func(b []byte) []byte { return b[:len(b)-1] },
			"longer":               func(b []byte) []byte { return append(b, 0) },
			"missing":              func([]byte) []byte { return nil },
			"swapped":              func([]byte) []byte { return bytes.Clone(other(name)) },
		} {
			back := w.store.Save()
			w.store.Change(name, change)
			if len(problems()) == 0 {
				t.Errorf("%s %s: the reader notices nothing", name, what)
			}
			if what == "missing" || what == "cut" {
				w.recheck()
				if len(w.target.Problems) == 0 {
					t.Errorf("%s %s: the server notices nothing", name, what)
				}
				w.Exec(`update backup_objects set bad = false`)
				w.Exec(`update backup_snapshots set bad = false`)
			}
			back()
		}
	}
}

func abs(n int) int { return max(n, -n) }

// Changed content of the same length is found by the sample.
func TestSampleFindsChanges(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	for _, n := range w.stored(format.ObjectDir) {
		w.store.Change(n, func(b []byte) []byte { b[len(b)-1] ^= 1; return b })
	}
	w.recheck()
	if !slices.Contains(w.checks(), checkChanged) {
		t.Errorf("%+v", w.target.Problems)
	}
	// The files are still in the database, so the next run sends them again and
	// the new snapshot is sound.
	for range 5 {
		w.recheck()
	}
	w.Exec(`update backup_objects set bad = true where target_id = $1 and starts_with(name, 'objects/')`, w.target.ID)
	w.later(day24)
	w.must(w.run())
	if c, err := w.newest(w.keys[0].Text).Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
		t.Errorf("%v %v", err, c.Problems)
	}
}

// Somebody with the access key of the server hides everything and stores other
// things over it. Nothing is lost, and both sides say what happened.
func TestIntruderWithTheAccessKey(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	want := w.state(w.Super)
	w.must(w.run())
	w.later(day24)
	w.must(w.run())
	before := w.now()
	w.later(time.Hour)

	current, err := w.s.target(t.Context(), w.target.ID)
	w.must(err)
	evil, err := w.s.open(t.Context(), current)
	w.must(err)
	for i, name := range append(append(w.stored(format.ObjectDir), w.stored(format.SnapshotDir)...), w.stored(format.KeyDir)...) {
		name = strings.TrimPrefix(name, w.target.Place.Prefix)
		if i%2 == 0 {
			_, err := evil.Put(t.Context(), name, strings.NewReader("pay me"), time.Time{})
			w.must(err)
		}
		w.must(evil.Hide(t.Context(), name))
		b, ok := evil.(target.Breaker)
		if !ok {
			t.Fatal("not a breaker")
		}
		for _, v := range w.store.All() {
			if v.Name == w.target.Place.Prefix+name && !v.Marker && len(v.Body) > 10 {
				if err := b.DeleteVersion(t.Context(), name, v.ID); err == nil {
					t.Fatalf("%s was deleted", name)
				}
			}
		}
	}
	w.store.Expire(1)

	w.recheck()
	if !slices.Contains(w.checks(), checkHidden) || slices.Contains(w.checks(), checkMissing) {
		t.Errorf("the server says %+v", w.target.Problems)
	}
	f := w.found(w.keys[0].Text)
	if len(f.Snapshots) != 2 || len(f.Problems) < 2 {
		t.Errorf("%d snapshots, %v", len(f.Snapshots), f.Problems)
	}
	s, err := f.Pick("")
	w.must(err)
	d := w.emptyDatabase()
	_, err = w.restore(s, d)
	w.must(err)
	w.same(w.state(d.conn), want)

	// With the time before the attack everything looks as it did.
	f, err = w.open(w.keys[0].Text).Snapshots(t.Context(), before)
	w.must(err)
	if len(f.Snapshots) != 2 || len(f.Problems) > 0 {
		t.Errorf("before the attack: %d snapshots, %v", len(f.Snapshots), f.Problems)
	}
}

// Each thing alone: with everything at once one alarm hides that another is
// broken.
func TestOneThingHiddenOrReplaced(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.later(day24)
	w.must(w.run())
	current, err := w.s.target(t.Context(), w.target.ID)
	w.must(err)
	evil, err := w.s.open(t.Context(), current)
	w.must(err)
	first := w.found(w.keys[0].Text).Snapshots[0]
	slot := ""
	for _, n := range w.stored(format.KeyDir) {
		if strings.Contains(n, w.keys[0].ID) {
			slot = strings.TrimPrefix(n, w.target.Place.Prefix)
		}
	}
	if slot == "" {
		t.Fatal("no slot for the key")
	}
	for what, name := range map[string]string{"object": first.Manifest.Contents.Name, "manifest": format.ManifestName(first.ID), "key": slot} {
		for how, attack := range map[string]func() error{
			"hidden": func() error { return evil.Hide(t.Context(), name) },
			"replaced": func() error {
				_, err := evil.Put(t.Context(), name, strings.NewReader("pay me"), time.Time{})
				return err
			},
			"replaced by the same length": func() error {
				n := 0
				for _, v := range w.store.All() {
					if v.Name == w.target.Place.Prefix+name {
						n = len(v.Body)
					}
				}
				_, err := evil.Put(t.Context(), name, bytes.NewReader(random(8, n)), time.Time{})
				return err
			},
		} {
			back := w.store.Save()
			w.must(attack())
			w.recheck()
			if got := w.checks(); !slices.Equal(got, []string{checkHidden}) || strings.Contains(w.target.Problems[0].Detail, "more)") {
				t.Errorf("%s %s: the server says %+v", what, how, w.target.Problems)
			}
			f, err := w.open(w.keys[0].Text).Snapshots(t.Context(), time.Time{})
			if err != nil || len(f.Snapshots) != 2 {
				t.Fatalf("%s %s: %d snapshots, %v", what, how, len(f.Snapshots), err)
			}
			if c, err := f.Snapshots[0].Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
				t.Errorf("%s %s: %v %v", what, how, err, c.Problems)
			}
			back()
		}
	}
	w.recheck()
	if len(w.target.Problems) > 0 {
		t.Errorf("%+v", w.target.Problems)
	}
}

func TestReplacedManifest(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.later(day24)
	w.must(w.run())
	f := w.found(w.keys[0].Text)
	old, last := f.Snapshots[0], f.Snapshots[1]
	name := func(s reader.Snapshot) string { return w.target.Place.Prefix + format.ManifestName(s.ID) }
	body := map[string][]byte{}
	for _, v := range w.store.All() {
		body[v.Name] = v.Body
	}
	resign := func(m format.Manifest, key keys.Pair, sign []byte) []byte {
		m.Pair = key.ID()
		b, err := format.Sign(m, sign)
		w.must(err)
		return b
	}
	forger, sign, err := keys.NewPair()
	w.must(err)
	_, own, err := w.s.currentPair(t.Context())
	w.must(err)
	mine, err := w.s.pairs(t.Context())
	w.must(err)
	pretend := last.Manifest
	pretend.ObjectCount--
	for what, forged := range map[string][]byte{
		"the older one":           body[name(old)],
		"signed by somebody else": resign(last.Manifest, forger, sign),
		"wrong signature":         []byte(strings.Replace(string(body[name(last)]), " ", "  ", 1) + " "),
		"garbage":                 []byte("x"),
	} {
		back := w.store.Save()
		w.store.Change(name(last), func([]byte) []byte { return forged })
		f := w.found(w.keys[0].Text)
		if len(f.Snapshots) != 1 || len(f.Problems) == 0 {
			t.Errorf("%s: %d snapshots, %v", what, len(f.Snapshots), f.Problems)
		}
		w.recheck()
		if len(w.target.Problems) == 0 {
			t.Errorf("%s: the server notices nothing", what)
		}
		back()
		w.Exec(`update backup_snapshots set bad = false`)
	}
	// Somebody who took the signing key from the server can sign, but the next
	// snapshot knows the checksum of the real one.
	back := w.store.Save()
	changed := old.Manifest
	changed.CreatedAt = changed.CreatedAt.Add(time.Second)
	b, err := format.Sign(changed, own)
	w.must(err)
	if _, err := format.Verify(b, old.ID, mine[old.Pair]); err != nil {
		t.Fatal(err)
	}
	w.store.Change(name(old), func([]byte) []byte { return b })
	if f := w.found(w.keys[0].Text); len(f.Problems) != 1 || !strings.Contains(f.Problems[0], "replaced") {
		t.Errorf("signed with the stolen key: %v", f.Problems)
	}
	back()
	// Deleting the newest or one that is needed shows, too.
	for _, s := range []reader.Snapshot{old, last} {
		w.must(func() error {
			current, err := w.s.target(t.Context(), w.target.ID)
			w.must(err)
			c, err := w.s.open(t.Context(), current)
			w.must(err)
			return c.Hide(t.Context(), format.ManifestName(s.ID))
		}())
		if f := w.found(w.keys[0].Text); len(f.Problems) != 1 || len(f.Snapshots) != 2 {
			t.Errorf("%v", f.Problems)
		}
		back()
	}
}

// visible counts the snapshots that nobody has hidden.
func visible(f reader.Found) (n int) {
	for _, s := range f.Snapshots {
		if !s.Hidden {
			n++
		}
	}
	return n
}

var errKilled = errors.New("killed")

// A run that is killed at any point leaves no snapshot that looks complete, and
// the next one does not send again what was stored.
func TestKilledRuns(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		step  string
		after int
	}{{"file", 1}, {"file", 5}, {"files", 1}, {"copied", 1}, {"part", 1}, {"part", 12}, {"archive", 2}, {"manifest", 1}, {"stored", 1}} {
		t.Run(fmt.Sprintf("%s %d", c.step, c.after), func(t *testing.T) {
			t.Parallel()
			w := newReady(t).small()
			var n atomic.Int32
			w.s.hook = func(step string) error {
				if step == c.step && int(n.Add(1)) >= c.after {
					return errKilled
				}
				return nil
			}
			if err := w.run(); !errors.Is(err, errKilled) {
				t.Fatalf("%v", err)
			}
			known := dbtest.Get[int](w.Env, `select count(*) from backup_objects where stored_at is not null and starts_with(name, 'objects/')`)
			if c.step == "part" && known < c.after {
				t.Errorf("only %d objects are known", known)
			}
			firstFiles := dbtest.Get[int](w.Env, `select count(distinct file) from backup_objects where stored_at is not null`)
			_ = w.store.Puts()
			w.s.hook = nil
			w.later(time.Second) // a snapshot is as old as its second
			w.must(w.run())
			sent := len(w.store.Puts())
			// Everything of one kind once: files, parts, lists, contents, manifest.
			if files := dbtest.Get[int](w.Env, `select count(*) - count(distinct file) from backup_objects where file is not null`); files != 0 {
				t.Errorf("%d files were sent twice", files)
			}
			total := dbtest.Get[int](w.Env, `select cardinality(objects) from backup_snapshots`)
			if parts := dbtest.Get[int](w.Env, `select count(*) from backup_objects where file is null and stored_at is not null and gzip`); parts > total {
				t.Errorf("%d parts for %d objects", parts, total)
			}
			if sent > total+4-min(firstFiles, 4) && c.step != "file" {
				t.Errorf("%d objects sent the second time, the snapshot has %d", sent, total)
			}
			f := w.found(w.keys[0].Text)
			if visible(f) != 1 || len(f.Problems) > 0 {
				t.Errorf("%d snapshots, %v", len(f.Snapshots), f.Problems)
			}
			s, err := f.Pick("")
			w.must(err)
			if c, err := s.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
				t.Errorf("%v %v", err, c.Problems)
			}
			if left := dbtest.Get[int](w.Env, `select count(*) from backup_objects where stored_at is null`); left != 0 {
				t.Errorf("%d uploads are neither done nor forgotten", left)
			}
			if len(w.target.Problems) > 0 {
				t.Errorf("%+v", w.target.Problems)
			}
		})
	}
}

// A deployment ends the process with its context, not with an error. The next
// start goes on at once.
func TestRestartInTheMiddle(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	ctx, stop := context.WithCancel(t.Context())
	var n atomic.Int32 // parts are sent side by side
	w.s.hook = func(step string) error {
		if step == "part" {
			if n.Add(1) == 5 {
				stop()
			}
		}
		return nil
	}
	current, err := w.s.target(t.Context(), w.target.ID)
	w.must(err)
	if err := w.s.backup(ctx, current, func(string, ...any) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if len(w.stored(format.SnapshotDir)) > 0 {
		t.Error("half a snapshot has a manifest")
	}
	if current, err = w.s.target(t.Context(), w.target.ID); err != nil || !w.s.due(current) || current.LastError != "" {
		t.Errorf("not due after a restart: %q, %v", current.LastError, err)
	}
	w.s.hook = nil
	w.must(w.s.tick(t.Context()))
	f := w.found(w.keys[0].Text)
	if len(f.Snapshots) != 1 || len(f.Problems) > 0 {
		t.Fatalf("%d snapshots, %v", len(f.Snapshots), f.Problems)
	}
	if c, err := f.Snapshots[0].Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
		t.Errorf("%v %v", err, c.Problems)
	}
	if twice := dbtest.Get[int](w.Env, `select count(*) - count(distinct file) from backup_objects where file is not null`); twice != 0 {
		t.Errorf("%d files were sent twice", twice)
	}
}

// People go on working while a snapshot is made. It is the state of one moment:
// all references are checked by the restore.
func TestWritesDuringASnapshot(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var made atomic.Int32
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			id := w.doc(w.anna.Tenant, fmt.Sprintf("Neu %d", i), random(1000+i, 20_000))
			made.Add(1)
			w.Exec(`insert into pages values ($1, 1, 'text', 'pdf_text')`, id)
			if i%3 == 0 {
				w.Exec(`delete from documents where id = $1`, id)
			}
		}
	})
	w.s.hook = func(step string) error {
		if step == "files" { // surely something arrives that was not sent
			w.doc(w.ben.Tenant, "Dazwischen", random(900, 3<<20))
		}
		return nil
	}
	err := w.run()
	close(stop)
	wg.Wait()
	w.must(err)
	w.s.hook = nil
	if made.Load() < 3 {
		t.Fatal("nothing was written meanwhile")
	}
	s := w.newest(w.keys[0].Text)
	if c, err := s.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
		t.Fatalf("%v %v", err, c.Problems)
	}
	d := w.emptyDatabase()
	_, err = w.restore(s, d)
	w.must(err)
	for sql, want := range map[string]int{
		`select count(*) from documents where title = 'Dazwischen'`: 1,
		`select count(*) from document_files f where not exists (select 1 from blob_chunks c where c.tenant_id = f.tenant_id and c.sha256 = f.sha256) and size > 0`: 0,
		`select count(*) from (select b.sha256 from blobs b join blob_chunks c using (tenant_id, sha256) group by b.tenant_id, b.sha256
			having encode(sha256(string_agg(c.data, '' order by c.idx)), 'hex') <> b.sha256) x`: 0,
	} {
		var n int
		if err := d.conn.QueryRow(t.Context(), sql).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d, %v", sql, n, err)
		}
	}
}

// If very much arrives between sending and copying, it is sent first instead of
// filling the disk.
func TestManyNewFiles(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.s.maxDelta = 1 << 20
	rounds := 0
	w.s.hook = func(step string) error {
		if step == "files" {
			if rounds++; rounds <= 2 {
				w.doc(w.ben.Tenant, fmt.Sprintf("Viel %d", rounds), random(700+rounds, 3<<20))
			}
		}
		return nil
	}
	w.must(w.run())
	if rounds != 3 {
		t.Errorf("%d rounds", rounds)
	}
	if c, err := w.newest(w.keys[0].Text).Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
		t.Errorf("%v %v", err, c.Problems)
	}
}

// Four months of daily backups. The locks of all that is needed always hold for
// at least 30 more days, the bucket deletes what is not needed, and what is
// needed stays although the rule of the bucket is at work every day.
func TestLocksOverMonths(t *testing.T) {
	t.Parallel()
	for name, lie := range map[string]s3test.Lie{"extending": 0, "storing again": s3test.RefusesLonger, "a target that only says yes": s3test.SaysLonger} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t).small()
			w.store.Lie(lie)
			w.setup()
			w.Exec(`update backup_targets set lock_days = 45, keep_daily = 3, keep_weekly = 2, keep_monthly = 2`)
			most := 0
			for day := range 125 {
				if day%5 == 0 {
					w.doc(w.anna.Tenant, fmt.Sprintf("Tag %d", day), random(2000+day, 3000))
				}
				if day == 40 {
					w.Exec(`delete from documents where title = 'Arztbrief'`)
				}
				if err := w.run(); err != nil {
					t.Fatalf("day %d: %v", day, err)
				}
				w.store.Expire(30)
				if len(w.target.Problems) > 0 {
					t.Fatalf("day %d: %+v", day, w.target.Problems)
				}
				needed := map[string]bool{}
				rows, err := w.Super.Query(t.Context(), `select o.name from backup_objects o join (select distinct unnest(objects) id from backup_snapshots) s on s.id = o.id
					union all select 'snapshots/' || id from backup_snapshots union all select name from backup_objects where starts_with(name, 'keys/')`)
				w.must(err)
				var n string
				for rows.Next() {
					w.must(rows.Scan(&n))
					needed[w.target.Place.Prefix+n] = true
				}
				w.must(rows.Err())
				longest := map[string]time.Time{}
				for _, v := range w.store.All() {
					if v.Until.After(longest[v.Name]) {
						longest[v.Name] = v.Until
					}
				}
				for n := range needed {
					if left := longest[n].Sub(w.now()); left < 30*day24-time.Minute {
						t.Fatalf("day %d: %s is locked for %v", day, n, left)
					}
				}
				most = max(most, len(w.store.All()))
				w.later(day24)
			}
			f := w.found(w.keys[0].Text)
			visible := 0
			for _, s := range f.Snapshots {
				if !s.Hidden {
					visible++
					if c, err := s.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
						t.Errorf("%s: %v %v", s.ID, err, c.Problems)
					}
				}
			}
			if kept := dbtest.Get[int](w.Env, `select count(*) from backup_snapshots`); visible != kept || kept > 9 || len(f.Problems) > 0 {
				t.Errorf("%d visible, %d kept, %v", visible, kept, f.Problems)
			}
			if n := dbtest.Get[int](w.Env, `select count(*) from backup_objects`); n > 400 {
				t.Errorf("%d objects are still known; nothing is tidied up", n)
			}
			for _, v := range w.store.All() {
				if !v.Marker && v.At.Before(w.now().Add(-120*day24)) && v.Until.Before(w.now()) {
					t.Errorf("%s from %v is neither needed nor deleted", v.Name, v.At)
				}
			}
			t.Logf("at most %d versions at the target", most)
		})
	}
}

// After a long pause the locks are made longer before the manifest says that the
// snapshot is complete, not later.
func TestLocksComeBeforeTheManifest(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.later(80 * day24)
	w.s.hook = func(step string) error {
		if step == "stored" {
			err := w.newest(w.keys[0].Text).Objects(t.Context(), func(o format.Object) error {
				until, err := w.remote().Locked(t.Context(), o.Name, "")
				if left := until.Sub(w.now()); err == nil && left < 30*day24 {
					err = fmt.Errorf("%s is locked for %v", o.Name, left)
				}
				return err
			})
			return errors.Join(err, errKilled)
		}
		return nil
	}
	w.Exec(`delete from backup_objects where id not in (select unnest(objects) from backup_snapshots) and starts_with(name, 'objects/')`)
	if err := w.run(); err == nil || err.Error() != errKilled.Error() {
		t.Error(err)
	}
}

// When no snapshot can be made, the old ones stay, locks are made longer all the
// same, and a reader sees nothing strange, also after a change of the settings.
func TestFailedRunKeepsEverything(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	for range 5 {
		w.must(w.run())
		w.later(day24)
	}
	w.Exec(`update backup_targets set keep_daily = 1, keep_weekly = 0, keep_monthly = 0`)
	w.later(60 * day24)
	w.s.hook = func(string) error { return errKilled }
	if err := w.run(); !errors.Is(err, errKilled) {
		t.Fatal(err)
	}
	if f := w.found(w.keys[0].Text); len(f.Problems) > 0 {
		t.Errorf("%v", f.Problems)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_snapshots where locked_until < $1`, w.now().Add(80*day24)); n > 0 {
		t.Errorf("%d locks were not made longer", n)
	}
	w.s.hook = nil
	w.must(w.run())
	f := w.found(w.keys[0].Text)
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_snapshots`); len(f.Problems) > 0 || n != 2 {
		t.Errorf("%d snapshots, %v", n, f.Problems)
	}
}

// A yearly archive can be locked longer than the rest.
func TestYearLock(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.Exec(`update backup_targets set year_lock_days = 3650`)
	w.must(w.run())
	s := w.newest(w.keys[0].Text)
	n := 0
	w.must(s.Objects(t.Context(), func(o format.Object) error {
		n++
		at, err := w.remote().Locked(t.Context(), o.Name, "")
		if err != nil || at.Before(w.now().Add(3649*day24)) {
			t.Errorf("%s is locked until %v, %v", o.Name, at, err)
		}
		return nil
	}))
	if n < 20 {
		t.Errorf("only %d objects", n)
	}
}

func TestTargetWithoutProtection(t *testing.T) {
	t.Parallel()
	w := newWorld(t).small()
	w.store.Lie(s3test.SaysNoButDoes)
	w.setup()
	if err := w.run(); err == nil || len(w.stored(format.SnapshotDir)) > 0 {
		t.Errorf("a target that lies is used: %v", err)
	}
	if !strings.Contains(w.target.LastError, "does not protect") {
		t.Errorf("%q", w.target.LastError)
	}
	w.Exec(`update backup_targets set allow_unlocked = true`)
	w.must(w.run())
	if w.target.protected() {
		t.Error("called protected")
	}
}

// The server notices when somebody weakens the bucket.
func TestSettingsOfTheBucketChange(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.store.Configure("lifecycle", []byte(`<LifecycleConfiguration><Rule><Status>Enabled</Status><Filter/><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`))
	w.recheck()
	if !slices.Equal(w.checks(), []string{checkSettings}) {
		t.Errorf("%+v", w.target.Problems)
	}
	w.store.Configure("lifecycle", nil)
	w.store.Configure("policy", []byte(`{"Statement":[]}`))
	w.recheck()
	if !slices.Equal(w.checks(), []string{checkSettings}) {
		t.Errorf("%+v", w.target.Problems)
	}
	// Taking the new state as right ends the alarm.
	_, err := w.s.retest(t.Context(), w.target)
	w.must(err)
	w.recheck()
	if len(w.target.Problems) > 0 {
		t.Errorf("%+v", w.target.Problems)
	}
	// A month later the test runs again and finds that the bucket lies now.
	w.store.Lie(s3test.Shortens)
	w.later(31 * day24)
	w.recheck()
	if w.target.protected() || !slices.Contains(w.checks(), checkLock) {
		t.Errorf("%+v", w.target.Problems)
	}
}

func TestUnusualChanges(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	for i := range 100 {
		w.doc(w.firm, fmt.Sprintf("Beleg %d", i), random(3000+i, 500))
	}
	w.must(w.run())
	w.later(day24)
	w.Exec(`delete from documents where title in ('Beleg 1', 'Beleg 2')`)
	w.must(w.run())
	if len(w.target.Problems) > 0 {
		t.Errorf("a normal day: %+v", w.target.Problems)
	}
	w.later(day24)
	w.Exec(`delete from documents where title like 'Beleg 1%' or title like 'Beleg 2%' or title like 'Beleg 3%' or title like 'Beleg 4%' or title like 'Beleg 5%' or title like 'Beleg 6%'`)
	w.must(w.run())
	if !slices.Equal(w.checks(), []string{checkUnusual}) {
		t.Errorf("%+v", w.target.Problems)
	}
	if len(w.found(w.keys[0].Text).Snapshots) != 3 {
		t.Error("the snapshots from before are gone")
	}
	last := snapshot{files: 1000, documents: 1000, removed: 30, changed: 300}
	for _, c := range []struct {
		now  snapshot
		want bool
	}{{snapshot{removed: 80}, false}, {snapshot{removed: 101}, true}, {snapshot{trashed: 150}, true}, {snapshot{changed: 899}, false}, {snapshot{changed: 901}, true}} {
		if got := unusual(c.now, []snapshot{last}) != ""; got != c.want {
			t.Errorf("%+v: %v", c.now, got)
		}
	}
}

// A damaged file is backed up as it is, does not stop anything, and is replaced
// once it was repaired. If another tenant has a sound copy, that one is taken.
func TestDamagedFiles(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.Exec(`update blob_chunks set data = '\x0102' where tenant_id = $1 and sha256 = $2`, w.anna.Tenant, format.Checksum(random(1, 300_000)))
	w.Exec(`update blob_chunks set data = '\x0102' where sha256 = $1`, format.Checksum(random(5, 1<<20)))
	w.must(w.run())
	s := w.newest(w.keys[0].Text)
	c := contents(t, s)
	if c.Totals.Damaged != 1 {
		t.Errorf("%d damaged files", c.Totals.Damaged)
	}
	m := memory{}
	res, err := s.Extract(t.Context(), c, reader.Filter{}, m.create)
	if err != nil || len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "Arztbrief") {
		t.Errorf("%v %v", err, res.Problems)
	}
	_ = w.store.Puts()
	w.later(day24)
	w.must(w.run())
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_objects where file is not null and file <> content`); n != 1 {
		t.Errorf("the damaged file was sent again: %d", n)
	}
	w.Exec(`update blob_chunks set data = $2 where sha256 = $1`, format.Checksum(random(5, 1<<20)), random(5, 1<<20))
	w.later(day24)
	w.must(w.run())
	if c := contents(t, w.newest(w.keys[0].Text)); c.Totals.Damaged != 0 {
		t.Error("the repaired file is not in the new snapshot")
	}
}

// A new table that nobody protected must stop the backup, not be left out.
func TestUnknownTable(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.Exec(`create table forgotten (id int); grant select on forgotten to aktenfuchs_backup; alter table forgotten enable row level security`)
	if err := w.run(); err == nil || !strings.Contains(err.Error(), "forgotten") {
		t.Errorf("%v", err)
	}
}

func TestOneAtATime(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	inside, release := make(chan struct{}), make(chan struct{})
	w.s.hook = func(step string) error {
		if step == "files" {
			close(inside)
			<-release
		}
		return nil
	}
	first := make(chan error, 1)
	current, err := w.s.target(t.Context(), w.target.ID)
	w.must(err)
	quiet := func(string, ...any) {}
	go func() { first <- w.s.backup(t.Context(), current, quiet) }()
	<-inside
	if err := w.s.backup(t.Context(), current, quiet); !errors.Is(err, errBusy) {
		t.Errorf("a second run: %v", err)
	}
	if err := w.s.tick(t.Context()); err != nil {
		t.Errorf("the worker complains about a run by hand: %v", err)
	}
	close(release)
	w.must(<-first)

	// A run that lost its lease stops.
	w.s.leaseTime = 200 * time.Millisecond
	w.s.hook = func(step string) error {
		if step == "copied" {
			w.Exec(`update backup_lease set holder = 'somebody else', locked_until = now() + interval '1 hour'`)
			time.Sleep(300 * time.Millisecond)
		}
		return nil
	}
	if err := w.s.backup(t.Context(), current, quiet); err == nil || !strings.Contains(err.Error(), "lease") {
		t.Errorf("without the lease: %v", err)
	}
}

func TestDue(t *testing.T) {
	t.Parallel()
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	ptr := func(s string) *time.Time { return new(at(s)) }
	for _, c := range []struct {
		now  string
		t    Target
		want bool
	}{
		{"2026-03-05 12:00", Target{Hour: 2}, true}, // never
		{"2026-03-05 01:59", Target{Hour: 2, LastOKAt: ptr("2026-03-04 02:01")}, false},
		{"2026-03-05 02:00", Target{Hour: 2, LastOKAt: ptr("2026-03-04 02:01")}, true},
		{"2026-03-05 02:10", Target{Hour: 2, LastOKAt: ptr("2026-03-05 02:01")}, false},
		{"2026-03-05 01:00", Target{Hour: 2, LastOKAt: ptr("2026-03-04 01:30")}, true}, // the server was off at 2
		{"2026-03-05 02:30", Target{Hour: 2, LastOKAt: ptr("2026-03-04 02:01"), NextTryAt: ptr("2026-03-05 03:05")}, false},
		{"2026-03-05 03:06", Target{Hour: 2, LastOKAt: ptr("2026-03-04 02:01"), NextTryAt: ptr("2026-03-05 03:05")}, true},
		{"2026-03-05 12:00", Target{Hour: 2, LastOKAt: ptr("2026-03-05 02:01"), RequestedAt: ptr("2026-03-05 11:59"), StartedAt: ptr("2026-03-05 02:00")}, true},
		{"2026-03-05 12:00", Target{Hour: 2, LastOKAt: ptr("2026-03-05 02:01"), RequestedAt: ptr("2026-03-05 01:59"), StartedAt: ptr("2026-03-05 02:00")}, false},
	} {
		s := &service{now: func() time.Time { return at(c.now) }, loc: time.UTC}
		if got := s.due(c.t); got != c.want {
			t.Errorf("%s %+v: %v", c.now, c.t, got)
		}
	}
}

// Errors go to the database, to the page and to the log. Postgres quotes rows in
// some of them.
func TestErrorsShowNoContents(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	err := w.s.exec(context.Background(), `insert into backup_recovery_keys (id, name, public_key) values ('x', 'GEHEIM', ''), ('y', 'geheim', '')`)
	if err == nil {
		t.Fatal("no error")
	}
	if s := explain(fmt.Errorf("table documents: %w", err)); strings.Contains(strings.ToLower(s), "geheim") || !strings.Contains(s, "documents") || !strings.Contains(s, "23505") {
		t.Errorf("%q", s)
	}
	b, _ := json.Marshal(w.target.Place)
	if strings.Contains(string(b), s3test.Secret) {
		t.Error("the place has the access key")
	}
}

func TestSplitter(t *testing.T) {
	t.Parallel()
	cut := func(rows [][]byte, step int) (parts [][]byte) {
		s := splitter{header: []byte("a,b\n"), csv: true, emit: func(p []byte) error { parts = append(parts, bytes.Clone(p)); return nil }}
		all := bytes.Join(rows, nil)
		for len(all) > 0 {
			n := min(step, len(all))
			if _, err := s.Write(all[:n]); err != nil {
				t.Fatal(err)
			}
			all = all[n:]
		}
		if err := s.flush(); err != nil {
			t.Fatal(err)
		}
		if s.rows != int64(len(rows)) {
			t.Errorf("%d rows instead of %d", s.rows, len(rows))
		}
		return parts
	}
	var rows [][]byte
	for i := range 30_000 {
		rows = append(rows, fmt.Appendf(nil, "%d,\"%x\n\"\"%d\"\n", i, random(i, 300), i))
	}
	parts := cut(rows, 1<<20)
	if len(parts) < 3 {
		t.Fatalf("%d parts", len(parts))
	}
	for _, p := range parts {
		if !bytes.HasPrefix(p, []byte("a,b\n")) || !bytes.HasSuffix(p, []byte("\"\n")) || len(p) > maxPart+1000 {
			t.Error("a part does not start or end with a row")
		}
	}
	if again := cut(rows, 777); !slices.EqualFunc(parts, again, bytes.Equal) {
		t.Error("the cuts depend on how the data arrives")
	}
	// A row more in the middle changes one or two parts.
	more := cut(slices.Insert(slices.Clone(rows), 12_000, []byte("x,y\n")), 1<<20)
	same := 0
	for _, p := range more {
		if slices.ContainsFunc(parts, func(o []byte) bool { return bytes.Equal(o, p) }) {
			same++
		}
	}
	if same < len(parts)-2 {
		t.Errorf("only %d of %d parts are the same", same, len(parts))
	}
}
