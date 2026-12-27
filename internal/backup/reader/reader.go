// Package reader finds, checks and opens snapshots at a target with a recovery
// key. It needs no database and keeps little in memory: a document is opened
// without reading the rest of its snapshot. It also runs in a browser.
//
// It does not trust the target. Somebody with the access key of the server can
// hide objects and put others in their place, but as long as the locks hold the
// old versions are still there, and the reader finds them.
package reader

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/target"
)

const contentsLimit = 256 << 20

var (
	// ErrNoBackup means that there is nothing at the target.
	ErrNoBackup = errors.New("there is no backup at this place")
	// ErrMissing means that an object is gone.
	ErrMissing = errors.New("missing at the target")
)

// Backup is an opened backup.
type Backup struct {
	t     target.Target
	pairs map[string]keys.Pair
	index map[string][]target.Version // of all objects, once Index was called
}

// Open unlocks a backup with a recovery key.
func Open(ctx context.Context, t target.Target, r keys.Recovery) (*Backup, error) {
	pub, err := r.Public()
	if err != nil {
		return nil, err
	}
	b := &Backup{t: t, pairs: map[string]keys.Pair{}}
	slots := 0
	err = t.List(ctx, format.KeyDir, func(v target.Version) error {
		if v.Hidden {
			return nil
		}
		slots++
		if !strings.HasSuffix(v.Name, "/"+pub.ID()+".json") {
			return nil
		}
		// A forged file may lie over the real one, so every version is tried.
		raw, err := Small(ctx, t, v)
		if err != nil {
			return err
		}
		slot, public, err := keys.ParseSlot(raw)
		if err != nil || format.SlotName(slot.Pair, slot.Recovery) != v.Name {
			return nil //nolint:nilerr // forged or damaged; another version may be fine
		}
		if pair, err := public.Open(r, slot.Sealed); err == nil {
			b.pairs[slot.Pair] = pair
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case slots == 0:
		return nil, ErrNoBackup
	case len(b.pairs) == 0:
		return nil, keys.ErrWrongKey
	}
	return b, nil
}

// Small reads a manifest or a key file.
func Small(ctx context.Context, t target.Target, v target.Version) ([]byte, error) {
	in, err := t.Get(ctx, v.Name, v.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = in.Close() }()
	return format.ReadManifest(in)
}

// Snapshot is a snapshot with a valid signature.
type Snapshot struct {
	format.Manifest
	SHA256   string
	Size     int64
	StoredAt time.Time // by the clock of the target
	Hidden   bool      // deleted, but still there

	b       *Backup
	pair    keys.Pair
	version target.Version
}

// Found is what is at the target.
type Found struct {
	Snapshots []Snapshot // from old to new
	Problems  []string
}

// Pick returns the newest snapshot, or the one with an id or the start of one.
func (f Found) Pick(id string) (Snapshot, error) {
	for _, s := range slices.Backward(f.Snapshots) {
		if strings.HasPrefix(s.ID, id) {
			return s, nil
		}
	}
	return Snapshot{}, errors.New("there is no such snapshot")
}

// Candidate is a version of a manifest that may be a snapshot.
type Candidate struct {
	target.Version
	Covered bool // a delete marker lies over it
}

// Manifests lists the versions of all manifests by the id of the snapshot, the
// oldest first. With at it returns the state of that time.
func Manifests(ctx context.Context, t target.Target, at time.Time) (byID map[string][]Candidate, err error) {
	byID = map[string][]Candidate{}
	covered := map[string]bool{}
	err = t.List(ctx, format.SnapshotDir, func(v target.Version) error {
		if !at.IsZero() && v.At.After(at) {
			return nil
		}
		id := strings.TrimPrefix(v.Name, format.SnapshotDir)
		if covered[id] = v.Hidden; !v.Hidden {
			byID[id] = append(byID[id], Candidate{Version: v})
		}
		return nil
	})
	for id, list := range byID {
		for i := range list {
			list[i].Covered = covered[id]
		}
	}
	return byID, err
}

// Snapshots lists the snapshots, with at as they were at that time. Forged and
// damaged manifests are problems; so is a snapshot that the newest one knows
// and that is hidden or gone, because aktenfuchs never does that.
func (b *Backup) Snapshots(ctx context.Context, at time.Time) (f Found, err error) {
	byID, err := Manifests(ctx, b.t, at)
	if err != nil {
		return f, err
	}
	for id, list := range byID {
		s, err := b.first(ctx, id, list)
		if err != nil {
			return f, err
		}
		if s == nil {
			f.Problems = append(f.Problems, fmt.Sprintf("snapshot %s has no valid manifest: it is damaged, forged, or for another recovery key", id))
			continue
		}
		f.Snapshots = append(f.Snapshots, *s)
	}
	slices.Sort(f.Problems)
	if len(f.Snapshots) == 0 {
		if len(f.Problems) == 0 {
			return f, ErrNoBackup
		}
		return f, nil
	}
	slices.SortFunc(f.Snapshots, func(a, b Snapshot) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID)) })
	newest := f.Snapshots[len(f.Snapshots)-1]
	if newest.Hidden {
		f.Problems = append(f.Problems, "the newest snapshot was deleted; aktenfuchs never does that")
	}
	for _, k := range newest.Kept {
		i := slices.IndexFunc(f.Snapshots, func(s Snapshot) bool { return s.ID == k.ID })
		switch {
		case i < 0:
			f.Problems = append(f.Problems, fmt.Sprintf("snapshot %s should be there and is missing", k.ID))
		case f.Snapshots[i].SHA256 != k.SHA256:
			f.Problems = append(f.Problems, fmt.Sprintf("snapshot %s was replaced", k.ID))
		case f.Snapshots[i].Hidden:
			f.Problems = append(f.Problems, fmt.Sprintf("snapshot %s should be there and was deleted", k.ID))
		}
	}
	return f, nil
}

