package backup

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/cli"
	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
)

func write(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (w *world) command(in string, args ...string) (out, errOut string, err error) {
	var o, e bytes.Buffer
	c := &commandLine{&cli.Console{In: strings.NewReader(in), Out: &o, Err: &e}, app.Env{App: w.App, Config: w.App.Config}, w.s}
	err = c.run(w.t.Context(), args)
	return o.String(), e.String(), err
}

// From nothing to a restored server, only with commands.
func TestCommands(t *testing.T) {
	t.Parallel()
	w := newWorld(t).small()
	access := write(t, "access", "\ufeff"+s3test.AccessKey+"\r\n"+s3test.Secret+"\r\n") // as Notepad writes it

	// Somebody reads the keys and types them in again.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	var recovery []string
	go func() {
		key := regexp.MustCompile(`AFR1-\S+`)
		lines := bufio.NewScanner(outR)
		for lines.Scan() {
			if k := key.FindString(lines.Text()); k != "" {
				if recovery = append(recovery, k); len(recovery) == 2 {
					go func() {
						_, _ = io.WriteString(inW, strings.ToLower(recovery[0])+"\n"+strings.ReplaceAll(recovery[1], "-", " ")+"\n")
					}()
				}
			}
		}
	}()
	go func() {
		c := &commandLine{&cli.Console{In: inR, Out: outW, Err: io.Discard}, app.Env{App: w.App, Config: w.App.Config}, w.s}
		err := c.run(t.Context(), []string{"setup", "--name", "Extern", "--endpoint", w.store.URL, "--region", s3test.Region, "--bucket", s3test.Bucket, "--access-key-file", access, "--cleanup-days", "30", "--private"})
		_ = outW.Close()
		done <- err
	}()
	w.must(<-done)
	if _, errOut, err := w.command("", "run"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	key := write(t, "key", recovery[1]+"\n")
	if out, _, err := w.command("", "status"); err != nil || !strings.Contains(out, "1 snapshots") || strings.Contains(out, recovery[0]) {
		t.Errorf("%v\n%s", err, out)
	}
	out, _, err := w.command("", "list", "--recovery-key-file", key)
	if err != nil || !strings.Contains(out, "yearly archive") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, _, err = w.command("", "list", "--recovery-key-file", key, "--documents"); err != nil || !strings.Contains(out, "2025-03-14  Anna: Stromrechnung  (Stadtwerke Beispiel)") || strings.Contains(out, "Weg damit") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, _, err = w.command(recovery[0]+"\n", "verify"); err != nil { // the key through a pipe
		t.Errorf("%v\n%s", err, out)
	}
	code := regexp.MustCompile(`works: (\S+)`).FindStringSubmatch(out)
	if code == nil {
		t.Fatalf("no code: %s", out)
	}
	if _, _, err := w.command(code[1]+"\n", "proof"); err != nil {
		t.Error(err)
	}
	if _, _, err := w.command("", "key", "remove", "--name", "Recovery key 1"); err == nil {
		t.Error("only one key is left")
	}
	if _, _, err := w.command("falsch\n", "verify"); err == nil {
		t.Error("a wrong key is accepted")
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from backup_snapshots where proved_at is not null`); n != 1 {
		t.Error("the proof was not noted")
	}

	// Without the server, typed in, and nobody knows the folder any more.
	typed := strings.Join([]string{w.store.URL, s3test.Region, s3test.Bucket, s3test.ReadKey, s3test.ReadSecret, recovery[0]}, "\n") + "\n"
	var typedOut bytes.Buffer
	if err := cli.List(t.Context(), &cli.Console{In: strings.NewReader(typed), Out: &typedOut, Err: io.Discard}, &cli.Source{}, nil); err != nil || !strings.Contains(typedOut.String(), "yearly archive") {
		t.Errorf("%v\n%s", err, typedOut.String())
	}

	// A new server: other passwords, another secret key, an empty database.
	d := w.emptyDatabase()
	cfg := &config.Config{DatabaseURL: d.app, MigrateDatabaseURL: d.dsn}
	restore := func(extra ...string) (string, error) {
		var o, e bytes.Buffer
		c := &commandLine{&cli.Console{In: strings.NewReader(""), Out: &o, Err: &e}, app.Env{App: w.App, Config: cfg}, w.s}
		err := c.run(t.Context(), append([]string{"restore", "--endpoint", w.store.URL, "--region", s3test.Region, "--bucket", s3test.Bucket,
			"--access-key-file", write(t, "read", s3test.ReadKey+"\n"+s3test.ReadSecret), "--recovery-key-file", key}, extra...))
		return o.String() + e.String(), err
	}
	secretFile := filepath.Join(t.TempDir(), "secret")
	if out, err := restore("--secret-key-file", secretFile); err != nil {
		t.Fatalf("%v\n%s", err, out)
	} else if strings.Contains(out, base64.StdEncoding.EncodeToString(w.App.Config.SecretKey)) {
		t.Error("the secret key is in the output")
	}
	b, err := os.ReadFile(secretFile)
	if err != nil || strings.TrimSpace(string(b)) != base64.StdEncoding.EncodeToString(w.App.Config.SecretKey) {
		t.Errorf("the secret key was not kept: %v", err)
	}
	again := filepath.Join(t.TempDir(), "again")
	if _, err := restore("--secret-key-file", again); err == nil {
		t.Error("restored over a database with data")
	}
	if _, err := os.Stat(again); err == nil {
		t.Error("an empty file for the secret key is left")
	}
	if _, _, err := w.command("", "run"); err != nil {
		t.Error(err)
	}
	// With two backups in the bucket somebody has to choose.
	if _, _, err := w.command("", "setup", "--name", "Zwei", "--endpoint", w.store.URL, "--region", s3test.Region, "--bucket", s3test.Bucket, "--access-key-file", access, "--private"); err != nil {
		t.Error(err)
	}
	if _, err := restore("--secret-key-file", filepath.Join(t.TempDir(), "two")); err == nil || !strings.Contains(err.Error(), "--prefix") {
		t.Errorf("two backups: %v", err)
	}
	if e := (&commandLine{&cli.Console{In: strings.NewReader(""), Out: io.Discard, Err: io.Discard}, app.Env{App: w.App, Config: cfg}, w.s}).run(t.Context(), []string{"run"}); e == nil {
		t.Error("a command of the server runs without its settings")
	}
}

// copyTo stores the newest content of the bucket as files, as a tool for S3 would.
func (w *world) copyTo(dir string) {
	w.t.Helper()
	for _, v := range w.store.All() {
		if v.Marker {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(v.Name))
		w.must(os.MkdirAll(filepath.Dir(path), 0o700))
		w.must(os.WriteFile(path, v.Body, 0o600))
	}
}

// build makes a program. It reads the source as well, or "go test" would not
// notice a change and show an old result.
func build(t *testing.T, args ...string) string {
	t.Helper()
	for _, f := range []string{"../../docs/backup-decrypt/main.go", "../../cmd/aktenfuchs-backup/main.go"} {
		if _, err := os.ReadFile(f); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(t.TempDir(), "tool")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.CommandContext(t.Context(), "go", append([]string{"build", "-o", bin}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return bin
}

// The small program works on a copy of the backup, with nothing else around:
// no configuration, no database, an empty environment.
func TestProgramForAnyComputer(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	copied, out := t.TempDir(), t.TempDir()
	w.copyTo(copied)
	bin := build(t, "aktenfuchs/cmd/aktenfuchs-backup")
	key := write(t, "key", "\ufeff"+w.keys[0].Text+"\r\n")
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(context.WithoutCancel(t.Context()), bin, args...)
		cmd.Env, cmd.Dir = []string{"PATH=/nonexistent"}, out
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	if s, err := run("list", "--dir", copied, "--recovery-key-file", key); err != nil || strings.Contains(s, "STORED AT") {
		t.Errorf("%v\n%s", err, s)
	}
	if s, err := run("verify", "--dir", copied, "--recovery-key-file", key); err != nil {
		t.Errorf("%v\n%s", err, s)
	}
	if s, err := run("extract", "--dir", copied, "--recovery-key-file", key, "--to", "dokumente"); err != nil {
		t.Fatalf("%v\n%s", err, s)
	}
	want := random(1, 300_000)
	path := "Anna/2025/Stadtwerke-Beispiel/2025-03-14_Stadtwerke-Beispiel_Stromrechnung.pdf"
	if b, err := os.ReadFile(filepath.Join(out, "dokumente", filepath.FromSlash(path))); err != nil || !bytes.Equal(b, want) {
		t.Errorf("%v", err)
	}
	if _, err := run("extract", "--dir", copied, "--recovery-key-file", key, "--to", "dokumente"); err == nil {
		t.Error("written into a folder with files")
	}
	if s, err := run("extract", "--dir", copied, "--recovery-key-file", key, "--zip", "alles.zip"); err != nil {
		t.Fatalf("%v\n%s", err, s)
	}
	z, err := zip.OpenReader(filepath.Join(out, "alles.zip"))
	w.must(err)
	defer func() { _ = z.Close() }()
	f, err := z.Open(path)
	w.must(err)
	if b, err := io.ReadAll(f); err != nil || !bytes.Equal(b, want) {
		t.Errorf("in the ZIP file: %v", err)
	}
	if s, err := run("extract", "--dir", copied, "--recovery-key-file", key, "--archives", "--to", "jahr"); err != nil {
		t.Errorf("%v\n%s", err, s)
	}
	if list, err := filepath.Glob(filepath.Join(out, "jahr", "*", "*.zip")); err != nil || len(list) != 3 {
		t.Errorf("%d archives, %v", len(list), err)
	}

	// Damage is an exit code, and a file that is not complete is not left.
	objects, err := filepath.Glob(filepath.Join(copied, "fuchs", "*", "objects", "*"))
	w.must(err)
	for _, o := range objects {
		w.must(os.Truncate(o, 10))
	}
	for _, args := range [][]string{{"verify"}, {"extract", "--zip", "kaputt.zip"}} {
		if s, err := run(append(args, "--dir", copied, "--recovery-key-file", key)...); err == nil {
			t.Errorf("%v of a damaged copy: %s", args, s)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "kaputt.zip")); err == nil {
		t.Error("a ZIP file that is not complete is left")
	}
}

// The program of the documentation reads a backup without any code of
// aktenfuchs, so the format is what docs/backup.md says.
func TestDecryptWithoutAktenfuchs(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	copied, out := t.TempDir(), filepath.Join(t.TempDir(), "out")
	w.copyTo(copied)
	list, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "../../docs/backup-decrypt/main.go").CombinedOutput()
	if err != nil || len(strings.Fields(string(list))) != 1 {
		t.Errorf("it needs more than the standard library: %v\n%s", err, list)
	}
	bin := build(t, "../../docs/backup-decrypt/main.go")
	cmd := exec.CommandContext(t.Context(), bin, filepath.Join(copied, w.target.Place.Prefix), write(t, "key", w.keys[1].Text+"\n"), out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	found := map[string]bool{}
	w.must(filepath.WalkDir(out, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		found[format.Checksum(b)] = true
		return err
	}))
	for _, b := range [][]byte{random(1, 300_000), random(2, 200_000), random(5, 1<<20), random(6, 1<<20+1), random(7, 100), {},
		[]byte(base64.StdEncoding.EncodeToString(w.App.Config.SecretKey))} {
		if !found[format.Checksum(b)] {
			t.Errorf("a file of %d bytes is missing", len(b))
		}
	}
	users, err := os.ReadFile(filepath.Join(out, "tables", "users-0001.csv"))
	if err != nil || !strings.Contains(string(users), "Anna") {
		t.Errorf("the table of users: %v", err)
	}
	wrong := exec.CommandContext(t.Context(), bin, filepath.Join(copied, w.target.Place.Prefix), write(t, "key", keys.NewRecovery().Text()), out+"2")
	if err := wrong.Run(); err == nil {
		t.Error("a wrong key works")
	}
}
