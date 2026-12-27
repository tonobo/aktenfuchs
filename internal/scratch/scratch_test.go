package scratch

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The test starts itself as a process that is killed while it works.
func TestMain(m *testing.M) {
	if base := os.Getenv("SCRATCH_TEST_BASE"); base != "" {
		dir, _, err := Open(base)
		if err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "clean.pdf"), []byte("x"), 0o600); err != nil {
			panic(err)
		}
		time.Sleep(time.Minute)
	}
	os.Exit(m.Run())
}

func TestWhatAKilledProcessLeaves(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	other := filepath.Join(base, "pdf-of-somebody-else")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // this test
	cmd.Env = append(os.Environ(), "SCRATCH_TEST_BASE="+base)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	find := func() []string {
		found, _ := filepath.Glob(filepath.Join(base, prefix+"*", "clean.pdf"))
		return found
	}
	for end := time.Now().Add(10 * time.Second); len(find()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it does not start")
		}
	}
	_, done, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if len(find()) != 1 {
		t.Error("the files of a process that works are gone")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	dir, done2, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(find()) != 0 {
		t.Error("the files of the killed process are still there")
	}
	done2()
	if _, err := os.Stat(dir); err == nil {
		t.Error("a process that ends leaves its directory")
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("that was not ours")
	}
}

func TestManyStartAtOnce(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			dir, done, err := Open(base)
			if err != nil {
				t.Error(err)
				return
			}
			defer done()
			for range 20 {
				time.Sleep(time.Millisecond)
				if _, err := os.Stat(dir); err != nil {
					t.Error("removed while in use")
					return
				}
			}
		})
	}
	wg.Wait()
}
