package escl

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"aktenfuchs/internal/channels/feed"
)

const (
	defaultPath    = "/eSCL"
	requestTimeout = 30 * time.Second
	pageTimeout    = 5 * time.Minute
	maxXML         = 1 << 20

	resolution = 300 // dpi, enough for text recognition
	// A4 in 1/300 inch, the unit of eSCL whatever the resolution is.
	a4Width, a4Height = 2480, 3508

	mimePDF  = "application/pdf"
	mimeJPEG = "image/jpeg"

	platen = "platen"
	adf    = "adf"
)

// States of the feeder that need somebody at the device.
var adfProblems = map[string]string{
	"ScannerAdfJam":                       "Paper is jammed in the feeder.",
	"ScannerAdfMispick":                   "The feeder could not pull in the paper.",
	"ScannerAdfHatchOpen":                 "The cover of the feeder is open.",
	"ScannerAdfDuplexPageTooShort":        "A page is too short for scanning both sides.",
	"ScannerAdfDuplexPageTooLong":         "A page is too long for scanning both sides.",
	"ScannerAdfMultipickDetected":         "The feeder pulled in several pages at once.",
	"ScannerAdfInputTrayFailed":           "The tray of the feeder has a problem.",
	"ScannerAdfInputTrayOverloaded":       "There is too much paper in the feeder.",
	"ScannerAdfDuplicatePageFeedsMaximum": "The feeder could not pull in the paper.",
}

// Options is what a person chooses.
type Options struct {
	Source string `json:"source"` // platen or adf
	Color  bool   `json:"color"`
	Duplex bool   `json:"duplex"`
}

// Valid returns the wrong fields.
func (o Options) Valid() map[string]string {
	if o.Source != platen && o.Source != adf {
		return map[string]string{"source": "invalid"}
	}
	return nil
}

// Names of elements are read without their namespaces, because devices do not
// agree on them.
type capabilities struct {
	XMLName      xml.Name `xml:"ScannerCapabilities"`
	Version      string   `xml:"Version"`
	MakeAndModel string   `xml:"MakeAndModel"`
	Platen       *struct {
		Input *inputCaps `xml:"PlatenInputCaps"`
	} `xml:"Platen"`
	ADF *struct {
		Simplex *inputCaps `xml:"AdfSimplexInputCaps"`
		Duplex  *inputCaps `xml:"AdfDuplexInputCaps"`
	} `xml:"Adf"`
}

type inputCaps struct {
	MaxWidth  int       `xml:"MaxWidth"`
	MaxHeight int       `xml:"MaxHeight"`
	Profiles  []profile `xml:"SettingProfiles>SettingProfile"`
}

type profile struct {
	ColorModes  []string `xml:"ColorModes>ColorMode"`
	Formats     []string `xml:"DocumentFormats>DocumentFormat"`
	FormatsExt  []string `xml:"DocumentFormats>DocumentFormatExt"`
	Resolutions []struct {
		X int `xml:"XResolution"`
		Y int `xml:"YResolution"`
	} `xml:"SupportedResolutions>DiscreteResolutions>DiscreteResolution"`
	Range *struct {
		X struct {
			Min int `xml:"Min"`
			Max int `xml:"Max"`
		} `xml:"XResolutionRange"`
	} `xml:"SupportedResolutions>ResolutionRange"`
}

type status struct {
	XMLName  xml.Name  `xml:"ScannerStatus"`
	State    string    `xml:"State"`
	AdfState string    `xml:"AdfState"`
	Jobs     []jobInfo `xml:"Jobs>JobInfo"`
}

type jobInfo struct {
	URI   string `xml:"JobUri"`
	State string `xml:"JobState"`
}

