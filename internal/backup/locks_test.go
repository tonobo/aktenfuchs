package backup

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/backup/cli"
	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// lockCalls answers requests that set a lock below a folder.
func lockCalls(dir string, status int) func(*http.Request) int {
	return func(r *http.Request) int {
		if _, ok := r.URL.Query()["retention"]; ok && r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/"+dir) {
			return status
		}
		return 0
	}
}

// shortest is the end of the shortest real lock below some folders.
func (w *world) shortest(dirs ...string) (until time.Time, name string) {
	first := true
	for _, v := range w.store.All() {
		if !v.Marker && slices.ContainsFunc(dirs, func(d string) bool { return strings.HasPrefix(v.Name, w.target.Place.Prefix+d) }) && (first || v.Until.Before(until)) {
			first, until, name = false, v.Until, v.Name
		}
	}
	return until, name
}

// A store that says yes to a lock and forgets it gets it again. If that does not
// help either, there is no snapshot, and files are not sent again every hour.
func TestForgottenLock(t *testing.T) {
	t.Parallel()
	w := newReady(t) // with a file that is sent in parts
	w.store.Lie(s3test.ForgetsPartLock)
	w.store.Fail(lockCalls("objects/", http.StatusForbidden))
	if err := w.run(); err == nil || len(w.stored(format.SnapshotDir)) > 0 {
		t.Fatalf("a snapshot without locks: %v", err)
	}
	if !strings.Contains(w.target.LastError, "make locks longer") {
		t.Errorf("%q", w.target.LastError)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_objects where locked_until is null and stored_at is not null and size > 20000000`); n == 0 {
		t.Error("a lock is believed")
	}
	files := dbtest.Get[int](w.Env, `select count(*) from backup_objects where file is not null`)
	for range 3 {
		w.later(time.Hour)
		_ = w.run()
	}
	large := 0
	for _, v := range w.store.All() {
		if v.Size > 20_000_000 {
			large++
		}
	}
	if large != 2 { // the file and the yearly archive with it
		t.Errorf("%d large objects after four attempts", large)
	}
	w.store.Fail(nil)
	w.later(time.Hour)
	w.must(w.run())
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_objects where file is not null`); n != files || files == 0 {
		t.Errorf("%d files the first time, %d now", files, n)
	}
	needed := dbtest.Get[int](w.Env, `select count(*) from backup_objects o where o.id in (select unnest(objects) from backup_snapshots) and coalesce(locked_until, 'epoch') < $1`, w.now().Add(60*day24))
	if needed > 0 {
		t.Errorf("%d needed objects have a short lock", needed)
	}
	for _, name := range w.neededNames() {
		if at, err := w.remote().Locked(t.Context(), name, ""); err != nil || at.Before(w.now().Add(60*day24)) {
			t.Errorf("%s: %v %v", name, at, err)
		}
	}
	// A store that forgets every lock does not hold any more.
	w.store.Lie(s3test.IgnoresLock)
	w.store.Fail(lockCalls("", http.StatusForbidden))
	w.doc(w.anna.Tenant, "Neu", random(50, 1000))
	w.later(time.Hour)
	_ = w.run()
	if w.target.protected() || !slices.Contains(w.checks(), checkLock) {
		t.Errorf("still called protected: %+v", w.target.Problems)
	}
}

func (w *world) neededNames() (names []string) {
	w.t.Helper()
	rows, err := w.Super.Query(w.t.Context(), `select name from backup_objects where id in (select unnest(objects) from backup_snapshots) order by name`)
	w.must(err)
	defer rows.Close()
	var n string
	for rows.Next() {
		w.must(rows.Scan(&n))
		names = append(names, n)
	}
	w.must(rows.Err())
	return names
}

// A lock that is gone or shorter than before is found, set again and reported,
// whatever it belongs to.
func TestLostLocks(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	prefix := w.target.Place.Prefix
	for _, name := range []string{w.neededNames()[0], format.ManifestName(w.newest(w.keys[0].Text).ID), strings.TrimPrefix(w.stored(format.KeyDir)[0], prefix)} {
		for _, until := range []time.Time{{}, w.now().Add(3 * day24)} {
			w.later(day24)
			w.store.Relock(prefix+name, until)
			if err := w.run(); err != nil {
				t.Fatal(err)
			}
			if at, err := w.remote().Locked(t.Context(), name, ""); err != nil || at.Before(w.now().Add(60*day24)) {
				t.Errorf("%s has %v, %v", name, at, err)
			}
			if !slices.Contains(w.checks(), checkLock) || !strings.Contains(w.target.Problems[0].Detail, name) {
				t.Errorf("%s: nobody is told: %+v", name, w.target.Problems)
			}
			w.later(8 * day24)
			w.must(w.run())
			if len(w.target.Problems) > 0 {
				t.Errorf("for ever: %+v", w.target.Problems)
			}
		}
	}
}

