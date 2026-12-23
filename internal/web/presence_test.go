package web

import (
	"testing"
	"time"
)

func TestPresenceTabCapAndDisconnect(t *testing.T) {
	p := NewPresence()
	now := time.Now()
	for i := 0; i < maxTabsPerListener+2; i++ {
		p.Touch("hash", "tab-"+string(rune('0'+i)), "203.0.113.9", "ua", "live", now)
	}
	if got := p.Count(now); got != maxTabsPerListener {
		t.Fatalf("tab count = %d, want %d", got, maxTabsPerListener)
	}
	if _, _, ok := p.Disconnect("missing", now); ok {
		t.Fatal("disconnect unknown listener succeeded")
	}
	hash, ip, ok := p.Disconnect(listenerID("hash", "tab-0"), now)
	if !ok || hash != "hash" || ip != "203.0.113.9" {
		t.Fatalf("disconnect = %q %q %v", hash, ip, ok)
	}
	if got := p.Count(now); got != 0 {
		t.Fatalf("listeners after disconnect = %d", got)
	}
	if !p.Revoked("hash", "tab-0", now) {
		t.Fatal("revocation missing")
	}
	p.BlockIP(ip, now, time.Minute)
	if !p.IPBlocked(ip, now) || p.IPBlocked(ip, now.Add(2*time.Minute)) {
		t.Fatal("ip block expiry wrong")
	}
}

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
