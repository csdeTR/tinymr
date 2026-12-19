package lowmem

import (
	"context"
	"testing"
	"time"
)

func TestGateSerializes(t *testing.T) {
	gate := NewGate(true)
	release, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		second, err := gate.Acquire(context.Background())
		if err != nil {
			t.Errorf("second acquire: %v", err)
			return
		}
		close(acquired)
		second()
	}()
	select {
	case <-acquired:
		t.Fatal("second acquire should block")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("second acquire did not proceed")
	}
}

func TestGateCancellation(t *testing.T) {
	gate := NewGate(true)
	release, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := gate.Acquire(ctx); err == nil {
		t.Fatal("expected cancellation")
	}
}

func TestDisabledGateNeverBlocks(t *testing.T) {
	gate := NewGate(false)
	release, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second()
	release()
}
