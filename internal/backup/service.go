// Package backup keeps encrypted snapshots of everything at a place where
// nobody can delete them for a while, not even this server.
//
// The server knows only public keys, so what it has in its database and in its
// environment is not enough to read a backup. That takes a recovery key. The
// packages below know the format, the targets and how to read a backup, and need
// no database.
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/s3"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
)

const (
	tickEvery  = time.Minute
	retryAfter = time.Hour
)

type service struct {
	app       *app.App
	now       func() time.Time
	loc       *time.Location
	leaseTime time.Duration
	maxDelta  int64
	partSize  int           // of uploads; 0: the default
	pause     time.Duration // before a request is repeated; 0: the default
	connect   func(ctx context.Context, p Place, a access) (target.Target, error)
	hook      func(step string) error // for tests
}

func newService(a *app.App) *service {
	s := &service{app: a, now: time.Now, loc: time.Local, leaseTime: leaseTime, maxDelta: defaultDelta}
	s.connect = s.connectS3
	return s
}

func (s *service) connectS3(_ context.Context, p Place, a access) (target.Target, error) {
	cfg := s.app.Config
	private := p.Private || cfg.AllowPrivateHooks
	d := &net.Dialer{Timeout: 15 * time.Second, ControlContext: outbound.Control(private, cfg.OutboundDeny)}
	if !private && !strings.HasPrefix(p.Endpoint, "https://") {
		return nil, outbound.ErrHTTPS
	}
	return s3.New(s3.Config{Endpoint: p.Endpoint, Region: p.Region, Bucket: p.Bucket, Prefix: p.Prefix, VirtualHost: p.VirtualHost, AccessKeyID: a.ID, SecretAccessKey: a.Secret, PartSize: s.partSize, Pause: s.pause,
		Now: s.now, Client: &http.Client{Transport: &http.Transport{DialContext: d.DialContext, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 16,
			TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 2 * time.Minute, IdleConnTimeout: time.Minute}}})
}

func (s *service) open(ctx context.Context, t Target) (target.Target, error) {
	b, err := s.app.Config.Open(sealTarget(t.ID), t.secret)
	if err != nil {
		return nil, err
	}
	var a access
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, errors.New("the stored access key is damaged")
	}
	return s.connect(ctx, t.Place, a)
}

// stepError says what was being done when an error came.
type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return e.step + ": " + e.err.Error() }

func (e *stepError) Unwrap() error { return e.err }

// during adds a step to an error, if there is one. explain keeps it.
func during(step string, err error) error {
	if err == nil {
		return nil
	}
	return &stepError{step, err}
}

// explain describes an error without contents of the database: some errors of
// Postgres quote the row.
func explain(err error) string {
	switch e := err.(type) { //nolint:errorlint // errors.As would skip the steps on the way
	case *stepError:
		return e.step + ": " + explain(e.err)
	case interface{ Unwrap() []error }:
		var all []string
		for _, one := range e.Unwrap() {
			all = append(all, explain(one))
		}
		return strings.Join(all, "; ")
	}
	var known *httpx.Error
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &known):
		return known.Message
	case errors.As(err, &pe):
		// Keep our own words in front, which name the step and the table.
		own, _, _ := strings.Cut(err.Error(), "ERROR: ")
		return strings.TrimSpace(own) + " database error " + pe.Code
	case errors.Is(err, context.Canceled):
		return "the backup was stopped"
	}
	var p target.Problem
	if errors.As(err, &p) || errors.Is(err, context.DeadlineExceeded) {
		return target.Explain(err)
	}
	return err.Error()
}

// tick runs every minute and does what is due.
func (s *service) tick(ctx context.Context) error {
	list, err := s.targets(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range list {
		if !t.Enabled || !s.due(t) {
			continue
		}
		err := s.backup(ctx, t, nil)
		if errors.Is(err, errBusy) {
			return nil // somebody runs one by hand; the next minute will do
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("backup to target %s: %s", t.ID, explain(err)))
		}
	}
	return errors.Join(errs...)
}

