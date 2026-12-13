package web

import (
	"testing"
	"time"
)

func TestPresenceExpiresListeners(t *testing.T) {
	p := NewPresence()
	now := time.Now()
	p.Touch("hash", "tab-0123456789", "203.0.113.9", "ua", "live", now)
	if got := p.Count(now.Add(time.Second)); got != 1 {
		t.Fatalf("listener count = %d, want 1", got)
	}
	if got := p.Count(now.Add(presenceTTL + time.Second)); got != 0 {
		t.Fatalf("expired listener count = %d, want 0", got)
	}
}
