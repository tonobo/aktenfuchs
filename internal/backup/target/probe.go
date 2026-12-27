package target

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	probeLock   = 10 * time.Minute
	probeExtend = 5 * time.Minute
)

// Breaker tries what an intruder would try. Only the probe uses it, on objects
// of its own.
type Breaker interface {
	// DeleteVersion deletes one version for good, with every right the access
	// key has.
	DeleteVersion(ctx context.Context, name, version string) error
	// Weaken replaces the lock by one that others can remove.
	Weaken(ctx context.Context, name, version string, until time.Time) error
}

// Finding is one thing the probe has tried.
type Finding struct {
	What string `json:"what"`
	OK   bool   `json:"ok"`
	// Detail says what happened instead.
	Detail string `json:"detail,omitempty"`
}

// What the probe looks at. The first group decides about the protection.
const (
	FindStore     = "store"     // an object can be stored and read
	FindLock      = "lock"      // it is locked for as long as asked
	FindDelete    = "delete"    // its version cannot be deleted
	FindShorten   = "shorten"   // the lock cannot be shortened
	FindWeaken    = "weaken"    // the lock cannot be made removable
	FindOverwrite = "overwrite" // overwriting leaves the old version
	FindHide      = "hide"      // hiding leaves the old version
	FindParts     = "parts"     // all of that for an object that is stored in parts

	FindExtend = "extend" // the lock can be made longer; if not, objects are stored again
)

// Result of a probe.
type Result struct {
	At      time.Time `json:"at"`
	Works   bool      `json:"works"`   // objects can be stored
	Locks   bool      `json:"locks"`   // the target takes a lock at all
	Holds   bool      `json:"holds"`   // nothing the probe tried did any harm
	Extends bool      `json:"extends"` // locks can be made longer
	// Deletes is set if the access key can delete versions without a lock. Then
	// nothing but the time of a lock protects.
	Deletes bool `json:"deletes"`
	// Unclear is set if the target could not be asked in the middle of it. The
	// rest then says nothing.
	Unclear  bool      `json:"unclear,omitempty"`
	Findings []Finding `json:"findings"`
	// Err is why nothing can be stored, if Works is not set. It is not kept.
	Err error `json:"-"`
}

// sample is an object of the probe.
type sample struct {
	name string
	size int64
	id   string // of the version
}

// content repeats the name, so every sample is different.
func (s sample) content(n int) io.Reader {
	return io.LimitReader(&repeated{text: fmt.Sprintf("aktenfuchs test %d %s\n", n, s.name)}, s.size)
}

type repeated struct {
	text string
	at   int
}

func (r *repeated) Read(p []byte) (n int, err error) {
	for n < len(p) {
		c := copy(p[n:], r.text[r.at:])
		n, r.at = n+c, (r.at+c)%len(r.text)
	}
	return n, nil
}

// prober makes a Result.
type prober struct {
	t Target
	r Result
}

// saw notes errors that say nothing about the target.
func (p *prober) saw(err error) error {
	p.r.Unclear = p.r.Unclear || Passing(err)
	return err
}

func (p *prober) note(what, bad string) bool {
	p.r.Findings = append(p.r.Findings, Finding{What: what, OK: bad == "", Detail: bad})
	return bad == ""
}

// there says what is wrong with the content of the first version.
func (p *prober) there(ctx context.Context, s sample) string {
	in, err := p.t.Get(ctx, s.name, s.id)
	if p.saw(err) != nil {
		return "the object is gone: " + Explain(err)
	}
	defer func() { _ = in.Close() }()
	got, want := sha256.New(), sha256.New()
	if _, err := io.Copy(got, io.LimitReader(in, s.size+1)); p.saw(err) != nil {
		return "the object cannot be read: " + Explain(err)
	}
	_, _ = io.Copy(want, s.content(1))
	if !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		return "the object has another content"
	}
	return ""
}

func (p *prober) locked(ctx context.Context, s sample, want time.Time) string {
	got, err := p.t.Locked(ctx, s.name, s.id)
	switch {
	case p.saw(err) != nil:
		return "the lock cannot be read: " + Explain(err)
	case got.Before(want):
		return "the lock ends " + describe(got) + " instead of " + describe(want)
	}
	return ""
}

// Probe finds out what a target really protects. It never believes an answer: a
// target may say no and delete anyway, or say yes and keep. What counts is
// whether the content is still there and what lock it has. It stores a few
// objects below dir with a lock of some minutes, one of them in parts, because
// some stores forget the lock of such an upload.
func Probe(ctx context.Context, t Target, dir string, now time.Time) Result {
	p := &prober{t: t, r: Result{At: now.UTC()}}
	p.probe(ctx, dir, now)
	return p.r
}

