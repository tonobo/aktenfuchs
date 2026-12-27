// Package jobs is the background queue in Postgres.
//
// A job is written in the transaction of the change it belongs to and runs at
// least once: after a crash another worker takes it over when the lease has
// ended, so handlers must be able to run twice. Failed jobs are retried with
// growing delays and end as "dead" after MaxAttempts.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

// Spec describes a job to queue.
type Spec struct {
	Kind     string
	Tenant   model.ID // the handler acts for this tenant
	Document model.ID // optional, must belong to Tenant; the job goes with it on a move or delete
	Payload  any      // optional; ids and options as JSON, no document content; not for edit grantees
	RunAt    time.Time
	// DedupeKey joins jobs that are waiting: a second one with the same tenant,
	// kind and key replaces the payload and keeps the earlier time. A job that
	// already runs is not touched: the new one waits until it has ended. What an
	// edit grantee queues does not change a waiting job of the owner.
	DedupeKey string
}

// Job is a claimed job.
type Job struct {
	ID       model.ID
	Kind     string
	Tenant   model.ID
	Document model.ID
	Attempt  int // 1 on the first run
	Payload  json.RawMessage

	outages int // before this run
}

// Decode reads the payload into v.
func (j Job) Decode(v any) error {
	if err := json.Unmarshal(j.Payload, v); err != nil {
		return Permanent(err)
	}
	return nil
}

// Enqueue queues a job in tx, the transaction of the change it belongs to.
func Enqueue(ctx context.Context, tx pgx.Tx, s Spec) error {
	var runAt *time.Time
	if !s.RunAt.IsZero() {
		runAt = &s.RunAt
	}
	payload := s.Payload
	if payload == nil {
		payload = struct{}{}
	}
	_, err := tx.Exec(ctx, `select app_enqueue($1::uuid, $2, $3::uuid, $4::uuid, $5::jsonb, $6::timestamptz, $7)`,
		model.NewID(), s.Kind, s.Tenant, s.Document, db.JSON(payload), runAt, s.DedupeKey)
	return err
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks an error that no retry can fix. The job is dead at once.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err}
}

type retryAfterError struct {
	err    error
	after  time.Duration
	outage bool
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

// RetryAfter marks an error that will pass, such as a rate limit. The job runs
// again after d, and this attempt does not count.
func RetryAfter(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	return &retryAfterError{err: err, after: d}
}

// Outage is RetryAfter for a problem of the other side that can also come from
// the job itself, such as a document that a provider chokes on. The pauses grow,
// and after some rounds the job is dead, whatever becomes of others meanwhile.
// When it is queued again it has one round, until a person retries it.
func Outage(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	return &retryAfterError{err: err, after: d, outage: true}
}

func isPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}
