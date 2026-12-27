package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/db"
)

// What the check looks at. The metrics and the alerts use these words.
const (
	checkMissing  = "missing"  // an object or manifest is gone
	checkHidden   = "hidden"   // something was deleted or overwritten by somebody else
	checkChanged  = "changed"  // other content than what was stored
	checkLock     = "lock"     // a lock is shorter than it should be, or none
	checkSettings = "settings" // the bucket is set up differently now
	checkUnusual  = "unusual"  // far more was deleted or changed than usual

	checkNewest   = 3
	sampleObjects = 25
	sampleBytes   = 512 << 20
	testEvery     = 30 * 24 * time.Hour
	testAgain     = 20 * time.Hour // after the setup
	testLate      = 7 * 24 * time.Hour
	unusualFor    = 7 * 24 * time.Hour
	lockLostFor   = 7 * 24 * time.Hour
	lockSlack     = 24 * time.Hour
	minCleanup    = 30 // days
)

var checks = []string{checkMissing, checkHidden, checkChanged, checkLock, checkSettings, checkUnusual}

type findings struct {
	count  map[string]int
	detail map[string]string // the first one
}

func (f *findings) add(check, format string, args ...any) {
	if f.count[check]++; f.count[check] == 1 {
		f.detail[check] = fmt.Sprintf(format, args...)
	}
}

func (f *findings) problems() []Problem {
	list := []Problem{}
	for _, c := range checks {
		if n := f.count[c]; n > 1 {
			list = append(list, Problem{c, fmt.Sprintf("%s (and %d more)", f.detail[c], n-1)})
		} else if n == 1 {
			list = append(list, Problem{c, f.detail[c]})
		}
	}
	return list
}

// check looks at the target the way an attacker would have left it: is
// everything there, visible, locked and unchanged? It reads the newest
// manifests and a sample of the objects. It cannot decrypt anything; that is
// what "backup verify" is for.
func (r *run) check(ctx context.Context) error {
	r.progress(ctx, "check", 0, 0)
	f := &findings{map[string]int{}, map[string]string{}}
	// A part that cannot be done must not hide what the others find.
	unsettled := during("look at the settings of the target", r.checkSettings(ctx, f))
	all, err := r.snapshots(ctx)
	if err != nil {
		return err
	}
	shortest, err := r.checkLocks(ctx, f)
	if err != nil {
		return err
	}
	if err := errors.Join(unsettled, during("look at the manifests", r.checkManifests(ctx, f, all)), during("list the objects", r.checkObjects(ctx, f)),
		during("read some objects", r.checkSample(ctx, f))); err != nil {
		// Without a complete check the old problems stay, and new ones are added.
		return errors.Join(err, r.storeProblems(ctx, f.with(r.t.Problems), shortest, false))
	}
	for _, s := range all {
		if s.unusual != "" && r.now().Sub(s.at) < unusualFor {
			f.add(checkUnusual, "snapshot %s: %s", s.id, s.unusual)
		}
	}
	list := f.problems()
	for _, p := range list {
		r.app.Log.ErrorContext(ctx, "backup: "+p.Detail, "check", p.Check, "target", r.t.ID)
	}
	return r.storeProblems(ctx, list, shortest, true)
}

func (r *run) storeProblems(ctx context.Context, list []Problem, shortest *time.Time, complete bool) error {
	return r.exec(ctx, `update backup_targets set checked_at = case when $5 then $2 else checked_at end, problems = $3, shortest_lock = $4, progress = null where id = $1`,
		r.t.ID, r.now(), db.JSON(list), shortest, complete)
}

// with adds older problems of other kinds.
func (f *findings) with(old []Problem) []Problem {
	list := f.problems()
	for _, p := range old {
		if f.count[p.Check] == 0 {
			list = append(list, p)
		}
	}
	return list
}

// checkLocks looks at the locks as the target told them last, and returns the
// end of the shortest one that something needed has.
func (r *run) checkLocks(ctx context.Context, f *findings) (shortest *time.Time, err error) {
	if r.t.LockLostAt != nil && r.now().Sub(*r.t.LockLostAt) < lockLostFor {
		f.add(checkLock, "%s", r.t.LockLost)
	}
	if !r.t.locks() {
		return nil, nil //nolint:nilnil // no locks
	}
	var n int
	var name *string
	err = r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `with needed as (
				select o.name, coalesce(o.locked_until, 'epoch') as until, o.id in (select unnest(objects) from backup_snapshots where target_id = $1 and yearly) or starts_with(o.name, $2) as yearly
				from backup_objects o where o.target_id = $1 and o.stored_at is not null and not o.bad
					and (starts_with(o.name, $2) or o.id in (select unnest(objects) from backup_snapshots where target_id = $1))
				union all select $3 || id, coalesce(locked_until, 'epoch'), yearly from backup_snapshots where target_id = $1 and not bad),
			short as (select * from needed where until < case when yearly then $5::timestamptz else $4::timestamptz end)
			select (select min(until) from needed), (select count(*) from short), (select name from short order by until, name limit 1)`,
			r.t.ID, format.KeyDir, format.SnapshotDir, r.due(r.t.lockDays(false)).Add(-lockSlack), r.due(r.t.lockDays(true)).Add(-lockSlack)).Scan(&shortest, &n, &name)
	})
	if err == nil && n > 0 {
		f.add(checkLock, "%d objects have less than two thirds of their lock left, such as %s", n, *name)
	}
	return shortest, err
}

