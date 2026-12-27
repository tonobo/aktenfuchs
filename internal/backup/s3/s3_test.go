package s3_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/backup/s3"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/backup/target"
)

// The examples of the documentation of Signature Version 4.
func TestSignature(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, rng, want string }{
		{"/test.txt", "bytes=0-9", "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		{"/?lifecycle", "", "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		{"/?max-keys=2&prefix=J", "", "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	} {
		r, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com"+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.rng != "" {
			r.Header.Set("Range", c.rng)
		}
		s3.Sign(r, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1",
			"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
		if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+c.want) {
			t.Errorf("%s: %s", c.path, got)
		}
	}
}

func client(t *testing.T, c s3.Config) *s3.Client {
	t.Helper()
	cl, err := s3.New(c)
	if err != nil {
		t.Fatal(err)
	}
	cl.Quick()
	return cl
}

func read(t *testing.T, c target.Target, name, version string) ([]byte, error) {
	t.Helper()
	in, err := c.Get(t.Context(), name, version)
	if err != nil {
		return nil, err
	}
	defer func() { _ = in.Close() }()
	return io.ReadAll(in)
}

func list(t *testing.T, c target.Target, prefix string) (all []target.Version) {
	t.Helper()
	if err := c.List(t.Context(), prefix, func(v target.Version) error { all = append(all, v); return nil }); err != nil {
		t.Fatal(err)
	}
	return all
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{byte(n)}).Read(b)
	return b
}

// suite runs against the stand-in and, if the environment names one, a real
// store.
func suite(t *testing.T, c s3.Config) {
	cl := client(t, c)
	until := time.Now().Add(3 * time.Minute).UTC().Truncate(time.Second)

	for _, n := range []int{0, 1, 16<<20 - 1, 16 << 20, 16<<20 + 1, 40 << 20} {
		name, want := fmt.Sprintf("objects/größe %d+(1)&=%%", n), random(n)
		v, _, err := target.Store(t.Context(), cl, name, bytes.NewReader(want), until)
		if err != nil {
			t.Fatalf("%d bytes: %v", n, err)
		}
		if v.Size != int64(n) || v.Tag == "" || v.ID == "" {
			t.Errorf("%d bytes: %+v", n, v)
		}
		if got, err := read(t, cl, name, v.ID); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%d bytes do not come back: %v", n, err)
		}
		if at, err := cl.Locked(t.Context(), name, v.ID); err != nil || !at.Equal(until) {
			t.Errorf("%d bytes are locked until %v instead of %v: %v", n, at, until, err)
		}
	}
	if got := list(t, cl, "objects/"); len(got) != 6 {
		t.Errorf("listed %d objects", len(got))
	}

	// Old versions come first, and stay behind a marker.
	first, err := cl.Put(t.Context(), "versions/a", strings.NewReader("1"), until)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // stores have times of a second
	if _, err := cl.Put(t.Context(), "versions/a", strings.NewReader("2"), until); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := cl.Hide(t.Context(), "versions/a"); err != nil {
		t.Fatal(err)
	}
	all := list(t, cl, "versions/")
	if len(all) != 3 || all[0].ID != first.ID || all[0].Hidden || !all[2].Hidden || all[0].Tag != first.Tag {
		t.Errorf("versions: %+v", all)
	}
	if _, err := read(t, cl, "versions/a", ""); !errors.Is(err, target.ErrNotFound) {
		t.Errorf("a hidden object: %v", err)
	}
	if got, err := read(t, cl, "versions/a", first.ID); err != nil || string(got) != "1" {
		t.Errorf("the first version: %q, %v", got, err)
	}

	r := target.Probe(t.Context(), cl, "test/", time.Now())
	if !r.Works || !r.Locks || !r.Holds || !r.Extends {
		t.Errorf("the probe says %+v", r)
	}
}

func TestStandIn(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	s.SetPage(2)
	suite(t, s.Config("fuchs/1"))
	if s.Uploads() != 0 {
		t.Error("uploads were left behind")
	}
}

