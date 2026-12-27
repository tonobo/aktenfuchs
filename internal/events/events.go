// Package events tells open browsers and other processes what has changed.
// Events are rows written in the transaction of the change; every web process
// polls the table and hands them to its subscribers. They carry ids and states,
// no content.
package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Event types of GET /events. Deadline and Membership tell the client to load
// the data again.
const (
	TypeDocument   = "document"   // data: model.DocumentEvent
	TypeInbox      = "inbox"      // data: model.InboxEvent, made by the web process
	TypeJob        = "job"        // data: model.JobEvent
	TypeDeadline   = "deadline"   // no data
	TypeChannel    = "channel"    // data: {"id"}, after a change of its health
	TypeMembership = "membership" // someone joined or left, or rights changed
)

const (
	pollInterval = time.Second
	// Transactions commit in another order than their events were written. Rows
	// this young are read again, and known ids are skipped.
	overlap   = 5 * time.Minute
	keep      = 24 * time.Hour
	bufferLen = 256
)

// types are those that come through the database.
var types = []string{TypeDocument, TypeJob, TypeDeadline, TypeChannel, TypeMembership}

// Event is a change. Tenant owns it; everybody the document is shared with
// gets it as well.
type Event struct {
	Type     string
	Tenant   model.ID
	Document model.ID
	User     model.ID   // if set, only for this person
	Audience []model.ID // more tenants, e.g. one that is about to lose access
	Data     any
}

// Received is an event as it arrives at a subscriber.
type Received struct {
	ID       int64
	Type     string
	Document model.ID
	User     model.ID
	Audience []model.ID
	Data     json.RawMessage
}

// For reports whether a should get the event.
func (e Received) For(a tenancy.Actor) bool {
	if e.User != "" {
		return e.User == a.UserID
	}
	return slices.ContainsFunc(e.Audience, a.CanRead)
}

// Publish records an event in the transaction of the change it is about.
func Publish(ctx context.Context, tx pgx.Tx, e Event) error {
	data := e.Data
	if data == nil {
		data = struct{}{}
	}
	_, err := tx.Exec(ctx, `select app_publish($1, $2::uuid, $3::uuid, $4::uuid, $5::uuid[], $6::jsonb)`,
		e.Type, e.Tenant, e.Document, e.User, e.Audience, db.JSON(data))
	return err
}

// PublishDocument tells everybody who sees the document its current state. For
// a permanent delete call it before the row is gone.
func PublishDocument(ctx context.Context, tx pgx.Tx, id model.ID) error {
	var tenant model.ID
	d := model.DocumentEvent{ID: id}
	err := tx.QueryRow(ctx, `select tenant_id, status, coalesce(processing_step, '') from documents where id = $1`, id).
		Scan(&tenant, &d.Status, &d.Step)
	if err != nil {
		return err
	}
	return Publish(ctx, tx, Event{Type: TypeDocument, Tenant: tenant, Document: id, Data: d})
}

// Audit writes an entry to the history of a document or tenant. The actor's
// name is stored with it. detail must not hold secrets.
func Audit(ctx context.Context, tx pgx.Tx, tenant, document model.ID, action string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	_, err := tx.Exec(ctx, `select app_audit($1::uuid, $2::uuid, $3, $4::jsonb)`, tenant, document, action, db.JSON(detail))
	return err
}

// Hub polls the events table once per process.
type Hub struct {
	db      *db.DB
	log     *slog.Logger
	metrics *metrics.Metrics
	mu      sync.Mutex
	subs    map[chan Received]struct{}
}

// NewHub returns a hub; Run makes it work.
func NewHub(d *db.DB, log *slog.Logger, m *metrics.Metrics) *Hub {
	return &Hub{db: d, log: log, metrics: m, subs: map[chan Received]struct{}{}}
}

// Subscribe returns all events from now on, unfiltered: check For. The channel
// is closed when the subscriber is too slow or the hub stops; the browser then
// connects again. Call cancel when done.
func (h *Hub) Subscribe() (events <-chan Received, cancel func()) {
	ch := make(chan Received, bufferLen)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.metrics.Streams.Inc()
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.drop(ch)
	}
}

func (h *Hub) drop(ch chan Received) {
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		h.metrics.Streams.Dec()
		close(ch)
	}
}

// Run polls until ctx ends.
func (h *Hub) Run(ctx context.Context) error {
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for ch := range h.subs {
			h.drop(ch)
		}
	}()
	seen := map[int64]time.Time{}
	first := true
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		list, err := h.poll(ctx, seen)
		switch {
		case err != nil && ctx.Err() == nil:
			h.log.Error("poll events", "err", err)
		case err == nil && !first:
			h.deliver(list)
		}
		first = first && err != nil // what happened before the start is old news
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (h *Hub) poll(ctx context.Context, seen map[int64]time.Time) (fresh []Received, err error) {
	known := make([]int64, 0, len(seen))
	for id, at := range seen {
		if time.Since(at) > 2*overlap {
			delete(seen, id)
			continue
		}
		known = append(known, id)
	}
	err = h.db.System(ctx, db.Events, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, type, document_id, user_id, audience, data from events
			where created_at > now() - make_interval(secs => $1) and id <> all ($2::bigint[]) order by id`, overlap.Seconds(), known)
		if err != nil {
			return err
		}
		fresh, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Received])
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, e := range fresh {
		seen[e.ID] = time.Now()
	}
	return fresh, nil
}

func (h *Hub) deliver(list []Received) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range list {
		kind := e.Type
		if !slices.Contains(types, kind) {
			kind = "other"
		}
		h.metrics.Events.WithLabelValues(kind).Inc()
		for ch := range h.subs {
			select {
			case ch <- e:
			default:
				h.drop(ch)
				h.metrics.StreamsDropped.Inc()
			}
		}
	}
}

// Cleanup deletes old events.
func (h *Hub) Cleanup(ctx context.Context) error {
	return h.db.System(ctx, db.Events, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from events where created_at < now() - make_interval(secs => $1)`, keep.Seconds())
		return err
	})
}