// Every object has its turn after some runs.
func TestSweepReachesEverything(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	for i := range 2*sweepLeast + 20 {
		w.doc(w.anna.Tenant, "x", random(3000+i, 50))
	}
	w.must(w.run())
	w.later(time.Hour)
	start := w.now()
	const old = `select count(*) from backup_objects where id in (select unnest(objects) from backup_snapshots) and lock_checked_at < $1`
	for i := range 4 {
		w.must(w.run())
		w.later(time.Hour)
		if left := dbtest.Get[int](w.Env, old, start); i == 0 && left == 0 || i == 3 && left > 0 {
			t.Errorf("%d locks were not read after run %d", left, i+1)
		}
	}
}

// If locks of old snapshots cannot be made longer, that is an error although
// there are new snapshots, and an alarm long before they end.
func TestLocksRunOut(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.store.Fail(lockCalls(format.SnapshotDir, http.StatusBadRequest))
	told := 0
	for day := 1; day <= 70; day += 3 {
		w.later(3 * day24)
		err := w.run()
		if len(w.target.Problems) > 0 && told == 0 {
			told = day
			until, _ := w.shortest(format.SnapshotDir)
			if left := until.Sub(w.now()); left < 50*day24 || left > 60*day24 {
				t.Errorf("the alarm comes %v before the end", left)
			}
		}
		if day > 40 && (err == nil || !strings.Contains(w.target.LastError, "make locks longer: ") || w.target.LastOKAt == nil || !w.target.LastOKAt.Equal(w.now())) {
			t.Fatalf("day %d: %v, last error %q, last snapshot %v", day, err, w.target.LastError, w.target.LastOKAt)
		}
	}
	if told == 0 || !slices.Contains(w.checks(), checkLock) {
		t.Errorf("no alarm: %+v", w.target.Problems)
	}
	until, _ := w.shortest(format.SnapshotDir)
	if w.target.ShortestLock == nil || !w.target.ShortestLock.Equal(until) {
		t.Errorf("shortest lock %v instead of %v", w.target.ShortestLock, until)
	}
	// One object that fails does not keep the others from their locks.
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_objects where id in (select unnest(objects) from backup_snapshots) and locked_until < $1`, w.now().Add(59*day24)); n > 0 {
		t.Errorf("%d other locks are short, too", n)
	}
	w.store.Fail(nil)
	w.must(w.run())
	if w.target.LastError != "" || len(w.target.Problems) > 0 {
		t.Errorf("%q %+v", w.target.LastError, w.target.Problems)
	}
}

// A test that is interrupted says nothing about the target. The last one stays,
// and locks are made longer.
func TestBrokenConnectionDuringTheTest(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.later(2 * day24)
	w.must(w.run()) // the second test
	before := w.target.Test.At
	w.later(35 * day24)
	w.store.Fail(lockCalls("test/", http.StatusInternalServerError))
	if err := w.run(); err == nil || !strings.Contains(w.target.LastError, "could not be reached") {
		t.Errorf("%v, %q", err, w.target.LastError)
	}
	if !w.target.protected() || !w.target.Test.At.Equal(before) {
		t.Errorf("%+v", w.target.Test)
	}
	if at, name := w.shortest("objects/", format.KeyDir, format.SnapshotDir); at.Before(w.now().Add(60 * day24)) {
		t.Errorf("%s is locked until %v", name, at)
	}
	if len(w.target.Problems) > 0 {
		t.Errorf("%+v", w.target.Problems)
	}
	w.later(8 * day24)
	_ = w.run()
	if !slices.Contains(w.checks(), checkLock) {
		t.Error("nobody is told that the test is overdue")
	}
	w.store.Fail(nil)
	w.must(w.run())
	if w.target.Test.At.Equal(before) || len(w.target.Problems) > 0 {
		t.Errorf("%+v %+v", w.target.Test, w.target.Problems)
	}
}

// An attempt at a yearly archive that fails leaves nothing behind that is locked
// for years, and the next one uses its archives.
func TestYearlyAttempts(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.Exec(`update backup_targets set year_lock_days = 3650`)
	w.s.hook = func(step string) error {
		if step == "manifest" {
			return errKilled
		}
		return nil
	}
	const archives = `select count(*) from backup_objects where archive is not null`
	first := 0
	for range 4 {
		if err := w.run(); !errors.Is(err, errKilled) {
			t.Fatal(err)
		}
		if first == 0 {
			first = dbtest.Get[int](w.Env, archives)
		}
		w.later(time.Hour)
	}
	for _, v := range w.store.All() {
		if v.Until.After(w.now().Add(400*day24)) && !strings.Contains(v.Name, "/"+format.KeyDir) { // keys are tiny and needed
			t.Errorf("%s of a failed attempt is locked until %v", v.Name, v.Until)
		}
	}
	w.s.hook = nil
	w.must(w.run())
	if n := dbtest.Get[int](w.Env, archives); n != first || n != 3 {
		t.Errorf("%d archives after the first attempt, %d after the last", first, n)
	}
	s := w.newest(w.keys[0].Text)
	if c, err := s.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 || len(contents(t, s).Archives) != 3 {
		t.Errorf("%v %+v", err, c)
	}
	for _, name := range w.neededNames() {
		if at, err := w.remote().Locked(t.Context(), name, ""); err != nil || at.Before(w.now().Add(3649*day24)) {
			t.Errorf("%s: %v %v", name, at, err)
		}
	}
	// The next year does not get the archives of this one.
	w.later(365 * day24)
	w.must(w.run())
	if n := dbtest.Get[int](w.Env, archives); n != 2*first {
		t.Errorf("%d archives in the second year", n)
	}
}

// A run that is killed right after its manifest leaves a snapshot that nobody
// looks after. It goes when there is a newer one.
func TestManifestWithoutARow(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	w.later(day24)
	w.s.hook = func(step string) error {
		if step == "stored" {
			return errKilled
		}
		return nil
	}
	if err := w.run(); !errors.Is(err, errKilled) {
		t.Fatal(err)
	}
	orphan := w.newest(w.keys[0].Text).ID
	w.s.hook = func(string) error { return errKilled }
	w.later(time.Hour)
	_ = w.run()
	if f := w.found(w.keys[0].Text); visible(f) != 2 || len(f.Problems) > 0 {
		t.Errorf("before a new snapshot: %d, %v", visible(f), f.Problems)
	}
	w.s.hook = nil
	w.later(time.Hour)
	w.must(w.run())
	if f := w.found(w.keys[0].Text); visible(f) != 2 || len(f.Problems) > 0 || w.newest(w.keys[0].Text).ID == orphan || slices.Contains(w.stored(format.SnapshotDir), w.target.Place.Prefix+format.ManifestName(orphan)) {
		t.Errorf("%d snapshots, %v", visible(f), f.Problems)
	}
	if len(w.target.Problems) > 0 {
		t.Errorf("%+v", w.target.Problems)
	}
}

// Nothing is left in the temporary directory, however a process ends.
func TestSpoolHasNoName(t *testing.T) {
	t.Parallel()
	s, err := newSpool(t.TempDir(), keys.Public{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if _, err := os.Stat(s.f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a killed process leaves %s: %v", s.f.Name(), err)
	}
}

// A file that is deleted while it is read is not stored as if it were whole.
func TestFileDeletedWhileItIsRead(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	sum := dbtest.Get[string](w.Env, `select sha256 from blobs where size > 20000000`)
	var once atomic.Bool
	var chunks atomic.Int32
	w.s.hook = func(step string) error {
		// The other files have 8 chunks together, so by then it is being read.
		if step == "chunk" && chunks.Add(1) > 9 && !once.Swap(true) {
			w.Exec(`delete from documents where title = 'Großer Scan'`)
			w.Exec(`delete from blobs where sha256 = $1`, sum)
		}
		return nil
	}
	w.must(w.run())
	if !once.Load() {
		t.Fatal("nothing was deleted")
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_objects where file = $1 and plain_size < 21 << 20 and stored_at is not null`, sum); n > 0 {
		t.Error("a part of the file counts as the file")
	}
}