// The order of the elements matters to some devices.
type settings struct {
	XMLName     xml.Name `xml:"scan:ScanSettings"`
	NSScan      string   `xml:"xmlns:scan,attr"`
	NSPwg       string   `xml:"xmlns:pwg,attr"`
	Version     string   `xml:"pwg:Version"`
	Intent      string   `xml:"scan:Intent"`
	Units       string   `xml:"pwg:ScanRegions>pwg:ScanRegion>pwg:ContentRegionUnits"`
	XOffset     int      `xml:"pwg:ScanRegions>pwg:ScanRegion>pwg:XOffset"`
	YOffset     int      `xml:"pwg:ScanRegions>pwg:ScanRegion>pwg:YOffset"`
	Width       int      `xml:"pwg:ScanRegions>pwg:ScanRegion>pwg:Width"`
	Height      int      `xml:"pwg:ScanRegions>pwg:ScanRegion>pwg:Height"`
	InputSource string   `xml:"pwg:InputSource"`
	ColorMode   string   `xml:"scan:ColorMode"`
	Format      string   `xml:"pwg:DocumentFormat"`
	FormatExt   string   `xml:"scan:DocumentFormatExt,omitempty"`
	XResolution int      `xml:"scan:XResolution"`
	YResolution int      `xml:"scan:YResolution"`
	Duplex      *bool    `xml:"scan:Duplex,omitempty"`
}

// httpError is an answer that is not a success.
type httpError struct {
	code  int
	after time.Duration // Retry-After
}

func (e *httpError) Error() string { return fmt.Sprintf("escl: status %d", e.code) }

type client struct {
	*http.Client
	base *url.URL
	poll time.Duration // pause while the device is busy
}

func newClient(c feed.Channel) (*client, error) {
	u, err := url.Parse(c.Config.URL)
	if err != nil {
		return nil, err
	}
	// People copy the address of a page below it.
	p := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/ScannerCapabilities")
	if p == "" {
		p = defaultPath
	}
	u.Path = p
	return &client{Client: c.Config.HTTP(), base: u, poll: busyPause}, nil
}

func (c *client) do(ctx context.Context, method, p string, body []byte) (*http.Response, error) {
	u := *c.base
	u.Path = p
	r, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		r.Header.Set("Content-Type", "text/xml")
	}
	resp, err := c.Do(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	_ = resp.Body.Close()
	e := &httpError{code: resp.StatusCode}
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		e.after = time.Duration(min(n, 60)) * time.Second
	}
	return nil, e
}

func (c *client) getXML(ctx context.Context, name string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, path.Join(c.base.Path, name), nil)
	if err != nil {
		return explainStatus(err)
	}
	defer func() { _ = resp.Body.Close() }()
	d := xml.NewDecoder(io.LimitReader(resp.Body, maxXML))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil } // names and numbers are ASCII
	if err := d.Decode(into); err != nil {
		return feed.Problem("Something answers at this address, but it is no scanner with eSCL (AirScan).")
	}
	return nil
}

func explainStatus(err error) error {
	var e *httpError
	if !errors.As(err, &e) {
		return err
	}
	switch {
	case e.code == http.StatusNotFound:
		return feed.Problem("The device answers, but does not offer scanning over the network (eSCL, AirScan). Look for that name in its settings.")
	case e.code == http.StatusUnauthorized, e.code == http.StatusForbidden:
		return feed.Problem("The device wants a login for scanning over the network. Switch that off in its settings.")
	case e.code/100 == 3:
		return feed.Problem("The device sends us on to another address, which is not followed. Often it wants https instead of http, or the other way round.")
	case e.code == http.StatusServiceUnavailable:
		return feed.Problem("The scanner is busy. Try again in a moment.")
	}
	return feed.Problemf("The device answered with status %d.", e.code)
}

func (c *client) capabilities(ctx context.Context) (caps capabilities, err error) {
	return caps, c.getXML(ctx, "ScannerCapabilities", &caps)
}

func (c *client) status(ctx context.Context) (s status, err error) {
	return s, c.getXML(ctx, "ScannerStatus", &s)
}

// ready says why a scan cannot start now. busy means that waiting helps.
func (s status) ready(source string) (busy bool, err error) {
	switch s.State {
	case "Processing", "Testing":
		return true, feed.Problem("The scanner is busy. Try again in a moment.")
	case "Stopped":
		if text, ok := adfProblems[s.AdfState]; ok {
			return false, feed.Problem(text)
		}
		return false, feed.Problem("The scanner has stopped. Its display should say why.")
	case "Down":
		return false, feed.Problem("The scanner is not available. Its display should say why.")
	}
	if source != adf {
		return false, nil
	}
	if text, ok := adfProblems[s.AdfState]; ok {
		return false, feed.Problem(text)
	}
	if s.AdfState == "ScannerAdfEmpty" {
		return false, feed.Problem("There is no paper in the feeder.")
	}
	return false, nil
}