// first returns the oldest version with a valid signature. Later ones come from
// somebody else: aktenfuchs writes a manifest once.
func (b *Backup) first(ctx context.Context, id string, list []Candidate) (*Snapshot, error) {
	for _, c := range list {
		raw, err := Small(ctx, b.t, c.Version)
		if errors.Is(err, format.ErrDamaged) || errors.Is(err, target.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		name, err := format.ManifestPair(raw)
		pair, ok := b.pairs[name]
		if err != nil || !ok {
			continue
		}
		m, err := format.Verify(raw, id, pair.Public)
		if err != nil {
			continue
		}
		return &Snapshot{Manifest: m, SHA256: format.Checksum(raw), Size: int64(len(raw)), StoredAt: c.At, Hidden: c.Covered, b: b, pair: pair, version: c.Version}, nil
	}
	return nil, nil //nolint:nilnil // nothing valid is no error here
}

// Index lists all objects once. Call it before reading much: without it every
// object costs a request more.
func (b *Backup) Index(ctx context.Context) error {
	index := map[string][]target.Version{}
	if err := b.t.List(ctx, format.ObjectDir, func(v target.Version) error {
		if !v.Hidden {
			index[v.Name] = append(index[v.Name], v)
		}
		return nil
	}); err != nil {
		return err
	}
	b.index = index
	return nil
}

func (b *Backup) versions(ctx context.Context, name string) (list []target.Version, err error) {
	if b.index != nil {
		return b.index[name], nil
	}
	err = b.t.List(ctx, name, func(v target.Version) error {
		if v.Name == name && !v.Hidden {
			list = append(list, v)
		}
		return nil
	})
	return list, err
}

// version finds the version of an object, whatever lies over it. If more than one
// has the right size, it reads them to find the right one.
func (b *Backup) version(ctx context.Context, o format.Object) (v target.Version, err error) {
	all, err := b.versions(ctx, o.Name)
	if err != nil {
		return v, err
	}
	fit := slices.DeleteFunc(slices.Clone(all), func(v target.Version) bool { return v.Size != o.Size })
	switch {
	case len(all) == 0:
		return v, fmt.Errorf("%s: %w", o.Name, ErrMissing)
	case len(fit) == 0:
		return v, fmt.Errorf("%s: %w: it has another size", o.Name, format.ErrDamaged)
	}
	if fit[0].Tag != "" && !slices.ContainsFunc(fit, func(v target.Version) bool { return v.Tag != fit[0].Tag }) {
		return fit[0], nil // all are the same
	}
	// The last one that is right: a lock that could not be made longer was renewed
	// by storing the same again.
	for _, v := range slices.Backward(fit[1:]) {
		ok, err := b.matches(ctx, v, o)
		if err != nil || ok {
			return v, err
		}
	}
	return fit[0], nil
}

// Object opens the encrypted form of an object.
func (b *Backup) Object(ctx context.Context, o format.Object) (io.ReadCloser, error) {
	chosen, err := b.version(ctx, o)
	if err != nil {
		return nil, err
	}
	in, err := b.t.Get(ctx, chosen.Name, chosen.ID)
	if errors.Is(err, target.ErrNotFound) {
		return nil, fmt.Errorf("%s: %w", o.Name, ErrMissing)
	}
	return in, err
}

func (b *Backup) matches(ctx context.Context, v target.Version, o format.Object) (bool, error) {
	in, err := b.t.Get(ctx, v.Name, v.ID)
	if err != nil {
		return false, err
	}
	defer func() { _ = in.Close() }()
	h := sha256.New()
	_, err = io.Copy(h, in)
	return hex.EncodeToString(h.Sum(nil)) == o.SHA256, err
}

type body struct {
	io.Reader
	io.Closer
	name string
}

func (b body) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("%s: %w", b.name, err)
	}
	return n, err
}

