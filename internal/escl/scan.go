package escl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/model"
)

const (
	busyPause    = 2 * time.Second
	busyLimit    = 2 * time.Minute // for waking up, or another scan
	checkTimeout = 30 * time.Second
	storeTimeout = 20 * time.Second
	storeTries   = 4
	maxPages     = 500
)

// nothingStored ends the message about an incomplete scan.
const nothingStored = " Nothing was stored; please scan all pages again."

// Ready asks the device whether this scan can start, so that a person learns at
// once about an empty feeder.
func Ready(ctx context.Context, c feed.Channel, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	d, err := newClient(c)
	if err != nil {
		return err
	}
	defer d.CloseIdleConnections()
	caps, err := d.capabilities(ctx)
	if err != nil {
		return err
	}
	if _, err := caps.request(o); err != nil {
		return err
	}
	s, err := d.status(ctx)
	if err != nil {
		return err
	}
	_, err = s.ready(o.Source)
	return err
}

// Check tries out a channel of kind escl.
func Check(ctx context.Context, _ *app.App, c feed.Channel) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	d, err := newClient(c)
	if err != nil {
		return "", err
	}
	defer d.CloseIdleConnections()
	caps, err := d.capabilities(ctx)
	if err != nil {
		return "", err
	}
	var can []string
	if caps.Platen != nil && caps.Platen.Input != nil {
		can = append(can, "glass")
	}
	if caps.ADF != nil {
		if caps.ADF.Duplex != nil {
			can = append(can, "feeder, both sides")
		} else if caps.ADF.Simplex != nil {
			can = append(can, "feeder")
		}
	}
	if len(can) == 0 {
		return "", feed.Problem("The device says that it has neither glass nor feeder.")
	}
	s, err := d.status(ctx)
	if err != nil {
		return "", err
	}
	// A scanner in use is a working scanner.
	if busy, err := s.ready(platen); err != nil && !busy {
		return "", err
	}
	name := feed.Clean(strings.TrimSpace(caps.MakeAndModel))
	if name == "" {
		name = "Scanner"
	}
	return name + ": " + strings.Join(can, "; ") + ".", nil
}

// scan makes one document of all pages, or none: half a letter in the archive
// is worse than an error.
func scan(ctx context.Context, a *app.App, c feed.Channel, o Options) error {
	d, err := newClient(c)
	if err != nil {
		return err
	}
	defer d.CloseIdleConnections()
	dir, err := os.MkdirTemp(a.Config.TempDir, "scan-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	pages, format, err := d.scan(ctx, dir, o, a.Config.MaxUpload)
	if err != nil {
		return err
	}
	name, err := join(ctx, dir, pages, format)
	if err != nil {
		return err
	}
	doc, err := os.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = doc.Close() }()
	title := "Scan " + time.Now().Format("2006-01-02 15.04.05") + ".pdf"
	// The paper is back in somebody's hand, so try hard to keep the pages.
	for i := 1; ; i++ {
		if _, err := doc.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, err = c.Take(ctx, a, model.Source{Kind: model.SourceESCL}, title, mimePDF, doc)
		var refused feed.Refused
		if errors.As(err, &refused) {
			return feed.Problem("The scan was not accepted: " + refused.Error() + ".")
		}
		if err == nil || i == storeTries || ctx.Err() != nil {
			break
		}
		a.Log.Warn("store scan, trying again", "channel", c.ID, "err", err)
		if err := sleep(ctx, time.Duration(i)*d.poll); err != nil {
			return err
		}
	}
	if err != nil {
		a.Log.Error("store scan", "channel", c.ID, "err", err)
		return feed.Problem("The pages were scanned but could not be stored. Please scan them again later.")
	}
	return nil
}

