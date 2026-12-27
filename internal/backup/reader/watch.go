package reader

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/target"
)

const watchAtOnce = 16

// Watched is what somebody sees who has no recovery key.
type Watched struct {
	Newest    Snapshot
	Snapshots int // that the newest one wants to keep, with itself
	Objects   int
	// Locked is when the first lock of all of that ends, and Shortest what it
	// belongs to. The zero time means that something has no lock.
	Locked   time.Time
	Shortest string
	Problems []string
}

// Watch looks at a backup from another machine, without a recovery key: is
// everything there that the newest snapshot wants to keep, and until when is it
// locked? It reads every lock and believes nothing that a server says about
// itself. Whether a snapshot can be opened it cannot tell; that is what Verify is
// for.
func Watch(ctx context.Context, t target.Target) (w Watched, err error) {
	b := &Backup{t: t, pairs: map[string]keys.Pair{}, index: map[string][]target.Version{}}
	problem := func(format string, args ...any) {
		if len(w.Problems) < maxProblems {
			w.Problems = append(w.Problems, fmt.Sprintf(format, args...))
		}
	}
	var locks [][]target.Version // to read; one of each list has to be locked
	opens := map[string][]string{}
	slots := map[string][]target.Version{}
	covered := map[string]bool{}
	see := func(into map[string][]target.Version) func(v target.Version) error {
		return func(v target.Version) error {
			if covered[v.Name] = v.Hidden; !v.Hidden {
				into[v.Name] = append(into[v.Name], v)
			}
			return nil
		}
	}
	if err := t.List(ctx, format.KeyDir, see(slots)); err != nil {
		return w, err
	}
	if len(slots) == 0 {
		return w, ErrNoBackup
	}
	for name, list := range slots {
		good := false
		for _, v := range list {
			raw, err := Small(ctx, t, v)
			if err != nil && !errors.Is(err, format.ErrDamaged) {
				return w, err
			}
			slot, public, err := keys.ParseSlot(raw)
			if err != nil || format.SlotName(slot.Pair, slot.Recovery) != name {
				continue
			}
			b.pairs[slot.Pair] = keys.Pair{Public: public}
			opens[slot.Pair] = append(opens[slot.Pair], slot.Recovery)
			locks, good = append(locks, []target.Version{v}), true
			break // later ones are not from aktenfuchs
		}
		if !good {
			problem("%s is no key file any more", name)
		} else if covered[name] {
			problem("%s was deleted; it is still there behind a marker", name)
		}
	}

	f, err := b.Snapshots(ctx, time.Time{})
	if err != nil {
		return w, err
	}
	w.Problems = append(w.Problems, f.Problems...)
	if len(f.Snapshots) == 0 {
		return w, ErrNoBackup
	}
	w.Newest = f.Snapshots[len(f.Snapshots)-1]
	kept := slices.DeleteFunc(slices.Clone(f.Snapshots), func(s Snapshot) bool {
		return s.ID != w.Newest.ID && !slices.ContainsFunc(w.Newest.Kept, func(k format.Ref) bool { return k.ID == s.ID })
	})
	w.Snapshots = len(kept)
	if len(kept) > 1 {
		last := kept[len(kept)-2]
		if w.Newest.Bytes < last.Bytes/2 {
			problem("the newest snapshot has %d bytes, the one before had %d", w.Newest.Bytes, last.Bytes)
		}
		if !slices.ContainsFunc(opens[w.Newest.Pair], func(id string) bool { return slices.Contains(opens[last.Pair], id) }) {
			problem("no recovery key that opens the snapshot before opens the newest one")
		}
	}

	if err := t.List(ctx, format.ObjectDir, see(b.index)); err != nil {
		return w, err
	}
	needed := map[string]format.Object{}
	for _, s := range kept {
		locks = append(locks, []target.Version{s.version})
		for _, o := range s.Manifest.Objects {
			needed[o.Name] = o
		}
		needed[s.Manifest.Contents.Name] = s.Manifest.Contents.Object
		if err := s.Objects(ctx, func(o format.Object) error { needed[o.Name] = o; return nil }); errors.Is(err, format.ErrDamaged) || errors.Is(err, ErrMissing) {
			problem("snapshot %s: %v", s.ID, err)
		} else if err != nil {
			return w, err
		}
	}
	w.Objects = len(needed)
	for _, o := range needed {
		same, other, err := b.copies(ctx, o)
		if errors.Is(err, format.ErrDamaged) || errors.Is(err, ErrMissing) {
			problem("%v", err)
			continue
		}
		if err != nil {
			return w, err
		}
		if covered[o.Name] {
			problem("%s was deleted; it is still there behind a marker", o.Name)
		}
		if other {
			problem("somebody stored something else as %s", o.Name)
		}
		locks = append(locks, same)
	}
	err = w.readLocks(ctx, t, locks)
	slices.Sort(w.Problems)
	return w, err
}

// copies returns all versions that are the object, and whether there are others.
// A lock that could not be made longer was renewed by storing the same again.
// Those have the same tag, so nothing is downloaded for them.
func (b *Backup) copies(ctx context.Context, o format.Object) (same []target.Version, other bool, err error) {
	all, err := b.versions(ctx, o.Name)
	if err != nil {
		return nil, false, err
	}
	good := map[string]bool{}
	first, err := b.version(ctx, o)
	if err != nil {
		return nil, false, err
	}
	if first.Tag != "" {
		good[first.Tag] = true
	}
	for _, v := range all {
		if v.Hidden {
			continue
		}
		ok, known := good[v.Tag]
		if v.ID == first.ID {
			ok = true
		} else if v.Size != o.Size {
			ok = false
		} else if !known {
			if ok, err = b.matches(ctx, v, o); err != nil {
				return nil, false, err
			}
			if v.Tag != "" {
				good[v.Tag] = ok
			}
		}
		if ok {
			same = append(same, v)
		}
		other = other || !ok
	}
	return same, other, nil
}

func (w *Watched) readLocks(ctx context.Context, t target.Target, list [][]target.Version) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	work := make(chan []target.Version)
	var mu sync.Mutex
	first := true
	var wg sync.WaitGroup
	for range watchAtOnce {
		wg.Go(func() {
			for copies := range work {
				var at time.Time
				name := copies[0].Name
				for _, v := range copies {
					one, err := target.ReadLock(ctx, t, name, v.ID)
					if err != nil {
						cancel(fmt.Errorf("read the lock of %s: %w", name, err))
					}
					if one.After(at) {
						at = one
					}
				}
				mu.Lock()
				if first || at.Before(w.Locked) || at.Equal(w.Locked) && strings.Compare(name, w.Shortest) < 0 {
					first, w.Locked, w.Shortest = false, at, name
				}
				mu.Unlock()
			}
		})
	}
	for _, v := range list {
		if ctx.Err() != nil {
			break
		}
		work <- v
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}
