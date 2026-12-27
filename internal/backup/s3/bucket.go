package s3

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"aktenfuchs/internal/backup/target"
)

const (
	ruleID = "aktenfuchs-backup-cleanup"
)

// ErrConfigured means that a bucket has rules of somebody else.
var ErrConfigured = errors.New("the bucket has rules already that aktenfuchs does not change")

type lifecycle struct {
	XMLName xml.Name        `xml:"LifecycleConfiguration"`
	Rules   []lifecycleRule `xml:"Rule"`
}

type lifecycleRule struct {
	ID         string `xml:"ID,omitempty"`
	Status     string
	Filter     *struct{ Prefix string } `xml:"Filter"`
	Prefix     *string                  `xml:"Prefix"`
	Expiration *struct {
		Days                      int    `xml:"Days,omitempty"`
		Date                      string `xml:"Date,omitempty"`
		ExpiredObjectDeleteMarker bool   `xml:"ExpiredObjectDeleteMarker,omitempty"`
	} `xml:"Expiration"`
	Noncurrent *struct {
		Days int `xml:"NoncurrentDays"`
	} `xml:"NoncurrentVersionExpiration"`
	Abort *struct {
		Days int `xml:"DaysAfterInitiation"`
	} `xml:"AbortIncompleteMultipartUpload"`
}

func (r lifecycleRule) prefix() string {
	switch {
	case r.Filter != nil:
		return r.Filter.Prefix
	case r.Prefix != nil:
		return *r.Prefix
	}
	return ""
}

func (c *Client) subresource(ctx context.Context, name string, out any) error {
	_, err := c.exchange(ctx, request{method: http.MethodGet, query: url.Values{name: {""}}}, out)
	return err
}

// Settings implements target.Guarded. What the access key may not read stays
// nil.
func (c *Client) Settings(ctx context.Context) (s target.Settings, err error) {
	missing := func(err error) bool { return errors.Is(err, target.ErrNotFound) }
	unknown := func(err error) bool { return errors.Is(err, target.ErrDenied) || errors.Is(err, target.ErrUnsupported) }

	var v struct{ Status string }
	if err := c.subresource(ctx, "versioning", &v); err == nil {
		s.Versioning = new(v.Status == "Enabled")
	} else if !unknown(err) {
		return s, err
	}
	var l struct{ ObjectLockEnabled string }
	if err := c.subresource(ctx, "object-lock", &l); err == nil || missing(err) {
		s.ObjectLock = new(l.ObjectLockEnabled == "Enabled")
	} else if !unknown(err) {
		return s, err
	}
	var rules lifecycle
	if err := c.subresource(ctx, "lifecycle", &rules); err == nil || missing(err) {
		days, hides := 0, false
		for _, r := range rules.Rules {
			// A rule for a part of our names counts, too.
			if p := r.prefix(); r.Status != "Enabled" || !strings.HasPrefix(p, c.c.Prefix) && !strings.HasPrefix(c.c.Prefix, p) {
				continue
			}
			if r.Noncurrent != nil && (days == 0 || r.Noncurrent.Days < days) {
				days = max(r.Noncurrent.Days, 1)
			}
			hides = hides || r.Expiration != nil && (r.Expiration.Days > 0 || r.Expiration.Date != "")
		}
		s.CleanupDays, s.DeletesVisible = &days, &hides
	} else if !unknown(err) {
		return s, err
	}
	resp, err := c.do(ctx, request{method: http.MethodGet, query: url.Values{"policy": {""}}})
	switch {
	case err == nil:
		defer func() { _ = resp.Body.Close() }()
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(resp.Body, listLimit)); err != nil {
			return s, err
		}
		s.Policy = new(hex.EncodeToString(h.Sum(nil)))
	case missing(err):
		s.Policy = new("")
	case !unknown(err):
		return s, err
	}
	return s, nil
}

// SetCleanup adds the rule that deletes hidden versions some days after they
// were hidden. Locked ones stay until their lock ends. It changes no bucket
// that has other rules.
func (c *Client) SetCleanup(ctx context.Context, days int) error {
	var have lifecycle
	if err := c.subresource(ctx, "lifecycle", &have); err != nil && !errors.Is(err, target.ErrNotFound) {
		return err
	}
	var others []lifecycleRule // of other setups in this bucket
	for _, r := range have.Rules {
		if !strings.HasPrefix(r.ID, ruleID) {
			return ErrConfigured
		}
		if r.prefix() != c.c.Prefix {
			others = append(others, r)
		}
	}
	r := lifecycleRule{ID: strings.TrimSpace(ruleID + " " + c.c.Prefix), Status: "Enabled", Filter: &struct{ Prefix string }{c.c.Prefix}}
	r.Expiration = &struct {
		Days                      int    `xml:"Days,omitempty"`
		Date                      string `xml:"Date,omitempty"`
		ExpiredObjectDeleteMarker bool   `xml:"ExpiredObjectDeleteMarker,omitempty"`
	}{ExpiredObjectDeleteMarker: true}
	r.Noncurrent = &struct {
		Days int `xml:"NoncurrentDays"`
	}{days}
	r.Abort = &struct {
		Days int `xml:"DaysAfterInitiation"`
	}{7}
	return c.configure(ctx, "lifecycle", lifecycle{Rules: append(others, r)})
}

func (c *Client) configure(ctx context.Context, name string, v any) error {
	b, err := xml.Marshal(v)
	if err != nil {
		return err
	}
	_, err = c.exchange(ctx, request{method: http.MethodPut, query: url.Values{name: {""}}, body: b}, nil)
	return err
}