// The alarm without a target ends only by a command on the server.
func TestEnd(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	expected := func() bool { return dbtest.Get[bool](w.Env, `select expected from metrics_backup_expected`) }
	if !expected() {
		t.Error("nobody expects a backup")
	}
	if _, _, err := w.command("", "end"); err == nil {
		t.Error("ended with a target")
	}
	w.Exec(`update backup_targets set enabled = false`)
	if dbtest.Get[int](w.Env, `select count(*) from metrics_backup where not enabled`) != 1 {
		t.Error("a target that is switched off is gone from the metrics")
	}
	w.must(w.s.removeTarget(t.Context(), w.target.ID))
	if out, _, err := w.command("", "status"); !expected() || err == nil || !strings.Contains(out, "backup end") {
		t.Errorf("%v %s", err, out)
	}
	if _, _, err := w.command("", "end"); err != nil || expected() {
		t.Error(err)
	}
}

// Recovery keys can be made on another computer. The server then never has one.
func TestKeysFromAnotherComputer(t *testing.T) {
	t.Parallel()
	w := newWorld(t).small()
	recovery, public := make([]keys.Recovery, 3), make([]string, 3)
	for i := range recovery {
		recovery[i] = keys.NewRecovery()
		p, err := recovery[i].Public()
		w.must(err)
		public[i] = p.Text()
	}
	for _, bad := range []string{"", recovery[0].Text(), public[0][:len(public[0])-1], strings.Replace(public[0], public[0][100:104], "AAAA", 1)} {
		if _, err := w.s.addKeys(t.Context(), addition{names: []string{"a", "b"}, public: []string{bad, public[1]}}); err == nil {
			t.Errorf("%.20q... is taken", bad)
		}
	}
	access := write(t, "access", s3test.AccessKey+"\n"+s3test.Secret+"\n")
	out, _, err := w.command(public[0]+"\n"+public[1]+"\n", "setup", "--public-keys", "--endpoint", w.store.URL, "--region", s3test.Region, "--bucket", s3test.Bucket, "--access-key-file", access, "--private")
	if err != nil || strings.Contains(out, "AFR1-") {
		t.Fatalf("%v\n%s", err, out)
	}
	w.target.ID = model.ID(dbtest.Get[string](w.Env, `select id::text from backup_targets`))
	w.must(w.run())
	first := w.newest(recovery[1].Text())
	if c, err := first.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
		t.Fatalf("%v %v", err, c.Problems)
	}
	// A third one without typing in any recovery key opens what comes from now on.
	if _, _, err := w.command(public[2]+"\n", "key", "add", "--public-keys", "--from-now-on", "--names", "Neu"); err != nil {
		t.Fatal(err)
	}
	w.later(day24)
	w.must(w.run())
	for i, want := range []int{2, 2, 1} {
		f := w.found(recovery[i].Text())
		if len(f.Snapshots) != want {
			t.Errorf("key %d opens %d snapshots instead of %d", i, len(f.Snapshots), want)
		}
		s, err := f.Pick("")
		w.must(err)
		if c, err := s.Verify(t.Context(), nil); err != nil || len(c.Problems) > 0 {
			t.Errorf("key %d: %v %v", i, err, c.Problems)
		}
	}
	if len(w.target.Problems) > 0 {
		t.Errorf("%+v", w.target.Problems)
	}
}

