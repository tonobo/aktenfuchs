package backup

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// routes are for admins of the instance. They show sizes, numbers and times,
// but nothing about what other people have, except who may see whose archive
// after a restore. Nothing here can read a backup.
func (s *service) routes(a *app.App) {
	for pattern, h := range map[string]httpx.HandlerFunc{
		"GET /admin/backup":                        s.getStatus,
		"GET /admin/backup/restored":               s.getReview,
		"POST /admin/backup/keys":                  s.postKeys,
		"DELETE /admin/backup/keys":                s.deleteKeys,
		"POST /admin/backup/keys/{id}/confirm":     s.postConfirm,
		"DELETE /admin/backup/keys/{id}":           s.deleteKey,
		"POST /admin/backup/targets":               s.postTarget,
		"PATCH /admin/backup/targets/{id}":         s.onTarget(s.patchTarget),
		"DELETE /admin/backup/targets/{id}":        s.deleteTarget,
		"POST /admin/backup/targets/{id}/test":     s.onTarget(s.postTest),
		"POST /admin/backup/targets/{id}/run":      s.onTarget(s.postRun),
		"POST /admin/backup/targets/{id}/sheet":    s.onTarget(s.postSheet),
		"GET /admin/backup/targets/{id}/snapshots": s.onTarget(s.getSnapshots),
		"POST /admin/backup/proof":                 s.postProof,
		"POST /admin/backup/resume":                s.postResume,
	} {
		a.Handle(pattern, h, app.InstanceAdmin())
	}
}

// lateAfter is the age of the newest snapshot that is no longer normal.
const lateAfter = 36 * time.Hour

// What the web app shows to admins until it is solved.
const (
	noticeRestored = "restored" // the server was restored and still rests
	noticeNone     = "none"     // there is no backup, and nobody has said that this is right
	noticeLate     = "late"     // the newest snapshot is too old
	noticeProblem  = "problem"  // the last check found something, or the target is not used
)

// status is what an admin sees.
type status struct {
	Notice   string        `json:"notice"` // empty: all is well
	Keys     []RecoveryKey `json:"keys"`
	Ready    bool          `json:"ready"`    // enough keys were typed in again
	Expected bool          `json:"expected"` // there should be a backup, so a missing target is an alarm
	Targets  []targetView  `json:"targets"`
	Restored *Restored     `json:"restored"`
}

type targetView struct {
	ID            model.ID       `json:"id"`
	Name          string         `json:"name"`
	Place         Place          `json:"place"`
	Enabled       bool           `json:"enabled"`
	AllowUnlocked bool           `json:"allowUnlocked"`
	LockDays      int            `json:"lockDays"`
	YearLockDays  *int           `json:"yearLockDays"`
	KeepDaily     int            `json:"keepDaily"`
	KeepWeekly    int            `json:"keepWeekly"`
	KeepMonthly   int            `json:"keepMonthly"`
	Hour          int            `json:"hour"`
	CreatedAt     time.Time      `json:"createdAt"`
	Test          *target.Result `json:"test"`
	Protected     bool           `json:"protected"`
	Settled       bool           `json:"settled"`
	ShortestLock  *time.Time     `json:"shortestLock"`
	Running       bool           `json:"running"`
	Progress      *Progress      `json:"progress"`
	LastOKAt      *time.Time     `json:"lastOkAt"`
	LastError     *string        `json:"lastError"`
	LastErrorAt   *time.Time     `json:"lastErrorAt"`
	NextTryAt     *time.Time     `json:"nextTryAt"`
	CheckedAt     *time.Time     `json:"checkedAt"`
	ProvedAt      *time.Time     `json:"provedAt"`
	Problems      []Problem      `json:"problems"`
	Settings      *bucketView    `json:"settings"`
	Requested     bool           `json:"requested"`
	Snapshots     int            `json:"snapshots"`
	Bytes         int64          `json:"bytes"`
}

// bucketView is how the bucket was set up when somebody last took that as right.
// A nil field could not be read.
type bucketView struct {
	Versioning     *bool `json:"versioning"`
	ObjectLock     *bool `json:"objectLock"`
	CleanupDays    *int  `json:"cleanupDays"`
	DeletesVisible *bool `json:"deletesVisible"`
}

type totals struct {
	snapshots int
	bytes     int64
	proved    *time.Time
}

