package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aktenfuchs/internal/dbtest"
)

func TestCommands(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	none := func(string) string { return "" }
	if err := run(t.Context(), nil, none, &out, &errOut); err != nil || !strings.Contains(out.String(), "import-paperless") {
		t.Errorf("help: %v\n%s", err, &out)
	}
	if err := run(t.Context(), []string{"serve"}, none, &out, &errOut); err == nil || !strings.Contains(err.Error(), "AKTENFUCHS_DATABASE_URL") {
		t.Errorf("without configuration: %v", err)
	}
	for _, name := range []string{"serve", "migrate", "import-paperless", "import", "export", "check"} {
		if err := run(t.Context(), []string{name, "--help"}, none, &out, &errOut); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s --help: %v", name, err)
		}
	}
	if err := run(t.Context(), []string{"cook"}, none, &out, &errOut); err == nil {
		t.Error("unknown command accepted")
	}
}

// The server removes what a killed one has left, before anything can fail.
func TestServeRemovesOldFiles(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	old := filepath.Join(temp, "aktenfuchs-work-1", "pdf-1")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"AKTENFUCHS_DATABASE_URL": "postgres://nobody@127.0.0.1:1/none",
		"AKTENFUCHS_SECRET_KEY":   base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"AKTENFUCHS_TEMP_DIR":     temp,
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"serve", "--roles", "none"}, func(k string) string { return env[k] }, &out, &out); err == nil || strings.Contains(err.Error(), "configuration") {
		t.Errorf("it has to get as far as the roles: %v", err)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) > 0 {
		t.Errorf("still there: %v %v", left, err)
	}
}

func TestMigrateCommand(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	env := map[string]string{
		"AKTENFUCHS_DATABASE_URL":         e.DSN,
		"AKTENFUCHS_MIGRATE_DATABASE_URL": e.MigrateDSN,
		"AKTENFUCHS_SECRET_KEY":           base64.StdEncoding.EncodeToString(make([]byte, 32)),
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"migrate"}, func(k string) string { return env[k] }, &out, &out); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
}