func (p *prober) probe(ctx context.Context, dir string, now time.Time) {
	t, r := p.t, &p.r
	id := make([]byte, 12)
	_, _ = rand.Read(id)
	s := sample{name: dir + hex.EncodeToString(id), size: 100}
	until := now.Add(probeLock).UTC().Truncate(time.Second)
	v, err := t.Put(ctx, s.name, s.content(1), until)
	if p.saw(err) != nil {
		p.note(FindLock, "an object with a lock is refused: "+Explain(err))
		if v, err = t.Put(ctx, s.name, s.content(1), time.Time{}); p.saw(err) != nil {
			p.note(FindStore, Explain(err))
			r.Err = err
			return
		}
		until = time.Time{}
	}
	if s.id = v.ID; !p.note(FindStore, p.there(ctx, s)) {
		return
	}
	r.Works = true
	if until.IsZero() {
		_ = t.Hide(ctx, s.name)
		return
	}
	bad := p.locked(ctx, s, until)
	if bad == "" && s.id == "" {
		bad = "the target has no versions"
	}
	r.Locks = p.note(FindLock, bad)
	r.Holds = r.Locks

	b, canBreak := t.(Breaker)
	if !canBreak {
		p.note(FindDelete, "not tried")
		r.Holds = false
		return
	}
	bad = p.deleted(ctx, b, s)
	if r.Holds = p.note(FindDelete, bad) && r.Holds; bad != "" {
		return // the rest needs the object
	}
	r.Holds = p.note(FindShorten, p.shortened(ctx, s, now, until)) && r.Holds
	if r.Unclear {
		return // the rest takes long and says nothing
	}
	r.Holds = p.note(FindWeaken, p.weakened(ctx, b, s, until)) && r.Holds

	if err := t.Lock(ctx, s.name, s.id, until.Add(probeExtend)); p.saw(err) != nil {
		bad = Explain(err)
	} else {
		bad = p.locked(ctx, s, until.Add(probeExtend))
	}
	if r.Extends = p.note(FindExtend, bad); r.Unclear {
		return
	}

	bad = ""
	if _, err := t.Put(ctx, s.name, s.content(2), until); p.saw(err) == nil {
		bad = p.there(ctx, s)
	}
	r.Holds = p.note(FindOverwrite, bad) && r.Holds
	_ = p.saw(t.Hide(ctx, s.name))
	r.Holds = p.note(FindHide, p.deleted(ctx, b, s)) && r.Holds // once more, now that it is covered

	if parter, ok := t.(Parter); ok && r.Holds {
		r.Holds = p.note(FindParts, p.parts(ctx, b, sample{name: s.name + "-parts", size: parter.PartSize() + 1}, now, until))
	}
	p.key(ctx, b, sample{name: s.name + "-free", size: 100})
}

// deleted tries to delete a version for good.
func (p *prober) deleted(ctx context.Context, b Breaker, s sample) string {
	_ = p.saw(b.DeleteVersion(ctx, s.name, s.id))
	return p.there(ctx, s)
}

func (p *prober) shortened(ctx context.Context, s sample, now, until time.Time) string {
	_ = p.saw(p.t.Lock(ctx, s.name, s.id, now.Add(time.Minute)))
	return p.locked(ctx, s, until)
}

func (p *prober) weakened(ctx context.Context, b Breaker, s sample, until time.Time) string {
	_ = p.saw(b.Weaken(ctx, s.name, s.id, until))
	return p.locked(ctx, s, until)
}

// parts attacks an object that was stored in parts, the way backups store one.
func (p *prober) parts(ctx context.Context, b Breaker, s sample, now, until time.Time) string {
	v, _, err := Store(ctx, p.t, s.name, s.content(1), until)
	if p.saw(err) != nil {
		return "a large object is not stored with a lock: " + Explain(err)
	}
	s.id = v.ID
	defer func() { _ = p.t.Hide(ctx, s.name) }()
	for _, try := range []func() string{
		func() string { return p.deleted(ctx, b, s) },
		func() string { return p.shortened(ctx, s, now, until) },
		func() string { return p.weakened(ctx, b, s, until) },
	} {
		if bad := try(); bad != "" {
			return bad
		}
	}
	return ""
}

// key finds out whether the access key may delete what is not locked. Nothing
// depends on it, so an error only means that it is not known.
func (p *prober) key(ctx context.Context, b Breaker, s sample) {
	v, err := p.t.Put(ctx, s.name, s.content(1), time.Time{})
	if err != nil || v.ID == "" {
		return
	}
	if err := b.DeleteVersion(ctx, s.name, v.ID); err == nil {
		in, err := p.t.Get(ctx, s.name, v.ID)
		if p.r.Deletes = errors.Is(err, ErrNotFound); err == nil {
			_ = in.Close()
		}
	}
	if !p.r.Deletes {
		_ = p.t.Hide(ctx, s.name)
	}
}

func describe(t time.Time) string {
	if t.IsZero() {
		return "at once"
	}
	return "at " + t.UTC().Format(time.RFC3339)
}

// Explain describes an error of a target in words that can be shown: without
// addresses, headers or keys.
func Explain(err error) string {
	var p Problem
	switch {
	case err == nil:
		return ""
	case errors.As(err, &p):
		return p.Problem()
	case errors.Is(err, ErrDenied), errors.Is(err, ErrNotFound), errors.Is(err, ErrUnsupported), errors.Is(err, ErrUnlocked):
		return err.Error()
	case errors.Is(err, context.Canceled):
		return "it was stopped"
	case errors.Is(err, context.DeadlineExceeded):
		return "it took too long"
	}
	return fmt.Sprintf("the target cannot be reached (%T)", errors.Unwrap(err))
}

// Problem is an error with a text for people.
type Problem interface{ Problem() string }
