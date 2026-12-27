package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const (
	wholePDF = "%PDF-1.4\n...\n%%EOF\n"
	halfPDF  = "%PDF-1.4\n..."
)

type watchTest struct {
	*apptest.Server
	t    *testing.T
	ing  *feedtest.Ingestor
	root string
	dir  string // of anna
	c    feed.Channel
	w    *watcher
	at   time.Time
}

func start(t *testing.T) *watchTest {
	t.Helper()
	x := &watchTest{t: t, ing: &feedtest.Ingestor{}, root: t.TempDir(), at: time.Now()}
	x.dir = filepath.Join(x.root, "anna")
	if err := os.Mkdir(x.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	x.Server = apptest.New(t, apptest.Options{Modules: []func(*app.App) error{x.ing.Register}, Config: func(c *config.Config) {
		c.WatchRoot, c.MaxUpload = x.root, 1000
	}})
	x.c = feedtest.Channel(t, x.Server, x.User("Anna"), model.ChannelWatch, feed.Config{Path: "anna"}, "")
	x.w = x.watcher()
	return x
}

func (x *watchTest) watcher() *watcher {
	w := newWatcher(x.App)
	w.now = func() time.Time { return x.at }
	return w
}

func (x *watchTest) write(name, content string) {
	x.t.Helper()
	if err := os.WriteFile(filepath.Join(x.dir, name), []byte(content), 0o644); err != nil {
		x.t.Fatal(err)
	}
}

// poll looks at the folder, waits for d on the clock of the test and looks
// again.
func (x *watchTest) poll(d time.Duration) (err error) {
	x.t.Helper()
	for range 2 {
		if _, e := x.w.poll(x.t.Context(), x.c); e != nil {
			err = e
		}
		x.at = x.at.Add(d)
	}
	_, e := x.w.poll(x.t.Context(), x.c)
	return errors.Join(err, e)
}

func (x *watchTest) names(sub string) (names []string) {
	x.t.Helper()
	entries, err := os.ReadDir(filepath.Join(x.dir, sub))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		x.t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names
}

func (x *watchTest) taken() (names []string) {
	for _, g := range x.ing.Taken() {
		names = append(names, g.Name)
	}
	return names
}

func TestTakesFinishedFiles(t *testing.T) {
	t.Parallel()
	x := start(t)
	x.write("scan.pdf", wholePDF)
	x.write("notes.txt", "hello")
	x.write("upload.pdf.part", halfPDF)
	x.write(".hidden.pdf", wholePDF)
	x.write("~$brief.docx", "x")
	if _, err := x.w.poll(t.Context(), x.c); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); len(got) != 0 {
		t.Errorf("taken at first sight: %v", got)
	}
	if err := x.poll(settle); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); !slices.Equal(got, []string{"notes.txt", "scan.pdf"}) {
		t.Errorf("taken %v", got)
	}
	if g := x.ing.Taken()[1]; g.Tenant != x.c.Tenant || g.Channel != x.c.ID || g.Source.Kind != model.SourceWatch || string(g.Data) != wholePDF {
		t.Errorf("%+v", g)
	}
	if got := x.names("done"); !slices.Equal(got, []string{"notes.txt", "scan.pdf"}) {
		t.Errorf("done: %v", got)
	}
	if got := x.names("."); len(got) != 3 {
		t.Errorf("left: %v", got)
	}
	// The next scan with the same name overwrites nothing.
	x.write("scan.pdf", wholePDF+"2")
	if err := x.poll(settle); err != nil {
		t.Fatal(err)
	}
	if got := x.names("done"); !slices.Equal(got, []string{"notes.txt", "scan (2).pdf", "scan.pdf"}) {
		t.Errorf("done: %v", got)
	}
}

func TestWaitsForSlowWriters(t *testing.T) {
	t.Parallel()
	x := start(t)
	content := ""
	for range 5 { // a page every few seconds
		content += halfPDF
		x.write("scan.pdf", content)
		if err := x.poll(settle / 2); err != nil {
			t.Fatal(err)
		}
	}
	// No change for longer, but the end is missing.
	if err := x.poll(settle); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); len(got) != 0 {
		t.Fatalf("taken too early: %v", got)
	}
	x.write("scan.pdf", content+"\n%%EOF")
	if err := x.poll(settle); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); len(got) != 1 {
		t.Errorf("not taken when finished: %v", got)
	}
	// A file that never gets its end is taken at last: better broken than lost.
	x.write("broken.pdf", halfPDF)
	x.write("empty.pdf", "")
	if err := x.poll(settleOpen); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); !slices.Equal(got, []string{"scan.pdf", "broken.pdf"}) {
		t.Errorf("taken %v", got)
	}
}

