package target

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrUnlocked means that a target says yes to a lock and does not have it.
var ErrUnlocked = errors.New("the backup target did not lock what is stored there")

// LockError means that an object is stored, but not locked as it should be.
type LockError struct{ Err error }

func (e *LockError) Error() string { return "lock what was stored: " + e.Err.Error() }

func (e *LockError) Unwrap() error { return e.Err }

// Store stores a new version, locked until a time, and returns what the target
// says about the lock. Some stores take the lock of an upload in parts, answer
// with success and forget it, so an answer to an upload proves nothing. A lock
// that is too short is set once more. If that does not help, the version is
// there all the same, and the error is a *LockError.
func Store(ctx context.Context, t Target, name string, r io.Reader, until time.Time) (v Version, locked time.Time, err error) {
	if v, err = t.Put(ctx, name, r, until); err != nil || until.IsZero() {
		return v, time.Time{}, err
	}
	if locked, err = ReadLock(ctx, t, name, v.ID); err == nil && !short(locked, until) {
		return v, locked, nil
	}
	if locked, err = Extend(ctx, t, name, v.ID, until); err != nil {
		err = &LockError{err}
	}
	return v, locked, err
}

// Extend makes a lock longer and returns what the target says about it
// afterwards, also after an error if it can still be read.
func Extend(ctx context.Context, t Target, name, version string, until time.Time) (locked time.Time, err error) {
	err = t.Lock(ctx, name, version, until)
	locked, rerr := ReadLock(ctx, t, name, version)
	switch {
	case err != nil:
		return locked, err
	case rerr != nil:
		return locked, rerr
	case short(locked, until):
		return locked, ErrUnlocked
	}
	return locked, nil
}

// ReadLock is Locked for a version that should exist: a store answers "not
// found" if there is no lock.
func ReadLock(ctx context.Context, t Target, name, version string) (time.Time, error) {
	at, err := t.Locked(ctx, name, version)
	if errors.Is(err, ErrNotFound) {
		return time.Time{}, nil
	}
	return at, err
}

// short compares times as stores keep them, in seconds.
func short(locked, until time.Time) bool { return locked.Before(until.Truncate(time.Second)) }

// Passing says whether an error tells nothing about the target, only that it
// could not be asked: a broken connection, or a store that is overloaded.
func Passing(err error) bool {
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrDenied) || errors.Is(err, ErrUnsupported) || errors.Is(err, ErrUnlocked) {
		return false
	}
	var p interface{ Passing() bool }
	if errors.As(err, &p) {
		return p.Passing()
	}
	return true
}