// request turns the choice into settings the device supports.
func (caps capabilities) request(o Options) (*settings, error) {
	var in *inputCaps
	s := &settings{NSScan: "http://schemas.hp.com/imaging/escl/2011/05/03", NSPwg: "http://www.pwg.org/schemas/2010/12/sm",
		Version: caps.Version, Intent: "Document", Units: "escl:ThreeHundredthsOfInches"}
	if s.Version == "" {
		s.Version = "2.0"
	}
	switch {
	case o.Source == platen:
		s.InputSource = "Platen"
		if caps.Platen != nil {
			in = caps.Platen.Input
		}
		if in == nil {
			return nil, feed.Problem("This device has no glass, only a feeder.")
		}
	case caps.ADF == nil || caps.ADF.Simplex == nil && caps.ADF.Duplex == nil:
		return nil, feed.Problem("This device has no feeder.")
	default:
		s.InputSource = "Feeder"
		if in = caps.ADF.Simplex; o.Duplex || in == nil {
			in = caps.ADF.Duplex
		}
		if in == nil {
			return nil, feed.Problem("The feeder of this device cannot scan both sides.")
		}
		s.Duplex = &o.Duplex
	}
	s.Width, s.Height = fit(a4Width, in.MaxWidth), fit(a4Height, in.MaxHeight)

	want := []string{"Grayscale8", "RGB24", "BlackAndWhite1"}
	if o.Color {
		want = []string{"RGB24", "Grayscale8", "BlackAndWhite1"}
	}
	p := profile{}
	if len(in.Profiles) > 0 {
		p = in.Profiles[0]
	}
	s.ColorMode = want[0]
	if len(p.ColorModes) > 0 {
		i := slices.IndexFunc(want, func(m string) bool { return slices.Contains(p.ColorModes, m) })
		if i < 0 {
			return nil, feed.Problem("The scanner offers no colour mode we know.")
		}
		s.ColorMode = want[i]
	}
	s.XResolution = p.resolution()
	s.YResolution = s.XResolution

	formats := append(slices.Clone(p.Formats), p.FormatsExt...)
	switch {
	case slices.Contains(formats, mimePDF), len(formats) == 0:
		s.Format = mimePDF
	case slices.Contains(formats, mimeJPEG):
		s.Format = mimeJPEG
	default:
		return nil, feed.Problem("The scanner offers neither PDF nor JPEG.")
	}
	if slices.Contains(p.FormatsExt, s.Format) {
		s.FormatExt = s.Format
	}
	return s, nil
}

// resolution returns the one closest to 300 dpi, rather more than less.
func (p profile) resolution() int {
	if p.Range != nil && p.Range.X.Max > 0 {
		return min(max(resolution, p.Range.X.Min), p.Range.X.Max)
	}
	best := 0
	for _, r := range p.Resolutions {
		if r.X != r.Y && r.Y != 0 {
			continue
		}
		if best == 0 || best < resolution && r.X > best || r.X >= resolution && r.X < best {
			best = r.X
		}
	}
	if best == 0 {
		return resolution
	}
	return best
}

func fit(want, most int) int {
	if most > 0 {
		return min(want, most)
	}
	return want
}

// create starts a scan job and returns its path. The host in the answer is
// ignored: devices often name a wrong one, and nobody shall lead us elsewhere.
func (c *client) create(ctx context.Context, s *settings) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	body, err := xml.Marshal(s)
	if err != nil {
		return "", err
	}
	resp, err := c.do(ctx, http.MethodPost, path.Join(c.base.Path, "ScanJobs"), append([]byte(xml.Header), body...))
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || strings.Trim(u.Path, "/") == "" {
		return "", feed.Problem("The scanner started, but did not say where the pages are.")
	}
	p := path.Clean("/" + u.Path)
	if !strings.Contains(p, "/ScanJobs/") {
		return "", feed.Problem("The scanner started, but did not say where the pages are.")
	}
	return p, nil
}