func (s *service) view(t Target, sum totals) targetView {
	v := targetView{ID: t.ID, Name: t.Name, Place: t.Place, Enabled: t.Enabled, AllowUnlocked: t.AllowUnlocked, LockDays: t.LockDays, YearLockDays: t.YearLockDays,
		KeepDaily: t.KeepDaily, KeepWeekly: t.KeepWeekly, KeepMonthly: t.KeepMonthly, Hour: t.Hour, CreatedAt: t.CreatedAt, Test: t.Test,
		Protected: t.protected(), Settled: t.settled(), ShortestLock: t.ShortestLock, LastOKAt: t.LastOKAt, LastErrorAt: t.LastErrorAt, NextTryAt: t.NextTryAt, CheckedAt: t.CheckedAt,
		Problems: t.Problems, Snapshots: sum.snapshots, Bytes: sum.bytes, ProvedAt: sum.proved, Requested: t.requested()}
	if b := t.Settings; b != nil {
		v.Settings = &bucketView{Versioning: b.Versioning, ObjectLock: b.ObjectLock, CleanupDays: b.CleanupDays, DeletesVisible: b.DeletesVisible}
	}
	if t.LastError != "" {
		v.LastError = &t.LastError
	}
	if v.Problems == nil {
		v.Problems = []Problem{}
	}
	// A server that died in the middle leaves its progress behind.
	if t.Progress != nil && s.now().Sub(t.Progress.At) < 10*time.Minute {
		v.Progress, v.Running = t.Progress, true
	}
	return v
}

func (s *service) notice(st status, ended bool) string {
	switch {
	case st.Restored != nil && st.Restored.ResumedAt == nil:
		return noticeRestored
	case s.app.Config.Demo:
		return ""
	}
	used, found := false, ""
	for _, t := range st.Targets {
		if !t.Enabled {
			continue
		}
		used = true
		newest := t.CreatedAt
		if t.LastOKAt != nil {
			newest = *t.LastOKAt
		}
		if s.now().Sub(newest) > lateAfter {
			return noticeLate
		}
		if !st.Ready || !t.Protected && !t.AllowUnlocked || len(t.Problems) > 0 || t.LastOKAt == nil && t.LastError != nil && !t.Requested && !t.Running {
			found = noticeProblem
		}
	}
	if !used && !ended {
		return noticeNone
	}
	return found
}

func (s *service) status(ctx context.Context) (st status, err error) {
	if st.Keys, err = s.recoveryKeys(ctx); err != nil {
		return st, err
	}
	if st.Keys == nil {
		st.Keys = []RecoveryKey{}
	}
	st.Ready = ready(st.Keys)
	if st.Restored, err = s.restored(ctx); err != nil {
		return st, err
	}
	list, err := s.targets(ctx)
	if err != nil {
		return st, err
	}
	sums, ended := map[model.ID]totals{}, false
	if err := s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select expected, ended_at is not null from backup_lease`).Scan(&st.Expected, &ended); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select t.id, (select count(*) from backup_snapshots s where s.target_id = t.id),
			(select coalesce(sum(o.size), 0)::bigint from backup_objects o where o.target_id = t.id and o.stored_at is not null),
			(select max(s.proved_at) from backup_snapshots s where s.target_id = t.id) from backup_targets t`)
		if err != nil {
			return err
		}
		var id model.ID
		var sum totals
		_, err = pgx.ForEachRow(rows, []any{&id, &sum.snapshots, &sum.bytes, &sum.proved}, func() error { sums[id] = sum; return nil })
		return err
	}); err != nil {
		return st, err
	}
	st.Targets = make([]targetView, len(list))
	for i, t := range list {
		st.Targets[i] = s.view(t, sums[t.ID])
	}
	st.Notice = s.notice(st, ended)
	return st, nil
}

func (s *service) getStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := s.status(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, st)
}

// secret keeps an answer out of every cache.
func secret(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

func (s *service) postKeys(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Names       []string `json:"names"`
		PublicKeys  []string `json:"publicKeys"`
		ExistingKey string   `json:"existingKey"`
	}](r)
	if err != nil {
		return err
	}
	if len(in.Names) == 0 || len(in.Names) > 10 {
		return httpx.Invalid("names", "invalid")
	}
	made, err := s.addKeys(r.Context(), addition{names: in.Names, public: in.PublicKeys, existing: in.ExistingKey})
	if err != nil {
		return err
	}
	secret(w)
	return httpx.JSON(w, http.StatusCreated, map[string]any{"keys": made})
}