// due says whether it is time: once a day after the chosen hour, when somebody
// asks for it, and again some time after a failure.
func (s *service) due(t Target) bool {
	now := s.now().In(s.loc)
	if t.requested() {
		return true
	}
	if t.NextTryAt != nil && now.Before(*t.NextTryAt) {
		return false
	}
	since := time.Date(now.Year(), now.Month(), now.Day(), t.Hour, 0, 0, 0, s.loc)
	if now.Before(since) {
		since = time.Date(now.Year(), now.Month(), now.Day()-1, t.Hour, 0, 0, 0, s.loc)
	}
	last := t.LastOKAt
	return last == nil || last.Before(since)
}

// backup makes a snapshot, looks after the old ones and checks the target. The
// last two happen also if there is no new snapshot: the locks must not run out
// because something else is broken.
func (s *service) backup(ctx context.Context, t Target, log func(msg string, args ...any)) error {
	if log == nil {
		log = func(msg string, args ...any) {
			s.app.Log.InfoContext(ctx, "backup: "+msg, append(args, "target", t.ID)...)
		}
	}
	return s.lease(ctx, func(ctx context.Context) error {
		if err := s.exec(ctx, `update backup_targets set started_at = greatest($2::timestamptz, requested_at) where id = $1`, t.ID, s.now()); err != nil {
			return err
		}
		start := time.Now()
		r := &run{service: s, t: t, log: log}
		err := func() (err error) {
			if r.store, err = s.open(ctx, t); err != nil {
				return err
			}
			var list []RecoveryKey
			if list, err = s.recoveryKeys(ctx); err != nil {
				return err
			}
			if !ready(list) {
				return errNotReady
			}
			if t.Test == nil {
				if r.t, err = s.test(ctx, t, r.store, false); err != nil {
					return err
				}
			}
			if !r.t.usable() {
				return httpx.ErrConflict.With("The target does not protect what is stored there. Test it again, or allow it anyway.")
			}
			if r.pair, r.sign, err = s.currentPair(ctx); err != nil {
				return err
			}
			return r.snapshot(ctx)
		}()
		if err == nil {
			log("snapshot stored", "took", time.Since(start).Round(time.Millisecond), "sent_bytes", r.added.Load())
		}
		if ctx.Err() != nil {
			return errors.Join(err, context.Cause(ctx)) // the next start goes on at once
		}
		if err != nil {
			if serr := s.exec(ctx, `update backup_targets set last_error = $2, last_error_at = $3, next_try_at = $4, progress = null where id = $1`,
				t.ID, explain(err), s.now(), s.now().Add(retryAfter)); serr != nil {
				return errors.Join(err, serr)
			}
		}
		if r.store == nil || r.t.Test == nil {
			return err
		}
		later := errors.Join(during("look after old snapshots", r.maintain(ctx)), during("check the target", r.check(ctx)))
		if later == nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(err, context.Cause(ctx))
		}
		// Locks that run out are worse than a missing snapshot, so this must show
		// as well.
		if err != nil {
			err = errors.Join(err, later)
		} else {
			err = later
		}
		return errors.Join(err, s.exec(ctx, `update backup_targets set last_error = $2, last_error_at = $3 where id = $1`, t.ID, explain(err), s.now()))
	})
}

// request asks the worker for a snapshot.
func (s *service) request(ctx context.Context, id model.ID) error {
	return s.exec(ctx, `update backup_targets set requested_at = $2, next_try_at = null where id = $1`, id, s.now())
}

// test finds out what the target protects and stores the result. If the target
// cannot be reached in the middle of it, nothing changes: a broken connection
// must not end the protection. With fresh the settings of the bucket as they are
// now are taken as right.
func (s *service) test(ctx context.Context, t Target, store target.Target, fresh bool) (Target, error) {
	res := target.Probe(ctx, store, format.TestDir, s.now())
	if ctx.Err() != nil {
		return t, ctx.Err()
	}
	if res.Unclear {
		return t, errUnclear
	}
	if g, ok := store.(target.Guarded); ok && (fresh || t.Settings == nil) {
		now, err := g.Settings(ctx)
		if err != nil {
			return t, during("read the settings of the bucket", err)
		}
		t.Settings = &now
	}
	t.Test, t.TestedAt = &res, new(s.now())
	return t, s.exec(ctx, `update backup_targets set test = $2, tested_at = $3, settings = $4 where id = $1`, t.ID, db.JSON(res), s.now(), orNullJSON(t.Settings))
}

