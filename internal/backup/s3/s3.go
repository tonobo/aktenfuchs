// Package s3 is a client for object stores with the interface of S3: signed
// requests, uploads in parts, versions and Object Lock. It uses only the
// standard library and no files, so it also runs in a browser.
package s3

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // S3 asks for it as a checksum
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"aktenfuchs/internal/backup/target"
)

const (
	partSize = 16 << 20

	attempts   = 6
	firstPause = 300 * time.Millisecond
	maxPause   = 20 * time.Second
	errorLimit = 64 << 10
	listLimit  = 32 << 20

	compliance = "COMPLIANCE"
	governance = "GOVERNANCE"
)

// Config says where a bucket is.
type Config struct {
	Endpoint string // https://s3.example.org
	Region   string // default us-east-1
	Bucket   string
	Prefix   string // of all names, ends with a slash or is empty
	// VirtualHost puts the bucket into the host name instead of the path.
	VirtualHost     bool
	AccessKeyID     string
	SecretAccessKey string

	// Client makes the requests. It must not follow redirects: they need
	// another signature.
	Client *http.Client
	// PartSize is the size of the parts of an upload; 0 means 16 MiB, which
	// allows objects of 160 GB, since an upload has at most 10,000 parts.
	PartSize int
	// Pause comes before the second attempt and grows then; 0 means the usual one.
	Pause time.Duration
	// Now is the clock, for tests.
	Now func() time.Time
}

// Client is a target in a bucket.
type Client struct {
	c        Config
	base     *url.URL
	partSize int
	pause    time.Duration
}

// New checks the settings. It connects to nothing.
func New(c Config) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(c.Endpoint, "/"))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return nil, errors.New("the endpoint must be an address such as https://s3.example.org")
	}
	if c.Bucket == "" || strings.ContainsAny(c.Bucket, "/?#% ") {
		return nil, errors.New("the name of the bucket is missing or wrong")
	}
	if c.Prefix != "" && !strings.HasSuffix(c.Prefix, "/") {
		c.Prefix += "/"
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Client == nil {
		c.Client = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 2 * time.Minute, MaxIdleConnsPerHost: 16, IdleConnTimeout: time.Minute}}
	}
	if c.PartSize == 0 {
		c.PartSize = partSize
	}
	if c.Pause == 0 {
		c.Pause = firstPause
	}
	client := *c.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.Client = &client
	if c.VirtualHost {
		u.Host = c.Bucket + "." + u.Host
	}
	return &Client{c: c, base: u, partSize: c.PartSize, pause: c.Pause}, nil
}

// String hides the access key from logs.
func (c *Client) String() string { return c.c.Endpoint + "/" + c.c.Bucket + "/" + c.c.Prefix }

// PartSize implements target.Parter.
func (c *Client) PartSize() int64 { return int64(c.partSize) }

// Error is an answer that says no.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string { return "s3: " + e.Problem() }

// Problem implements target.Problem. The message of the store is left out: it
// can contain the access key.
func (e *Error) Problem() string {
	return strings.TrimSpace(fmt.Sprintf("the store answers %d %s", e.Status, e.Code))
}

// Is implements the errors of package target.
func (e *Error) Is(t error) bool {
	switch t {
	case target.ErrNotFound:
		return e.Status == http.StatusNotFound
	case target.ErrDenied:
		return e.Status == http.StatusForbidden
	case target.ErrUnsupported:
		return e.Status == http.StatusNotImplemented || e.Status == http.StatusMethodNotAllowed
	}
	return false
}

// Passing says whether it is worth trying again.
func (e *Error) Passing() bool {
	return e.Status >= 500 && e.Status != http.StatusNotImplemented || e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout ||
		e.Code == "SlowDown" || e.Code == "RequestTimeout" || e.Code == "BadDigest"
}

type request struct {
	method  string
	key     string // of the object, without the prefix; empty: the bucket
	query   url.Values
	header  http.Header
	body    []byte
	noRetry bool
}

// do sends a request until it gets an answer that is no passing problem. The
// caller closes the body.
func (c *Client) do(ctx context.Context, q request) (*http.Response, error) {
	var last error
	pause := c.pause
	for n := range attempts {
		if n > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(float64(pause) * (0.5 + rand.Float64()))):
			}
			pause = min(3*pause, maxPause)
		}
		resp, err := c.once(ctx, q)
		if err == nil {
			return resp, nil
		}
		last = err
		var no *Error
		if ctx.Err() != nil || q.noRetry || errors.As(err, &no) && !no.Passing() {
			return nil, err
		}
	}
	return nil, last
}

