// Package target is what a backup needs from the place it is kept at. It is
// small on purpose, so that other kinds than S3 fit.
package target

import (
	"context"
	"errors"
	"io"
	"time"
)

// Errors of a target. Check them with errors.Is.
var (
	ErrNotFound    = errors.New("not found at the backup target")
	ErrDenied      = errors.New("the backup target does not allow this")
	ErrUnsupported = errors.New("the backup target cannot do this")
)

// Version is one of the contents a name has had. Targets without versions have
// one per name, with an empty ID.
type Version struct {
	Name string
	ID   string
	Size int64
	// Tag changes with the content. It is empty if the target has nothing like
	// it.
	Tag string
	// At is when the target got it, by its own clock.
	At time.Time
	// Hidden is set for a delete marker: older versions are still there, but
	// normal reading does not find them.
	Hidden bool
}

// Target keeps objects. Names use slashes. No method may destroy a version that
// is locked, and none is called that could destroy more than one object.
type Target interface {
	// Put stores a new version of name, locked until a time. The zero time
	// means without a lock. It does not find out whether the target kept to the
	// lock; Store does.
	Put(ctx context.Context, name string, r io.Reader, until time.Time) (Version, error)
	// Get reads a version. An empty id means what is visible now.
	Get(ctx context.Context, name, version string) (io.ReadCloser, error)
	// List calls fn for all versions below a prefix, ordered by name and, for
	// each name, from the oldest to the newest.
	List(ctx context.Context, prefix string, fn func(Version) error) error
	// Lock sets the time until which nobody can delete a version. An honest
	// target accepts only later times.
	Lock(ctx context.Context, name, version string, until time.Time) error
	// Locked returns that time, zero if there is no lock that holds against
	// everybody.
	Locked(ctx context.Context, name, version string) (time.Time, error)
	// Hide takes a name out of sight. With versions this only sets a marker.
	Hide(ctx context.Context, name string) error
}

// Parter is a target that stores large objects in parts. Some stores treat
// those in another way, so the probe tries one.
type Parter interface{ PartSize() int64 }

// Guarded is a target whose settings can be looked at.
type Guarded interface {
	// Settings returns what protects the objects, as far as it can be read.
	Settings(ctx context.Context) (Settings, error)
}

// Settings of a bucket. A nil field could not be read.
type Settings struct {
	Versioning *bool `json:"versioning"`
	ObjectLock *bool `json:"objectLock"`
	// CleanupDays is after how many days hidden versions are deleted; 0: never.
	CleanupDays *int `json:"cleanupDays"`
	// DeletesVisible is set if a rule hides or deletes objects by their age.
	DeletesVisible *bool `json:"deletesVisible"`
	// Policy is a checksum of the access policy.
	Policy *string `json:"policy"`
}