// invalid is a problem with a field, with a sentence that people understand.
func invalid(field, message string) error {
	return httpx.Invalid(field, "invalid").With("%s", message)
}

// refused is like invalid, with a reason that the web app has a text for.
func refused(field, reason, message string) error {
	return httpx.Invalid(field, reason).With("%s", message)
}

// reason names what keeps a target from working, and the field it is about.
func reason(err error) (field, reason string) {
	var no *s3.Error
	switch {
	case errors.Is(err, outbound.ErrHTTPS):
		return "place", "https_required"
	case errors.Is(err, outbound.ErrBlocked):
		return "place", "private_address"
	case errors.Is(err, s3.ErrConfigured):
		return "cleanupDays", "foreign_rules"
	case errors.As(err, &no):
		switch {
		case no.Code == "AuthorizationHeaderMalformed" || no.Status/100 == 3:
			return "place", "wrong_region"
		case no.Code == "SignatureDoesNotMatch" || no.Code == "InvalidAccessKeyId":
			return "accessKeyId", "wrong_access"
		case errors.Is(err, target.ErrDenied):
			return "accessKeyId", "denied"
		case errors.Is(err, target.ErrNotFound):
			return "place", "no_bucket"
		}
	}
	if err != nil && target.Passing(err) {
		return "place", "unreachable"
	}
	return "place", "invalid"
}

// orNullJSON keeps a missing value from becoming the JSON value null.
func orNullJSON[T any](v *T) any {
	if v == nil {
		return nil
	}
	return db.JSON(v)
}

// ---- keys ----

// NewKey is a recovery key that was just added. Text is shown once, and empty if
// the key was made on another computer.
type NewKey struct {
	RecoveryKey
	Text string `json:"text,omitempty"`
}

// addition says which recovery keys to add.
type addition struct {
	names []string
	// public has the public halves of keys that were made on another computer, in
	// the order of the names. Without it the keys are made here.
	public []string
	// existing is a recovery key that opens the older backups for the new ones.
	existing string
	// fromNow does without: the new keys open only what is stored from now on,
	// and everything is sent again. Only the command line may do that: whoever
	// takes over an admin in the web app could otherwise replace all keys without
	// knowing any.
	fromNow bool
}

