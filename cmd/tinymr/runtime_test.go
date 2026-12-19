package main

import (
	"testing"

	"github.com/csdeTR/tinymr/internal/lowmem"
)

func TestResolveRuntimeModeFlags(t *testing.T) {
	decision, err := resolveRuntimeMode(true, true, false, false, false)
	if err != nil || decision.Mode != lowmem.ModeLow {
		t.Fatalf("low flag decision=%+v err=%v", decision, err)
	}
	decision, err = resolveRuntimeMode(false, false, true, true, false)
	if err != nil || decision.Mode != lowmem.ModeStandard {
		t.Fatalf("standard flag decision=%+v err=%v", decision, err)
	}
	if _, err := resolveRuntimeMode(true, true, true, true, false); err == nil {
		t.Fatal("conflicting flags accepted")
	}
}

func TestResolveRuntimeModeEnvironment(t *testing.T) {
	t.Setenv("TINYMR_LOW_MEMORY", "true")
	decision, err := resolveRuntimeMode(false, false, false, false, false)
	if err != nil || decision.Mode != lowmem.ModeLow {
		t.Fatalf("env true decision=%+v err=%v", decision, err)
	}
	t.Setenv("TINYMR_LOW_MEMORY", "0")
	decision, err = resolveRuntimeMode(false, false, false, false, false)
	if err != nil || decision.Mode != lowmem.ModeStandard {
		t.Fatalf("env false decision=%+v err=%v", decision, err)
	}
	t.Setenv("TINYMR_LOW_MEMORY", "invalid")
	if _, err := resolveRuntimeMode(false, false, false, false, false); err == nil {
		t.Fatal("invalid environment value accepted")
	}
}
