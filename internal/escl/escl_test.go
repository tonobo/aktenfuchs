package escl

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const jobPath = "/eSCL/ScanJobs/7"

// scanner is a simple device with glass and feeder.
type scanner struct {
	mu       sync.Mutex
	formats  []string
	pages    [][]byte
	state    string
	adf      string
	adfAfter string // state of the feeder once the pages are out
	jobState string
	busy     int    // answers 503 to this many new jobs
	slow     int    // and to this many requests for a page
	location string // of the job
	noADF    bool

	asked   scanSettings
	next    int
	deleted int
	created int
}

type scanSettings struct {
	InputSource    string `xml:"InputSource"`
	ColorMode      string `xml:"ColorMode"`
	DocumentFormat string `xml:"DocumentFormat"`
	XResolution    int    `xml:"XResolution"`
	Duplex         string `xml:"Duplex"`
	Width          int    `xml:"ScanRegions>ScanRegion>Width"`
	Height         int    `xml:"ScanRegions>ScanRegion>Height"`
}

func (s *scanner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /eSCL/ScannerCapabilities":
		formats := ""
		for _, f := range s.formats {
			formats += "<pwg:DocumentFormat>" + f + "</pwg:DocumentFormat>"
		}
		caps := `<scan:MaxWidth>2550</scan:MaxWidth><scan:MaxHeight>3300</scan:MaxHeight><scan:SettingProfiles><scan:SettingProfile>
<scan:ColorModes><scan:ColorMode>BlackAndWhite1</scan:ColorMode><scan:ColorMode>Grayscale8</scan:ColorMode><scan:ColorMode>RGB24</scan:ColorMode></scan:ColorModes>
<scan:DocumentFormats>` + formats + `</scan:DocumentFormats><scan:SupportedResolutions><scan:DiscreteResolutions>
<scan:DiscreteResolution><scan:XResolution>200</scan:XResolution><scan:YResolution>200</scan:YResolution></scan:DiscreteResolution>
<scan:DiscreteResolution><scan:XResolution>600</scan:XResolution><scan:YResolution>600</scan:YResolution></scan:DiscreteResolution>
<scan:DiscreteResolution><scan:XResolution>300</scan:XResolution><scan:YResolution>300</scan:YResolution></scan:DiscreteResolution>
</scan:DiscreteResolutions></scan:SupportedResolutions></scan:SettingProfile></scan:SettingProfiles>`
		feeder := `<scan:Adf><scan:AdfSimplexInputCaps>` + caps + `</scan:AdfSimplexInputCaps><scan:AdfDuplexInputCaps>` + caps + `</scan:AdfDuplexInputCaps></scan:Adf>`
		if s.noADF {
			feeder = ""
		}
		_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><scan:ScannerCapabilities xmlns:scan="http://schemas.hp.com/imaging/escl/2011/05/03" xmlns:pwg="http://www.pwg.org/schemas/2010/12/sm">
<pwg:Version>2.63</pwg:Version><pwg:MakeAndModel>Example Scan 100</pwg:MakeAndModel><scan:Platen><scan:PlatenInputCaps>%s</scan:PlatenInputCaps></scan:Platen>%s</scan:ScannerCapabilities>`, caps, feeder)
	case "GET /eSCL/ScannerStatus":
		_, _ = fmt.Fprintf(w, `<scan:ScannerStatus xmlns:scan="http://schemas.hp.com/imaging/escl/2011/05/03" xmlns:pwg="http://www.pwg.org/schemas/2010/12/sm">
<pwg:State>%s</pwg:State><scan:AdfState>%s</scan:AdfState><scan:Jobs><scan:JobInfo><pwg:JobUri>%s</pwg:JobUri><pwg:JobState>%s</pwg:JobState></scan:JobInfo></scan:Jobs></scan:ScannerStatus>`,
			s.state, s.adf, jobPath, s.jobState)
	case "POST /eSCL/ScanJobs":
		if s.busy > 0 {
			s.busy--
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.asked = scanSettings{}
		if err := xml.NewDecoder(r.Body).Decode(&s.asked); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.created++
		s.next = 0
		w.Header().Set("Location", s.location)
		w.WriteHeader(http.StatusCreated)
	case "GET " + jobPath + "/NextDocument":
		if s.slow > 0 {
			s.slow--
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if s.next == len(s.pages) {
			if s.adfAfter != "" {
				s.adf = s.adfAfter
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(s.pages[s.next])
		s.next++
	case "DELETE " + jobPath:
		s.deleted++
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func jpegPage(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func greyPage(t *testing.T) []byte { return jpegPage(t, image.NewGray(image.Rect(0, 0, 248, 351))) }

func colorPage(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 351, 248))
	for x := range 351 {
		img.Set(x, 100, color.RGBA{R: 255, A: 255})
	}
	return jpegPage(t, img)
}

func pdfPage(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := fromJPEGs(&b, files(t, greyPage(t))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func files(t *testing.T, pages ...[]byte) (names []string) {
	t.Helper()
	dir := t.TempDir()
	for i, p := range pages {
		names = append(names, filepath.Join(dir, strconv.Itoa(i)))
		if err := os.WriteFile(names[i], p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

type scanTest struct {
	*apptest.Server
	ing *feedtest.Ingestor
	dev *scanner
	c   feed.Channel
}

func start(t *testing.T) *scanTest {
	t.Helper()
	x := &scanTest{ing: &feedtest.Ingestor{}, dev: &scanner{state: "Idle", adf: "ScannerAdfLoaded", formats: []string{mimeJPEG, mimePDF},
		location: "http://203.0.113.9" + jobPath}} // a wrong host, as devices like to send
	web := httptest.NewServer(x.dev)
	t.Cleanup(web.Close)
	x.Server = apptest.New(t, apptest.Options{Modules: []func(*app.App) error{x.ing.Register, Register}, Jobs: true, Config: func(c *config.Config) { c.MaxUpload = 1 << 20 }})
	x.c = feedtest.Channel(t, x.Server, x.User("Anna"), model.ChannelESCL, feed.Config{URL: web.URL, AllowLocal: true}, "")
	return x
}

// scan talks to the device without the long pauses.
func (x *scanTest) scan(t *testing.T, o Options, limit int64) ([]string, string, error) {
	t.Helper()
	d, err := newClient(x.c)
	if err != nil {
		t.Fatal(err)
	}
	defer d.CloseIdleConnections()
	d.poll = 5 * time.Millisecond
	return d.scan(t.Context(), t.TempDir(), o, limit)
}

func (x *scanTest) lastError() string {
	return dbtest.Get[string](x.Env, `select coalesce(last_error, '') from channels where id = $1`, x.c.ID)
}

func pageCount(t *testing.T, doc []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "doc.pdf")
	if err := os.WriteFile(name, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("qpdf", "--check", name).CombinedOutput(); err != nil {
		t.Errorf("qpdf: %v: %s", err, out)
	}
	out, err := exec.Command("pdfinfo", name).CombinedOutput()
	if err != nil {
		t.Fatalf("pdfinfo: %v: %s", err, out)
	}
	for l := range strings.Lines(string(out)) {
		if n, ok := strings.CutPrefix(l, "Pages:"); ok {
			return strings.TrimSpace(n)
		}
	}
	return ""
}

// The whole way: queued, scanned by the worker, stored once.
func TestScanJob(t *testing.T) {
	t.Parallel()
	for _, format := range []string{mimeJPEG, mimePDF} {
		x := start(t)
		x.dev.formats = []string{format}
		x.dev.pages = [][]byte{greyPage(t), colorPage(t), greyPage(t)}
		if format == mimePDF {
			x.dev.pages = [][]byte{pdfPage(t), pdfPage(t), pdfPage(t)}
		}
		ctx := x.AsTenant(x.c.Tenant)
		if err := x.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return errors.Join(Start(ctx, tx, x.c, Options{Source: adf, Color: true, Duplex: true}),
				Start(ctx, tx, x.c, Options{Source: adf, Color: true, Duplex: true})) // a second click
		}); err != nil {
			t.Fatal(err)
		}
		x.WaitForJobs()
		got := x.ing.Taken()
		if len(got) != 1 {
			t.Fatalf("%s: %d documents", format, len(got))
		}
		g := got[0]
		if g.Tenant != x.c.Tenant || g.Channel != x.c.ID || g.Source.Kind != model.SourceESCL || g.MIME != mimePDF || !strings.HasSuffix(g.Name, ".pdf") {
			t.Errorf("%s: %+v", format, g)
		}
		if n := pageCount(t, g.Data); n != "3" {
			t.Errorf("%s: %s pages", format, n)
		}
		if want := (scanSettings{"Feeder", "RGB24", format, 300, "true", 2480, 3300}); x.dev.asked != want {
			t.Errorf("asked for %+v, want %+v", x.dev.asked, want)
		}
		if x.dev.created != 1 || x.dev.deleted != 0 {
			t.Errorf("%s: %d jobs, %d deleted", format, x.dev.created, x.dev.deleted)
		}
		if e := x.lastError(); e != "" {
			t.Errorf("last error %q", e)
		}
	}
}

// Not parallel, because it measures memory. A long scan in colour is as large
// as an upload may be.
func TestScanIsNotHeldInMemory(t *testing.T) {
	const size = 32 << 20
	chunk := make([]byte, 64<<10)
	served := false
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/eSCL/ScannerCapabilities":
			_, _ = io.WriteString(w, `<ScannerCapabilities><Adf><AdfSimplexInputCaps/></Adf></ScannerCapabilities>`)
		case "/eSCL/ScannerStatus":
			_, _ = io.WriteString(w, `<ScannerStatus><State>Idle</State></ScannerStatus>`)
		case "/eSCL/ScanJobs":
			w.Header().Set("Location", jobPath)
			w.WriteHeader(http.StatusCreated)
		default:
			if served {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			served = true
			_, _ = io.WriteString(w, "%PDF-1.4")
			for range size / len(chunk) {
				_, _ = w.Write(chunk)
			}
		}
	}))
	defer web.Close()
	x := &scanTest{c: feed.Channel{Config: feed.Config{URL: web.URL, AllowLocal: true}}}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	pages, format, err := x.scan(t, Options{Source: adf}, 2*size)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := join(t.Context(), t.TempDir(), pages, format); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > size/4 {
		t.Errorf("%d MB of memory for a scan of %d MB", n>>20, size>>20)
	}
}

func TestGlassAndBusyDevice(t *testing.T) {
	t.Parallel()
	x := start(t)
	x.dev.adf = "ScannerAdfEmpty" // does not matter for the glass
	x.dev.busy, x.dev.slow = 2, 2
	x.dev.pages = [][]byte{greyPage(t)}
	pages, _, err := x.scan(t, Options{Source: platen}, 1<<20)
	if err != nil || len(pages) != 1 {
		t.Fatalf("%d pages, %v", len(pages), err)
	}
	if a := x.dev.asked; a.InputSource != "Platen" || a.ColorMode != "Grayscale8" || a.Duplex != "" {
		t.Errorf("%+v", a)
	}
}

func TestProblemsOfTheDevice(t *testing.T) {
	t.Parallel()
	feeder := Options{Source: adf}
	for name, tt := range map[string]struct {
		change  func(*scanner)
		o       Options
		limit   int64
		want    string
		deleted int
	}{
		"empty":           {func(s *scanner) { s.adf = "ScannerAdfEmpty" }, feeder, 1 << 20, "no paper", 0},
		"open":            {func(s *scanner) { s.adf = "ScannerAdfHatchOpen" }, feeder, 1 << 20, "cover", 0},
		"stopped":         {func(s *scanner) { s.state = "Stopped" }, feeder, 1 << 20, "display", 0},
		"no feeder":       {func(s *scanner) { s.noADF = true }, feeder, 1 << 20, "no feeder", 0},
		"jam after two":   {func(s *scanner) { s.adfAfter = "ScannerAdfJam" }, feeder, 1 << 20, "jammed in the feeder. This was after page 2. Nothing was stored", 1},
		"stopped by hand": {func(s *scanner) { s.jobState = "Aborted" }, feeder, 1 << 20, "stopped at the device", 1},
		"no page":         {func(s *scanner) { s.pages = nil }, feeder, 1 << 20, "no page", 1},
		"too large":       {func(*scanner) {}, feeder, 100, "larger than allowed", 1},
		"no job":          {func(s *scanner) { s.location = "" }, feeder, 1 << 20, "where the pages are", 0},
		"strange job":     {func(s *scanner) { s.location = "/admin/reset" }, feeder, 1 << 20, "where the pages are", 0},
		"format":          {func(s *scanner) { s.formats = []string{"image/tiff"} }, feeder, 1 << 20, "neither PDF nor JPEG", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dev := &scanner{state: "Idle", adf: "ScannerAdfLoaded", formats: []string{mimeJPEG}, location: jobPath, pages: [][]byte{greyPage(t), greyPage(t)}}
			tt.change(dev)
			web := httptest.NewServer(dev)
			defer web.Close()
			x := &scanTest{dev: dev, c: feed.Channel{Config: feed.Config{URL: web.URL, AllowLocal: true}}}
			pages, _, err := x.scan(t, tt.o, tt.limit)
			text, known := feed.Explain(err)
			if err == nil || !known || !strings.Contains(text, tt.want) || len(pages) != 0 {
				t.Errorf("%d pages, %q (%v)", len(pages), text, err)
			}
			if dev.deleted != tt.deleted {
				t.Errorf("%d jobs deleted, want %d", dev.deleted, tt.deleted)
			}
		})
	}
}

// A failed scan stores nothing, tells the owner, and is not tried again.
func TestFailedScan(t *testing.T) {
	t.Parallel()
	x := start(t)
	x.dev.formats = []string{mimeJPEG}
	x.dev.pages, x.dev.adfAfter = [][]byte{greyPage(t)}, "ScannerAdfJam"
	ctx := x.AsTenant(x.c.Tenant)
	if err := x.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return Start(ctx, tx, x.c, Options{Source: adf}) }); err != nil {
		t.Fatal(err)
	}
	x.WaitForJobs()
	if len(x.ing.Taken()) != 0 || x.dev.created != 1 {
		t.Errorf("%d documents, %d scans", len(x.ing.Taken()), x.dev.created)
	}
	if e := x.lastError(); !strings.Contains(e, "jammed") {
		t.Errorf("last error %q", e)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from events where type = 'channel' and tenant_id = $1`, x.c.Tenant); n != 1 {
		t.Errorf("%d events", n)
	}
}