// addKeys adds recovery keys. If there are keys already, one of them has to open
// the older backups for the new ones.
func (s *service) addKeys(ctx context.Context, in addition) (made []NewKey, err error) {
	have, err := s.recoveryKeys(ctx)
	if err != nil {
		return nil, err
	}
	names := in.names
	for i, n := range names {
		if names[i] = strings.TrimSpace(n); names[i] == "" || len(names[i]) > 100 {
			return nil, invalid("names", "Give every key a name.")
		}
	}
	var old *keys.Recovery
	if len(have) > 0 && !in.fromNow {
		if in.existing == "" {
			return nil, invalid("existingKey", "An existing recovery key is needed, so that the new one can open the older backups too.")
		}
		r, err := keys.ParseRecovery(in.existing)
		if err != nil {
			return nil, invalid("existingKey", err.Error())
		}
		old = &r
	}
	if len(have)+len(names) < minKeys {
		return nil, invalid("names", "At least two recovery keys are needed, in case one gets lost.")
	}
	if len(in.public) > 0 && len(in.public) != len(names) {
		return nil, invalid("publicKeys", "Every name needs the public half of its key.")
	}
	fresh := make([]keys.RecoveryPublic, len(names))
	for i, n := range names {
		k := NewKey{RecoveryKey: RecoveryKey{Name: n, CreatedAt: s.now().UTC()}}
		if len(in.public) > 0 {
			if fresh[i], err = keys.ParsePublicText(in.public[i]); err != nil {
				return nil, invalid("publicKeys", err.Error())
			}
			// The program that made it gives the public half only to somebody who has
			// typed the key in again.
			k.ConfirmedAt = &k.CreatedAt
		} else {
			r := keys.NewRecovery()
			if fresh[i], err = r.Public(); err != nil {
				return nil, err
			}
			k.Text = r.Text()
		}
		k.ID, k.public = fresh[i].ID(), fresh[i].Bytes()
		made = append(made, k)
	}
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select 1 from backup_lease for update`); err != nil { // one change of keys at a time
			return err
		}
		if now, err := recoveryKeys(ctx, tx); err != nil {
			return err
		} else if len(now) != len(have) {
			return httpx.ErrConflict.With("Somebody else has just changed the recovery keys. Try again.")
		}
		var opened []keys.Pair
		if !in.fromNow {
			if opened, err = openPairs(ctx, tx, old); err != nil {
				return err
			}
		}
		for _, k := range made {
			if _, err := tx.Exec(ctx, `insert into backup_recovery_keys (id, name, public_key, confirmed_at) values ($1, $2, $3, $4)`, k.ID, k.Name, k.public, k.ConfirmedAt); err != nil {
				return err
			}
		}
		if old == nil {
			return s.newPairForAll(ctx, tx)
		}
		for _, p := range opened {
			if err := storeSlots(ctx, tx, p, fresh); err != nil {
				return err
			}
		}
		return nil
	})
	if db.IsCode(err, "23505") {
		return nil, httpx.ErrConflict.With("There is a recovery key with this name.")
	}
	if err != nil {
		return nil, err
	}
	s.app.Log.InfoContext(ctx, "backup: recovery keys added", "keys", len(made))
	return made, nil
}

// openPairs opens all key pairs with a recovery key, or none without one.
func openPairs(ctx context.Context, tx pgx.Tx, r *keys.Recovery) (list []keys.Pair, err error) {
	if r == nil {
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from backup_pairs`).Scan(&n); err != nil || n > 0 {
			return nil, errors.Join(err, httpx.ErrConflict)
		}
		return nil, nil
	}
	pub, err := r.Public()
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select p.public_key, p.signing_key, s.sealed from backup_pairs p left join backup_slots s on s.pair_id = p.id and s.recovery_id = $1
		order by p.created_at`, pub.ID())
	if err != nil {
		return nil, err
	}
	var public, signing, sealed []byte
	_, err = pgx.ForEachRow(rows, []any{&public, &signing, &sealed}, func() error {
		if sealed == nil {
			return invalid("existingKey", "This recovery key does not open all backups there are. Use another one.")
		}
		p, err := keys.ParsePublic(public, signing)
		if err != nil {
			return err
		}
		pair, err := p.Open(*r, sealed)
		list = append(list, pair)
		return err
	})
	return list, err
}

// opensCurrent tries whether a recovery key opens what is stored from now on.
func opensCurrent(ctx context.Context, tx pgx.Tx, r keys.Recovery, id string) error {
	var public, signing, sealed []byte
	err := tx.QueryRow(ctx, `select p.public_key, p.signing_key, s.sealed from backup_pairs p join backup_slots s on s.pair_id = p.id where p.retired_at is null and s.recovery_id = $1`, id).
		Scan(&public, &signing, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.ErrNotFound
	}
	if err != nil {
		return err
	}
	p, err := keys.ParsePublic(public, signing)
	if err == nil {
		_, err = p.Open(r, sealed)
	}
	return err
}

func storeSlots(ctx context.Context, tx pgx.Tx, p keys.Pair, to []keys.RecoveryPublic) error {
	for _, r := range to {
		sealed, err := p.Seal(r)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into backup_slots (pair_id, recovery_id, sealed) values ($1, $2, $3)`, p.ID(), r.ID(), sealed); err != nil {
			return err
		}
	}
	return nil
}

// newPair makes the key pair for all snapshots from now on. Its private half is
// sealed for the recovery keys and then forgotten.
func (s *service) newPair(ctx context.Context, tx pgx.Tx, to []keys.RecoveryPublic) error {
	p, sign, err := keys.NewPair()
	if err != nil {
		return err
	}
	sealed, err := s.app.Config.Seal(sealPair(p.ID()), sign.Seed())
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update backup_pairs set retired_at = now(), signing_secret = null where retired_at is null`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into backup_pairs (id, public_key, signing_key, signing_secret) values ($1, $2, $3, $4)`,
		p.ID(), p.Key.Bytes(), []byte(p.Signing), sealed); err != nil {
		return err
	}
	return storeSlots(ctx, tx, p, to)
}

