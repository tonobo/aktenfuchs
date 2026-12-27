package firefly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
)

const (
	perPage   = 100
	maxBody   = 4 << 20 // of one page
	maxValues = 200_000 // in one page; small ones need far more memory than text

	withdrawal = "withdrawal"
	deposit    = "deposit"
)

var errTooMuch = jobs.Permanent(errors.New("Firefly III sends more than can be read at once")) //nolint:staticcheck // a name

// connection is what is needed to ask one Firefly III.
type connection struct {
	baseURL, token string
}

// page is the part of TransactionArray that matters here, see
// https://api-docs.firefly-iii.org.
type page struct {
	Data []struct {
		ID         string `json:"id"`
		Attributes struct {
			GroupTitle   *string `json:"group_title"`
			Transactions []split `json:"transactions"`
		} `json:"attributes"`
	} `json:"data"`
	Meta struct {
		Pagination struct {
			TotalPages int `json:"total_pages"`
		} `json:"pagination"`
	} `json:"meta"`
}

type split struct {
	Type            string  `json:"type"`
	Date            string  `json:"date"` // RFC 3339
	Amount          string  `json:"amount"`
	CurrencyCode    string  `json:"currency_code"`
	ForeignAmount   *string `json:"foreign_amount"`
	ForeignCurrency *string `json:"foreign_currency_code"`
	Description     string  `json:"description"`
	SourceName      *string `json:"source_name"`
	SourceIBAN      *string `json:"source_iban"`
	DestinationName *string `json:"destination_name"`
	DestinationIBAN *string `json:"destination_iban"`
	Notes           *string `json:"notes"`
	InternalRef     *string `json:"internal_reference"`
}

// transactions reads all transactions of a kind in a period. This GET is the
// only request that is ever made.
func (s *service) transactions(ctx context.Context, c connection, left *budget, kind string, from, to model.Date) (all []transaction, err error) {
	for n := 1; ; n++ {
		q := url.Values{"type": {kind}, "start": {string(from)}, "end": {string(to)}, "limit": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(n)}}
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/transactions?"+q.Encode(), nil)
		if err != nil {
			return nil, jobs.Permanent(errors.New("the address of Firefly III is not valid"))
		}
		r.Header.Set("Authorization", "Bearer "+c.token)
		r.Header.Set("Accept", "application/vnd.api+json")
		p, err := s.get(r, left)
		if err != nil {
			return nil, err
		}
		for _, d := range p.Data {
			if left.transactions -= max(1, len(d.Attributes.Transactions)); left.transactions < 0 {
				return nil, errTooMuch
			}
			if t, ok := newTransaction(d.ID, d.Attributes.GroupTitle, d.Attributes.Transactions); ok {
				all = append(all, t)
			}
		}
		if len(p.Data) == 0 || n >= p.Meta.Pagination.TotalPages {
			return all, nil
		}
	}
}

func (s *service) get(r *http.Request, left *budget) (p page, err error) {
	resp, err := s.client.Do(r)
	if err != nil {
		err = outbound.Reason(err)
		if outbound.Refused(err) {
			err = jobs.Permanent(err)
		}
		return p, err
	}
	defer outbound.Drain(resp)
	if c := resp.StatusCode; c != http.StatusOK {
		err := fmt.Errorf("Firefly III answered with status %d", c) //nolint:staticcheck // a name
		if c >= 500 || c == http.StatusTooManyRequests || c == http.StatusRequestTimeout {
			return p, err
		}
		return p, jobs.Permanent(err)
	}
	limit := min(maxBody, left.bytes)
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return p, outbound.Reason(err)
	}
	if left.bytes -= int64(len(body)); int64(len(body)) > limit || bytes.Count(body, []byte(",")) > maxValues {
		return p, errTooMuch
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return p, jobs.Permanent(errors.New("the answer does not come from Firefly III")) // the text may quote it
	}
	return p, nil
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}