func TestRefusedAndFailedFiles(t *testing.T) {
	t.Parallel()
	x := start(t)
	x.write("large.txt", strings.Repeat("x", 1001))
	x.write("odd.xyz", "odd")
	x.write("later.txt", "later")
	x.write("fine.txt", "fine")
	broken := true
	x.ing.Answer = func(g feedtest.Taken) (string, error) {
		switch {
		case g.Name == "odd.xyz":
			return "unsupported", nil
		case g.Name == "later.txt" && broken:
			return "internal", nil
		}
		return "", nil
	}
	if err := x.poll(settle); err == nil {
		t.Error("the failure is not reported")
	}
	if got := x.names("failed"); !slices.Equal(got, []string{"large.txt", "large.txt.reason.txt", "odd.xyz", "odd.xyz.reason.txt"}) {
		t.Errorf("failed: %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(x.dir, "failed", "odd.xyz.reason.txt")); !strings.Contains(string(b), "not supported") {
		t.Errorf("reason %q", b)
	}
	if got := x.taken(); !slices.Equal(got, []string{"fine.txt"}) {
		t.Errorf("one bad file stops the others: %v", got)
	}
	broken = false
	if err := x.poll(settle); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); !slices.Equal(got, []string{"fine.txt", "later.txt"}) {
		t.Errorf("not made up for: %v", got)
	}
}

// Links and pipes lead nowhere, neither out of the root nor to a neighbour.
func TestNoWayOut(t *testing.T) {
	t.Parallel()
	x := start(t)
	ben := filepath.Join(x.root, "ben")
	secret := filepath.Join(t.TempDir(), "secret.txt")
	for _, err := range []error{
		os.Mkdir(ben, 0o755),
		os.WriteFile(secret, []byte("secret"), 0o644),
		os.WriteFile(filepath.Join(ben, "ben.txt"), []byte("ben"), 0o644),
		os.Symlink(secret, filepath.Join(x.dir, "a.txt")),
		os.Symlink("../ben/ben.txt", filepath.Join(x.dir, "b.txt")),
		os.Symlink(ben, filepath.Join(x.root, "link")),
		syscall.Mkfifo(filepath.Join(x.dir, "pipe.txt"), 0o644),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := x.poll(time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); len(got) != 0 {
		t.Errorf("taken %v", got)
	}
	for _, p := range []string{"link", "link/deeper", "../anna", "/etc", "missing"} {
		c := x.c
		c.Config.Path = p
		if _, err := Check(t.Context(), x.App, c); err == nil {
			t.Errorf("opened %q", p)
		}
	}
	// Somebody replaces the target of the moves by a link.
	if err := os.Symlink(ben, filepath.Join(x.dir, "done")); err != nil {
		t.Fatal(err)
	}
	x.write("c.txt", "c")
	if err := x.poll(settle); err == nil {
		t.Error("a link as target is accepted")
	}
	if entries, _ := os.ReadDir(ben); len(entries) != 1 {
		t.Errorf("something was moved to ben: %v", entries)
	}
}

func TestFolderWithoutWriteAccess(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root may write everywhere")
	}
	x := start(t)
	x.write("scan.pdf", wholePDF)
	if err := os.Chmod(x.dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(x.dir, 0o755) })
	if err := x.poll(settle); err == nil {
		t.Error("no error")
	}
	if _, err := Check(t.Context(), x.App, x.c); err == nil || !strings.Contains(err.Error(), "may not write") {
		t.Errorf("check: %v", err)
	}
	if got := x.taken(); len(got) != 0 {
		t.Errorf("taken without a place to put it: %v", got)
	}
}

// The process dies after a file was stored and before it was moved.
func TestCrashBeforeMove(t *testing.T) {
	t.Parallel()
	x := start(t)
	x.write("scan.pdf", wholePDF)
	for _, d := range []string{"done", "failed"} {
		if err := os.Mkdir(filepath.Join(x.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(x.dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(x.dir, 0o755) })
	if os.Getuid() == 0 {
		t.Skip("root may write everywhere")
	}
	if err := x.poll(settle); err == nil {
		t.Error("no error although the file cannot be moved")
	}
	if err := os.Chmod(x.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	x.w = x.watcher() // another process
	if err := x.poll(settle); err != nil {
		t.Fatal(err)
	}
	if got := x.taken(); len(got) != 1 {
		t.Errorf("taken %v", got)
	}
	if got := x.names("done"); len(got) != 1 {
		t.Errorf("done: %v", got)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mail_seen`); n != 0 {
		t.Errorf("%d rows left", n)
	}
}

func TestCheckCountsFiles(t *testing.T) {
	t.Parallel()
	x := start(t)
	x.write("scan.pdf", wholePDF)
	if detail, err := Check(t.Context(), x.App, x.c); err != nil || !strings.Contains(detail, "waiting: 1") {
		t.Errorf("%q, %v", detail, err)
	}
	x.App.Config.WatchRoot = ""
	if _, err := Check(t.Context(), x.App, x.c); err == nil || !strings.Contains(err.Error(), "AKTENFUCHS_WATCH_ROOT") {
		t.Errorf("%v", err)
	}
}

// The module as a process runs it.
func TestRegister(t *testing.T) {
	t.Parallel()
	x := start(t)
	if err := Register(x.App); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- x.App.Serve(ctx, []app.Role{app.RoleIngest}, nil) }()
	x.Eventually("a look at the folder", func() bool {
		return dbtest.Get[bool](x.Env, `select last_ok_at is not null from channels where id = $1`, x.c.ID)
	})
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}
