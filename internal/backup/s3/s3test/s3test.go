// Package s3test is a small object store for tests: one bucket with versions
// and Object Lock, behaving like the stores that were tried by hand. It can also
// lie, break off and answer slowly, and tests can change what it holds like
// somebody with access to its disks.
package s3test

import (
	"bytes"
	"crypto/md5" //nolint:gosec // S3 asks for it as a checksum
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aktenfuchs/internal/backup/s3"
)

// Access of the test store. The second key may only read.
const (
	Bucket       = "backup"
	Region       = "test-1"
	AccessKey    = "TESTACCESSKEY"
	Secret       = "test/secret+key"
	ReadKey      = "TESTREADKEY"
	ReadSecret   = "test/read+key"
	timeLayout   = "2006-01-02T15:04:05.000Z"
	minimumPart  = 5 << 20
	compliance   = "COMPLIANCE"
	governance   = "GOVERNANCE"
	denied       = "AccessDenied"
	maximumRead  = 256 << 20
	objectHeader = "X-Amz-Object-Lock-"
)

// Lie is something a store does although it should not. Lies can be added up.
type Lie int

// Lies.
const (
	DeletesLocked   Lie = 1 << iota // deletes locked versions, with status 204
	SaysNoButDoes                   // the same, with status 403
	Shortens                        // accepts an earlier end of a lock
	Weakens                         // accepts governance mode instead of compliance
	OverwritesOld                   // has no versions: new content replaces the old
	RefusesLock                     // no Object Lock at all
	IgnoresLock                     // takes the header and forgets it
	RefusesLonger                   // locks cannot be made longer
	SaysLonger                      // says yes to a longer lock and keeps the old end
	RefusesVersion                  // cannot list versions
	ForgetsPartLock                 // forgets the lock of an upload in parts, as Ceph does
	Forgets                         // keeps only size and checksum of the content
)

// Version is a stored version.
type Version struct {
	Name   string
	ID     string
	Body   []byte
	Size   int64
	SHA256 string
	ETag   string
	At     time.Time
	Marker bool
	Mode   string
	Until  time.Time
}

// Server is the store.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	versions map[string][]*Version // the last one is current
	uploads  map[string]*upload
	next     int
	config   map[string][]byte // lifecycle, policy
	lies     Lie
	clock    func() time.Time
	page     int
	fault    func(*http.Request) int
	cut      int // breaks off the next downloads after this many bytes
	cuts     int
	puts     []string
	send     func() // the rest of the current answer, without the mutex
	unlocked bool   // versioning or lock are switched off
}

type upload struct {
	name   string
	header http.Header
	parts  map[int][]byte
}