func TestReadyAndCheck(t *testing.T) {
	t.Parallel()
	dev := &scanner{state: "Idle", adf: "ScannerAdfEmpty", formats: []string{mimePDF}, location: jobPath}
	cert := feedtest.NewCert(t, false)
	web := httptest.NewUnstartedServer(dev)
	web.TLS = &tls.Config{Certificates: []tls.Certificate{cert.TLS}}
	web.StartTLS()
	defer web.Close()
	c := feed.Channel{Config: feed.Config{URL: web.URL + "/eSCL/", AllowLocal: true, CertSHA256: cert.Pin}}
	if err := Ready(t.Context(), c, Options{Source: adf}); err == nil || !strings.Contains(err.Error(), "no paper") {
		t.Errorf("empty feeder: %v", err)
	}
	if err := Ready(t.Context(), c, Options{Source: platen}); err != nil {
		t.Errorf("glass: %v", err)
	}
	dev.state = "Processing"
	if err := Ready(t.Context(), c, Options{Source: platen}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("busy: %v", err)
	}
	if detail, err := Check(t.Context(), nil, c); err != nil || detail != "Example Scan 100: glass; feeder, both sides." {
		t.Errorf("%q, %v", detail, err)
	}
	// The certificate counts for this channel only.
	c.Config.CertSHA256 = ""
	_, err := Check(t.Context(), nil, c)
	if text, known := feed.Explain(err); err == nil || !known || !strings.Contains(text, "fingerprint") {
		t.Errorf("unknown certificate: %q", text)
	}
	c.Config.AllowLocal = false
	if _, err := Check(t.Context(), nil, c); err == nil {
		t.Error("this machine may be asked")
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html></html>") }))
	defer other.Close()
	c.Config = feed.Config{URL: other.URL, AllowLocal: true}
	if _, err := Check(t.Context(), nil, c); err == nil || !strings.Contains(err.Error(), "no scanner") {
		t.Errorf("web page: %v", err)
	}
}

func TestResolution(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		has  []int
		want int
	}{{nil, 300}, {[]int{75, 150, 200}, 200}, {[]int{600, 200, 400}, 400}, {[]int{100, 300, 600}, 300}, {[]int{1200, 600}, 600}} {
		var p profile
		for _, r := range tt.has {
			p.Resolutions = append(p.Resolutions, struct {
				X int `xml:"XResolution"`
				Y int `xml:"YResolution"`
			}{r, r})
		}
		if got := p.resolution(); got != tt.want {
			t.Errorf("%v: %d, want %d", tt.has, got, tt.want)
		}
	}
}

func TestJoinPDFsLeavesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := join(context.Background(), dir, files(t, pdfPage(t), []byte("%PDF- broken")), mimePDF); err == nil {
		t.Error("a broken page is accepted")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	if pageCount(t, pdfPage(t)) != "1" {
		t.Error("the PDF of one JPEG is wrong")
	}
}