// scan stores the pages in dir and returns their files.
func (c *client) scan(ctx context.Context, dir string, o Options, limit int64) (pages []string, format string, err error) {
	caps, err := c.capabilities(ctx)
	if err != nil {
		return nil, "", err
	}
	want, err := caps.request(o)
	if err != nil {
		return nil, "", err
	}
	job, err := c.start(ctx, want, o)
	if err != nil {
		return nil, "", err
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		// Otherwise the device keeps waiting for us and is busy.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		defer cancel()
		if resp, err := c.do(ctx, http.MethodDelete, job, nil); err == nil {
			_ = resp.Body.Close()
		}
	}()

	var total int64
	for {
		page := filepath.Join(dir, "page-"+strconv.Itoa(len(pages)))
		size, err := c.next(ctx, job, page, limit-total)
		if errors.Is(err, errNoMore) {
			break
		}
		if err != nil {
			return nil, "", c.incomplete(ctx, job, len(pages), err)
		}
		total += size
		if pages = append(pages, page); len(pages) > maxPages {
			return nil, "", feed.Problemf("The scan has more than %d pages.%s", maxPages, nothingStored)
		}
	}
	// A jam also looks like the end of the pages.
	if err := c.incomplete(ctx, job, len(pages), nil); err != nil {
		return nil, "", err
	}
	if len(pages) == 0 {
		return nil, "", feed.Problem("The scanner delivered no page.")
	}
	finished = true
	return pages, want.Format, nil
}

// start waits while the device wakes up or works for somebody else.
func (c *client) start(ctx context.Context, want *settings, o Options) (job string, err error) {
	for end := time.Now().Add(busyLimit); ; {
		s, err := c.status(ctx)
		if err != nil {
			return "", err
		}
		busy, err := s.ready(o.Source)
		if err == nil {
			if job, err = c.create(ctx, want); err == nil {
				return job, nil
			}
			var h *httpError
			if !errors.As(err, &h) {
				return "", err
			}
			// 409 is for settings the device does not like, or an empty feeder.
			if busy = h.code == http.StatusServiceUnavailable; h.code == http.StatusConflict {
				err = feed.Problem("The scanner refused the scan. Is there paper in it?")
			} else {
				err = explainStatus(err)
			}
		}
		if !busy || time.Now().After(end) {
			return "", err
		}
		if err := sleep(ctx, c.poll); err != nil {
			return "", err
		}
	}
}

var errNoMore = errors.New("no more pages")

// next stores a page as a file.
func (c *client) next(ctx context.Context, job, file string, limit int64) (size int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	for {
		resp, err := c.do(ctx, http.MethodGet, path.Join(job, "NextDocument"), nil)
		var h *httpError
		switch {
		case errors.As(err, &h) && (h.code == http.StatusNotFound || h.code == http.StatusGone):
			return 0, errNoMore
		case errors.As(err, &h) && h.code == http.StatusServiceUnavailable: // still scanning
			if err := sleep(ctx, max(c.poll, h.after)); err != nil {
				return 0, err
			}
			continue
		case err != nil:
			return 0, explainStatus(err)
		}
		defer func() { _ = resp.Body.Close() }()
		f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return 0, err
		}
		size, err := io.Copy(f, io.LimitReader(resp.Body, limit+1))
		if err := errors.Join(err, f.Close()); err != nil {
			return 0, err
		}
		if size > limit {
			return 0, feed.Problem("The scan is larger than allowed.")
		}
		if size == 0 {
			return 0, io.ErrUnexpectedEOF
		}
		return size, nil
	}
}

// incomplete finds out whether the scan ended early, and why. cause is what
// went wrong while loading, or nil.
func (c *client) incomplete(ctx context.Context, job string, pages int, cause error) error {
	after := ""
	if pages > 0 {
		after = fmt.Sprintf(" This was after page %d.", pages)
	}
	s, err := c.status(ctx)
	if err == nil {
		if text, ok := adfProblems[s.AdfState]; ok {
			return feed.Problem(text + after + nothingStored)
		}
		i := slices.IndexFunc(s.Jobs, func(j jobInfo) bool {
			return path.Base(strings.TrimRight(j.URI, "/")) == path.Base(job)
		})
		if i >= 0 && (s.Jobs[i].State == "Aborted" || s.Jobs[i].State == "Canceled") {
			return feed.Problem("The scan was stopped at the device." + after + nothingStored)
		}
	}
	if cause == nil {
		return nil // some devices do not tell; the pages are there
	}
	text, _ := feed.Explain(cause)
	return errors.Join(feed.Problem(text+after+nothingStored), cause)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
