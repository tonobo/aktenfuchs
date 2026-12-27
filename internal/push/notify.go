package push

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
	"aktenfuchs/internal/tenancy"
)

const (
	timeToLive   = 24 * time.Hour // at the push service, for a device that is off
	atOnce       = 4              // devices per message
	maxTries     = 6
	firstPause   = time.Minute
	longestPause = 6 * time.Hour

	// Old documents that come by the thousand, and nobody has filed by hand: those
	// of an import, and of mails that lay in a mailbox before it was connected.
	oldNews = ` app_user() is null and exists (select 1 from documents o where o.id = $1::uuid and (o.source_kind = 'import'
		or coalesce(app_ordered(o.id) = 'old', false))) `
)

var errPassing = errors.New("the push service has a problem")

// message is the payload of a job. It names no document but in Href, and holds
// no text of one.
type message struct {
	Text   string   `json:"text"` // key of texts
	User   model.ID `json:"user,omitempty"`
	Tenant model.ID `json:"tenant,omitempty"`
	Except model.ID `json:"except,omitempty"` // who has done it knows already
	Href   string   `json:"href"`
	Tag    string   `json:"tag"`
	// For another try: the devices that are left, as hashes.
	Devices []string `json:"devices,omitempty"`
	Try     int      `json:"try,omitempty"`
}

// Notify implements app.Notifier. A notification nobody can get, or that the
// caller may not send, is dropped: it never stops the change it is about. Of old
// documents, see oldNews, only deadlines still to come are told.
func (s *Service) Notify(ctx context.Context, tx pgx.Tx, n model.Notification) error {
	m := message{Text: n.Kind, User: n.User, Tenant: n.Tenant, Href: n.Href, Tag: n.DedupeKey}
	if n.Kind == model.NotifyDeadline {
		m.Text = fmt.Sprintf("deadline.%v", n.Params["kind"])
	}
	if _, ok := textFor("en", m.Text); !ok || (n.User == "") == (n.Tenant == "") {
		s.log.ErrorContext(ctx, "notification without text or receiver", "kind", m.Text)
		return nil
	}
	if !strings.HasPrefix(m.Href, "/") || strings.HasPrefix(m.Href, "//") {
		m.Href = pages[n.Kind]
	}
	if m.Tag == "" {
		m.Tag = n.Kind
		if n.Document != "" && n.Kind != model.NotifyInbox {
			m.Tag += "-" + string(n.Document)
		}
	}
	if a, _ := tenancy.For(ctx); a.UserID != n.User {
		m.Except = a.UserID
	}
	// The job acts for one tenant and reaches its members, whom it invited,
	// shares with or offers a document to: the owner of the document, or else a
	// tenant of the caller that has to do with the receiver.
	var from model.ID
	var old bool
	err := tx.QueryRow(ctx, `select`+oldNews+`, coalesce(
		(select d.tenant_id from documents d where d.id = $1::uuid and d.tenant_id = any (app_edit_tenants())),
		(select t from unnest(app_edit_tenants()) t where t = $2::uuid),
		(select m.tenant_id from memberships m where m.user_id = $3::uuid and m.state in ('active', 'pending') and m.tenant_id = any (app_edit_tenants())
			order by m.state = 'pending' desc, m.created_at desc limit 1),
		(select s.owner_tenant from shares s where s.target_tenant = $2::uuid and s.revoked_at is null and s.owner_tenant = any (app_edit_tenants()) limit 1))`,
		n.Document, n.Tenant, n.User).Scan(&old, &from)
	if err != nil || (old && n.Kind != model.NotifyDeadline) {
		return err
	}
	if from == "" {
		s.log.InfoContext(ctx, "notification dropped, the sender has nothing to do with the receiver", "kind", n.Kind)
		return nil
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobSend, Tenant: from, Payload: m, DedupeKey: string(n.User+n.Tenant) + " " + m.Tag})
}

// DocumentFiled implements app.Notifier.
func (s *Service) DocumentFiled(ctx context.Context, tx pgx.Tx, document model.ID) error {
	var tenant model.ID
	var hooks []model.ID
	var firefly bool
	err := tx.QueryRow(ctx, `select d.tenant_id, array(select w.id from webhooks w where w.tenant_id = d.tenant_id and w.enabled order by w.id),
			exists (select 1 from integrations i where i.tenant_id = d.tenant_id and i.kind = 'firefly' and i.config->>'enabled' = 'true')
		from documents d where d.id = $1::uuid and d.tenant_id = any (app_edit_tenants())
			and not (`+oldNews+`)`, document).Scan(&tenant, &hooks, &firefly)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, h := range hooks {
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobWebhook, Tenant: tenant, Document: document, Payload: map[string]model.ID{"webhook": h}}); err != nil {
			return err
		}
	}
	if firefly {
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobFirefly, Tenant: tenant, Document: document, DedupeKey: string(document)})
	}
	return nil
}

type device struct {
	User                           model.ID
	Locale, Endpoint, P256dh, Auth string
}

func (d device) hash() string {
	h := sha256.Sum256([]byte(d.Endpoint))
	return hex.EncodeToString(h[:])
}