// New starts a store that ends with the test.
func New(t testing.TB) *Server {
	s := &Server{versions: map[string][]*Version{}, uploads: map[string]*upload{}, config: map[string][]byte{}, clock: time.Now, page: 1000}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// Config is what a client needs.
func (s *Server) Config(prefix string) s3.Config {
	return s3.Config{Endpoint: s.URL, Region: Region, Bucket: Bucket, Prefix: prefix, AccessKeyID: AccessKey, SecretAccessKey: Secret, Client: s.Client()}
}

func (s *Server) lock(fn func()) { s.mu.Lock(); defer s.mu.Unlock(); fn() }

// Lie changes how the store behaves.
func (s *Server) Lie(l Lie) { s.lock(func() { s.lies = l }) }

// SetClock changes the clock of the store.
func (s *Server) SetClock(now func() time.Time) { s.lock(func() { s.clock = now }) }

// SetPage sets how many entries a list has at most.
func (s *Server) SetPage(n int) { s.lock(func() { s.page = n }) }

// Fail calls fn before each request; a result other than 0 is the answer.
func (s *Server) Fail(fn func(*http.Request) int) { s.lock(func() { s.fault = fn }) }

// Cut breaks off the next n downloads after some bytes.
func (s *Server) Cut(after, n int) { s.lock(func() { s.cut, s.cuts = after, n }) }

// SwitchOff ends versioning and Object Lock of the bucket.
func (s *Server) SwitchOff() { s.lock(func() { s.unlocked = true }) }

// Configure sets lifecycle or policy; nil removes it.
func (s *Server) Configure(name string, body []byte) {
	s.lock(func() {
		if delete(s.config, name); body != nil {
			s.config[name] = body
		}
	})
}

// Configured returns lifecycle or policy.
func (s *Server) Configured(name string) (b string) {
	s.lock(func() { b = string(s.config[name]) })
	return b
}

// Puts returns the names that were stored since the last call.
func (s *Server) Puts() (names []string) {
	s.lock(func() { names, s.puts = s.puts, nil })
	return names
}

// All returns copies of all versions, by name and age.
func (s *Server) All() (all []Version) {
	s.lock(func() {
		for _, name := range s.names() {
			for _, v := range s.versions[name] {
				all = append(all, *v)
			}
		}
	})
	return all
}

// Names returns the visible names below a prefix.
func (s *Server) Names(prefix string) (names []string) {
	s.lock(func() {
		for _, n := range s.names() {
			if list := s.versions[n]; strings.HasPrefix(n, prefix) && !list[len(list)-1].Marker {
				names = append(names, n)
			}
		}
	})
	return names
}

// Change does what nobody can do through the interface: it changes the content
// of every version of a name. fn gets a copy; nil removes the name.
func (s *Server) Change(name string, fn func([]byte) []byte) {
	s.lock(func() {
		var left []*Version
		for _, v := range s.versions[name] {
			c := *v
			if !c.Marker {
				if c.Body = fn(bytes.Clone(v.Body)); c.Body == nil {
					continue
				}
				c.Size = int64(len(c.Body))
			}
			left = append(left, &c)
		}
		if delete(s.versions, name); len(left) > 0 {
			s.versions[name] = left
		}
	})
}

// Relock does what nobody can do through the interface: it changes the lock of
// every version of a name. The zero time removes it.
func (s *Server) Relock(name string, until time.Time) {
	s.lock(func() {
		for _, v := range s.versions[name] {
			if v.Mode, v.Until = compliance, until; until.IsZero() {
				v.Mode = ""
			}
		}
	})
}

// Save returns the state of the store, to go back to it.
func (s *Server) Save() (restore func()) {
	saved := map[string][]*Version{}
	s.lock(func() {
		for n, list := range s.versions {
			for _, v := range list {
				c := *v
				saved[n] = append(saved[n], &c)
			}
		}
	})
	return func() {
		s.lock(func() {
			s.versions = map[string][]*Version{}
			for n, list := range saved {
				for _, v := range list {
					c := *v
					s.versions[n] = append(s.versions[n], &c)
				}
			}
		})
	}
}

// Expire does what the cleanup rule of a bucket does: it deletes versions that
// were hidden or covered for some days, unless they are locked.
func (s *Server) Expire(days int) {
	s.lock(func() {
		now := s.clock()
		for n, list := range s.versions {
			var left []*Version
			for i, v := range list {
				if i < len(list)-1 && !now.Before(list[i+1].At.AddDate(0, 0, days)) && !now.Before(v.Until) {
					continue
				}
				left = append(left, v)
			}
			if len(left) == 1 && left[0].Marker {
				left = nil
			}
			if delete(s.versions, n); len(left) > 0 {
				s.versions[n] = left
			}
		}
	})
}

func (s *Server) names() []string {
	names := make([]string, 0, len(s.versions))
	for n := range s.versions {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

type answer struct {
	XMLName xml.Name `xml:"Error"`
	Code    string
	Message string
	Status  int `xml:"-"`
}

func (a *answer) Error() string { return a.Code }

func no(status int, code string) *answer {
	return &answer{Status: status, Code: code, Message: "with " + AccessKey + ", which must not be shown"}
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maximumRead))
	if err != nil {
		return
	}
	s.mu.Lock()
	fault := s.fault
	s.mu.Unlock()
	if fault != nil {
		if status := fault(r); status != 0 {
			w.WriteHeader(status)
			return
		}
	}
	s.mu.Lock()
	err = s.serve(w, r, body)
	send := s.send
	s.send = nil
	s.mu.Unlock()
	if send != nil {
		send() // somebody may store something while reading this
	}
	if err != nil {
		var a *answer
		if !errors.As(err, &a) {
			a = no(http.StatusInternalServerError, "InternalError")
		}
		writeXML(w, a.Status, a)
	}
}

func writeXML(w http.ResponseWriter, status int, v any) {
	b, _ := xml.Marshal(v)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write(append([]byte(xml.Header), b...))
}

// allowed checks the signature by making it again, and the checksums.
func (s *Server) allowed(r *http.Request, body []byte) error {
	auth := r.Header.Get("Authorization")
	id, secret := AccessKey, Secret
	if strings.Contains(auth, "Credential="+ReadKey+"/") {
		if id, secret = ReadKey, ReadSecret; r.Method != http.MethodGet && r.Method != http.MethodHead {
			return no(http.StatusForbidden, denied)
		}
	}
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		return no(http.StatusForbidden, denied)
	}
	sum := sha256.Sum256(body)
	again := r.Clone(r.Context())
	again.Header.Del("Authorization")
	s3.Sign(again, id, secret, Region, hex.EncodeToString(sum[:]), at)
	if again.Header.Get("Authorization") != auth {
		return no(http.StatusForbidden, "SignatureDoesNotMatch")
	}
	digest := md5.Sum(body) //nolint:gosec
	if h := r.Header.Get("Content-Md5"); len(body) > 0 && h != base64.StdEncoding.EncodeToString(digest[:]) {
		return no(http.StatusBadRequest, "BadDigest")
	}
	return nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, body []byte) error {
	if err := s.allowed(r, body); err != nil {
		return err
	}
	bucket, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != Bucket {
		return no(http.StatusNotFound, "NoSuchBucket")
	}
	q := r.URL.Query()
	if name == "" {
		return s.serveBucket(w, r.Method, q, body)
	}
	switch {
	case q.Has("uploads") && r.Method == http.MethodPost:
		if _, err := s.lockOf(r.Header); err != nil {
			return err
		}
		s.next++
		id := "upload " + strconv.Itoa(s.next)
		s.uploads[id] = &upload{name: name, header: r.Header.Clone(), parts: map[int][]byte{}}
		writeXML(w, http.StatusOK, struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			UploadID string   `xml:"UploadId"`
		}{UploadID: id})
	case q.Has("uploadId"):
		return s.serveUpload(w, r.Method, name, q, body)
	case q.Has("retention"):
		return s.serveRetention(w, r, name, q.Get("versionId"), body)
	case r.Method == http.MethodPut:
		v, err := s.put(name, r.Header, body)
		if err != nil {
			return err
		}
		w.Header().Set("X-Amz-Version-Id", v.ID)
		w.Header().Set("Etag", `"`+v.ETag+`"`)
	case r.Method == http.MethodDelete:
		return s.remove(w, r, name, q)
	case r.Method == http.MethodGet:
		return s.get(w, r, name, q.Get("versionId"))
	default:
		return no(http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
	return nil
}

func (s *Server) lockOf(h http.Header) (Version, error) {
	v := Version{Mode: h.Get(objectHeader + "Mode")}
	if v.Mode == "" {
		return v, nil
	}
	if s.lies&(RefusesLock|OverwritesOld) != 0 || s.unlocked {
		return v, no(http.StatusBadRequest, "InvalidRequest")
	}
	until, err := time.Parse(time.RFC3339, h.Get(objectHeader+"Retain-Until-Date"))
	if err != nil || !until.After(s.clock()) {
		return v, no(http.StatusBadRequest, "InvalidArgument")
	}
	if v.Until = until; s.lies&IgnoresLock != 0 {
		return Version{}, nil
	}
	return v, nil
}

func (s *Server) put(name string, h http.Header, body []byte) (*Version, error) {
	v, err := s.lockOf(h)
	if err != nil {
		return nil, err
	}
	s.next++
	sum, digest := sha256.Sum256(body), md5.Sum(body) //nolint:gosec
	v.Name, v.Size, v.At, v.ID = name, int64(len(body)), s.clock().UTC(), fmt.Sprintf("v%06d", s.next)
	v.SHA256, v.ETag = hex.EncodeToString(sum[:]), hex.EncodeToString(digest[:])
	if s.lies&Forgets == 0 || len(body) < 64<<10 {
		v.Body = bytes.Clone(body)
	}
	if s.lies&OverwritesOld != 0 || s.unlocked {
		v.ID = ""
		s.versions[name] = nil
	}
	s.versions[name] = append(s.versions[name], &v)
	s.puts = append(s.puts, name)
	return &v, nil
}

func (s *Server) serveUpload(w http.ResponseWriter, method, name string, q url.Values, body []byte) error {
	u := s.uploads[q.Get("uploadId")]
	if u == nil || u.name != name {
		return no(http.StatusNotFound, "NoSuchUpload")
	}
	switch method {
	case http.MethodDelete:
		delete(s.uploads, q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPut:
		n, err := strconv.Atoi(q.Get("partNumber"))
		if err != nil || n < 1 || n > 10000 {
			return no(http.StatusBadRequest, "InvalidArgument")
		}
		u.parts[n] = body
		digest := md5.Sum(body) //nolint:gosec
		w.Header().Set("Etag", `"`+hex.EncodeToString(digest[:])+`"`)
	case http.MethodPost:
		var end struct {
			Part []struct {
				PartNumber int
				ETag       string
			}
		}
		if xml.Unmarshal(body, &end) != nil || len(end.Part) != len(u.parts) {
			return no(http.StatusBadRequest, "InvalidPart")
		}
		var all []byte
		digests := md5.New() //nolint:gosec
		for i, p := range end.Part {
			b, ok := u.parts[p.PartNumber]
			digest := md5.Sum(b) //nolint:gosec
			if !ok || p.ETag != `"`+hex.EncodeToString(digest[:])+`"` || p.PartNumber != i+1 {
				return no(http.StatusBadRequest, "InvalidPart")
			}
			if len(b) < minimumPart && i < len(end.Part)-1 {
				return no(http.StatusBadRequest, "EntityTooSmall")
			}
			digests.Write(digest[:])
			all = append(all, b...)
		}
		if s.lies&ForgetsPartLock != 0 {
			u.header = nil
		}
		v, err := s.put(name, u.header, all)
		if err != nil {
			return err
		}
		v.ETag = fmt.Sprintf("%x-%d", digests.Sum(nil), len(end.Part))
		delete(s.uploads, q.Get("uploadId"))
		w.Header().Set("X-Amz-Version-Id", v.ID)
		writeXML(w, http.StatusOK, struct {
			XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
			ETag    string
		}{ETag: `"` + v.ETag + `"`})
	}
	return nil
}

// Uploads returns the number of uploads in parts that nobody has finished.
func (s *Server) Uploads() (n int) {
	s.lock(func() { n = len(s.uploads) })
	return n
}

func (s *Server) find(name, version string) (*Version, error) {
	list := s.versions[name]
	if version == "" {
		if len(list) == 0 || list[len(list)-1].Marker {
			return nil, no(http.StatusNotFound, "NoSuchKey")
		}
		return list[len(list)-1], nil
	}
	i := slices.IndexFunc(list, func(v *Version) bool { return v.ID == version })
	if i < 0 {
		return nil, no(http.StatusNotFound, "NoSuchVersion")
	}
	return list[i], nil
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, name, version string) error {
	v, err := s.find(name, version)
	if err != nil {
		return err
	}
	if v.Marker {
		return no(http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
	from := 0
	if h := r.Header.Get("Range"); h != "" {
		if _, err := fmt.Sscanf(h, "bytes=%d-", &from); err != nil || from >= len(v.Body) {
			return no(http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
		}
	}
	w.Header().Set("X-Amz-Version-Id", v.ID)
	w.Header().Set("Etag", `"`+v.ETag+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(v.Body)-from))
	b, cut := v.Body[from:], -1
	if s.cuts > 0 && len(b) > s.cut {
		s.cuts--
		cut = s.cut
	}
	s.send = func() {
		if from > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		if cut >= 0 {
			_, _ = w.Write(b[:cut])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(b)
	}
	return nil
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request, name string, q url.Values) error {
	list := s.versions[name]
	if !q.Has("versionId") {
		if s.lies&OverwritesOld != 0 || s.unlocked {
			delete(s.versions, name)
		} else {
			s.next++
			s.versions[name] = append(list, &Version{Name: name, ID: fmt.Sprintf("v%06d", s.next), Marker: true, At: s.clock().UTC()})
			w.Header().Set("X-Amz-Delete-Marker", "true")
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	v, err := s.find(name, q.Get("versionId"))
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return nil //nolint:nilerr // deleting nothing works
	}
	bypass := v.Mode == governance && r.Header.Get("X-Amz-Bypass-Governance-Retention") == "true"
	locked := v.Until.After(s.clock()) && !bypass
	if locked && s.lies&(DeletesLocked|SaysNoButDoes) == 0 {
		return no(http.StatusForbidden, denied)
	}
	if s.versions[name] = slices.DeleteFunc(list, func(o *Version) bool { return o == v }); len(s.versions[name]) == 0 {
		delete(s.versions, name)
	}
	if locked && s.lies&SaysNoButDoes != 0 {
		return no(http.StatusForbidden, denied)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type retention struct {
	XMLName         xml.Name `xml:"Retention"`
	Mode            string
	RetainUntilDate string
}

func (s *Server) serveRetention(w http.ResponseWriter, r *http.Request, name, version string, body []byte) error {
	v, err := s.find(name, version)
	if err != nil {
		return err
	}
	if r.Method == http.MethodGet {
		if v.Mode == "" {
			return no(http.StatusNotFound, "NoSuchObjectLockConfiguration")
		}
		writeXML(w, http.StatusOK, retention{Mode: v.Mode, RetainUntilDate: v.Until.Format(timeLayout)})
		return nil
	}
	var want retention
	if err := xml.Unmarshal(body, &want); err != nil {
		return no(http.StatusBadRequest, "MalformedXML")
	}
	until, err := time.Parse(time.RFC3339, want.RetainUntilDate)
	if err != nil {
		return no(http.StatusBadRequest, "MalformedXML")
	}
	strict := v.Mode == compliance && v.Until.After(s.clock())
	switch {
	case strict && until.Before(v.Until) && s.lies&Shortens == 0,
		strict && want.Mode != compliance && s.lies&Weakens == 0,
		until.After(v.Until) && s.lies&RefusesLonger != 0:
		return no(http.StatusForbidden, denied)
	case until.After(v.Until) && s.lies&SaysLonger != 0:
		return nil
	}
	v.Mode, v.Until = want.Mode, until
	return nil
}

func (s *Server) serveBucket(w http.ResponseWriter, method string, q url.Values, body []byte) error {
	for _, name := range []string{"lifecycle", "policy"} {
		if !q.Has(name) {
			continue
		}
		if method == http.MethodPut {
			s.config[name] = body
			return nil
		}
		b, ok := s.config[name]
		if !ok {
			return no(http.StatusNotFound, "NoSuchConfiguration")
		}
		_, _ = w.Write(b)
		return nil
	}
	on := "Enabled"
	if s.unlocked {
		on = ""
	}
	switch {
	case method != http.MethodGet: // DeleteBucket above all: no test may ever need it
		return no(http.StatusTeapot, "NobodyShouldAskForThis")
	case q.Has("versioning"):
		writeXML(w, http.StatusOK, struct {
			XMLName xml.Name `xml:"VersioningConfiguration"`
			Status  string   `xml:",omitempty"`
		}{Status: on})
	case q.Has("object-lock"):
		if s.lies&(RefusesLock|OverwritesOld) != 0 || s.unlocked {
			return no(http.StatusNotFound, "ObjectLockConfigurationNotFoundError")
		}
		writeXML(w, http.StatusOK, struct {
			XMLName           xml.Name `xml:"ObjectLockConfiguration"`
			ObjectLockEnabled string
		}{ObjectLockEnabled: on})
	case q.Has("versions"):
		if s.lies&RefusesVersion != 0 {
			return no(http.StatusNotImplemented, "NotImplemented")
		}
		s.list(w, q, true)
	default:
		s.list(w, q, false)
	}
	return nil
}

type item struct {
	XMLName      xml.Name
	Key          string
	VersionID    string `xml:"VersionId,omitempty"`
	IsLatest     bool
	LastModified string
	ETag         string `xml:",omitempty"`
	Size         int64
}

func (s *Server) list(w http.ResponseWriter, q url.Values, versions bool) {
	type folder struct{ Prefix string }
	var all []item
	var folders []folder
	for _, name := range s.names() {
		if !strings.HasPrefix(name, q.Get("prefix")) {
			continue
		}
		if d := q.Get("delimiter"); d != "" {
			if head, _, ok := strings.Cut(name[len(q.Get("prefix")):], d); ok {
				if f := (folder{q.Get("prefix") + head + d}); !slices.Contains(folders, f) {
					folders = append(folders, f)
				}
				continue
			}
		}
		list := s.versions[name]
		for i, v := range slices.Backward(list) { // newest first, as S3 does
			it := item{XMLName: xml.Name{Local: "Version"}, Key: name, VersionID: v.ID, IsLatest: i == len(list)-1,
				LastModified: v.At.Format(timeLayout), ETag: `"` + v.ETag + `"`, Size: v.Size}
			if v.Marker {
				it.XMLName.Local, it.ETag = "DeleteMarker", ""
			}
			if v.ID == "" {
				it.VersionID = "null"
			}
			if !versions {
				if v.Marker || !it.IsLatest {
					break
				}
				it.XMLName.Local = "Contents"
			}
			all = append(all, it)
		}
	}
	from := 0
	if versions {
		if key := q.Get("key-marker"); key != "" {
			from = 1 + slices.IndexFunc(all, func(i item) bool { return i.Key == key && i.VersionID == q.Get("version-id-marker") })
		}
	} else if token := q.Get("continuation-token"); token != "" {
		from, _ = strconv.Atoi(token)
	}
	page := struct {
		XMLName               xml.Name `xml:"ListResult"`
		IsTruncated           bool
		NextKeyMarker         string `xml:",omitempty"`
		NextVersionIDMarker   string `xml:"NextVersionIdMarker,omitempty"`
		NextContinuationToken string `xml:",omitempty"`
		Items                 []item
		CommonPrefixes        []folder
	}{CommonPrefixes: folders}
	end := min(from+s.page, len(all))
	if page.Items = all[from:end]; end < len(all) {
		page.IsTruncated = true
		if last := all[end-1]; versions {
			page.NextKeyMarker, page.NextVersionIDMarker = last.Key, last.VersionID
		} else {
			page.NextContinuationToken = strconv.Itoa(end)
		}
	}
	writeXML(w, http.StatusOK, page)
}
