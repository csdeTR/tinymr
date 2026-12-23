package lowmem

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDetectMemoryLimitUsesSmallestKnownValue(t *testing.T) {
	dir := t.TempDir()
	v2 := filepath.Join(dir, "memory.max")
	v1 := filepath.Join(dir, "memory.limit_in_bytes")
	meminfo := filepath.Join(dir, "meminfo")
	if err := os.WriteFile(v2, []byte("134217728\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v1, []byte("268435456\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:        1048576 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := DetectMemoryLimitAt(Paths{CgroupV2: v2, CgroupV1: v1, Meminfo: meminfo})
	if !ok || got != 128<<20 {
		t.Fatalf("got %d ok=%v, want %d", got, ok, uint64(128<<20))
	}
}

func TestDetectMemoryLimitIgnoresMaxAndUnlimited(t *testing.T) {
	v2 := writeTemp(t, "memory.max", "max\n")
	v1 := writeTemp(t, "memory.limit_in_bytes", "9223372036854771712\n")
	meminfo := writeTemp(t, "meminfo", "MemTotal: 65536 kB\n")
	got, ok := DetectMemoryLimitAt(Paths{CgroupV2: v2, CgroupV1: v1, Meminfo: meminfo})
	if !ok || got != 64<<20 {
		t.Fatalf("got %d ok=%v, want 64MiB", got, ok)
	}
}

func TestDetectMemoryLimitUnknown(t *testing.T) {
	if _, ok := DetectMemoryLimitAt(Paths{CgroupV2: "/does/not/exist", CgroupV1: "/does/not/exist", Meminfo: "/does/not/exist"}); ok {
		t.Fatal("unknown paths should return unknown")
	}
}

func TestDetectMemoryLimitFromOwnCgroupAncestors(t *testing.T) {
	root := t.TempDir()
	scope := filepath.Join(root, "user.slice", "scope")
	if err := os.MkdirAll(scope, 0o755); err != nil {
		t.Fatal(err)
	}
	writePath := func(path, value string) {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePath(filepath.Join(root, "memory.max"), "max")
	writePath(filepath.Join(root, "user.slice", "memory.max"), "134217728")
	writePath(filepath.Join(scope, "memory.max"), "67108864")
	proc := filepath.Join(t.TempDir(), "cgroup")
	writePath(proc, "0::/user.slice/scope")
	meminfo := writeTemp(t, "meminfo", "MemTotal: 16777216 kB\n")
	got, ok := DetectMemoryLimitAt(Paths{
		CgroupV2: filepath.Join(root, "missing"), CgroupV1: filepath.Join(root, "missing"),
		Meminfo: meminfo, ProcSelfCgroup: proc, CgroupV2Root: root,
	})
	if !ok || got != 64<<20 {
		t.Fatalf("got %d ok=%v, want 64MiB", got, ok)
	}
}

func TestResolveMatrix(t *testing.T) {
	askYes := func(uint64) (bool, error) { return true, nil }
	askNo := func(uint64) (bool, error) { return false, nil }
	lowMemory := func() (uint64, bool) { return 64 << 20, true }
	largeMemory := func() (uint64, bool) { return 512 << 20, true }

	tests := []struct {
		name    string
		input   ResolveInput
		wantLow bool
		wantErr bool
	}{
		{name: "flag low wins", input: ResolveInput{LowFlagSet: true, LowFlag: true, Detect: largeMemory}, wantLow: true},
		{name: "flag standard wins", input: ResolveInput{LowFlagSet: true, LowFlag: false, Detect: largeMemory}, wantLow: false},
		{name: "both flags conflict", input: ResolveInput{LowFlagSet: true, LowFlag: true, NoLowFlagSet: true, NoLowFlag: true, Detect: largeMemory}, wantErr: true},
		{name: "env true", input: ResolveInput{EnvSet: true, EnvValue: "true", Detect: largeMemory}, wantLow: true},
		{name: "env false", input: ResolveInput{EnvSet: true, EnvValue: "0", Detect: largeMemory}, wantLow: false},
		{name: "env invalid", input: ResolveInput{EnvSet: true, EnvValue: "yes", Detect: largeMemory}, wantErr: true},
		{name: "maintenance auto low", input: ResolveInput{AutoBelowThreshold: true, Detect: lowMemory}, wantLow: true},
		{name: "tty prompt yes", input: ResolveInput{StdinTTY: true, Ask: askYes, Detect: lowMemory}, wantLow: true},
		{name: "tty prompt no", input: ResolveInput{StdinTTY: true, Ask: askNo, Detect: lowMemory}, wantLow: false},
		{name: "non tty refuses", input: ResolveInput{Detect: lowMemory}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			decision, err := Resolve(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err=%v wantErr=%v decision=%+v", err, tt.wantErr, decision)
			}
			if !tt.wantErr && (decision.Mode == ModeLow) != tt.wantLow {
				t.Fatalf("mode=%v wantLow=%v", decision.Mode, tt.wantLow)
			}
		})
	}
}

func TestMemoryLimitFor(t *testing.T) {
	if got := MemoryLimitFor(64 << 20); got != int64((64<<20)/3) {
		t.Fatalf("64MiB limit = %d", got)
	}
	if got := MemoryLimitFor(1 << 30); got != MaxMemoryLimit {
		t.Fatalf("large limit = %d", got)
	}
	if got := MemoryLimitFor(0); got != MaxMemoryLimit {
		t.Fatalf("unknown limit = %d", got)
	}
}
