package instance

import (
	"path/filepath"
	"testing"
)

func TestAcquireRejectsSecondHolderAndReusesStaleFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	first, err := Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(dir); err == nil {
		t.Fatal("second instance acquired the same data directory")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Acquire(dir)
	if err != nil {
		t.Fatalf("stale lock file blocked a new instance: %v", err)
	}
	if second.Path() != filepath.Join(dir, lockFileName) {
		t.Fatalf("lock path = %q", second.Path())
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}
