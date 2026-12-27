package backup

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"testing"
	"time"

	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const standIn = "AKTENFUCHS_TEST_STAND_IN"

// TestStandIn is the stand-in for S3 in a process of its own, so that its
// memory does not count.
func TestStandIn(t *testing.T) {
	mode := os.Getenv(standIn)
	if mode == "" {
		t.Skip("only for TestLarge")
	}
	s := s3test.New(t)
	if mode == "forgets" {
		s.Lie(s3test.Forgets)
	}
	fmt.Println("at", s.URL)
	_, _ = io.Copy(io.Discard, os.Stdin) // until the other process ends
}

func otherProcess(t *testing.T, keeps bool) (url string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStandIn$")
	cmd.Env = append(os.Environ(), standIn+"="+map[bool]string{true: "keeps", false: "forgets"}[keeps])
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	if _, err := fmt.Fscanf(out, "at %s\n", &url); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()
	return url
}

// TestLarge measures time, memory and size with much data. It runs only with
// AKTENFUCHS_TEST_BACKUP_MB set. Above 2000 the target keeps no contents, so
// nothing is restored, and the check rightly finds that objects are damaged.
func TestLarge(t *testing.T) {
	mb, _ := strconv.Atoi(os.Getenv("AKTENFUCHS_TEST_BACKUP_MB"))
	if mb == 0 {
		t.Skip("AKTENFUCHS_TEST_BACKUP_MB is not set")
	}
	w := newWorld(t).small()
	restores := mb <= 2000
	w.store.URL = otherProcess(t, restores)
	w.setup()
	if w.target.Test == nil || !w.target.protected() {
		t.Fatal("not protected")
	}
	const size = 500_000 // as a scan of some pages
	ids := make([]model.ID, mb*1_000_000/size)
	numbers := make([]int, len(ids))
	for i := range ids {
		numbers[i], ids[i] = i, w.Document(w.firm, fmt.Sprintf("Dokument %d", i))
	}
	w.must(parallel(t.Context(), 8, numbers, func(_ context.Context, i int) error {
		b := make([]byte, size/2+i*7919%size)
		_, _ = rand.NewChaCha8([32]byte{byte(i), byte(i >> 8), byte(i >> 16), 9}).Read(b)
		w.file(w.firm, ids[i], "original", b)
		return nil
	}))
	w.Exec(`insert into pages select id, 1, repeat(md5(id::text) || ' Text der Seite ', 60), 'pdf_text' from documents where title like 'Dokument%'`)
	w.Exec(`insert into chunks (tenant_id, document_id, idx, text, embedding) select tenant_id, id, g, repeat(md5(id::text) || ' ', 30),
		(select array_agg(sin(i * g + hashtext(id::text)))::vector from generate_series(1, 1024) i) from documents, generate_series(0, 1) g where title like 'Dokument%'`)
	t.Logf("database: %s, files %d MB", dbtest.Get[string](w.Env, `select pg_size_pretty(pg_database_size(current_database()))`), dbtest.Get[int64](w.Env, `select sum(size)::bigint from blobs`)/1e6)

	measure := func(what string, fn func() error) {
		stop, peak := make(chan struct{}), make(chan uint64)
		runtime.GC()
		go func() {
			var m runtime.MemStats
			var most uint64
			for {
				runtime.ReadMemStats(&m)
				most = max(most, m.HeapAlloc)
				select {
				case <-stop:
					peak <- most
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
		}()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		err := fn()
		took := time.Since(start)
		close(stop)
		t.Logf("%s: %v, heap at most %d MB above the start", what, took.Round(time.Millisecond), (int64(<-peak)-int64(before.HeapAlloc))/1e6)
		w.must(err)
	}
	report := func() {
		t.Logf("  sent %s", dbtest.Get[string](w.Env, `select pg_size_pretty(added_bytes) || ' of ' || pg_size_pretty(bytes) || ', ' || cardinality(objects) || ' objects' from backup_snapshots order by created_at desc limit 1`))
	}
	var start time.Time
	w.s.hook = func(step string) error {
		switch step {
		case "files":
			start = time.Now()
		case "copied":
			t.Logf("  the transaction of the snapshot: %v", time.Since(start).Round(time.Millisecond))
		}
		return nil
	}
	measure("first snapshot, a yearly archive", w.run)
	report()
	if !restores { // or the archive that the target forgot is made again
		w.Exec(`update backup_objects set bad = false`)
		w.Exec(`update backup_snapshots set bad = false`)
	}
	w.later(day24)
	for i := range 10 {
		w.doc(w.firm, fmt.Sprintf("Neu %d", i), random(5000+i, size))
	}
	measure("the next day, 10 new documents", w.run)
	report()
	if len(w.target.Problems) > 0 && restores {
		t.Errorf("%+v", w.target.Problems)
	}
	if !restores {
		return
	}
	b := w.open(w.keys[0].Text)
	f, err := b.Snapshots(t.Context(), time.Time{})
	w.must(err)
	w.must(b.Index(t.Context()))
	s := f.Snapshots[len(f.Snapshots)-1]
	measure("verify", func() error {
		c, err := s.Verify(t.Context(), nil)
		if len(c.Problems) > 0 {
			t.Errorf("%v", c.Problems)
		}
		return err
	})
	d := w.emptyDatabase()
	measure("restore", func() error { _, err := w.restore(s, d); return err })
}
