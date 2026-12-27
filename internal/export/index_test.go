package export

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	listPattern   = regexp.MustCompile(`(?s)<ul id="list">(.*?)</ul>`)
	statusPattern = regexp.MustCompile(`(?s)<p class="soft" id="status"[^>]*>(.*?)</p>`)
)

// The page has to work from a disc: opened as a file, without any server.
func TestIndexInBrowser(t *testing.T) {
	t.Parallel()
	browser, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("chromium is not installed")
	}
	s := start(t, nil, false)
	archive(t, s)
	dir := mustExport(t, s, "--tenant", "Anna")
	for name, c := range map[string]struct {
		hash, status string
		want, not    []string
	}{
		"everything":      {"", "2 documents", []string{"Stromrechnung März &lt;b&gt;", "Post von der Schule", "thumbnail.jpg"}, []string{"<b>"}},
		"text, no accent": {"#q=grosse+kwh", "1 document", []string{"Stromrechnung", "<mark>Größe</mark>"}, []string{"Schule"}},
		"amount":          {"#q=89,90", "1 document", []string{"Stromrechnung"}, []string{"Schule"}},
		"tag":             {"#q=rechnung+haus", "Nothing found", nil, []string{"<li>"}},
		"mail":            {"#q=museum", "1 document", []string{schoolFile + ".html"}, []string{"Stromrechnung"}},
	} {
		t.Run(name, func(t *testing.T) {
			out := dump(t, browser, filepath.Join(dir, "index.html")+c.hash)
			list, status := listPattern.FindSubmatch(out), statusPattern.FindSubmatch(out)
			if list == nil || status == nil {
				t.Fatalf("no list in\n%s", out)
			}
			if string(status[1]) != c.status {
				t.Errorf("status %q, want %q", status[1], c.status)
			}
			for _, w := range c.want {
				if !strings.Contains(string(list[1]), w) {
					t.Errorf("%q is missing in\n%s", w, list[1])
				}
			}
			for _, w := range c.not {
				if strings.Contains(string(list[1]), w) {
					t.Errorf("%q is in\n%s", w, list[1])
				}
			}
		})
	}
}

// dump returns the page as the browser has it after running the scripts.
func dump(t *testing.T, browser, page string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second) // a busy machine takes long to start it
	defer cancel()
	cmd := exec.CommandContext(ctx, browser, "--headless", "--disable-gpu", "--no-first-run", "--lang=en-US", "--user-data-dir="+t.TempDir(),
		"--virtual-time-budget=5000", "--dump-dom", "file://"+page)
	cmd.Env = append(os.Environ(), "LANGUAGE=en_US", "LANG=en_US.UTF-8")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("chromium: %v\n%s", err, stderr.Bytes())
	}
	return out
}

// Windows opens a page inside a ZIP file by unpacking the page alone.
func TestIndexWithoutTheRest(t *testing.T) {
	t.Parallel()
	browser, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("chromium is not installed")
	}
	s := start(t, nil, false)
	archive(t, s)
	page, err := os.ReadFile(filepath.Join(mustExport(t, s, "--tenant", "Anna"), "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), `<a href="list.html">`) {
		t.Error("without scripts the page does not lead to the list")
	}
	alone := filepath.Join(t.TempDir(), "index.html")
	if err := os.WriteFile(alone, page, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := string(dump(t, browser, alone)); !strings.Contains(out, `id="warning">The documents are missing next to this page.`) || strings.Contains(out, `<div id="plain">`) {
		t.Errorf("no hint in\n%s", out)
	}
}

// Every link of the plain list leads to a file.
func TestList(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	dir := mustExport(t, s, "--tenant", "Anna")
	b, err := os.ReadFile(filepath.Join(dir, "list.html"))
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	links := regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(links) != 5 { // the search, two for the bill, two for the mail
		t.Errorf("links: %q", links)
	}
	for _, l := range links {
		if _, err := os.Stat(filepath.Join(dir, l[1])); err != nil {
			t.Error(err)
		}
	}
	if strings.Contains(page, "<script") || !strings.Contains(page, "Stromrechnung März &lt;b&gt;</a>") || strings.Index(page, "<h2>2025") > strings.Index(page, "<h2>2024") {
		t.Errorf("list:\n%s", page)
	}
}
