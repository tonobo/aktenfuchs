package watch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/model"
)

const (
	doneDir   = "done"
	failedDir = "failed"
	reasonExt = ".reason.txt"

	batch    = 50
	maxNames = 5000 // entries looked at per poll

	settle     = 8 * time.Second  // no change for this long
	settleOpen = 2 * time.Minute  // if the end of a PDF or JPEG is missing
	settleNone = 15 * time.Minute // if it is empty

	tailLength = 2048
)

// Names that programs use while they write.
var (
	partialSuffixes = []string{".part", ".partial", ".tmp", ".temp", ".crdownload", ".filepart", ".download", ".swp", ".lock", "~"}
	partialPrefixes = []string{".", "~$", "~"}
)

// look is what a file was like when it was last seen.
type look struct {
	size  int64
	mod   time.Time
	since time.Time // unchanged from here on
}

// watcher remembers files between polls. Every process has its own memory: if
// another one takes a folder over, it waits a little longer, no more.
type watcher struct {
	app *app.App
	now func() time.Time

	mu    sync.Mutex
	looks map[model.ID]map[string]look
}

func newWatcher(a *app.App) *watcher {
	return &watcher{app: a, now: time.Now, looks: map[model.ID]map[string]look{}}
}

// open opens the folder of a channel. Nothing outside can be reached through
// the result, and no part of the path may be a link, or it could lead into the
// folder of somebody else.
func open(a *app.App, c feed.Channel) (*os.Root, error) {
	if a.Config.WatchRoot == "" {
		return nil, feed.Problem("Watch folders are not switched on. An administrator has to set AKTENFUCHS_WATCH_ROOT.")
	}
	root, err := os.OpenRoot(a.Config.WatchRoot)
	if err != nil {
		a.Log.Error("open watch root", "err", err)
		return nil, feed.Problem("The directory for watch folders cannot be opened on the server.")
	}
	defer func() { _ = root.Close() }()
	p := c.Config.Path
	if !fs.ValidPath(p) || p == "." {
		return nil, feed.Problem("The folder is not valid.")
	}
	for i := 0; i <= len(p); i++ {
		if i < len(p) && p[i] != '/' {
			continue
		}
		info, err := root.Lstat(p[:i])
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, feed.Problemf("The folder “%s” does not exist.", p[:i])
		case errors.Is(err, fs.ErrPermission):
			return nil, feed.Problemf("The server may not open the folder “%s”.", p[:i])
		case err != nil:
			return nil, fmt.Errorf("watch folder: %w", err)
		case !info.IsDir():
			return nil, feed.Problemf("“%s” is not a folder. Links are not followed.", p[:i])
		}
	}
	dir, err := root.OpenRoot(p)
	if errors.Is(err, fs.ErrPermission) {
		return nil, feed.Problemf("The server may not open the folder “%s”.", p)
	}
	return dir, err
}

// prepare makes sure that files can be moved away, before any is taken in.
func prepare(dir *os.Root) error {
	for _, d := range []string{doneDir, failedDir} {
		if err := dir.Mkdir(d, 0o770); err != nil && !errors.Is(err, fs.ErrExist) {
			return feed.Problem("The server may not write into the folder, so it could not move files away after taking them in.")
		}
		if info, err := dir.Lstat(d); err != nil || !info.IsDir() {
			return feed.Problemf("“%s” in the folder must be a folder.", d)
		}
	}
	return nil
}

func (w *watcher) poll(ctx context.Context, c feed.Channel) (res feed.Result, err error) {
	dir, err := open(w.app, c)
	if err != nil {
		return res, err
	}
	defer func() { _ = dir.Close() }()
	names, err := list(dir)
	if err != nil {
		return res, err
	}
	ready := w.settled(c.ID, dir, names)
	if len(ready) == 0 {
		return res, nil
	}
	if err := prepare(dir); err != nil {
		return res, err
	}
	res.More = len(ready) > batch
	var first error
	for _, name := range ready[:min(len(ready), batch)] {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if err := w.take(ctx, c, dir, name); err != nil {
			if errors.Is(err, app.ErrUnavailable) {
				return feed.Result{}, err
			}
			w.app.Log.Error("take file from watch folder", "channel", c.ID, "err", err)
			if first == nil {
				first = err
			}
		}
	}
	if first != nil {
		return feed.Result{}, first
	}
	return res, nil
}

