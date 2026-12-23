package lowmem

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	ThresholdBytes = uint64(128 << 20)
	MinMemoryLimit = int64(16 << 20)
	MaxMemoryLimit = int64(48 << 20)
	unlimitedBytes = uint64(1) << 60
)

type Mode uint8

const (
	ModeStandard Mode = iota
	ModeLow
)

type Decision struct {
	Mode        Mode
	Source      string
	MemoryBytes uint64
	MemoryKnown bool
}

type Paths struct {
	CgroupV2       string
	CgroupV1       string
	Meminfo        string
	ProcSelfCgroup string
	CgroupV2Root   string
	CgroupV1Root   string
}

var DefaultPaths = Paths{
	CgroupV2:       "/sys/fs/cgroup/memory.max",
	CgroupV1:       "/sys/fs/cgroup/memory/memory.limit_in_bytes",
	Meminfo:        "/proc/meminfo",
	ProcSelfCgroup: "/proc/self/cgroup",
	CgroupV2Root:   "/sys/fs/cgroup",
	CgroupV1Root:   "/sys/fs/cgroup/memory",
}

type ResolveInput struct {
	LowFlagSet         bool
	LowFlag            bool
	NoLowFlagSet       bool
	NoLowFlag          bool
	EnvValue           string
	EnvSet             bool
	StdinTTY           bool
	AutoBelowThreshold bool
	Ask                func(memoryBytes uint64) (bool, error)
	Detect             func() (uint64, bool)
}

type ExplicitModeError struct {
	MemoryBytes uint64
	MemoryKnown bool
}

func (e *ExplicitModeError) Error() string {
	if e.MemoryKnown {
		return fmt.Sprintf("可用内存约 %d MB，低于 128 MB，当前为非交互环境，必须显式指定运行模式", e.MemoryBytes>>20)
	}
	return "检测到低内存环境，当前为非交互环境，必须显式指定运行模式"
}

func DetectMemoryLimit() (uint64, bool) {
	return DetectMemoryLimitAt(DefaultPaths)
}

func DetectMemoryLimitAt(paths Paths) (uint64, bool) {
	var values []uint64
	values = append(values, detectCgroupLimits(paths)...)
	if value, ok := readLimitFile(paths.CgroupV2); ok {
		values = append(values, value)
	}
	if value, ok := readLimitFile(paths.CgroupV1); ok {
		values = append(values, value)
	}
	if value, ok := readMemTotal(paths.Meminfo); ok {
		values = append(values, value)
	}
	if len(values) == 0 {
		return 0, false
	}
	smallest := values[0]
	for _, value := range values[1:] {
		if value < smallest {
			smallest = value
		}
	}
	return smallest, true
}

func detectCgroupLimits(paths Paths) []uint64 {
	if paths.ProcSelfCgroup == "" {
		return nil
	}
	data, err := os.ReadFile(paths.ProcSelfCgroup)
	if err != nil {
		return nil
	}
	var v2Path, v1Path string
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 || parts[2] == "" {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			v2Path = parts[2]
			continue
		}
		for _, controller := range strings.Split(parts[1], ",") {
			if controller == "memory" {
				v1Path = parts[2]
			}
		}
	}
	var values []uint64
	if v2Path != "" && paths.CgroupV2Root != "" {
		root := filepath.Clean(paths.CgroupV2Root)
		current := filepath.Clean(filepath.Join(root, strings.TrimPrefix(v2Path, "/")))
		for strings.HasPrefix(current, root) {
			if value, ok := readLimitFile(filepath.Join(current, "memory.max")); ok {
				values = append(values, value)
			}
			if current == root {
				break
			}
			current = filepath.Dir(current)
		}
	}
	if v1Path != "" && paths.CgroupV1Root != "" {
		root := filepath.Clean(paths.CgroupV1Root)
		current := filepath.Clean(filepath.Join(root, strings.TrimPrefix(v1Path, "/")))
		for strings.HasPrefix(current, root) {
			if value, ok := readLimitFile(filepath.Join(current, "memory.limit_in_bytes")); ok {
				values = append(values, value)
			}
			if current == root {
				break
			}
			current = filepath.Dir(current)
		}
	}
	return values
}

func readLimitFile(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	text := strings.TrimSpace(string(data))
	if text == "" || strings.EqualFold(text, "max") {
		return 0, false
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil || value == 0 || value >= unlimitedBytes {
		return 0, false
	}
	return value, true
}

func readMemTotal(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		kib, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || kib == 0 {
			return 0, false
		}
		return kib << 10, true
	}
	return 0, false
}

func Resolve(in ResolveInput) (Decision, error) {
	detect := in.Detect
	if detect == nil {
		detect = DetectMemoryLimit
	}
	memory, known := detect()
	decision := Decision{MemoryBytes: memory, MemoryKnown: known}

	if in.LowFlagSet && in.NoLowFlagSet {
		return decision, errors.New("-low-memory 与 -no-low-memory 不能同时使用")
	}
	if in.LowFlagSet {
		decision.Source = "flag"
		if in.LowFlag {
			decision.Mode = ModeLow
		} else {
			decision.Mode = ModeStandard
		}
		return decision, nil
	}
	if in.NoLowFlagSet {
		decision.Source = "flag"
		if in.NoLowFlag {
			decision.Mode = ModeStandard
		} else {
			decision.Mode = ModeLow
		}
		return decision, nil
	}
	if in.EnvSet {
		decision.Source = "env"
		switch strings.ToLower(strings.TrimSpace(in.EnvValue)) {
		case "1", "true":
			decision.Mode = ModeLow
		case "0", "false":
			decision.Mode = ModeStandard
		default:
			return decision, fmt.Errorf("TINYMR_LOW_MEMORY 的值无效：%q", in.EnvValue)
		}
		return decision, nil
	}

	decision.Source = "default"
	if !known || memory >= ThresholdBytes {
		decision.Mode = ModeStandard
		return decision, nil
	}
	if in.AutoBelowThreshold {
		decision.Mode = ModeLow
		return decision, nil
	}
	if !in.StdinTTY {
		return decision, &ExplicitModeError{MemoryBytes: memory, MemoryKnown: known}
	}
	if in.Ask == nil {
		return decision, errors.New("无法读取交互输入")
	}
	low, err := in.Ask(memory)
	if err != nil {
		return decision, err
	}
	decision.Source = "prompt"
	if low {
		decision.Mode = ModeLow
	} else {
		decision.Mode = ModeStandard
	}
	return decision, nil
}

func MemoryLimitFor(total uint64) int64 {
	if total == 0 {
		return MaxMemoryLimit
	}
	limit := int64(total / 3)
	if limit < MinMemoryLimit {
		return MinMemoryLimit
	}
	if limit > MaxMemoryLimit {
		return MaxMemoryLimit
	}
	return limit
}

func Apply(memoryLimit int64) {
	debug.SetMemoryLimit(memoryLimit)
	debug.SetGCPercent(50)
}