// send delivers to all devices. Those that fail for now get a job of their own,
// so that nobody hears the same twice.
func (s *Service) send(ctx context.Context, j jobs.Job) error {
	var m message
	if err := j.Decode(&m); err != nil {
		return err
	}
	var devices []device
	err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select user_id, locale, endpoint, p256dh, auth from app_push_targets($1::uuid, $2::uuid)`, m.User, m.Tenant)
		if err != nil {
			return err
		}
		devices, err = pgx.CollectRows(rows, pgx.RowToStructByPos[device])
		return err
	})
	if err != nil {
		return err
	}

	var mu sync.Mutex
	var gone []device
	var reached, again []string
	var pause time.Duration
	var wg sync.WaitGroup
	slot := make(chan struct{}, atOnce)
	for _, d := range devices {
		if d.User == m.Except || (m.Try > 0 && !slices.Contains(m.Devices, d.hash())) {
			continue
		}
		slot <- struct{}{}
		wg.Go(func() {
			defer func() { <-slot }()
			expired, wait, err := s.deliver(ctx, d, m)
			s.count(d.Endpoint, expired, err)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case expired:
				gone = append(gone, d)
			case err == nil:
				reached = append(reached, d.Endpoint)
			case errors.Is(err, errPassing):
				again = append(again, d.hash())
				pause = max(pause, wait)
			}
			if err != nil {
				s.log.WarnContext(ctx, "push not delivered", "user", d.User, "err", err)
			}
		})
	}
	wg.Wait()
	if len(reached) > 0 {
		if err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select app_push_used($1)`, reached)
			return err
		}); err != nil { // no reason to send everything again
			s.log.WarnContext(ctx, "use of devices not noted", "err", err)
		}
	}
	if len(gone) == 0 && len(again) == 0 {
		return nil
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, d := range gone {
			if _, err := tx.Exec(ctx, `select app_drop_push_subscription($1)`, d.Endpoint); err != nil {
				return err
			}
		}
		if len(again) == 0 || m.Try+1 >= maxTries {
			return nil
		}
		m.Devices, m.Try = again, m.Try+1
		pause = min(max(pause, firstPause<<(m.Try-1)), longestPause)
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobSend, Tenant: j.Tenant, Payload: m, RunAt: time.Now().Add(pause)})
	})
}

// count notes a message without the address of the device.
func (s *Service) count(endpoint string, gone bool, err error) {
	service := "other"
	if u, err := url.Parse(endpoint); err == nil {
		host := "." + strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		for suffix, name := range map[string]string{".googleapis.com": "google", ".mozilla.com": "mozilla", ".apple.com": "apple", ".windows.com": "microsoft"} {
			if strings.HasSuffix(host, suffix) {
				service = name
			}
		}
	}
	result := "delivered"
	switch {
	case gone:
		result = "gone"
	case errors.Is(err, errPassing):
		result = "retry"
	case err != nil:
		result = metrics.Refused
	}
	s.metrics.PushMessages.WithLabelValues(service, result).Inc()
}

func (s *Service) deliver(ctx context.Context, d device, m message) (gone bool, wait time.Duration, err error) {
	t, ok := textFor(d.Locale, m.Text)
	if !ok {
		return false, 0, fmt.Errorf("no text for %q", m.Text)
	}
	plain, err := model.MarshalJSON(model.PushPayload{Title: t.title, Body: t.body, URL: m.Href, Tag: m.Tag})
	if err != nil {
		return false, 0, err
	}
	if !s.known(d.Endpoint) {
		return true, 0, errors.New("the device does not use a known push service")
	}
	receiver, auth, err := deviceKeys(d.P256dh, d.Auth)
	if err != nil {
		return true, 0, err
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return false, 0, err
	}
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt) // never fails
	body, err := encrypt(receiver, auth, sender, salt, plain)
	if err != nil {
		return false, 0, err
	}
	key, err := s.config.VAPIDKey()
	if err != nil {
		return false, 0, err
	}
	proof, err := authorization(key, d.Endpoint, s.config.VAPIDSubject, time.Now())
	if err != nil {
		return false, 0, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Endpoint, bytes.NewReader(body))
	if err != nil {
		return true, 0, errors.New("the address of the device is not valid")
	}
	topic := sha256.Sum256([]byte(m.Tag))
	r.Header.Set("Authorization", proof)
	r.Header.Set("Content-Encoding", "aes128gcm")
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("TTL", strconv.Itoa(int(timeToLive.Seconds())))
	r.Header.Set("Topic", b64.EncodeToString(topic[:24])) // replaces an undelivered one; 32 characters
	r.Header.Set("Urgency", "normal")
	resp, err := s.client.Do(r)
	if err != nil {
		reason := outbound.Reason(err)
		if outbound.Refused(reason) {
			return false, 0, reason
		}
		return false, 0, fmt.Errorf("%w: %w", errPassing, reason)
	}
	defer outbound.Drain(resp)
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		return false, 0, nil
	case c == http.StatusNotFound || c == http.StatusGone:
		return true, 0, nil
	case c == http.StatusTooManyRequests || c >= 500:
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return false, time.Duration(max(seconds, 0)) * time.Second, fmt.Errorf("%w: status %d", errPassing, c)
	default:
		return false, 0, fmt.Errorf("the push service refuses the message: status %d", c)
	}
}