func (s *service) postConfirm(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Key string `json:"key"`
	}](r)
	if err != nil {
		return err
	}
	if err := s.confirmKey(r.Context(), r.PathValue("id"), in.Key); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) deleteKey(w http.ResponseWriter, r *http.Request) error {
	if err := s.removeKey(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) deleteKeys(w http.ResponseWriter, r *http.Request) error {
	if err := s.startOver(r.Context()); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) postTarget(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[Settings](r)
	if err != nil {
		return err
	}
	if in.Place.Private {
		return invalid("place", "Only the operator can allow a target in a private network, with \"aktenfuchs backup setup --private\".")
	}
	t, err := s.addTarget(r.Context(), in)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, s.view(t, totals{}))
}

// onTarget looks up the target of the path.
func (s *service) onTarget(fn func(w http.ResponseWriter, r *http.Request, t Target) error) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := httpx.PathID(r, "id")
		if err != nil {
			return err
		}
		t, err := s.target(r.Context(), id)
		if err != nil {
			return err
		}
		return fn(w, r, t)
	}
}

func (s *service) patchTarget(w http.ResponseWriter, r *http.Request, t Target) error {
	in, err := httpx.Decode[Change](r)
	if err != nil {
		return err
	}
	if _, err = s.changeTarget(r.Context(), t, in); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) deleteTarget(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.removeTarget(r.Context(), id); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) postTest(w http.ResponseWriter, r *http.Request, t Target) error {
	t, err := s.retest(r.Context(), t)
	var step *stepError
	if errors.Is(err, errUnclear) || errors.As(err, &step) {
		return refused("place", "unreachable", explain(err))
	}
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, t.Test)
}

func (s *service) postRun(w http.ResponseWriter, r *http.Request, t Target) error {
	if err := s.request(r.Context(), t.ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

func (s *service) postSheet(w http.ResponseWriter, r *http.Request, t Target) error {
	in, err := httpx.Decode[struct {
		AccessKeyID     string `json:"accessKeyId"`
		SecretAccessKey string `json:"secretAccessKey"`
	}](r)
	if err != nil {
		return err
	}
	if in.AccessKeyID == "" || in.SecretAccessKey == "" {
		return httpx.Invalid("accessKeyId", "required")
	}
	text, err := s.sheet(r.Context(), t, access{in.AccessKeyID, in.SecretAccessKey})
	if err != nil {
		return err
	}
	secret(w)
	return httpx.JSON(w, http.StatusOK, map[string]string{"place": text})
}

type snapshotView struct {
	ID         string     `json:"id"`
	CreatedAt  time.Time  `json:"createdAt"`
	Yearly     bool       `json:"yearly"`
	Bytes      int64      `json:"bytes"`
	AddedBytes int64      `json:"addedBytes"`
	Documents  int        `json:"documents"`
	Files      int        `json:"files"`
	Damaged    int        `json:"damaged"`
	Unusual    *string    `json:"unusual"`
	Bad        bool       `json:"bad"`
	LockedTo   *time.Time `json:"lockedUntil"`
	CheckedAt  *time.Time `json:"checkedAt"`
	ProvedAt   *time.Time `json:"provedAt"`
}

func (s *service) snapshotViews(ctx context.Context, t Target) (list []snapshotView, err error) {
	err = s.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, created_at, yearly, bytes, added_bytes, documents, files, damaged, unusual, bad, locked_until, checked_at, proved_at
			from backup_snapshots where target_id = $1 order by created_at desc, id`, t.ID)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[snapshotView])
		return err
	})
	return list, err
}

func (s *service) getSnapshots(w http.ResponseWriter, r *http.Request, t Target) error {
	list, err := s.snapshotViews(r.Context(), t)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *service) postProof(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Code string `json:"code"`
	}](r)
	if err != nil {
		return err
	}
	if err := s.prove(r.Context(), in.Code); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *service) postResume(w http.ResponseWriter, r *http.Request) error {
	if err := s.resume(r.Context()); err != nil {
		return err
	}
	return httpx.NoContent(w)
}
