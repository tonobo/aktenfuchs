package cli

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aktenfuchs/internal/backup/keys"
)

func TestZIPThatIsNotCompleteIsRemoved(t *testing.T) {
	t.Parallel()
	for ok, want := range map[bool]bool{true: true, false: false} {
		name := filepath.Join(t.TempDir(), "x.zip")
		z, err := newZip(name)
		if err != nil {
			t.Fatal(err)
		}
		w, err := z.create("a/b.pdf")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, "x")
		if err := z.finish(ok); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(name); (err == nil) != want {
			t.Errorf("finished %v: %v", ok, err)
		}
		if ok {
			if _, err := newZip(name); err == nil {
				t.Error("an existing file is overwritten")
			}
		}
	}
}

func TestFolderKeepsInside(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f, err := newFolder(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.finish(true) }()
	for _, name := range []string{"../evil", "a/../../evil", "/evil"} {
		if w, err := f.create(name); err == nil {
			_ = w.Close()
			if _, err := os.Stat(filepath.Join(dir, "evil")); err == nil {
				t.Errorf("%s was written outside", name)
			}
		}
	}
}

func TestTitlesCannotControlTheTerminal(t *testing.T) {
	t.Parallel()
	if got := clean("a\x1b[2J\u009bb\nc"); got != "a [2J b c" {
		t.Errorf("%q", got)
	}
}

// The public half comes only after somebody has typed the key in again.
func TestNewKey(t *testing.T) {
	t.Parallel()
	for _, right := range []bool{true, false} {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := NewKey(t.Context(), &Console{In: inR, Out: outW, Err: io.Discard}, nil, nil)
			_ = outW.Close()
			done <- err
		}()
		var secret keys.Recovery
		var public string
		lines := bufio.NewScanner(outR)
		for lines.Scan() {
			if k := regexp.MustCompile(`AFR1-\S+`).FindString(lines.Text()); k != "" {
				secret, _ = keys.ParseRecovery(k)
				if !right {
					k = keys.NewRecovery().Text()
				}
				go func() { _, _ = io.WriteString(inW, k+"\n") }()
			}
			if strings.HasPrefix(lines.Text(), "AFP1-") {
				public = lines.Text()
			}
		}
		if err := <-done; (err == nil) != right || (public != "") != right {
			t.Fatalf("typed in right: %v; %v, %q", right, err, public)
		}
		if right {
			want, err := secret.Public()
			if err != nil {
				t.Fatal(err)
			}
			if got, err := keys.ParsePublicText(public); err != nil || got.ID() != want.ID() {
				t.Errorf("%v: another public half", err)
			}
		}
	}
}