// Some stores forget the lock of an upload in parts, and say nothing.
func TestPartsAreLockedAnyway(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	s.Lie(s3test.ForgetsPartLock)
	suite(t, s.Config("fuchs/1"))

	// If the lock cannot be set later either, that is an error and no backup.
	until := time.Now().Add(time.Hour)
	for _, lie := range []s3test.Lie{s3test.RefusesLonger, s3test.SaysLonger} {
		s.Lie(s3test.ForgetsPartLock | lie)
		cl := client(t, s.Config("fuchs/2"))
		v, at, err := target.Store(t.Context(), cl, "objects/a", bytes.NewReader(random(17<<20)), until)
		var le *target.LockError
		if !errors.As(err, &le) || v.ID == "" || !at.IsZero() {
			t.Errorf("lie %b: an upload in parts without a lock passes: %+v, %v, %v", lie, v, at, err)
		}
		r := target.Probe(t.Context(), cl, "test/", time.Now())
		if r.Holds || r.Findings[len(r.Findings)-1].What != target.FindParts {
			t.Errorf("lie %b: the probe finds nothing: %+v", lie, r)
		}
	}
}

// TestRealStore needs a bucket with Object Lock:
//
//	BACKUP_TEST_S3_ENDPOINT, _REGION, _BUCKET, _ACCESS_KEY, _SECRET_KEY
//
// It writes about 100 MB below a prefix of its own and locks it for some minutes.
func TestRealStore(t *testing.T) {
	const env = "BACKUP_TEST_S3_"
	if os.Getenv(env+"ENDPOINT") == "" {
		t.Skip(env + "ENDPOINT is not set")
	}
	suite(t, s3.Config{Endpoint: os.Getenv(env + "ENDPOINT"), Region: os.Getenv(env + "REGION"), Bucket: os.Getenv(env + "BUCKET"),
		AccessKeyID: os.Getenv(env + "ACCESS_KEY"), SecretAccessKey: os.Getenv(env + "SECRET_KEY"), Prefix: fmt.Sprintf("aktenfuchs-test-%d/", time.Now().UnixNano())})
}