// confirmKey notes that somebody has kept a key: they typed it in again.
func (s *service) confirmKey(ctx context.Context, id, text string) error {
	r, err := keys.ParseRecovery(text)
	if err != nil {
		return invalid("key", err.Error())
	}
	pub, err := r.Public()
	if err != nil {
		return err
	}
	if pub.ID() != id {
		return invalid("key", "This is another recovery key.")
	}
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := opensCurrent(ctx, tx, r, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update backup_recovery_keys set confirmed_at = coalesce(confirmed_at, $2) where id = $1`, id, s.now())
		if err == nil && tag.RowsAffected() == 0 {
			return httpx.ErrNotFound
		}
		return err
	})
}

// removeKey makes a new key pair without the key. The lost key still opens what
// was stored before; nobody can change that.
func (s *service) removeKey(ctx context.Context, id string) error {
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select 1 from backup_lease for update`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from backup_recovery_keys where id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.ErrNotFound
		}
		left, err := recoveryKeys(ctx, tx)
		if err != nil {
			return err
		}
		if !ready(left) {
			return httpx.ErrConflict.With("Two recovery keys that were typed in again must be left. Add another one first.")
		}
		return s.newPairForAll(ctx, tx)
	})
}

// startOver forgets recovery keys that never came into use, because somebody
// left the setup before they had typed two in again. Nobody can show these keys
// once more. Nothing was stored for them yet, so nobody loses anything; as soon
// as there is a chance of that, only a recovery key can add others.
func (s *service) startOver(ctx context.Context) error {
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select 1 from backup_lease for update`); err != nil {
			return err
		}
		// Whoever confirms one at the same moment is waited for, or finds it gone.
		if _, err := tx.Exec(ctx, `select 1 from backup_recovery_keys for update`); err != nil {
			return err
		}
		list, err := recoveryKeys(ctx, tx)
		if err != nil {
			return err
		}
		var used bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from backup_objects) or exists (select 1 from backup_snapshots)`).Scan(&used); err != nil {
			return err
		}
		if used || ready(list) {
			return httpx.ErrConflict.With("These recovery keys are in use. Add another one instead.")
		}
		if _, err := tx.Exec(ctx, `delete from backup_recovery_keys`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `delete from backup_pairs`)
		s.app.Log.InfoContext(ctx, "backup: recovery keys that were never confirmed are forgotten", "keys", len(list))
		return err
	})
}

// newPairForAll makes a key pair that all recovery keys open.
func (s *service) newPairForAll(ctx context.Context, tx pgx.Tx) error {
	list, err := recoveryKeys(ctx, tx)
	if err != nil {
		return err
	}
	to := make([]keys.RecoveryPublic, len(list))
	for i, k := range list {
		if to[i], err = keys.ParseRecoveryPublic(k.public); err != nil {
			return err
		}
	}
	return s.newPair(ctx, tx, to)
}

// ---- targets ----