// Open returns the plain content of an object of the snapshot. What it returns
// is checked, but only io.EOF says that it is complete.
func (s Snapshot) Open(ctx context.Context, b format.Blob) (io.ReadCloser, error) {
	in, err := s.b.Object(ctx, b.Object)
	if err != nil {
		return nil, err
	}
	plain, err := format.Open(s.pair, b, in)
	if err != nil {
		_ = in.Close()
		return nil, fmt.Errorf("%s: %w", b.Name, err)
	}
	return body{plain, in, b.Name}, nil
}

// Contents reads the list of what the snapshot has.
func (s Snapshot) Contents(ctx context.Context) (c format.Contents, err error) {
	in, err := s.Open(ctx, s.Manifest.Contents)
	if err != nil {
		return c, err
	}
	defer func() { _ = in.Close() }()
	raw, err := io.ReadAll(io.LimitReader(in, contentsLimit))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("%w: the contents of the snapshot cannot be read", format.ErrDamaged)
	}
	return c, nil
}

func lines[T any](ctx context.Context, s Snapshot, parts []format.Blob, fn func(T) error) error {
	for _, p := range parts {
		// All of a part is checked before the first line counts.
		var buf bytes.Buffer
		in, err := s.Open(ctx, p)
		if err != nil {
			return err
		}
		_, err = io.Copy(&buf, in)
		_ = in.Close()
		if err != nil {
			return err
		}
		if err := format.Lines(&buf, fn); err != nil {
			return err
		}
	}
	return nil
}

// Documents calls fn for every document, in the order of their arrival.
func (s Snapshot) Documents(ctx context.Context, c format.Contents, fn func(format.Document) error) error {
	return lines(ctx, s, c.Documents, fn)
}

// Files calls fn for every stored file.
func (s Snapshot) Files(ctx context.Context, c format.Contents, fn func(format.File) error) error {
	return lines(ctx, s, c.Files, fn)
}

// Objects calls fn for every object of the snapshot.
func (s Snapshot) Objects(ctx context.Context, fn func(format.Object) error) error {
	n := 0
	for _, list := range s.Manifest.Objects {
		in, err := s.b.Object(ctx, list)
		if err != nil {
			return err
		}
		err = ReadObjects(in, list, func(o format.Object) error { n++; return fn(o) })
		_ = in.Close()
		if err != nil {
			return err
		}
	}
	if n != s.ObjectCount {
		return fmt.Errorf("%w: the list of objects is not complete", format.ErrDamaged)
	}
	return nil
}

// ReadObjects reads a list of objects.
func ReadObjects(in io.Reader, list format.Object, fn func(format.Object) error) error {
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, format.Checked(in, list.Size, list.SHA256)); err != nil {
		return fmt.Errorf("%s: %w", list.Name, err)
	}
	return format.Lines(&buf, fn)
}
