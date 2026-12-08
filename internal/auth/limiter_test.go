package auth

import "testing"

func TestLimiterBurst(t *testing.T) {
	limiter := NewLimiter(60, 2)
	if !limiter.Allow("client") {
		t.Fatal("first request rejected")
	}
	if !limiter.Allow("client") {
		t.Fatal("second request rejected")
	}
	if limiter.Allow("client") {
		t.Fatal("burst exceeded")
	}
	if !limiter.Allow("other") {
		t.Fatal("independent key rejected")
	}
}