func (c *Client) once(ctx context.Context, q request) (*http.Response, error) {
	u := *c.base
	path := "/"
	if !c.c.VirtualHost {
		path += c.c.Bucket
		if q.key != "" {
			path += "/"
		}
	}
	if q.key != "" {
		path += c.c.Prefix + q.key
	}
	u.Path, u.RawPath = path, Escape(path, true)
	u.RawQuery = strings.ReplaceAll(q.query.Encode(), "+", "%20")
	r, err := http.NewRequestWithContext(ctx, q.method, u.String(), bytes.NewReader(q.body))
	if err != nil {
		return nil, err
	}
	for k, v := range q.header {
		r.Header[k] = v
	}
	hash := emptyHash
	if len(q.body) > 0 {
		sum := sha256.Sum256(q.body)
		hash = hex.EncodeToString(sum[:])
		digest := md5.Sum(q.body) //nolint:gosec
		r.Header.Set("Content-Md5", base64.StdEncoding.EncodeToString(digest[:]))
	}
	Sign(r, c.c.AccessKeyID, c.c.SecretAccessKey, c.c.Region, hash, c.c.Now())
	resp, err := c.c.Client.Do(r)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) { // without the address
			err = u.Err
		}
		return nil, fmt.Errorf("s3: %w", err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, readError(resp)
}

func readError(resp *http.Response) *Error {
	e := &Error{Status: resp.StatusCode}
	var body struct{ Code string }
	b, _ := io.ReadAll(io.LimitReader(resp.Body, errorLimit))
	if xml.Unmarshal(b, &body) == nil && len(body.Code) < 100 {
		e.Code = body.Code
	}
	return e
}

func (c *Client) exchange(ctx context.Context, q request, out any) (http.Header, error) {
	resp, err := c.do(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, listLimit))
	if err != nil {
		return nil, fmt.Errorf("s3: read answer: %w", err)
	}
	if out != nil {
		if err := xml.Unmarshal(b, out); err != nil {
			return nil, errors.New("s3: the answer cannot be read")
		}
	}
	return resp.Header, nil
}

func lockHeader(until time.Time) http.Header {
	h := http.Header{"Content-Type": {"application/octet-stream"}}
	if !until.IsZero() {
		h.Set("X-Amz-Object-Lock-Mode", compliance)
		h.Set("X-Amz-Object-Lock-Retain-Until-Date", until.UTC().Format(time.RFC3339))
	}
	return h
}

func untag(s string) string { return strings.Trim(s, `"`) }

// Put implements target.Target. It holds one part in memory. A store that got
// something else than what was sent is an error. A forgotten lock is not: see
// target.Store.
func (c *Client) Put(ctx context.Context, name string, r io.Reader, until time.Time) (target.Version, error) {
	v := target.Version{Name: name, At: c.c.Now().UTC()}
	part, more, err := c.readPart(r, nil)
	if err != nil {
		return v, err
	}
	if !more {
		h, err := c.exchange(ctx, request{method: http.MethodPut, key: name, header: lockHeader(until), body: part}, nil)
		if err != nil {
			return v, err
		}
		v.ID, v.Tag, v.Size = h.Get("X-Amz-Version-Id"), untag(h.Get("Etag")), int64(len(part))
		return v, nil
	}

	var start struct {
		UploadID string `xml:"UploadId"`
	}
	if _, err := c.exchange(ctx, request{method: http.MethodPost, key: name, query: url.Values{"uploads": {""}}, header: lockHeader(until)}, &start); err != nil {
		return v, err
	}
	if v, err = c.putParts(ctx, v, start.UploadID, part, r); err != nil {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = c.exchange(stop, request{method: http.MethodDelete, key: name, query: url.Values{"uploadId": {start.UploadID}}, noRetry: true}, nil)
		return v, err
	}
	return v, nil
}

type donePart struct {
	PartNumber int
	ETag       string
}

func (c *Client) putParts(ctx context.Context, v target.Version, upload string, part []byte, r io.Reader) (target.Version, error) {
	var done struct {
		XMLName xml.Name   `xml:"CompleteMultipartUpload"`
		Part    []donePart `xml:"Part"`
	}
	for more := true; ; {
		n := len(done.Part) + 1
		h, err := c.exchange(ctx, request{method: http.MethodPut, key: v.Name, body: part,
			query: url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {upload}}}, nil)
		if err != nil {
			return v, err
		}
		done.Part = append(done.Part, donePart{n, h.Get("Etag")})
		v.Size += int64(len(part))
		if !more {
			break
		}
		if part, more, err = c.readPart(r, part); err != nil {
			return v, err
		}
		if len(part) == 0 {
			break
		}
	}
	body, err := xml.Marshal(done)
	if err != nil {
		return v, err
	}
	var end struct {
		XMLName xml.Name
		Code    string
		ETag    string
	}
	h, err := c.exchange(ctx, request{method: http.MethodPost, key: v.Name, query: url.Values{"uploadId": {upload}}, body: body}, &end)
	if err != nil {
		return v, err
	}
	if end.XMLName.Local == "Error" { // with status 200
		return v, &Error{Status: http.StatusInternalServerError, Code: end.Code}
	}
	v.ID, v.Tag = h.Get("X-Amz-Version-Id"), untag(end.ETag)
	return v, nil
}

