package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
)

const (
	eventFiled = "document.filed"

	headerEvent     = "Aktenfuchs-Event"
	headerDelivery  = "Aktenfuchs-Delivery" // the same for every try
	headerSignature = "Aktenfuchs-Signature"

	restsFor = time.Hour // until the next look whether the owner has signed in again
)

var errRests = errors.New("who set this webhook up has to sign in again")

// body is what a webhook gets.
type body struct {
	Event    string    `json:"event"`
	Delivery model.ID  `json:"delivery"`
	At       time.Time `json:"at"`
	Document document  `json:"document"`
}

type document struct {
	ID            model.ID       `json:"id"`
	TenantID      model.ID       `json:"tenantId"`
	Title         string         `json:"title"`
	DocDate       *model.Date    `json:"docDate"`
	Correspondent *string        `json:"correspondent"`
	Category      *string        `json:"category"`
	AIPolicy      model.AIPolicy `json:"aiPolicy"` // "none": the receiver should not pass it to an AI either
	Tags          []string       `json:"tags"`
	Facts         []fact         `json:"facts"`
	URL           string         `json:"url"`
}

type fact struct {
	Key      string         `json:"key"`
	Type     model.FactType `json:"type"`
	Value    string         `json:"value"`
	Currency string         `json:"currency,omitempty"`
}

// Signature signs a body: the receiver computes the HMAC-SHA256 of
// "<t>.<body>" with the secret, compares it with v1, and refuses old times.
func Signature(secret string, at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(t + "."))
	m.Write(body)
	return "t=" + t + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

func (s *service) deliver(ctx context.Context, j jobs.Job) error {
	var p struct {
		Webhook model.ID `json:"webhook"`
	}
	if err := j.Decode(&p); err != nil {
		return err
	}
	// The end of a right switches webhooks off at once. This is for one that was
	// made at the same moment.
	if err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_check_hooks($1::uuid)`, j.Tenant)
		return err
	}); err != nil {
		return err
	}
	var url string
	var sealed []byte
	var rests bool
	b := body{Event: eventFiled, Delivery: j.ID, At: time.Now().UTC()}
	d := &b.Document
	err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select url, secret, app_access_rests(created_by) from webhooks where id = $1 and enabled`, p.Webhook).Scan(&url, &sealed, &rests); err != nil || rests {
			return err
		}
		err := tx.QueryRow(ctx, `select id, tenant_id, title, doc_date::text, correspondent_name, category_name, ai_policy,
				array(select t.name from document_tags dt join tags t on t.id = dt.tag_id
					where dt.document_id = d.id and dt.tenant_id = d.tenant_id and dt.state = 'confirmed' order by t.name)
			from documents d where id = $1 and tenant_id = $2 and status <> 'trashed'`, j.Document, j.Tenant).
			Scan(&d.ID, &d.TenantID, &d.Title, &d.DocDate, &d.Correspondent, &d.Category, &d.AIPolicy, &d.Tags)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select key, type, value, coalesce(currency, '') from facts where document_id = $1 order by key`, j.Document)
		if err != nil {
			return err
		}
		d.Facts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[fact])
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // removed, switched off, or the document is gone
	}
	if err != nil {
		return err
	}
	if rests {
		return jobs.RetryAfter(errRests, restsFor)
	}
	d.URL = s.config.BaseURL + "/documents/" + string(d.ID)
	secret, err := s.config.Open(sealContext(p.Webhook), sealed)
	if err != nil {
		return jobs.Permanent(err)
	}
	status, err := s.post(ctx, url, string(secret), b)
	note := ""
	if err != nil {
		note = err.Error()
	}
	noted := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update webhooks set last_status = $2, last_at = now(), last_error = nullif($3, '') where id = $1`, p.Webhook, status, note)
		return err
	})
	if err == nil && noted != nil { // it has arrived; sending it again would be worse
		return nil
	}
	return err
}

// post sends once. A refused request is not tried again, except for the answers
// that ask for it.
func (s *service) post(ctx context.Context, url, secret string, b body) (status int, err error) {
	content, err := model.MarshalJSON(b)
	if err != nil {
		return 0, jobs.Permanent(err)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(content))
	if err != nil {
		return 0, jobs.Permanent(errors.New("the address is not valid"))
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "aktenfuchs")
	r.Header.Set(headerEvent, b.Event)
	r.Header.Set(headerDelivery, string(b.Delivery))
	r.Header.Set(headerSignature, Signature(secret, time.Now(), content))
	resp, err := s.client.Do(r)
	if err != nil {
		err = outbound.Reason(err)
		if outbound.Refused(err) {
			err = jobs.Permanent(err)
		}
		return 0, err
	}
	defer outbound.Drain(resp)
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		return c, nil
	case c >= 500 || c == http.StatusTooManyRequests || c == http.StatusRequestTimeout || c == http.StatusConflict || c == http.StatusTooEarly:
		return c, fmt.Errorf("the webhook answered with status %d", c)
	default:
		return c, jobs.Permanent(fmt.Errorf("the webhook answered with status %d", c))
	}
}