// list returns the names of regular files that are not being written by a
// program that says so.
func list(dir *os.Root) (names []string, err error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	entries, err := d.ReadDir(maxNames)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		lower := strings.ToLower(name)
		if slices.ContainsFunc(partialPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) ||
			slices.ContainsFunc(partialSuffixes, func(s string) bool { return strings.HasSuffix(lower, s) }) {
			continue
		}
		if e.Type().IsRegular() || e.Type() == fs.ModeIrregular {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// settled returns the files that nobody has written to for a while, and
// remembers the others.
func (w *watcher) settled(channel model.ID, dir *os.Root, names []string) (ready []string) {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	old, next := w.looks[channel], map[string]look{}
	for _, name := range names {
		info, err := dir.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		l, known := old[name]
		if !known || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
			next[name] = look{info.Size(), info.ModTime(), now}
			continue
		}
		next[name] = l
		wait := settle
		switch {
		case l.size == 0:
			wait = settleNone
		case now.Sub(l.since) >= settle && !finished(dir, name):
			wait = settleOpen
		}
		if now.Sub(l.since) >= wait {
			ready = append(ready, name)
		}
	}
	w.looks[channel] = next
	return ready
}

// finished looks for the end mark of formats that have one. Scanners pause
// between two pages, longer than any fixed time.
func finished(dir *os.Root, name string) bool {
	var mark []byte
	switch strings.ToLower(path.Ext(name)) {
	case ".pdf":
		mark = []byte("%%EOF")
	case ".jpg", ".jpeg":
		mark = []byte{0xff, 0xd9}
	default:
		return true
	}
	f, info, err := openFile(dir, name)
	if err != nil {
		return true // take reports it
	}
	defer func() { _ = f.Close() }()
	tail := make([]byte, min(info.Size(), tailLength))
	if _, err := f.ReadAt(tail, info.Size()-int64(len(tail))); err != nil && !errors.Is(err, io.EOF) {
		return true
	}
	return bytes.Contains(tail, mark)
}

// openFile opens regular files only. Without O_NONBLOCK a pipe put in place
// of the file would hang.
func openFile(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// take copies a file, hands it over and moves it away. Files that were taken
// in but could not be moved are known by name, size and time.
func (w *watcher) take(ctx context.Context, c feed.Channel, dir *os.Root, name string) error {
	f, before, err := openFile(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if errors.Is(err, fs.ErrPermission) {
		return feed.Problemf("The server may not read the file “%s”.", name)
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	key := fmt.Sprintf("watch:%d:%d:%+q", before.Size(), before.ModTime().UnixNano(), name)
	seen, err := c.Seen(ctx, w.app, key, 0)
	if err != nil {
		return err
	}
	if !seen {
		var refused feed.Refused
		err := w.ingest(ctx, c, f, before, name)
		switch {
		case errors.Is(err, errChanged):
			return nil
		case errors.As(err, &refused):
			w.app.Log.Warn("file not accepted", "channel", c.ID, "code", refused.Code)
			return w.fail(dir, name, refused.Error())
		case err != nil:
			return err
		}
		if err := w.app.DB.Tx(c.Acting(context.WithoutCancel(ctx)), func(ctx context.Context, tx pgx.Tx) error {
			return c.MarkSeen(ctx, tx, key, "")
		}); err != nil {
			return err
		}
	}
	if err := move(dir, name, doneDir); err != nil {
		w.app.Log.Error("move file", "channel", c.ID, "err", err)
		return feed.Problemf("“%s” was taken in but cannot be moved to “%s”. May the server write into the folder?", name, doneDir)
	}
	// Forget it, so that a new file of the same name and time is taken in.
	return w.app.DB.Tx(c.Acting(context.WithoutCancel(ctx)), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from mail_seen where channel_id = $1 and mail_key = $2`, c.ID, key)
		return err
	})
}

var errChanged = errors.New("the file changed while it was read")

func (w *watcher) ingest(ctx context.Context, c feed.Channel, f *os.File, before fs.FileInfo, name string) error {
	copied, err := feed.Spool(w.app, f, w.app.Config.MaxUpload)
	if errors.Is(err, feed.ErrTooLarge) {
		return feed.Refused{Code: "too_large"}
	}
	if err != nil {
		return err
	}
	defer func() { _ = copied.Close() }()
	after, err := f.Stat()
	if err != nil {
		return err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || copied.Size != before.Size() {
		return errChanged // somebody still writes; settled starts again
	}
	_, err = c.Take(ctx, w.app, model.Source{Kind: model.SourceWatch}, feed.Clean(name), "", copied)
	return err
}

func (w *watcher) fail(dir *os.Root, name, reason string) error {
	if err := move(dir, name, failedDir); err != nil {
		w.app.Log.Error("move file", "err", err)
		return feed.Problemf("“%s” was not accepted (%s) and cannot be moved to “%s”.", name, reason, failedDir)
	}
	// The reason is a help only.
	if f, err := dir.OpenFile(path.Join(failedDir, name+reasonExt), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o660); err == nil {
		_, _ = fmt.Fprintf(f, "Not accepted: %s.\n", reason)
		_ = f.Close()
	}
	return nil
}

// move never overwrites: a name that exists gets a number.
func move(dir *os.Root, name, to string) error {
	ext := path.Ext(name)
	target := path.Join(to, name)
	for i := 2; ; i++ {
		if _, err := dir.Lstat(target); errors.Is(err, fs.ErrNotExist) {
			return dir.Rename(name, target)
		} else if err != nil {
			return err
		}
		target = path.Join(to, fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext))
	}
}

// Check tries out a channel of kind watch.
func Check(_ context.Context, a *app.App, c feed.Channel) (string, error) {
	dir, err := open(a, c)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	names, err := list(dir)
	if err != nil {
		return "", feed.Problem("The server may not read the folder.")
	}
	if err := prepare(dir); err != nil {
		return "", err
	}
	return fmt.Sprintf("The folder is there. Files waiting: %d.", len(names)), nil
}
