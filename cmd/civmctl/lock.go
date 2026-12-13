package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/emersonbusson/civm/internal/dockerlock"
)

const lockScopeDockerHeavy = "docker-heavy"

const (
	lockEventAcquire      = "lock_acquire"
	lockEventRelease      = "lock_release"
	lockEventWaitExceeded = "lock_wait_budget_exceeded"
)

type lockFlags struct {
	scope   string
	budget  time.Duration
	wait    time.Duration
	repo    string
	runID   string
	jsonOut bool
}

func runLock(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "acquire":
			return runLockAcquire(args[1:])
		case "release":
			return runLockRelease(args[1:])
		}
	}
	return runLockExec(args)
}

func parseLockFlags(name string, args []string, lf *lockFlags, withExec bool) (*flag.FlagSet, error) {
	fs := flag.NewFlagSet("lock "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&lf.scope, "scope", lockScopeDockerHeavy, "monitoring label (docker-heavy only)")
	fs.DurationVar(&lf.budget, "budget", 0, "hold time before raising over_budget (default 50m)")
	fs.DurationVar(&lf.wait, "wait", 0, "maximum wait for the lock (default 75m)")
	fs.StringVar(&lf.repo, "repo", "", "lock holder repository")
	fs.StringVar(&lf.runID, "run-id", "", "lock holder run ID")
	fs.BoolVar(&lf.jsonOut, "json", false, "write lock events as JSON to stderr")
	if withExec {
		fs.Bool("exec", false, "execute the command after -- while holding the lock")
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if lf.scope != lockScopeDockerHeavy {
		return nil, fmt.Errorf("unknown --scope %q (use %s)", lf.scope, lockScopeDockerHeavy)
	}
	return fs, nil
}

func buildLockOptions(lf lockFlags) dockerlock.Options {
	opts := dockerlock.DefaultOptions()
	opts.Scope = lf.scope
	opts.Repo = lf.repo
	opts.RunID = lf.runID
	if lf.budget > 0 {
		opts.HoldBudget = lf.budget
	}
	if lf.wait > 0 {
		opts.WaitBudget = lf.wait
	}
	return opts
}

func runLockExec(args []string) int {
	var lf lockFlags
	fs, err := parseLockFlags("exec", args, &lf, true)
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid lock arguments:", err)
		return exitUsage
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fmt.Fprintln(os.Stderr, "usage: civmctl lock --exec --scope docker-heavy [--budget 50m] [--wait 75m] -- <cmd...>")
		return exitUsage
	}

	opts := buildLockOptions(lf)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lock, err := dockerlock.Acquire(ctx, opts)
	if err != nil {
		if errors.Is(err, dockerlock.ErrWaitBudgetExceeded) {
			emitLockEvent(lf.jsonOut, lockEvent{
				Event:    lockEventWaitExceeded,
				Scope:    lf.scope,
				Repo:     lf.repo,
				RunID:    lf.runID,
				WaitedMS: lf.wait.Milliseconds(),
			})
			return exitLockWaitTimeout
		}
		fmt.Fprintln(os.Stderr, "cannot acquire lock:", err)
		return exitLockInternal
	}
	emitLockEvent(lf.jsonOut, lockEvent{
		Event:  lockEventAcquire,
		Scope:  lock.Scope(),
		Repo:   lf.repo,
		RunID:  lf.runID,
		WaitMS: lock.WaitedMS(),
		PID:    os.Getpid(),
	})

	released := make(chan struct{})
	releaseOnce := releaseFunc(lock, lf, released)
	defer releaseOnce()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			releaseOnce()
			cancel()
		case <-released:
		}
	}()

	code := runInnerCommand(ctx, cmdArgs)
	releaseOnce()
	return code
}

func releaseFunc(lock *dockerlock.Lock, lf lockFlags, released chan struct{}) func() {
	var done bool
	return func() {
		if done {
			return
		}
		done = true
		holdMS := lock.HoldMS()
		over := lock.OverBudget()
		if err := lock.Release(); err != nil {
			fmt.Fprintln(os.Stderr, "cannot release lock:", err)
		}
		emitLockEvent(lf.jsonOut, lockEvent{
			Event:      lockEventRelease,
			Scope:      lf.scope,
			Repo:       lf.repo,
			RunID:      lf.runID,
			HoldMS:     holdMS,
			OverBudget: over,
			PID:        os.Getpid(),
		})
		close(released)
	}
}

func runInnerCommand(ctx context.Context, cmdArgs []string) int {

	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "command failed:", err)
		return exitLockInternal
	}
	return 0
}

func runLockAcquire(args []string) int {
	var lf lockFlags
	if _, err := parseLockFlags("acquire", args, &lf, false); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid lock acquire arguments:", err)
		return exitUsage
	}
	opts := buildLockOptions(lf)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lock, err := dockerlock.Acquire(ctx, opts)
	if err != nil {
		if errors.Is(err, dockerlock.ErrWaitBudgetExceeded) {
			emitLockEvent(lf.jsonOut, lockEvent{Event: lockEventWaitExceeded, Scope: lf.scope, Repo: lf.repo, RunID: lf.runID, WaitedMS: lf.wait.Milliseconds()})
			return exitLockWaitTimeout
		}
		fmt.Fprintln(os.Stderr, "cannot acquire lock:", err)
		return exitLockInternal
	}
	emitLockEvent(lf.jsonOut, lockEvent{Event: lockEventAcquire, Scope: lock.Scope(), Repo: lf.repo, RunID: lf.runID, WaitMS: lock.WaitedMS(), PID: os.Getpid()})
	if err := lock.Release(); err != nil {
		fmt.Fprintln(os.Stderr, "cannot release lock:", err)
		return exitLockInternal
	}
	emitLockEvent(lf.jsonOut, lockEvent{Event: lockEventRelease, Scope: lf.scope, Repo: lf.repo, RunID: lf.runID, PID: os.Getpid()})
	return 0
}

func runLockRelease(args []string) int {
	var lf lockFlags
	if _, err := parseLockFlags("release", args, &lf, false); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid lock release arguments:", err)
		return exitUsage
	}
	opts := buildLockOptions(lf)
	if _, err := dockerlock.ReclaimStale(opts); err != nil {
		fmt.Fprintln(os.Stderr, "cannot reclaim stale lock:", err)
		return exitLockInternal
	}
	return 0
}

type lockEvent struct {
	Timestamp  string `json:"timestamp"`
	Event      string `json:"event"`
	Scope      string `json:"scope,omitempty"`
	Repo       string `json:"repo,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	WaitMS     int64  `json:"wait_ms,omitempty"`
	WaitedMS   int64  `json:"waited_ms,omitempty"`
	HoldMS     int64  `json:"hold_ms,omitempty"`
	OverBudget bool   `json:"over_budget,omitempty"`
	PID        int    `json:"pid,omitempty"`
}

func emitLockEvent(jsonOut bool, ev lockEvent) {
	ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	if jsonOut {
		data, err := json.Marshal(ev)
		if err != nil {
			return
		}
		fmt.Fprintln(os.Stderr, string(data))
		return
	}
	fmt.Fprintf(os.Stderr, "lock %s scope=%s repo=%s run_id=%s wait_ms=%d hold_ms=%d over_budget=%t\n",
		ev.Event, ev.Scope, ev.Repo, ev.RunID, ev.WaitMS, ev.HoldMS, ev.OverBudget)
}