func TestProblemsPass(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	cl := client(t, s.Config(""))
	var n atomic.Int32
	s.Fail(func(*http.Request) int { return []int{503, 500, 429, 0}[n.Add(1)%4] })
	want := random(20 << 20)
	v, err := cl.Put(t.Context(), "objects/a", bytes.NewReader(want), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s.Fail(nil)
	s.Cut(3<<20, 4) // each time after 3 MB
	if got, err := read(t, cl, "objects/a", v.ID); err != nil || !bytes.Equal(got, want) {
		t.Errorf("a download with breaks: %d bytes, %v", len(got), err)
	}

	s.Fail(func(*http.Request) int { return 403 })
	n.Store(0)
	_, err = cl.Put(t.Context(), "objects/b", strings.NewReader("x"), time.Time{})
	if !errors.Is(err, target.ErrDenied) {
		t.Errorf("a refusal: %v", err)
	}
	s.Fail(nil)

	// A reader that breaks leaves no unfinished upload.
	bad := io.MultiReader(bytes.NewReader(want), badReader{})
	if _, err := cl.Put(t.Context(), "objects/c", bad, time.Time{}); !errors.Is(err, errBad) {
		t.Errorf("a broken reader: %v", err)
	}
	if s.Uploads() != 0 || slices.Contains(s.Names(""), "objects/c") {
		t.Error("half an object was stored")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cl.Put(ctx, "objects/d", strings.NewReader("x"), time.Time{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled upload: %v", err)
	}
}

var errBad = errors.New("the disk is broken")

type badReader struct{}

func (badReader) Read([]byte) (int, error) { return 0, errBad }

// Errors go to logs and to the database, so they must not have what the store
// says about the access key.
func TestErrorsHideTheKey(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	c := s.Config("")
	c.SecretAccessKey = "wrong-secret"
	cl := client(t, c)
	_, err := cl.Put(t.Context(), "a", strings.NewReader("x"), time.Time{})
	if err == nil {
		t.Fatal("a wrong key works")
	}
	c.Endpoint = "http://127.0.0.1:1"
	_, down := client(t, c).Put(t.Context(), "a", strings.NewReader("x"), time.Time{})
	for _, text := range []string{err.Error(), target.Explain(err), fmt.Sprintf("%+v %v", cl, cl), target.Explain(down), down.Error()} {
		if strings.Contains(text, s3test.AccessKey) || strings.Contains(text, "wrong-secret") {
			t.Errorf("shows the access key: %s", text)
		}
	}
}

func TestProbeFindsLies(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		lie           s3test.Lie
		locks, holds  bool
		extends, work bool
		bad           string
	}{
		{0, true, true, true, true, ""},
		{s3test.DeletesLocked, true, false, false, true, target.FindDelete},
		{s3test.SaysNoButDoes, true, false, false, true, target.FindDelete},
		{s3test.Shortens, true, false, true, true, target.FindShorten},
		{s3test.Weakens, true, false, true, true, target.FindWeaken},
		{s3test.OverwritesOld, false, false, false, true, target.FindLock},
		{s3test.RefusesLock, false, false, false, true, target.FindLock},
		{s3test.IgnoresLock, false, false, false, true, target.FindLock},
		{s3test.RefusesLonger, true, true, false, true, target.FindExtend},
		{s3test.SaysLonger, true, true, false, true, target.FindExtend},
	} {
		s := s3test.New(t)
		s.Lie(c.lie)
		r := target.Probe(t.Context(), client(t, s.Config("p/")), "test/", time.Now())
		var bad string
		for _, f := range r.Findings {
			if !f.OK && bad == "" {
				bad = f.What
			}
		}
		if r.Locks != c.locks || r.Holds != c.holds || r.Extends != c.extends || r.Works != c.work || bad != c.bad {
			t.Errorf("lie %b: %+v", c.lie, r)
		}
		for _, v := range s.All() {
			if !strings.HasPrefix(v.Name, "p/test/") {
				t.Errorf("the probe touched %s", v.Name)
			}
		}
	}
	s := s3test.New(t)
	s.Fail(func(*http.Request) int { return 403 })
	if r := target.Probe(t.Context(), client(t, s.Config("")), "test/", time.Now()); r.Works || r.Holds {
		t.Errorf("a store that refuses everything: %+v", r)
	}
}

// A store that says yes to a longer lock and keeps the old one is found out.
func TestExtendReadsTheLock(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	cl := client(t, s.Config("p/"))
	short := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	v, at, err := target.Store(t.Context(), cl, "objects/a", strings.NewReader("x"), short)
	if err != nil || !at.Equal(short) {
		t.Fatalf("%v %v", at, err)
	}
	s.Lie(s3test.SaysLonger)
	if at, err := target.Extend(t.Context(), cl, v.Name, v.ID, short.Add(time.Hour)); !errors.Is(err, target.ErrUnlocked) || !at.Equal(short) {
		t.Errorf("%v %v", at, err)
	}
	s.Lie(0)
	if at, err := target.Extend(t.Context(), cl, v.Name, v.ID, short.Add(time.Hour)); err != nil || !at.Equal(short.Add(time.Hour)) {
		t.Errorf("%v %v", at, err)
	}
}

// The probe says whether the access key can delete what has no lock, and it does
// not take a broken connection for an answer.
func TestProbeKeyAndConnection(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	cfg := s.Config("p/")
	cfg.PartSize, cfg.Pause = 5<<20, time.Millisecond
	probe := func() target.Result { return target.Probe(t.Context(), client(t, cfg), "test/", time.Now()) }
	if r := probe(); !r.Holds || !r.Deletes || r.Unclear {
		t.Errorf("%+v", r)
	}
	s.Fail(func(r *http.Request) int {
		if r.Method == http.MethodDelete && r.URL.Query().Has("versionId") {
			return http.StatusForbidden
		}
		return 0
	})
	if r := probe(); !r.Holds || r.Deletes || r.Unclear {
		t.Errorf("a key that cannot delete versions: %+v", r)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		n := 0
		s.Fail(func(r *http.Request) int {
			if r.Method == method {
				if n++; n > 1 {
					return http.StatusServiceUnavailable
				}
			}
			return 0
		})
		if r := probe(); !r.Unclear {
			t.Errorf("%s breaks: %+v", method, r)
		}
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	cl := client(t, s.Config("p/"))
	get := func() target.Settings {
		t.Helper()
		got, err := cl.Settings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := get()
	if !*got.Versioning || !*got.ObjectLock || *got.CleanupDays != 0 || *got.DeletesVisible || *got.Policy != "" {
		t.Errorf("a new bucket: %+v", got)
	}
	if err := cl.SetCleanup(t.Context(), 30); err != nil {
		t.Fatal(err)
	}
	if got = get(); *got.CleanupDays != 30 || *got.DeletesVisible {
		t.Errorf("with our rule: %+v", got)
	}
	if err := cl.SetCleanup(t.Context(), 45); err != nil || *get().CleanupDays != 45 {
		t.Errorf("our own rule cannot be changed: %v", err)
	}
	// An intruder makes the rule shorter, adds one by age, and changes the policy.
	s.Configure("lifecycle", []byte(`<LifecycleConfiguration><Rule><Status>Enabled</Status><Prefix>p/objects/</Prefix><Expiration><Days>1</Days></Expiration></Rule>`+
		`<Rule><Status>Enabled</Status><Filter/><NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays></NoncurrentVersionExpiration></Rule>`+
		`<Rule><Status>Disabled</Status><Filter/><NoncurrentVersionExpiration><NoncurrentDays>9</NoncurrentDays></NoncurrentVersionExpiration></Rule></LifecycleConfiguration>`))
	s.Configure("policy", []byte(`{}`))
	if got = get(); *got.CleanupDays != 1 || !*got.DeletesVisible || *got.Policy == "" {
		t.Errorf("after an attack: %+v", got)
	}
	if err := cl.SetCleanup(t.Context(), 30); !errors.Is(err, s3.ErrConfigured) {
		t.Errorf("foreign rules were replaced: %v", err)
	}
	s.SwitchOff()
	if got = get(); *got.Versioning || *got.ObjectLock {
		t.Errorf("switched off: %+v", got)
	}
	s.Fail(func(*http.Request) int { return 403 })
	if got = get(); got.Versioning != nil || got.Policy != nil {
		t.Errorf("unreadable settings: %+v", got)
	}
}

// Two installations, or two setups, may share a bucket.
func TestCleanupOfAnotherFolderStays(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	one, two := client(t, s.Config("one/")), client(t, s.Config("two/"))
	for _, c := range []*s3.Client{one, two, one} {
		if err := c.SetCleanup(t.Context(), 40); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*s3.Client{one, two} {
		if got, err := c.Settings(t.Context()); err != nil || *got.CleanupDays != 40 {
			t.Errorf("%s: %+v, %v", c, got, err)
		}
	}
	if n := strings.Count(s.Configured("lifecycle"), "<Rule>"); n != 2 {
		t.Errorf("%d rules", n)
	}
}

func TestReadOnlyKey(t *testing.T) {
	t.Parallel()
	s := s3test.New(t)
	if _, err := client(t, s.Config("")).Put(t.Context(), "a", strings.NewReader("x"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	c := s.Config("")
	c.AccessKeyID, c.SecretAccessKey = s3test.ReadKey, s3test.ReadSecret
	cl := client(t, c)
	if got, err := read(t, cl, "a", ""); err != nil || string(got) != "x" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := cl.Put(t.Context(), "b", strings.NewReader("x"), time.Time{}); !errors.Is(err, target.ErrDenied) {
		t.Errorf("it may write: %v", err)
	}
}

// An error of the callback is not one of the store: List must not begin again
// without the versions.
func TestListReturnsTheErrorOfTheCallback(t *testing.T) {
	t.Parallel()
	c, err := s3.New(s3test.New(t).Config("p"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Put(t.Context(), "objects/a", strings.NewReader("a"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = c.List(t.Context(), "", func(target.Version) error { calls++; return target.ErrUnsupported })
	if calls != 1 || !errors.Is(err, target.ErrUnsupported) {
		t.Errorf("%d calls, %v", calls, err)
	}
}