func (r *run) checkSettings(ctx context.Context, f *findings) error {
	var late error
	if r.t.Test != nil && (r.unlocked.Load() || r.now().Sub(r.t.Test.At) > r.t.testEvery()) {
		t, err := r.test(ctx, r.t, r.store, false)
		if err == nil {
			r.t = t
		} else if late = err; r.now().Sub(r.t.Test.At) > r.t.testEvery()+testLate {
			f.add(checkLock, "what the target protects could not be tested since %s", r.t.Test.At.Format(time.DateOnly))
		}
	}
	if !r.t.protected() && !r.t.AllowUnlocked {
		f.add(checkLock, "the target does not protect what is stored there")
	}
	g, ok := r.store.(target.Guarded)
	if !ok || r.t.Settings == nil {
		return late
	}
	now, err := g.Settings(ctx)
	if err != nil {
		return errors.Join(late, during("read the settings of the bucket", err))
	}
	for _, p := range compareSettings(*r.t.Settings, now) {
		f.add(checkSettings, "%s", p)
	}
	return late
}

// testEvery is short for a new target. Object stores can take a while until a
// new bucket behaves as it will later, so one test at the setup proves little.
func (t Target) testEvery() time.Duration {
	if !t.settled() {
		return testAgain
	}
	return testEvery
}

// settled says whether the last test was made some time after the setup.
func (t Target) settled() bool { return t.Test != nil && t.Test.At.Sub(t.CreatedAt) > testAgain/2 }

// compareSettings returns what is worse than at the setup. What the access key
// may not read says nothing.
func compareSettings(was, is target.Settings) (list []string) {
	off := func(was, is *bool) bool { return was != nil && *was && is != nil && !*is }
	if off(was.Versioning, is.Versioning) {
		list = append(list, "the bucket keeps no versions any more")
	}
	if off(was.ObjectLock, is.ObjectLock) {
		list = append(list, "the bucket has no Object Lock any more")
	}
	if is.DeletesVisible != nil && *is.DeletesVisible {
		list = append(list, "a rule of the bucket deletes objects by their age, although snapshots still need them")
	}
	if d := is.CleanupDays; d != nil && *d > 0 && *d < minCleanup {
		list = append(list, fmt.Sprintf("a rule of the bucket deletes old versions after %d days; it should wait for at least %d", *d, minCleanup))
	} else if d != nil && was.CleanupDays != nil && *was.CleanupDays > 0 && (*d == 0 || *d < *was.CleanupDays) {
		list = append(list, "the rule of the bucket for old versions was changed")
	}
	if was.Policy != nil && is.Policy != nil && *was.Policy != *is.Policy {
		list = append(list, "the access policy of the bucket was changed")
	}
	return list
}

// checkManifests looks at all snapshots, and into the newest ones and one more.
func (r *run) checkManifests(ctx context.Context, f *findings, all []snapshot) error {
	there, err := reader.Manifests(ctx, r.store, time.Time{})
	if err != nil {
		return err
	}
	pairs, err := r.pairs(ctx)
	if err != nil {
		return err
	}
	other := -1
	if len(all) > checkNewest {
		other = rand.IntN(len(all) - checkNewest)
	}
	for i, s := range all {
		versions := there[s.id]
		at := slices.IndexFunc(versions, func(c reader.Candidate) bool { return c.ID == s.version })
		if at < 0 {
			f.add(checkMissing, "snapshot %s is gone", s.id)
			if err := r.exec(ctx, `update backup_snapshots set bad = true where target_id = $1 and id = $2`, r.t.ID, s.id); err != nil {
				return err
			}
			continue
		}
		if versions[at].Covered {
			f.add(checkHidden, "snapshot %s was deleted by somebody else; it is still there behind a marker", s.id)
		}
		for _, v := range versions {
			if v.Tag != versions[at].Tag || v.Size != versions[at].Size {
				f.add(checkHidden, "somebody stored another manifest as snapshot %s", s.id)
			}
		}
		if i < len(all)-checkNewest && i != other {
			continue
		}
		raw, err := reader.Small(ctx, r.store, versions[at].Version)
		if err != nil {
			return err
		}
		if _, err := format.Verify(raw, s.id, pairs[s.pair]); err != nil || format.Checksum(raw) != s.sha256 {
			f.add(checkChanged, "the manifest of snapshot %s has another content", s.id)
		}
		if err := r.exec(ctx, `update backup_snapshots set checked_at = $3 where target_id = $1 and id = $2`, r.t.ID, s.id, r.now()); err != nil {
			return err
		}
	}
	return nil
}

