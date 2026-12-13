package dockerlock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/procstat"
)

const defaultScope = "docker-heavy"

const heartbeatFileMode os.FileMode = 0o640

const runDirMode os.FileMode = 0o755

const (
	backoffStep   = 100 * time.Millisecond
	backoffJitter = 10 * time.Millisecond
)

const staleHeartbeatMultiplier = 3

var ErrWaitBudgetExceeded = errors.New("docker-heavy lock wait budget exceeded")

type Heartbeat struct {
	PID           int       `json:"pid"`
	PIDStartTicks uint64    `json:"pid_start_ticks"`
	Scope         string    `json:"scope"`
	AcquiredAt    time.Time `json:"acquired_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	Repo          string    `json:"repo,omitempty"`
	RunID         string    `json:"run_id,omitempty"`
}

type Options struct {
	LockPath string

	HeartbeatPath string

	Scope string

	WaitBudget time.Duration

	HoldBudget time.Duration

	HeartbeatEvery time.Duration

	Repo  string
	RunID string

	NowFn           func() time.Time
	FlockFn         func(fd int, how int) error
	OpenFileFn      func(name string, flag int, perm os.FileMode) (*os.File, error)
	ReadFileFn      func(name string) ([]byte, error)
	WriteFileFn     func(name string, data []byte, perm os.FileMode) error
	RemoveFn        func(name string) error
	MkdirAllFn      func(path string, perm os.FileMode) error
	PidAliveFn      func(pid int) bool
	PidStartTicksFn func(pid int) (uint64, error)
}

type Lock struct {
	opts      Options
	file      *os.File
	scope     string
	acquireAt time.Time
	waited    time.Duration

	stop     chan struct{}
	done     chan struct{}
	mu       sync.Mutex
	released bool
	over     bool
}

func DefaultOptions() Options {
	return Options{
		LockPath:        civm.DefaultDockerHeavyLockPath,
		HeartbeatPath:   civm.DefaultDockerHeavyLockPath + ".hb",
		Scope:           defaultScope,
		WaitBudget:      time.Duration(civm.DefaultDockerHeavyLockWaitMinutes) * time.Minute,
		HoldBudget:      time.Duration(civm.DefaultDockerHeavyLockBudgetMinutes) * time.Minute,
		HeartbeatEvery:  time.Duration(civm.DefaultDockerHeavyHeartbeatSeconds) * time.Second,
		NowFn:           time.Now,
		FlockFn:         syscall.Flock,
		OpenFileFn:      os.OpenFile,
		ReadFileFn:      os.ReadFile,
		WriteFileFn:     os.WriteFile,
		RemoveFn:        os.Remove,
		MkdirAllFn:      os.MkdirAll,
		PidAliveFn:      defaultPidAlive,
		PidStartTicksFn: procstat.PidStartTicks,
	}
}

func applyDefaults(opts *Options) {
	if opts.LockPath == "" {
		opts.LockPath = civm.DefaultDockerHeavyLockPath
	}
	if opts.HeartbeatPath == "" {
		opts.HeartbeatPath = opts.LockPath + ".hb"
	}
	if opts.Scope == "" {
		opts.Scope = defaultScope
	}
	if opts.WaitBudget <= 0 {
		opts.WaitBudget = time.Duration(civm.DefaultDockerHeavyLockWaitMinutes) * time.Minute
	}
	if opts.HoldBudget <= 0 {
		opts.HoldBudget = time.Duration(civm.DefaultDockerHeavyLockBudgetMinutes) * time.Minute
	}
	if opts.HeartbeatEvery <= 0 {
		opts.HeartbeatEvery = time.Duration(civm.DefaultDockerHeavyHeartbeatSeconds) * time.Second
	}
	if opts.NowFn == nil {
		opts.NowFn = time.Now
	}
	if opts.FlockFn == nil {
		opts.FlockFn = syscall.Flock
	}
	if opts.OpenFileFn == nil {
		opts.OpenFileFn = os.OpenFile
	}
	if opts.ReadFileFn == nil {
		opts.ReadFileFn = os.ReadFile
	}
	if opts.WriteFileFn == nil {
		opts.WriteFileFn = os.WriteFile
	}
	if opts.RemoveFn == nil {
		opts.RemoveFn = os.Remove
	}
	if opts.MkdirAllFn == nil {
		opts.MkdirAllFn = os.MkdirAll
	}
	if opts.PidAliveFn == nil {
		opts.PidAliveFn = defaultPidAlive
	}
	if opts.PidStartTicksFn == nil {
		opts.PidStartTicksFn = procstat.PidStartTicks
	}
}

func Acquire(ctx context.Context, opts Options) (*Lock, error) {
	applyDefaults(&opts)
	if err := validateAbsPath(opts.LockPath, "lock-path"); err != nil {
		return nil, err
	}
	if err := opts.MkdirAllFn(filepath.Dir(opts.LockPath), runDirMode); err != nil {
		return nil, fmt.Errorf("dockerlock: create directory %s: %w", filepath.Dir(opts.LockPath), err)
	}

	start := opts.NowFn()
	deadline := start.Add(opts.WaitBudget)
	for {
		lock, err := tryAcquireOnce(ctx, opts)
		if err != nil {
			return nil, err
		}
		if lock != nil {
			lock.waited = opts.NowFn().Sub(start)
			return lock, nil
		}
		if !opts.NowFn().Before(deadline) {
			return nil, ErrWaitBudgetExceeded
		}
		if err := sleepCtx(ctx, nextBackoff()); err != nil {
			return nil, err
		}
	}
}

func tryAcquireOnce(ctx context.Context, opts Options) (*Lock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := opts.OpenFileFn(opts.LockPath, os.O_CREATE|os.O_RDWR, heartbeatFileMode)
	if err != nil {
		return nil, fmt.Errorf("dockerlock: open %s: %w", opts.LockPath, err)
	}
	if err := opts.FlockFn(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if isContention(err) {

			_, _ = reclaimStale(opts)
			return nil, nil
		}
		return nil, fmt.Errorf("dockerlock: flock %s: %w", opts.LockPath, err)
	}

	now := opts.NowFn()
	l := &Lock{
		opts:      opts,
		file:      f,
		scope:     opts.Scope,
		acquireAt: now,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	if err := l.writeHeartbeat(now); err != nil {
		_ = l.unlockAndClose()
		return nil, err
	}
	go l.heartbeatLoop()
	return l, nil
}

func (l *Lock) WaitedMS() int64 { return l.waited.Milliseconds() }

func (l *Lock) Scope() string { return l.scope }

func (l *Lock) OverBudget() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.over
}

func (l *Lock) HoldMS() int64 {
	return l.opts.NowFn().Sub(l.acquireAt).Milliseconds()
}

func (l *Lock) Release() error {
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return nil
	}
	l.released = true
	l.mu.Unlock()

	close(l.stop)
	<-l.done

	var firstErr error
	if err := l.opts.RemoveFn(l.opts.HeartbeatPath); err != nil && !os.IsNotExist(err) {
		firstErr = fmt.Errorf("dockerlock: remove heartbeat %s: %w", l.opts.HeartbeatPath, err)
	}
	if err := l.unlockAndClose(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (l *Lock) unlockAndClose() error {
	ferr := l.opts.FlockFn(int(l.file.Fd()), syscall.LOCK_UN)
	cerr := l.file.Close()
	if ferr != nil {
		return fmt.Errorf("dockerlock: unlock %s: %w", l.opts.LockPath, ferr)
	}
	if cerr != nil {
		return fmt.Errorf("dockerlock: close %s: %w", l.opts.LockPath, cerr)
	}
	return nil
}

func (l *Lock) heartbeatLoop() {
	defer close(l.done)
	ticker := time.NewTicker(l.opts.HeartbeatEvery)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			now := l.opts.NowFn()
			if now.Sub(l.acquireAt) >= l.opts.HoldBudget {
				l.mu.Lock()
				l.over = true
				l.mu.Unlock()
			}

			_ = l.writeHeartbeat(now)
		}
	}
}

func (l *Lock) writeHeartbeat(now time.Time) error {
	startTicks, err := l.opts.PidStartTicksFn(os.Getpid())
	if err != nil {
		return fmt.Errorf("dockerlock: read PID start ticks: %w", err)
	}
	hb := Heartbeat{
		PID:           os.Getpid(),
		PIDStartTicks: startTicks,
		Scope:         l.scope,
		AcquiredAt:    l.acquireAt,
		ExpiresAt:     now.Add(staleHeartbeatMultiplier * l.opts.HeartbeatEvery),
		Repo:          l.opts.Repo,
		RunID:         l.opts.RunID,
	}
	data, err := json.Marshal(hb)
	if err != nil {
		return fmt.Errorf("dockerlock: serialize heartbeat: %w", err)
	}
	if err := l.opts.WriteFileFn(l.opts.HeartbeatPath, data, heartbeatFileMode); err != nil {
		return fmt.Errorf("dockerlock: write heartbeat %s: %w", l.opts.HeartbeatPath, err)
	}
	return nil
}

func IsActive(opts Options) (bool, error) {
	applyDefaults(&opts)
	hb, ok, err := readHeartbeat(opts)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return isFresh(opts, hb), nil
}

func Holder(opts Options) string {
	applyDefaults(&opts)
	hb, ok, err := readHeartbeat(opts)
	if err != nil || !ok || !isFresh(opts, hb) {
		return ""
	}
	switch {
	case hb.Repo != "" && hb.RunID != "":
		return hb.Repo + "#" + hb.RunID
	case hb.Repo != "":
		return hb.Repo
	default:
		return strconv.Itoa(hb.PID)
	}
}

func isFresh(opts Options, hb Heartbeat) bool {
	if !opts.PidAliveFn(hb.PID) {
		return false
	}
	startTicks, err := opts.PidStartTicksFn(hb.PID)
	if err != nil || startTicks != hb.PIDStartTicks {
		return false
	}
	return opts.NowFn().Before(hb.ExpiresAt)
}

func reclaimStale(opts Options) (bool, error) {
	hb, ok, err := readHeartbeat(opts)
	if err != nil {
		return false, err
	}
	if ok && isFresh(opts, hb) {
		return false, nil
	}
	if err := opts.RemoveFn(opts.HeartbeatPath); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("dockerlock: reclaim heartbeat %s: %w", opts.HeartbeatPath, err)
	}
	return true, nil
}

func ReclaimStale(opts Options) (bool, error) {
	applyDefaults(&opts)
	return reclaimStale(opts)
}

func readHeartbeat(opts Options) (Heartbeat, bool, error) {
	data, err := opts.ReadFileFn(opts.HeartbeatPath)
	if err != nil {
		if os.IsNotExist(err) {
			return Heartbeat{}, false, nil
		}
		return Heartbeat{}, false, fmt.Errorf("dockerlock: read heartbeat %s: %w", opts.HeartbeatPath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return Heartbeat{}, false, nil
	}
	var hb Heartbeat
	if err := json.Unmarshal(data, &hb); err != nil {

		return Heartbeat{}, false, nil
	}
	return hb, true, nil
}

func validateAbsPath(path, field string) error {
	if strings.ContainsRune(path, 0) {
		return fmt.Errorf("dockerlock: %s contains a NUL byte", field)
	}
	if !filepath.IsAbs(filepath.Clean(path)) {
		return fmt.Errorf("dockerlock: %s must be an absolute path, got %q", field, path)
	}
	return nil
}

func nextBackoff() time.Duration {

	jitter := time.Duration(rand.Int64N(int64(2*backoffJitter+1))) - backoffJitter
	d := backoffStep + jitter
	if d < 0 {
		d = backoffStep
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func isContention(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}

func defaultPidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}

	return errors.Is(err, syscall.EPERM)
}