// Settings of a target that people choose.
type Settings struct {
	Name            string `json:"name"`
	Place           Place  `json:"place"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	AllowUnlocked   bool   `json:"allowUnlocked"`
	LockDays        int    `json:"lockDays"`
	YearLockDays    *int   `json:"yearLockDays"`
	KeepDaily       int    `json:"keepDaily"`
	KeepWeekly      int    `json:"keepWeekly"`
	KeepMonthly     int    `json:"keepMonthly"`
	Hour            int    `json:"hour"`
	// CleanupDays sets the rule of the bucket that deletes hidden versions after
	// so many days; 0 leaves the bucket as it is.
	CleanupDays int `json:"cleanupDays"`
}

// UnmarshalJSON starts with the defaults, so that a client can leave out what it
// does not care about. A typo is still an error.
func (s *Settings) UnmarshalJSON(b []byte) error {
	type plain Settings
	p := plain(defaults())
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return err
	}
	*s = Settings(p)
	return nil
}

// Change is what can be changed about a target. The place stays: another place
// is another target.
type Change struct {
	Name            *string         `json:"name"`
	Enabled         *bool           `json:"enabled"`
	AllowUnlocked   *bool           `json:"allowUnlocked"`
	LockDays        *int            `json:"lockDays"`
	YearLockDays    json.RawMessage `json:"yearLockDays"` // null: like lockDays
	KeepDaily       *int            `json:"keepDaily"`
	KeepWeekly      *int            `json:"keepWeekly"`
	KeepMonthly     *int            `json:"keepMonthly"`
	Hour            *int            `json:"hour"`
	AccessKeyID     string          `json:"accessKeyId"`
	SecretAccessKey string          `json:"secretAccessKey"`
	// CleanupDays sets the rule of the bucket as in Settings.
	CleanupDays *int `json:"cleanupDays"`
}

// configurer is a target that can be set up.
type configurer interface {
	SetCleanup(ctx context.Context, days int) error
}

// String hides the access key from logs.
func (s Settings) String() string { return "settings of " + s.Name }

// GoString hides the access key from logs, too.
func (s Settings) GoString() string { return s.String() }

func defaults() Settings {
	return Settings{LockDays: 90, KeepDaily: 7, KeepWeekly: 5, KeepMonthly: 12, Hour: 2}
}

func (s Settings) check() error {
	var bad []string
	limit := func(field string, v, from, to int) {
		if v < from || v > to {
			bad = append(bad, field, "invalid")
		}
	}
	if s.Name = strings.TrimSpace(s.Name); s.Name == "" || len(s.Name) > 100 {
		bad = append(bad, "name", "required")
	}
	limit("lockDays", s.LockDays, 45, 3650)
	if s.YearLockDays != nil {
		limit("yearLockDays", *s.YearLockDays, 45, 36500)
	}
	limit("keepDaily", s.KeepDaily, 1, 366)
	limit("keepWeekly", s.KeepWeekly, 0, 520)
	limit("keepMonthly", s.KeepMonthly, 0, 1200)
	limit("hour", s.Hour, 0, 23)
	if s.CleanupDays != 0 {
		limit("cleanupDays", s.CleanupDays, minCleanup, 3650)
	}
	if bad != nil {
		return httpx.Invalid(bad...)
	}
	return nil
}

// addTarget stores a target after it has been tried. Backups start at once.
func (s *service) addTarget(ctx context.Context, in Settings) (t Target, err error) {
	if err := in.check(); err != nil {
		return t, err
	}
	if in.AccessKeyID == "" || in.SecretAccessKey == "" {
		return t, invalid("accessKeyId", "The access key is missing.")
	}
	if in.Place.Prefix = strings.Trim(in.Place.Prefix, "/"); in.Place.Prefix != "" {
		in.Place.Prefix += "/"
	}
	id := model.NewID()
	// Every installation and every setup has a folder of its own, so that a
	// restored copy never mixes with the original.
	in.Place.Prefix += "aktenfuchs-" + string(id[len(id)-12:]) + "/"
	a := access{in.AccessKeyID, in.SecretAccessKey}
	store, err := s.connect(ctx, in.Place, a)
	if err != nil {
		field, why := reason(err)
		return t, refused(field, why, err.Error())
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return t, err
	}
	sealed, err := s.app.Config.Seal(sealTarget(id), raw)
	if err != nil {
		return t, err
	}
	res := target.Probe(ctx, store, format.TestDir, s.now())
	switch {
	case ctx.Err() != nil:
		return t, ctx.Err()
	case !res.Works:
		field, why := reason(res.Err)
		return t, refused(field, why, "Nothing can be stored there: "+res.Findings[len(res.Findings)-1].Detail)
	case res.Unclear:
		return t, refused("place", "unreachable", "The target could not be reached during the test. Try again.")
	}
	if err := configure(ctx, store, in.CleanupDays); err != nil {
		return t, noCleanup(ctx, err)
	}
	var settings *target.Settings
	if g, ok := store.(target.Guarded); ok {
		now, err := g.Settings(ctx)
		if err != nil {
			return t, invalid("place", "The settings of the bucket cannot be read: "+target.Explain(err))
		}
		settings = &now
	}
	if err := s.exec(ctx, `with wanted as (update backup_lease set expected = true, ended_at = null)
		insert into backup_targets (id, name, config, secret, allow_unlocked, lock_days, year_lock_days, keep_daily, keep_weekly, keep_monthly, hour, tested_at, test, settings)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`, id, in.Name, db.JSON(in.Place), sealed, in.AllowUnlocked, in.LockDays, in.YearLockDays,
		in.KeepDaily, in.KeepWeekly, in.KeepMonthly, in.Hour, s.now(), db.JSON(res), orNullJSON(settings)); err != nil {
		return t, err
	}
	return s.target(ctx, id)
}

// changeTarget changes the settings of a target. A new access key must be able
// to read and write there.
func (s *service) changeTarget(ctx context.Context, t Target, c Change) (Target, error) {
	in := Settings{Name: t.Name, AllowUnlocked: t.AllowUnlocked, LockDays: t.LockDays, YearLockDays: t.YearLockDays, KeepDaily: t.KeepDaily,
		KeepWeekly: t.KeepWeekly, KeepMonthly: t.KeepMonthly, Hour: t.Hour}
	set(&in.Name, c.Name)
	set(&t.Enabled, c.Enabled)
	set(&in.AllowUnlocked, c.AllowUnlocked)
	set(&in.LockDays, c.LockDays)
	set(&in.KeepDaily, c.KeepDaily)
	set(&in.KeepWeekly, c.KeepWeekly)
	set(&in.KeepMonthly, c.KeepMonthly)
	set(&in.Hour, c.Hour)
	if c.YearLockDays != nil {
		in.YearLockDays = nil
		if err := json.Unmarshal(c.YearLockDays, &in.YearLockDays); err != nil {
			return t, httpx.Invalid("yearLockDays", "invalid")
		}
	}
	set(&in.CleanupDays, c.CleanupDays)
	if err := in.check(); err != nil {
		return t, err
	}
	secret := t.secret
	if (c.AccessKeyID == "") != (c.SecretAccessKey == "") {
		return t, invalid("secretAccessKey", "Both parts of the access key are needed.")
	}
	if c.AccessKeyID != "" {
		a := access{c.AccessKeyID, c.SecretAccessKey}
		store, err := s.connect(ctx, t.Place, a)
		if err != nil {
			return t, invalid("accessKeyId", explain(err))
		}
		if res := target.Probe(ctx, store, format.TestDir, s.now()); !res.Works {
			_, why := reason(res.Err)
			return t, errors.Join(ctx.Err(), refused("accessKeyId", why, "Nothing can be stored with this access key."))
		}
		raw, err := json.Marshal(a)
		if err != nil {
			return t, err
		}
		if secret, err = s.app.Config.Seal(sealTarget(t.ID), raw); err != nil {
			return t, err
		}
		t.secret = secret
	}
	if in.CleanupDays > 0 {
		if err := s.cleanup(ctx, &t, in.CleanupDays); err != nil {
			return t, err
		}
	}
	if err := s.exec(ctx, `with wanted as (update backup_lease set expected = true, ended_at = null where $3)
		update backup_targets set name = $2, enabled = $3, allow_unlocked = $4, lock_days = $5, year_lock_days = $6, keep_daily = $7,
		keep_weekly = $8, keep_monthly = $9, hour = $10, secret = $11, settings = $12 where id = $1`, t.ID, strings.TrimSpace(in.Name), t.Enabled, in.AllowUnlocked, in.LockDays,
		in.YearLockDays, in.KeepDaily, in.KeepWeekly, in.KeepMonthly, in.Hour, secret, orNullJSON(t.Settings)); err != nil {
		return t, err
	}
	return s.target(ctx, t.ID)
}

// cleanup sets the rule for old versions in the bucket of a target. Of the
// settings that are taken as right only this one changes, so that the check
// still finds what somebody else has changed.
func (s *service) cleanup(ctx context.Context, t *Target, days int) error {
	store, err := s.open(ctx, *t)
	if err != nil {
		return err
	}
	if err := configure(ctx, store, days); err != nil {
		return noCleanup(ctx, err)
	}
	if t.Settings != nil {
		now := *t.Settings
		now.CleanupDays = &days
		t.Settings = &now
	}
	return nil
}

func set[T any](to, v *T) {
	if v != nil {
		*to = *v
	}
}

// end says that there shall be no backups any more. Only the command line can do
// that: who takes over the web app must not be able to end the alarm.
func (s *service) end(ctx context.Context) error {
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update backup_lease set expected = false, ended_at = now() where not exists (select 1 from backup_targets where enabled)`)
		if err == nil && tag.RowsAffected() == 0 {
			return httpx.ErrConflict.With("There is still a target that is switched on. Remove it first.")
		}
		return err
	})
}