// checkObjects compares the list of the target with what should be there. Both
// are in the order of names, so neither is held in memory.
func (r *run) checkObjects(ctx context.Context, f *findings) error {
	type want struct {
		id     int64
		object target.Version
	}
	var page []want
	last, done := "", false
	next := func() (*want, error) {
		if len(page) == 0 && !done {
			if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
				rows, err := tx.Query(ctx, `select id, name, version, size, tag from backup_objects where target_id = $1 and name collate "C" > $2 and stored_at is not null and not bad
					and not starts_with(name, $3) -- a run was killed after its manifest, see hideOrphans
					order by name collate "C" limit 5000`, r.t.ID, last, format.SnapshotDir)
				if err != nil {
					return err
				}
				page, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (w want, err error) {
					return w, row.Scan(&w.id, &w.object.Name, &w.object.ID, &w.object.Size, &w.object.Tag)
				})
				return err
			}); err != nil {
				return nil, err
			}
			done = len(page) == 0
		}
		if len(page) == 0 {
			return nil, nil //nolint:nilnil // the end
		}
		return &page[0], nil
	}
	take := func() { last, page = page[0].object.Name, page[1:] }

	var missing []int64
	var found, foreign, hidden bool // about the current name
	settle := func(w *want) {
		switch {
		case !found:
			f.add(checkMissing, "%s is gone", w.object.Name)
			missing = append(missing, w.id)
		case hidden:
			f.add(checkHidden, "%s was deleted by somebody else; it is still there behind a marker", w.object.Name)
		case foreign:
			f.add(checkHidden, "somebody stored something else as %s", w.object.Name)
		}
		found, foreign, hidden = false, false, false
		take()
	}
	see := func(v target.Version) error {
		for {
			w, err := next()
			if err != nil || w == nil || v.Name < w.object.Name {
				return err // nobody needs v
			}
			if v.Name == w.object.Name {
				same := v.Size == w.object.Size && (w.object.Tag == "" || v.Tag == w.object.Tag)
				found = found || same && v.ID == w.object.ID
				hidden = v.Hidden
				foreign = foreign || !v.Hidden && !same
				return nil
			}
			settle(w)
		}
	}
	// The names of keys come before those of objects.
	for _, dir := range []string{format.KeyDir, format.ObjectDir} {
		if err := r.store.List(ctx, dir, see); err != nil {
			return err
		}
	}
	for {
		w, err := next()
		if err != nil {
			return err
		}
		if w == nil {
			break
		}
		settle(w)
	}
	if len(missing) == 0 {
		return nil
	}
	// The next run sends them again if the database still has them.
	return r.exec(ctx, `with gone as (update backup_objects set bad = true where id = any ($2) returning id)
		update backup_snapshots s set bad = true where s.target_id = $1 and s.objects && $2`, r.t.ID, missing)
}

// checkSample downloads some objects.
func (r *run) checkSample(ctx context.Context, f *findings) error {
	list, err := r.objects(ctx, `select `+objectColumns+` from backup_objects o where o.target_id = $1 and o.stored_at is not null and not o.bad
		and o.id in (select unnest(objects) from backup_snapshots where target_id = $1) order by random() limit $2`, r.t.ID, sampleObjects)
	if err != nil {
		return err
	}
	left := int64(sampleBytes)
	for _, o := range list {
		if left -= o.blob.Size; left < 0 {
			continue
		}
		in, err := r.store.Get(ctx, o.blob.Name, o.version)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, format.Checked(in, o.blob.Size, o.blob.SHA256))
		_ = in.Close()
		if errors.Is(err, format.ErrDamaged) {
			f.add(checkChanged, "%s has another content than what was stored", o.blob.Name)
			err = r.exec(ctx, `with gone as (update backup_objects set bad = true where id = $2 returning id)
				update backup_snapshots s set bad = true where s.target_id = $1 and s.objects && array[$2::bigint]`, r.t.ID, o.id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
