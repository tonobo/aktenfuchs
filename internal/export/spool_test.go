package export

import (
	"errors"
	"os"
	"testing"
)

// Texts of documents are in there, so nothing must be left when a process is
// killed.
func TestSpoolHasNoName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := newSpool(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if _, err := os.Stat(s.f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a killed process leaves %s: %v", s.f.Name(), err)
	}
}
