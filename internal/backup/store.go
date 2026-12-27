package backup

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	leaseTime = time.Minute
	minKeys   = 2 // recovery keys that were typed in again
)

var (
	errBusy     = errors.New("another backup is running")
	errUnclear  = errors.New("the target could not be reached during the test, so the last result stays")
	errNotReady = httpx.ErrConflict.With("Backups need at least two recovery keys that were typed in again.")
)

// Place is where a target is, without its access key.
type Place struct {
	Endpoint    string `json:"endpoint"`
	Region      string `json:"region"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix"`
	VirtualHost bool   `json:"virtualHost"`
	// Private lets the target be in a private network. Only the operator can
	// set it, on the command line.
	Private bool `json:"private,omitempty"`
}

type access struct{ ID, Secret string }

// Problem is something the check has found.
type Problem struct {
	Check  string `json:"check"`
	Detail string `json:"detail"`
}

// Progress of a running backup.
type Progress struct {
	Phase string    `json:"phase"` // files, tables, upload, archive, finish, check
	Done  int64     `json:"done"`
	Total int64     `json:"total"`
	At    time.Time `json:"at"`
}

// Target is a row of backup_targets.
type Target struct {
	ID            model.ID
	Name          string
	Place         Place
	secret        []byte
	Enabled       bool
	AllowUnlocked bool
	LockDays      int
	YearLockDays  *int
	KeepDaily     int
	KeepWeekly    int
	KeepMonthly   int
	Hour          int
	CreatedAt     time.Time
	TestedAt      *time.Time
	Test          *target.Result
	Settings      *target.Settings
	RequestedAt   *time.Time
	StartedAt     *time.Time
	NextTryAt     *time.Time
	LastError     string
	LastErrorAt   *time.Time
	LastOKAt      *time.Time
	CheckedAt     *time.Time
	Problems      []Problem
	Progress      *Progress
	ShortestLock  *time.Time // of everything needed, at the last check
	LockLostAt    *time.Time // when a lock was last found shorter than before
	LockLost      string
}

// protected says whether nobody can delete a locked object before its lock ends.
// It says nothing about objects whose lock has ended.
func (t Target) protected() bool { return t.Test != nil && t.Test.Holds }

// locks says whether the target takes locks at all. They are set and made longer
// also when the last test has found a hole: some protection is better than none.
func (t Target) locks() bool { return t.Test != nil && t.Test.Locks }

// requested says whether somebody wants a snapshot that has not started yet.
func (t Target) requested() bool {
	return t.RequestedAt != nil && (t.StartedAt == nil || t.RequestedAt.After(*t.StartedAt))
}

func (t Target) usable() bool {
	return t.Enabled && t.Test != nil && t.Test.Works && (t.Test.Holds || t.AllowUnlocked)
}

func sealTarget(id model.ID) string { return "backup-target:" + string(id) }
func sealPair(id string) string     { return "backup-pair:" + id }

func (s *service) system(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return s.app.DB.System(ctx, db.Backup, fn)
}

func (s *service) exec(ctx context.Context, sql string, args ...any) error {
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

func (s *service) targets(ctx context.Context) (list []Target, err error) {
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, name, config, secret, enabled, allow_unlocked, lock_days, year_lock_days, keep_daily, keep_weekly,
			keep_monthly, hour, created_at, tested_at, test, settings, requested_at, started_at, next_try_at, coalesce(last_error, ''), last_error_at,
			last_ok_at, checked_at, problems, progress, shortest_lock, lock_lost_at, coalesce(lock_lost, '') from backup_targets order by created_at, id`)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (t Target, err error) {
			var config, test, settings, problems, progress []byte
			if err := r.Scan(&t.ID, &t.Name, &config, &t.secret, &t.Enabled, &t.AllowUnlocked, &t.LockDays, &t.YearLockDays, &t.KeepDaily, &t.KeepWeekly,
				&t.KeepMonthly, &t.Hour, &t.CreatedAt, &t.TestedAt, &test, &settings, &t.RequestedAt, &t.StartedAt, &t.NextTryAt, &t.LastError, &t.LastErrorAt,
				&t.LastOKAt, &t.CheckedAt, &problems, &progress, &t.ShortestLock, &t.LockLostAt, &t.LockLost); err != nil {
				return t, err
			}
			for _, p := range []struct {
				raw  []byte
				into any
			}{{config, &t.Place}, {test, &t.Test}, {settings, &t.Settings}, {problems, &t.Problems}, {progress, &t.Progress}} {
				if p.raw != nil {
					err = errors.Join(err, json.Unmarshal(p.raw, p.into))
				}
			}
			return t, err
		})
		return err
	})
	return list, err
}

func (s *service) target(ctx context.Context, id model.ID) (Target, error) {
	list, err := s.targets(ctx)
	for _, t := range list {
		if t.ID == id {
			return t, nil
		}
	}
	return Target{}, errors.Join(err, httpx.ErrNotFound)
}

// RecoveryKey is what is known about a recovery key.
type RecoveryKey struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	CreatedAt   time.Time  `json:"createdAt"`
	ConfirmedAt *time.Time `json:"confirmedAt"`
	public      []byte
}

func (s *service) recoveryKeys(ctx context.Context) (list []RecoveryKey, err error) {
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error { list, err = recoveryKeys(ctx, tx); return err })
	return list, err
}

func recoveryKeys(ctx context.Context, tx pgx.Tx) ([]RecoveryKey, error) {
	rows, err := tx.Query(ctx, `select id, name, created_at, confirmed_at, public_key from backup_recovery_keys order by created_at, name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (k RecoveryKey, err error) {
		return k, r.Scan(&k.ID, &k.Name, &k.CreatedAt, &k.ConfirmedAt, &k.public)
	})
}

