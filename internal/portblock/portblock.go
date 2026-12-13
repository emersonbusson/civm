package portblock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/emersonbusson/civm/internal/civm"
)

var ErrPortWindowExhausted = errors.New("civm port window exhausted")

const tempSuffix = ".tmp"

type Allocation struct {
	Slot string `json:"slot"`
	Base int    `json:"base"`
}

type Options struct {
	StatePath string

	BlockStart int

	BlockSize int

	WindowEnd int

	ReadFileFn  func(path string) ([]byte, error)
	WriteFileFn func(path string, data []byte, perm os.FileMode) error
	MkdirAllFn  func(path string, perm os.FileMode) error

	FlockFn func(fd int, how int) error
}

func DefaultOptions() Options {
	return Options{
		StatePath:   civm.DefaultPortBlockStatePath,
		BlockStart:  civm.DefaultRunnerPortBlockStart,
		BlockSize:   civm.DefaultRunnerPortBlockSize,
		WindowEnd:   civm.DefaultRunnerPortWindowEnd,
		ReadFileFn:  os.ReadFile,
		WriteFileFn: os.WriteFile,
		MkdirAllFn:  os.MkdirAll,
		FlockFn:     syscall.Flock,
	}
}

func applyDefaults(opts *Options) {
	if opts.StatePath == "" {
		opts.StatePath = civm.DefaultPortBlockStatePath
	}
	if opts.BlockStart == 0 {
		opts.BlockStart = civm.DefaultRunnerPortBlockStart
	}
	if opts.BlockSize == 0 {
		opts.BlockSize = civm.DefaultRunnerPortBlockSize
	}
	if opts.WindowEnd == 0 {
		opts.WindowEnd = civm.DefaultRunnerPortWindowEnd
	}
	if opts.ReadFileFn == nil {
		opts.ReadFileFn = os.ReadFile
	}
	if opts.WriteFileFn == nil {
		opts.WriteFileFn = os.WriteFile
	}
	if opts.MkdirAllFn == nil {
		opts.MkdirAllFn = os.MkdirAll
	}
	if opts.FlockFn == nil {
		opts.FlockFn = syscall.Flock
	}
}

func Allocate(opts Options, slot string) (int, error) {
	applyDefaults(&opts)
	if err := validateOptions(opts); err != nil {
		return 0, err
	}
	if strings.TrimSpace(slot) == "" {
		return 0, errors.New("portblock: slot required")
	}

	if err := opts.MkdirAllFn(filepath.Dir(opts.StatePath), 0o755); err != nil {
		return 0, fmt.Errorf("portblock: create state directory %s: %w", opts.StatePath, err)
	}

	lockPath := opts.StatePath + ".lock"
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 0, fmt.Errorf("portblock: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = lf.Close() }()

	if err := opts.FlockFn(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return 0, fmt.Errorf("portblock: flock %s: %w", lockPath, err)
	}
	defer func() { _ = opts.FlockFn(int(lf.Fd()), syscall.LOCK_UN) }()

	state, err := readState(opts)
	if err != nil {
		return 0, err
	}

	if base, ok := state[slot]; ok {
		return base, nil
	}

	base, err := nextFreeBase(opts, state)
	if err != nil {
		return 0, err
	}
	state[slot] = base

	if err := writeState(opts, state); err != nil {
		return 0, err
	}
	return base, nil
}

func validateOptions(opts Options) error {
	if opts.BlockSize <= 0 {
		return fmt.Errorf("portblock: block-size must be >0, got %d", opts.BlockSize)
	}
	if opts.WindowEnd <= opts.BlockStart {
		return fmt.Errorf("portblock: window-end (%d) must exceed block-start (%d)", opts.WindowEnd, opts.BlockStart)
	}
	return nil
}

func nextFreeBase(opts Options, state map[string]int) (int, error) {
	used := make(map[int]struct{}, len(state))
	for _, base := range state {
		used[base] = struct{}{}
	}
	for base := opts.BlockStart; base+opts.BlockSize <= opts.WindowEnd; base += opts.BlockSize {
		if _, taken := used[base]; !taken {
			return base, nil
		}
	}
	return 0, ErrPortWindowExhausted
}

func readState(opts Options) (map[string]int, error) {
	data, err := opts.ReadFileFn(opts.StatePath)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]int{}, nil
		}
		return nil, fmt.Errorf("portblock: read state %s: %w", opts.StatePath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]int{}, nil
	}
	var allocations []Allocation
	if err := json.Unmarshal(data, &allocations); err != nil {
		return nil, fmt.Errorf("portblock: parse state %s: %w", opts.StatePath, err)
	}
	state := make(map[string]int, len(allocations))
	for _, a := range allocations {
		state[a.Slot] = a.Base
	}
	return state, nil
}

func writeState(opts Options, state map[string]int) error {
	data, err := marshalState(state)
	if err != nil {
		return err
	}
	tmp := opts.StatePath + tempSuffix
	if err := opts.WriteFileFn(tmp, data, 0o600); err != nil {
		return fmt.Errorf("portblock: write temporary file %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, opts.StatePath); err != nil {
		return fmt.Errorf("portblock: rename %s -> %s: %w", tmp, opts.StatePath, err)
	}
	return nil
}

func marshalState(state map[string]int) ([]byte, error) {
	slots := make([]string, 0, len(state))
	for slot := range state {
		slots = append(slots, slot)
	}
	sort.Strings(slots)
	allocations := make([]Allocation, 0, len(slots))
	for _, slot := range slots {
		allocations = append(allocations, Allocation{Slot: slot, Base: state[slot]})
	}
	data, err := json.MarshalIndent(allocations, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("portblock: serialize state: %w", err)
	}
	return data, nil
}
