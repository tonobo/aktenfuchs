package tool

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoSecrets(t *testing.T) {
	t.Setenv("AKTENFUCHS_SECRET_KEY", "geheim")
	t.Setenv("TESSDATA_PREFIX", "/data")
	out, err := Command(t.Context(), t.TempDir(), "env").Output()
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out); strings.Contains(s, "geheim") || !strings.Contains(s, "PATH=") || !strings.Contains(s, "TESSDATA_PREFIX=/data") {
		t.Errorf("%s", s)
	}
}

// Every program that the server starts goes through Command.
func TestOneWayToStartPrograms(t *testing.T) {
	seen := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path) //nolint:gosec // our own source
			if err != nil {
				return err
			}
			seen++
			for _, call := range []string{"exec.Command", "os.StartProcess", "syscall.Exec", "syscall.ForkExec", "exec.Cmd{"} {
				if bytes.Contains(b, []byte(call)) && !strings.HasSuffix(path, "internal/tool/tool.go") {
					t.Errorf("%s uses %s", path, call)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if seen < 100 {
		t.Errorf("only %d files", seen)
	}
}
