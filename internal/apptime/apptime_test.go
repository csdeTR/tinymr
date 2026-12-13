package apptime

import (
	"testing"
	"time"
)

func TestSetAndLocation(t *testing.T) {
	t.Cleanup(func() { _ = Set("UTC") })
	if err := Set("Asia/Shanghai"); err != nil {
		t.Fatal(err)
	}
	if got := Location().String(); got != "Asia/Shanghai" {
		t.Fatalf("location = %q", got)
	}
	_, offset := time.Date(2026, 1, 1, 0, 0, 0, 0, Location()).Zone()
	if offset != 8*60*60 {
		t.Fatalf("offset = %d", offset)
	}
}

func TestSetRejectsUnknownZone(t *testing.T) {
	if err := Set("Mars/Olympus"); err == nil {
		t.Fatal("unknown zone accepted")
	}
	if !Valid("UTC") || Valid("Mars/Olympus") {
		t.Fatal("Valid mismatch")
	}
}