// A key that was made here and opens only later snapshots can be confirmed.
func TestNewKeyFromNowOn(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	made, err := w.s.addKeys(t.Context(), addition{names: []string{"Neu"}, fromNow: true})
	w.must(err)
	if err := w.s.confirmKey(t.Context(), made[0].ID, w.keys[0].Text); err == nil {
		t.Error("confirmed with another key")
	}
	w.must(w.s.confirmKey(t.Context(), made[0].ID, made[0].Text))
	// It does not open the older ones, so it cannot open them for others.
	if _, err := w.s.addKeys(t.Context(), addition{names: []string{"Noch einer"}, existing: made[0].Text}); err == nil {
		t.Error("a key that opens only some snapshots is taken for all")
	}
	w.later(day24)
	w.must(w.run())
	for key, want := range map[string]int{made[0].Text: 1, w.keys[0].Text: 2} {
		if f := w.found(key); len(f.Snapshots) != want {
			t.Errorf("%d snapshots instead of %d", len(f.Snapshots), want)
		}
	}
}

// Another machine sees what a server that was taken over does not tell.
func TestCheckFromAnotherMachine(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	access := write(t, "access", s3test.ReadKey+"\n"+s3test.ReadSecret+"\n")
	check := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := cli.Check(t.Context(), &cli.Console{In: strings.NewReader(""), Out: &out, Err: &out}, &cli.Source{Now: w.now, Client: w.store.Client()},
			append([]string{"--endpoint", w.store.URL, "--region", s3test.Region, "--bucket", s3test.Bucket, "--prefix", "fuchs", "--access-key-file", access}, args...))
		return out.String(), err
	}
	if _, err := check(); err == nil {
		t.Error("nothing is there, and nothing is wrong")
	}
	for range 3 {
		w.later(day24)
		w.must(w.run())
	}
	if out, err := check(); err != nil || !strings.Contains(out, "3 snapshots") {
		t.Fatalf("%v\n%s", err, out)
	}
	prefix := w.target.Place.Prefix
	object, manifest, key := prefix+w.neededNames()[0], w.stored(format.SnapshotDir)[0], w.stored(format.KeyDir)[0]
	for name, c := range map[string]struct {
		do   func()
		want string
	}{
		"object without a lock":   {func() { w.store.Relock(object, time.Time{}) }, "has no lock"},
		"manifest without a lock": {func() { w.store.Relock(manifest, time.Time{}) }, "has no lock"},
		"key file without a lock": {func() { w.store.Relock(key, time.Time{}) }, "has no lock"},
		"short lock":              {func() { w.store.Relock(object, w.now().Add(20*day24)) }, "20.0 more days"},
		"object is gone":          {func() { w.store.Change(object, func([]byte) []byte { return nil }) }, "PROBLEM"},
		"manifest is gone":        {func() { w.store.Change(manifest, func([]byte) []byte { return nil }) }, "PROBLEM"},
		"manifest is damaged":     {func() { w.store.Change(manifest, func(b []byte) []byte { b[len(b)/2] ^= 1; return b }) }, "PROBLEM"},
		"key file is damaged":     {func() { w.store.Change(key, func(b []byte) []byte { return b[:20] }) }, "no key file"},
	} {
		back := w.store.Save()
		c.do()
		if out, err := check(); !errors.Is(err, cli.ErrProblems) || !strings.Contains(out, c.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		back()
	}
	current, err := w.s.target(t.Context(), w.target.ID)
	w.must(err)
	c, err := w.s.open(t.Context(), current)
	w.must(err)
	// The same once more, without a lock, changes nothing. Something else does.
	back := w.store.Save()
	for _, v := range w.store.All() {
		if v.Name == object {
			_, err = c.Put(t.Context(), strings.TrimPrefix(object, prefix), bytes.NewReader(v.Body), time.Time{})
			w.must(err)
			if out, err := check(); err != nil {
				t.Errorf("a copy on top: %v\n%s", err, out)
			}
			_, err = c.Put(t.Context(), strings.TrimPrefix(object, prefix), bytes.NewReader(make([]byte, len(v.Body))), w.now().Add(90*day24))
			w.must(err)
		}
	}
	if out, err := check(); !errors.Is(err, cli.ErrProblems) || !strings.Contains(out, "something else") {
		t.Errorf("another content on top: %v\n%s", err, out)
	}
	back()
	w.must(c.Hide(t.Context(), strings.TrimPrefix(object, prefix)))
	if out, err := check(); err == nil || !strings.Contains(out, "behind a marker") {
		t.Errorf("%v\n%s", err, out)
	}
	w.later(2 * day24)
	if out, err := check(); err == nil || !strings.Contains(out, "stored 48h") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, _ := check("--max-age", "100h"); strings.Contains(out, "ago") {
		t.Errorf("%s", out)
	}
}

// One error does not keep the others from their turn, very many are the end.
func TestEachGoesOnAfterErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ all, bad, least, most int }{{50, 0, 50, 50}, {50, 3, 50, 50}, {500, 500, tooManyErrors, 100}} {
		list := make([]int, c.all)
		for i := range list {
			list[i] = i
		}
		var seen atomic.Int32
		err := each(t.Context(), list, func(_ context.Context, i int) error {
			if seen.Add(1); i < c.bad {
				return errKilled
			}
			return nil
		})
		if n := int(seen.Load()); n < c.least || n > c.most || (err != nil) != (c.bad > 0) || c.bad > 0 && !errors.Is(err, errKilled) {
			t.Errorf("%d of %d bad: %d were tried, %v", c.bad, c.all, n, err)
		}
	}
}
