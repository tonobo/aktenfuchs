package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/gfs"
	"aktenfuchs/internal/backup/target"
)

const (
	extendAtOnce  = 8
	tooManyErrors = 20 // the target is not there at all

	// Each run reads this share of the locks, and at least so many.
	sweepRuns  = 7
	sweepLeast = 200

	// What counts as far more changes than usual: more than this many and this
	// share, and three times as many as in the last weeks.
	unusualFiles   = 50
	unusualShare   = 0.1
	changedShare   = 0.5
	unusualFactor  = 3
	unusualHistory = 14
)

var errTooMany = errors.New("too many errors")

// snapshot is a row of backup_snapshots.
type snapshot struct {
	id, sha256  string
	size        int64
	version     string
	until       time.Time
	at          time.Time
	yearly, bad bool
	files       int
	documents   int
	trashed     int
	removed     int
	changed     int
	unusual     string
	pair        string
}

func (t Target) policy() gfs.Policy {
	return gfs.Policy{Daily: t.KeepDaily, Weekly: t.KeepWeekly, Monthly: t.KeepMonthly}
}

// snapshots lists the snapshots at the target that belong there, from old to
// new.
func (r *run) snapshots(ctx context.Context) (list []snapshot, err error) {
	err = r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, sha256, size, version, coalesce(locked_until, 'epoch'), created_at, yearly, bad, files, documents, trashed,
			removed_files, changed_documents, coalesce(unusual, ''), pair_id from backup_snapshots where target_id = $1 order by created_at, id`, r.t.ID)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (s snapshot, err error) {
			return s, row.Scan(&s.id, &s.sha256, &s.size, &s.version, &s.until, &s.at, &s.yearly, &s.bad, &s.files, &s.documents, &s.trashed, &s.removed, &s.changed, &s.unusual, &s.pair)
		})
		return err
	})
	return list, err
}

// removedFiles counts the files of the last snapshot that are not in this one.
func (r *run) removedFiles(ctx context.Context, last snapshot, ids []int64) (n int, err error) {
	err = r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `with old as (select o.file from backup_snapshots s cross join lateral unnest(s.objects) as x (id) join backup_objects o on o.id = x.id
				where s.target_id = $1 and s.id = $2 and o.file is not null)
			select count(*) from old where not exists (select 1 from backup_objects o join unnest($3::bigint[]) as x (id) on x.id = o.id where o.file = old.file)`,
			r.t.ID, last.id, ids).Scan(&n)
	})
	return n, err
}

// unusual describes changes that look like an attack or a mistake, or returns
// "". The old snapshots are safe either way; somebody just has to look.
func unusual(now snapshot, old []snapshot) string {
	if len(old) == 0 {
		return ""
	}
	last := old[len(old)-1]
	old = old[max(0, len(old)-unusualHistory):]
	most := func(count func(s snapshot) int) (n int) {
		for _, s := range old {
			if s.unusual == "" {
				n = max(n, count(s))
			}
		}
		return n
	}
	far := func(n, of, usual int, share float64) bool {
		return n > unusualFiles && float64(n) > share*float64(of) && n > unusualFactor*usual
	}
	removed := func(s snapshot) int { return s.removed }
	changed := func(s snapshot) int { return s.changed }
	switch trash := now.trashed - last.trashed; {
	case far(now.removed, last.files, most(removed), unusualShare):
		return fmt.Sprintf("%d of %d files were deleted or replaced since the snapshot before", now.removed, last.files)
	case far(trash, last.documents, 0, unusualShare):
		return fmt.Sprintf("%d of %d documents were put into the trash since the snapshot before", trash, last.documents)
	case far(now.changed, last.documents, most(changed), changedShare):
		return fmt.Sprintf("%d of %d documents were changed since the snapshot before", now.changed, last.documents)
	}
	return ""
}

// due returns the time before which a lock is made longer: when a third of it is
// over. So two thirds are always left, also if the server is gone tomorrow.
func (r *run) due(days int) time.Time {
	return r.now().UTC().Add(time.Duration(days) * 24 * time.Hour * 2 / 3)
}

// keepLocked makes the locks of objects long enough. If one cannot be, it is an
// error: a manifest must not name what somebody can delete.
func (r *run) keepLocked(ctx context.Context, ids []int64, days int) error {
	if !r.t.protected() {
		return nil
	}
	list, err := r.objects(ctx, `select `+objectColumns+` from backup_objects o join unnest($2::bigint[]) as x (id) on x.id = o.id
		where o.target_id = $1 and coalesce(o.locked_until, 'epoch') < $3`, r.t.ID, ids, r.due(days))
	if err != nil {
		return err
	}
	return r.extend(ctx, list, days)
}

func (r *run) objects(ctx context.Context, sql string, args ...any) (list []object, err error) {
	err = r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, scanObject)
		return err
	})
	return list, err
}

// each calls fn for all of a list and goes on after errors, so that one object
// does not keep the others from their locks. Too many errors are the end.
func each[T any](ctx context.Context, list []T, fn func(context.Context, T) error) error {
	var mu sync.Mutex
	var first error
	failed := 0
	err := parallel(ctx, extendAtOnce, list, func(ctx context.Context, v T) error {
		err := fn(ctx, v)
		if err == nil {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if failed++; first == nil {
			first = err
		}
		if failed >= tooManyErrors {
			return errTooMany
		}
		return ctx.Err()
	})
	switch {
	case first == nil:
		return err
	case failed > 1:
		return during(fmt.Sprintf("%d errors, the first", failed), first)
	}
	return first
}

func (r *run) extend(ctx context.Context, list []object, days int) error {
	until := r.now().UTC().Add(time.Duration(days) * 24 * time.Hour).Truncate(time.Second)
	return each(ctx, list, func(ctx context.Context, o object) error {
		v, at, err := r.lockLonger(ctx, target.Version{Name: o.blob.Name, ID: o.version, Tag: o.tag, Size: o.blob.Size}, o.blob.SHA256, o.until, until)
		if errors.Is(err, target.ErrNotFound) || errors.Is(err, format.ErrDamaged) {
			// The check will say so. The next run sends it again if it still can.
			r.log("an object is gone from the target", "object", o.blob.Name)
			return r.exec(ctx, `update backup_objects set bad = true where id = $1`, o.id)
		}
		if serr := r.exec(ctx, `update backup_objects set locked_until = $2, version = $3, tag = $4, lock_checked_at = $5 where id = $1`, o.id, orNull(at), v.ID, v.Tag, r.now()); serr != nil {
			return serr
		}
		return during(o.blob.Name, err)
	})
}

// lockLonger extends a lock and returns what the target says about it
// afterwards. If the target cannot do that, it stores the same content once more
// under a new lock. After an error the old version still counts.
func (r *run) lockLonger(ctx context.Context, v target.Version, sum string, was, until time.Time) (_ target.Version, at time.Time, err error) {
	if r.t.Test.Extends || !r.t.protected() {
		at, err = target.Extend(ctx, r.store, v.Name, v.ID, until)
		if at.IsZero() && target.Passing(err) {
			at = was // not asked
		}
		if err == nil || !r.t.protected() || !errors.Is(err, target.ErrDenied) && !errors.Is(err, target.ErrUnsupported) {
			return v, at, err
		}
	} else if at, err = target.ReadLock(ctx, r.store, v.Name, v.ID); err != nil {
		return v, was, err
	}
	if p, ok := r.store.(target.Parter); ok && at.IsZero() && was.Unix() <= 0 && v.Size > p.PartSize() {
		// The store forgot the lock of an upload in parts and gives none later.
		// Another upload would only be one more copy without a lock.
		return v, at, target.ErrUnlocked
	}
	in, err := r.store.Get(ctx, v.Name, v.ID)
	if err != nil {
		return v, at, err
	}
	defer func() { _ = in.Close() }()
	again, locked, err := target.Store(ctx, r.store, v.Name, struct{ io.Reader }{format.Checked(in, v.Size, sum)}, until)
	if err != nil {
		// Without a new lock the copy is of no use. The next test tells whether
		// this target can still be used, so that this does not go on every day.
		if r.noteUnlocked(v.Name, err) == nil {
			err = target.ErrUnlocked
		}
		return v, at, err
	}
	return again, locked, nil
}

// maintain keeps the locks long enough and lets go of snapshots that nobody
// needs. It runs also when no new snapshot could be made, but then lets go of
// nothing: what goes is what the newest manifest does not list any more, or a
// reader would take it for an attack. An error in one part does not stop the
// others.
func (r *run) maintain(ctx context.Context) error {
	var errs []error
	if r.t.locks() {
		errs = append(errs, during("read locks", r.readLocks(ctx)))
	}
	if r.keep != nil {
		errs = append(errs, during("remove a snapshot", r.letGo(ctx)), during("remove a manifest", r.hideOrphans(ctx)))
	}
	if r.t.locks() {
		errs = append(errs, during("make locks longer", r.lockAll(ctx)))
	}
	if r.keep != nil { // before that, what looks unused can be the start of a snapshot
		errs = append(errs, during("tidy up", r.hideUnused(ctx)))
	}
	return errors.Join(errs...)
}

func (r *run) letGo(ctx context.Context) error {
	all, err := r.snapshots(ctx)
	if err != nil {
		return err
	}
	for _, s := range all {
		if r.keep[s.id] {
			continue
		}
		// The manifest goes first: without it nobody looks for the objects.
		if err := r.store.Hide(ctx, format.ManifestName(s.id)); err != nil && !errors.Is(err, target.ErrNotFound) {
			return err
		}
		if err := r.exec(ctx, `delete from backup_snapshots where target_id = $1 and id = $2`, r.t.ID, s.id); err != nil {
			return err
		}
		r.log("snapshot is not needed any more", "snapshot", s.id)
	}
	return nil
}

// hideOrphans hides manifests of runs that ended before the snapshot was in the
// database. Nobody makes the locks of what they name longer, so they must not
// be listed for ever. It happens once there is a newer snapshot: until then such
// a manifest is good, and the newest one must not disappear.
func (r *run) hideOrphans(ctx context.Context) error {
	list, err := r.objects(ctx, `select `+objectColumns+` from backup_objects o where o.target_id = $1 and starts_with(o.name, $2)`, r.t.ID, format.SnapshotDir)
	if err != nil {
		return err
	}
	return each(ctx, list, func(ctx context.Context, o object) error {
		if err := r.store.Hide(ctx, o.blob.Name); err != nil && !errors.Is(err, target.ErrNotFound) {
			return err
		}
		return r.exec(ctx, `delete from backup_objects where id = $1`, o.id)
	})
}

// readLocks reads locks back from the target: of all manifests and keys, and of
// a part of the objects, so that each one had its turn after some runs. A lock
// that is shorter than the target said before is set again and reported.
func (r *run) readLocks(ctx context.Context) error {
	var lost []string
	var mu sync.Mutex
	read := func(ctx context.Context, name, version string, was time.Time) (time.Time, error) {
		at, err := target.ReadLock(ctx, r.store, name, version)
		if err != nil || was.Unix() <= 0 || !at.Before(was.Truncate(time.Second)) {
			return at, err
		}
		now, err := target.Extend(ctx, r.store, name, version, was)
		if errors.Is(err, target.ErrNotFound) {
			return was, nil // it is gone; the check says so
		}
		mu.Lock()
		lost = append(lost, name)
		mu.Unlock()
		r.log("a lock is shorter than it was", "object", name, "was", was, "is", at, "now", now)
		return now, err
	}
	var errs []error
	objects, err := r.objects(ctx, `with needed as (select distinct unnest(objects) as id from backup_snapshots where target_id = $1)
		(select `+objectColumns+` from backup_objects o where o.target_id = $1 and starts_with(o.name, $2) and o.stored_at is not null and not o.bad)
		union all
		(select `+objectColumns+` from backup_objects o join needed n on n.id = o.id where not o.bad order by o.lock_checked_at nulls first, o.id
			limit (select greatest($3, ceil(count(*) / $4::numeric))::bigint from needed))`, r.t.ID, format.KeyDir, sweepLeast, sweepRuns)
	if err != nil {
		return err
	}
	errs = append(errs, each(ctx, objects, func(ctx context.Context, o object) error {
		at, err := read(ctx, o.blob.Name, o.version, o.until)
		if err != nil && at.IsZero() && target.Passing(err) {
			return during(o.blob.Name, err)
		}
		return errors.Join(during(o.blob.Name, err), r.exec(ctx, `update backup_objects set locked_until = $2, lock_checked_at = $3 where id = $1`, o.id, orNull(at), r.now()))
	}))
	all, err := r.snapshots(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	errs = append(errs, each(ctx, all, func(ctx context.Context, s snapshot) error {
		name := format.ManifestName(s.id)
		at, err := read(ctx, name, s.version, s.until)
		if err != nil && at.IsZero() && target.Passing(err) {
			return during(name, err)
		}
		return errors.Join(during(name, err), r.exec(ctx, `update backup_snapshots set locked_until = $3, lock_checked_at = $4 where target_id = $1 and id = $2`, r.t.ID, s.id, orNull(at), r.now()))
	}))
	if len(lost) > 0 {
		slices.Sort(lost)
		text := fmt.Sprintf("%s was locked for a shorter time than it was before", lost[0])
		if len(lost) > 1 {
			text = fmt.Sprintf("%s and %d more were locked for a shorter time than before", lost[0], len(lost)-1)
		}
		r.t.LockLostAt, r.t.LockLost = new(r.now()), text
		errs = append(errs, r.exec(ctx, `update backup_targets set lock_lost_at = $2, lock_lost = $3 where id = $1`, r.t.ID, r.now(), text))
	}
	return errors.Join(errs...)
}

func (r *run) lockAll(ctx context.Context) error {
	var errs []error
	for _, yearly := range []bool{true, false} {
		// An object of a yearly archive gets the longer lock, so that comes first.
		days := r.t.lockDays(yearly)
		list, err := r.objects(ctx, `select `+objectColumns+` from backup_objects o where o.target_id = $1 and o.stored_at is not null and not o.bad
			and coalesce(o.locked_until, 'epoch') < $2 and (o.id in (select unnest(objects) from backup_snapshots where target_id = $1 and yearly = $3)
				or $3 and starts_with(o.name, 'keys/')) order by o.id`, r.t.ID, r.due(days), yearly)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		errs = append(errs, r.extend(ctx, list, days))
	}
	all, err := r.snapshots(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	all = slices.DeleteFunc(all, func(s snapshot) bool { return !s.until.Before(r.due(r.t.lockDays(s.yearly))) })
	return errors.Join(append(errs, each(ctx, all, func(ctx context.Context, s snapshot) error {
		until := r.now().UTC().Add(time.Duration(r.t.lockDays(s.yearly)) * 24 * time.Hour).Truncate(time.Second)
		name := format.ManifestName(s.id)
		v, at, err := r.lockLonger(ctx, target.Version{Name: name, ID: s.version, Size: s.size}, s.sha256, s.until, until)
		if errors.Is(err, target.ErrNotFound) || errors.Is(err, format.ErrDamaged) {
			return r.exec(ctx, `update backup_snapshots set bad = true where target_id = $1 and id = $2`, r.t.ID, s.id)
		}
		if serr := r.exec(ctx, `update backup_snapshots set locked_until = $3, version = $4, lock_checked_at = $5 where target_id = $1 and id = $2`, r.t.ID, s.id, orNull(at), v.ID, r.now()); serr != nil {
			return serr
		}
		return during(name, err)
	}))...)
}

// hideUnused hides objects that no snapshot needs. With versions this destroys
// nothing: the rule of the bucket deletes them later, when their lock is over.
func (r *run) hideUnused(ctx context.Context) error {
	list, err := r.objects(ctx, `select `+objectColumns+` from backup_objects o left join (select distinct unnest(objects) as id from backup_snapshots where target_id = $1) n
			on n.id = o.id where o.target_id = $1 and n.id is null and o.stored_at < $2 and starts_with(o.name, $3) order by o.id`,
		r.t.ID, r.now().Add(-keepUnused), format.ObjectDir)
	if err != nil {
		return err
	}
	return each(ctx, list, func(ctx context.Context, o object) error {
		if err := r.store.Hide(ctx, o.blob.Name); err != nil && !errors.Is(err, target.ErrNotFound) {
			return during(o.blob.Name, err)
		}
		return r.exec(ctx, `delete from backup_objects where id = $1`, o.id)
	})
}