func ready(list []RecoveryKey) bool {
	n := 0
	for _, k := range list {
		if k.ConfirmedAt != nil {
			n++
		}
	}
	return n >= minKeys
}

// currentPair returns the key pair for new snapshots and the key that signs
// them.
func (s *service) currentPair(ctx context.Context) (p keys.Public, sign ed25519.PrivateKey, err error) {
	var id string
	var public, signing, sealed []byte
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select id, public_key, signing_key, signing_secret from backup_pairs where retired_at is null`).Scan(&id, &public, &signing, &sealed)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, errNotReady
	}
	if err != nil {
		return p, nil, err
	}
	if p, err = keys.ParsePublic(public, signing); err != nil {
		return p, nil, err
	}
	seed, err := s.app.Config.Open(sealPair(id), sealed)
	if err != nil {
		return p, nil, err
	}
	if len(seed) != ed25519.SeedSize || p.ID() != id {
		return p, nil, errors.New("the stored backup key is damaged")
	}
	return p, ed25519.NewKeyFromSeed(seed), nil
}

func (s *service) pairs(ctx context.Context) (byID map[string]keys.Public, err error) {
	byID = map[string]keys.Public{}
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, public_key, signing_key from backup_pairs`)
		if err != nil {
			return err
		}
		var id string
		var public, signing []byte
		_, err = pgx.ForEachRow(rows, []any{&id, &public, &signing}, func() error {
			p, err := keys.ParsePublic(public, signing)
			byID[id] = p
			return err
		})
		return err
	})
	return byID, err
}

// object is a stored object.
type object struct {
	id      int64
	blob    format.Blob
	file    string // checksum that a stored file should have
	version string
	tag     string
	until   time.Time
}

const objectColumns = `o.id, o.name, coalesce(o.content, ''), coalesce(o.file, ''), o.gzip, o.size, coalesce(o.sha256, ''), o.plain_size, o.version, o.tag, coalesce(o.locked_until, 'epoch')`

func (o *object) fields() []any {
	return []any{&o.id, &o.blob.Name, &o.blob.PlainSHA256, &o.file, &o.blob.GZip, &o.blob.Size, &o.blob.SHA256, &o.blob.PlainSize, &o.version, &o.tag, &o.until}
}

func scanObject(r pgx.CollectableRow) (o object, err error) { return o, r.Scan(o.fields()...) }

// lease keeps the one run going. The context ends when somebody else has taken
// over.
func (s *service) lease(ctx context.Context, fn func(ctx context.Context) error) error {
	holder := string(model.NewID())
	take := func(ctx context.Context) (ok bool, err error) {
		err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update backup_lease set holder = $1, locked_until = now() + make_interval(secs => $2)
				where holder = $1 or locked_until is null or locked_until < now()`, holder, s.leaseTime.Seconds())
			ok = tag.RowsAffected() == 1
			return err
		})
		return ok, err
	}
	if ok, err := take(ctx); err != nil {
		return err
	} else if !ok {
		return errBusy
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(s.leaseTime / 4)
		defer tick.Stop()
		for last := time.Now(); ; {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			ok, err := take(ctx)
			if err == nil && ok {
				last = time.Now()
			}
			if err == nil && !ok || time.Since(last) > s.leaseTime*3/4 {
				cancel(errors.New("lost the lease of the backup"))
				return
			}
		}
	}()
	err := fn(ctx)
	if cause := context.Cause(ctx); err != nil && cause != nil {
		err = cause
	}
	cancel(nil)
	<-done
	stop, end := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer end()
	if rerr := s.exec(stop, `update backup_lease set holder = null, locked_until = null where holder = $1`, holder); rerr != nil {
		err = errors.Join(err, fmt.Errorf("release the lease: %w", rerr))
	}
	return err
}