// readPart fills a part; more is false if the reader has ended.
func (c *Client) readPart(r io.Reader, buf []byte) (_ []byte, more bool, err error) {
	buf = buf[:0]
	for len(buf) < c.partSize {
		if len(buf) == cap(buf) {
			buf = slices.Grow(buf, min(max(cap(buf), 64<<10), c.partSize-len(buf)))
		}
		n, err := r.Read(buf[len(buf):min(cap(buf), c.partSize)])
		buf = buf[:len(buf)+n]
		if errors.Is(err, io.EOF) {
			return buf, false, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
	return buf, true, nil
}

// Get implements target.Target. If the connection breaks, it goes on where it
// was.
func (c *Client) Get(ctx context.Context, name, version string) (io.ReadCloser, error) {
	b := &body{c: c, ctx: ctx, name: name, version: version}
	if err := b.open(); err != nil {
		return nil, err
	}
	return b, nil
}

type body struct {
	c             *Client
	ctx           context.Context // of Get: reads belong to it
	name, version string
	in            io.ReadCloser
	at            int64
	broken        int
}

func (b *body) open() error {
	q := request{method: http.MethodGet, key: b.name, header: http.Header{}}
	if b.version != "" {
		q.query = url.Values{"versionId": {b.version}}
	}
	if b.at > 0 {
		q.header.Set("Range", fmt.Sprintf("bytes=%d-", b.at))
	}
	resp, err := b.c.do(b.ctx, q)
	if err != nil {
		return err
	}
	if b.at > 0 && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		return errors.New("s3: the store cannot continue a download")
	}
	if b.version == "" { // stay with it, also after a break
		b.version = resp.Header.Get("X-Amz-Version-Id")
	}
	b.in = resp.Body
	return nil
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.in.Read(p)
	b.at += int64(n)
	if err == nil || errors.Is(err, io.EOF) || b.ctx.Err() != nil {
		return n, err
	}
	if b.broken++; b.broken >= attempts {
		return n, fmt.Errorf("s3: %w", err)
	}
	_ = b.in.Close()
	return n, b.open()
}

func (b *body) Close() error { return b.in.Close() }

type listed struct {
	Key          string
	VersionID    string `xml:"VersionId"`
	LastModified time.Time
	ETag         string
	Size         int64
}

// List implements target.Target. Without the right to list versions it lists
// what is visible.
func (c *Client) List(ctx context.Context, prefix string, fn func(target.Version) error) error {
	called := false
	err := c.listVersions(ctx, prefix, func(v target.Version) error { called = true; return fn(v) })
	if errors.Is(err, target.ErrUnsupported) && !called { // not an error of fn
		return c.listVisible(ctx, prefix, fn)
	}
	return err
}

func (c *Client) version(l listed, hidden bool) target.Version {
	id := l.VersionID
	if id == "null" { // from before versioning
		id = ""
	}
	return target.Version{Name: strings.TrimPrefix(l.Key, c.c.Prefix), ID: id, Size: l.Size, Tag: untag(l.ETag), At: l.LastModified.UTC(), Hidden: hidden}
}

// Folders lists the folders below the prefix of the client whose names start
// with start, also if everything in them is hidden.
func (c *Client) Folders(ctx context.Context, start string) (names []string, err error) {
	var page struct {
		IsTruncated    bool
		CommonPrefixes []struct{ Prefix string }
	}
	q := url.Values{"versions": {""}, "delimiter": {"/"}, "prefix": {c.c.Prefix + start}}
	if _, err := c.exchange(ctx, request{method: http.MethodGet, query: q}, &page); err != nil {
		return nil, err
	}
	if page.IsTruncated {
		return nil, errors.New("s3: there are too many folders")
	}
	for _, p := range page.CommonPrefixes {
		names = append(names, p.Prefix)
	}
	return names, nil
}

func (c *Client) listVersions(ctx context.Context, prefix string, fn func(target.Version) error) error {
	var group []target.Version // versions of one name, newest first
	flush := func() error {
		// The order of the store is not enough: markers come separately.
		slices.Reverse(group)
		slices.SortStableFunc(group, func(a, b target.Version) int { return a.At.Compare(b.At) })
		for _, v := range group {
			if err := fn(v); err != nil {
				return err
			}
		}
		group = group[:0]
		return nil
	}
	q := url.Values{"versions": {""}, "prefix": {c.c.Prefix + prefix}}
	for {
		var page struct {
			Entries             []entry `xml:",any"`
			IsTruncated         bool
			NextKeyMarker       string
			NextVersionIDMarker string `xml:"NextVersionIdMarker"`
		}
		if _, err := c.exchange(ctx, request{method: http.MethodGet, query: q}, &page); err != nil {
			return err
		}
		var found []target.Version
		for _, e := range page.Entries {
			if e.XMLName.Local == "Version" || e.XMLName.Local == "DeleteMarker" {
				found = append(found, c.version(e.listed, e.XMLName.Local == "DeleteMarker"))
			}
		}
		slices.SortStableFunc(found, func(a, b target.Version) int { return strings.Compare(a.Name, b.Name) })
		for _, v := range found {
			if len(group) > 0 && group[0].Name != v.Name {
				if err := flush(); err != nil {
					return err
				}
			}
			group = append(group, v)
		}
		if !page.IsTruncated {
			return flush()
		}
		if page.NextKeyMarker == "" {
			return errors.New("s3: the list has no end")
		}
		q.Set("key-marker", page.NextKeyMarker)
		q.Set("version-id-marker", page.NextVersionIDMarker)
	}
}

type entry struct {
	XMLName xml.Name
	listed
}

func (c *Client) listVisible(ctx context.Context, prefix string, fn func(target.Version) error) error {
	q := url.Values{"list-type": {"2"}, "prefix": {c.c.Prefix + prefix}}
	for {
		var page struct {
			Contents              []listed
			IsTruncated           bool
			NextContinuationToken string
		}
		if _, err := c.exchange(ctx, request{method: http.MethodGet, query: q}, &page); err != nil {
			return err
		}
		for _, l := range page.Contents {
			if err := fn(c.version(l, false)); err != nil {
				return err
			}
		}
		if !page.IsTruncated {
			return nil
		}
		if page.NextContinuationToken == "" {
			return errors.New("s3: the list has no end")
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

type retention struct {
	XMLName         xml.Name `xml:"Retention"`
	Mode            string
	RetainUntilDate string
}

func (c *Client) retain(ctx context.Context, name, version, mode string, until time.Time, bypass bool) error {
	b, err := xml.Marshal(retention{Mode: mode, RetainUntilDate: until.UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	h := http.Header{}
	if bypass {
		h.Set("X-Amz-Bypass-Governance-Retention", "true")
	}
	_, err = c.exchange(ctx, request{method: http.MethodPut, key: name, query: versioned("retention", version), header: h, body: b}, nil)
	return err
}

func versioned(what, version string) url.Values {
	q := url.Values{what: {""}}
	if version != "" {
		q.Set("versionId", version)
	}
	return q
}

// Lock implements target.Target.
func (c *Client) Lock(ctx context.Context, name, version string, until time.Time) error {
	return c.retain(ctx, name, version, compliance, until, false)
}

// Locked implements target.Target. A lock in governance mode is none: some
// people can remove it.
func (c *Client) Locked(ctx context.Context, name, version string) (time.Time, error) {
	var r retention
	if _, err := c.exchange(ctx, request{method: http.MethodGet, key: name, query: versioned("retention", version)}, &r); err != nil {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339, r.RetainUntilDate)
	if err != nil || r.Mode != compliance {
		return time.Time{}, nil
	}
	return at.UTC(), nil
}

// Hide implements target.Target. It never names a version, so the store sets a
// marker and deletes nothing.
func (c *Client) Hide(ctx context.Context, name string) error {
	_, err := c.exchange(ctx, request{method: http.MethodDelete, key: name}, nil)
	return err
}

// DeleteVersion implements target.Breaker, for the probe only.
func (c *Client) DeleteVersion(ctx context.Context, name, version string) error {
	_, err := c.exchange(ctx, request{method: http.MethodDelete, key: name, query: url.Values{"versionId": {version}},
		header: http.Header{"X-Amz-Bypass-Governance-Retention": {"true"}}}, nil)
	return err
}

// Weaken implements target.Breaker, for the probe only.
func (c *Client) Weaken(ctx context.Context, name, version string, until time.Time) error {
	return c.retain(ctx, name, version, governance, until, true)
}