// removeTarget forgets a target. What is stored there stays there. Without any
// target there is an alarm until somebody calls end.
func (s *service) removeTarget(ctx context.Context, id model.ID) error {
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from backup_targets where id = $1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return httpx.ErrNotFound
		}
		return err
	})
}

func configure(ctx context.Context, store target.Target, days int) error {
	if c, ok := store.(configurer); ok && days > 0 {
		return c.SetCleanup(ctx, days)
	}
	return nil
}

// noCleanup says why the rule of the bucket could not be set.
func noCleanup(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, why := reason(err)
	return refused("cleanupDays", why, "The bucket cannot be set up: "+explain(err))
}

// sheet returns the second code of a recovery sheet: where the backup is and an
// access key that can read it. The key must not be able to do more: a sheet is
// printed, and the key of the server would let its finder hide the backup.
func (s *service) sheet(ctx context.Context, t Target, a access) (string, error) {
	store, err := s.connect(ctx, t.Place, a)
	if err != nil {
		return "", invalid("accessKeyId", explain(err))
	}
	if _, err := reader.Manifests(ctx, store, time.Time{}); err != nil {
		_, why := reason(err)
		return "", refused("accessKeyId", why, "This access key cannot read the backup: "+target.Explain(err))
	}
	name := format.TestDir + "sheet-" + string(model.NewID())
	if _, err := store.Put(ctx, name, strings.NewReader("x"), time.Time{}); err == nil {
		_ = store.Hide(ctx, name)
		return "", refused("accessKeyId", "can_write", "This access key can write. Make one that can only read.")
	} else if !errors.Is(err, target.ErrDenied) {
		return "", invalid("accessKeyId", "It is not clear whether this access key can write: "+target.Explain(err))
	}
	return keys.Place{Endpoint: t.Place.Endpoint, Region: t.Place.Region, Bucket: t.Place.Bucket, Prefix: t.Place.Prefix, VirtualHost: t.Place.VirtualHost,
		AccessKeyID: a.ID, SecretAccessKey: a.Secret}.Text(), nil
}

// retest tries a target again and takes its settings of now as right.
func (s *service) retest(ctx context.Context, t Target) (Target, error) {
	store, err := s.open(ctx, t)
	if err != nil {
		return t, err
	}
	return s.test(ctx, t, store, true)
}

// prove notes that somebody has opened a snapshot with a recovery key: only then
// they know its code.
func (s *service) prove(ctx context.Context, code string) error {
	sum := format.Checksum([]byte(strings.ToUpper(strings.TrimSpace(code))))
	return s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update backup_snapshots set proved_at = $2 where proof_hash = $1`, sum, s.now())
		if err == nil && tag.RowsAffected() == 0 {
			return invalid("code", "No snapshot has this code.")
		}
		return err
	})
}

// Restored tells whether this database was restored and is still paused.
type Restored struct {
	Snapshot   string     `json:"snapshot"`
	To         time.Time  `json:"to"` // when the snapshot was made
	RestoredAt time.Time  `json:"restoredAt"`
	ResumedAt  *time.Time `json:"resumedAt"`
}

func (s *service) restored(ctx context.Context) (r *Restored, err error) {
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var v Restored
		err := tx.QueryRow(ctx, `select snapshot, restored_at, resumed_at from restore_state`).Scan(&v.Snapshot, &v.RestoredAt, &v.ResumedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		v.To, _ = format.SnapshotTime(v.Snapshot)
		r = &v
		return err
	})
	return r, err
}

func (s *service) resume(ctx context.Context) error {
	return s.exec(ctx, `update restore_state set resumed_at = $1 where resumed_at is null`, s.now())
}
