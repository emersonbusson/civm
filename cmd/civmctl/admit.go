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
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/emersonbusson/civm/internal/admit"
	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/memwatchdog"
)

const (
	exitAdmitWaitTimeout = 78
	exitAdmitInternal    = 79
)

const admitDefaultUser = "runner"

const (
	admitEventAcquired    = "admit_acquired"
	admitEventWait        = "admit_wait"
	admitEventWaitTimeout = "admit_wait_timeout"
	admitEventReleased    = "admit_released"
)

type admitFlags struct {
	weight    string
	exclusive string
	waitMin   int
	jsonOut   bool
}

type systemdRunSpec struct {
	User  string
	Group string
	MemMB int64
	Unit  string
	Cmd   []string
}

func runAdmit(args []string) int {
	var af admitFlags
	fs := flag.NewFlagSet("admit", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&af.weight, "weight", "auto", "heavy|light|auto (auto uses CIVM_JOB_WEIGHT or heavy)")
	fs.StringVar(&af.exclusive, "exclusive", "", "exclusive resource (example: docker)")
	fs.IntVar(&af.waitMin, "wait-minutes", civm.DefaultAdmitWaitMinutes, "minutes to wait before timing out")
	fs.BoolVar(&af.jsonOut, "json", false, "write admission events as JSON to stderr")
	fs.Bool("exec", false, "run the command after -- once admitted")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid admit arguments:", err)
		return exitUsage
	}
	payload := fs.Args()
	if len(payload) == 0 {
		fmt.Fprintln(os.Stderr, "usage: civmctl admit [--weight heavy|light|auto] [--exclusive docker] [--wait-minutes 30] --exec -- <cmd...>")
		return exitUsage
	}
	weight, err := resolveWeight(af.weight, os.Getenv("CIVM_JOB_WEIGHT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid admit arguments:", err)
		return exitUsage
	}
	return admitAndRun(af, weight, payload)
}

func admitAndRun(af admitFlags, weight admit.Weight, payload []string) int {
	opts := admit.Options{
		MaxHeavy:       civm.DefaultAdmitMaxHeavy,
		HeavyMaxMB:     civm.DefaultAdmitHeavyMaxMB,
		SlotPrefix:     civm.DefaultAdmitSlotPathPrefix,
		DockerSlotPath: civm.DefaultAdmitDockerSlotPath,
		Weight:         weight,
		Exclusive:      af.exclusive,
		WaitBudget:     time.Duration(af.waitMin) * time.Minute,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if weight == admit.WeightHeavy {

		if err := ensureAdmitRunDir(filepath.Dir(civm.DefaultAdmitSlotPathPrefix)); err != nil {
			fmt.Fprintln(os.Stderr, "cannot create slot directory:", err)
			return exitAdmitInternal
		}

		if !cgroupMemoryEnforceable() {
			fmt.Fprintln(os.Stderr, "cgroup v2 memory controller unavailable, rejecting heavy job")
			return exitAdmitInternal
		}
		emitAdmitEvent(af.jsonOut, admitEvent{Event: admitEventWait, Weight: string(weight), WaitMin: af.waitMin})
	}
	adm, err := admit.Acquire(ctx, opts)
	if err != nil {
		if errors.Is(err, admit.ErrWaitBudgetExceeded) {
			emitAdmitEvent(af.jsonOut, admitEvent{Event: admitEventWaitTimeout, Weight: string(weight), WaitMin: af.waitMin})
			return exitAdmitWaitTimeout
		}
		fmt.Fprintln(os.Stderr, "cannot acquire admission:", err)
		return exitAdmitInternal
	}
	emitAdmitEvent(af.jsonOut, admitEvent{Event: admitEventAcquired, Weight: string(weight), Slot: adm.SlotPath(), PID: os.Getpid()})

	released := make(chan struct{})
	releaseOnce := admitReleaseFunc(adm, af, released)
	defer releaseOnce()
	return runUnderAdmission(ctx, adm, releaseOnce, released, payload)
}

func runUnderAdmission(ctx context.Context, adm *admit.Admission, releaseOnce func(), released chan struct{}, payload []string) int {
	memMB, err := effectiveMemMB(civm.DefaultAdmitHeavyMaxMB, hostMemTotalMB(), civm.DefaultAdmitHostReserveMB, civm.DefaultAdmitMaxHeavy)
	if err != nil {

		fmt.Fprintln(os.Stderr, "cannot determine effective MemoryMax:", err)
		return exitAdmitInternal
	}

	argv := buildSystemdRunArgs(systemdRunSpec{
		User:  runnerUser(),
		Group: runnerUser(),
		MemMB: memMB,
		Unit:  adm.UnitName(),
		Cmd:   payload,
	})

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)
	go forwardSignal(sigCh, cmd, releaseOnce, released)

	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "cannot start systemd-run:", err)
		return exitAdmitInternal
	}
	code := waitChild(cmd)
	releaseOnce()
	return code
}

func waitChild(cmd *exec.Cmd) int {
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "cannot run payload:", err)
		return exitAdmitInternal
	}
	return 0
}

func forwardSignal(sigCh <-chan os.Signal, cmd *exec.Cmd, releaseOnce func(), released <-chan struct{}) {
	select {
	case sig := <-sigCh:
		releaseOnce()
		if cmd.Process != nil {
			_ = cmd.Process.Signal(sig)
		}
	case <-released:
	}
}

func admitReleaseFunc(adm *admit.Admission, af admitFlags, released chan struct{}) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if err := adm.Release(); err != nil {
				fmt.Fprintln(os.Stderr, "cannot release admission:", err)
			}
			emitAdmitEvent(af.jsonOut, admitEvent{Event: admitEventReleased, Slot: adm.SlotPath(), PID: os.Getpid()})
			close(released)
		})
	}
}

func resolveWeight(flagVal, envVal string) (admit.Weight, error) {
	switch admit.Weight(strings.TrimSpace(flagVal)) {
	case admit.WeightHeavy:
		return admit.WeightHeavy, nil
	case admit.WeightLight:
		return admit.WeightLight, nil
	case "auto":
		switch admit.Weight(strings.TrimSpace(envVal)) {
		case admit.WeightLight:
			return admit.WeightLight, nil
		case admit.WeightHeavy:
			return admit.WeightHeavy, nil
		default:
			return admit.WeightHeavy, nil
		}
	default:
		return "", fmt.Errorf("invalid weight %q (use heavy, light or auto)", flagVal)
	}
}

func effectiveMemMB(heavyMaxMB, memTotalMB, hostReserveMB int64, maxHeavy int) (int64, error) {
	if heavyMaxMB > 0 {
		return heavyMaxMB, nil
	}
	if maxHeavy < 1 {
		maxHeavy = 1
	}
	if memTotalMB <= 0 {
		return 0, fmt.Errorf("host MemTotal unavailable, rejecting heavy job")
	}
	budget := (memTotalMB - hostReserveMB) / int64(maxHeavy)
	if budget < admitMinMemMB {
		return 0, fmt.Errorf("insufficient memory for %d heavy jobs: (MemTotal %dMB - reserve %dMB)/%d < minimum %dMB",
			maxHeavy, memTotalMB, hostReserveMB, maxHeavy, admitMinMemMB)
	}
	return budget, nil
}

const admitMinMemMB int64 = 512

func buildSystemdRunArgs(spec systemdRunSpec) []string {
	prefix := []string{"sudo", "systemd-run", "--collect"}
	if spec.Unit != "" {

		prefix = append(prefix, "--unit="+spec.Unit)
	}
	prefix = append(prefix,
		"--pipe", "--wait",
		"-p", "User="+spec.User,
		"-p", "Group="+spec.Group,
		"-p", fmt.Sprintf("MemoryMax=%dM", spec.MemMB),
		"-p", "MemorySwapMax=0",
		"--",
	)
	args := make([]string, 0, len(prefix)+len(spec.Cmd))
	args = append(args, prefix...)
	return append(args, spec.Cmd...)
}

func runnerUser() string {
	return civm.ResolveRunnerUser(admitDefaultUser)
}

func ensureAdmitRunDir(dir string) error {
	user := runnerUser()

	out, err := exec.Command("sudo", "install", "-d", "-o", user, "-g", user, "-m", "0755", dir).CombinedOutput()
	if err == nil {
		return nil
	}

	if fi, statErr := os.Stat(dir); statErr == nil && fi.IsDir() {
		if syscall.Access(dir, 0x2) == nil {
			return nil
		}
	}
	return fmt.Errorf("%s: %w (%s)", dir, err, strings.TrimSpace(string(out)))
}

func cgroupMemoryEnforceable() bool {
	data, err := os.ReadFile("/sys/fs/cgroup/cgroup.controllers")
	if err != nil {
		return false
	}
	for _, c := range strings.Fields(string(data)) {
		if c == "memory" {
			return true
		}
	}
	return false
}

func hostMemTotalMB() int64 {
	mem, err := memwatchdog.Sample(memwatchdog.DefaultOptions())
	if err != nil {
		return 0
	}
	return mem.MemTotalMB
}

type admitEvent struct {
	Timestamp string `json:"timestamp"`
	Event     string `json:"event"`
	Weight    string `json:"weight,omitempty"`
	Slot      string `json:"slot,omitempty"`
	WaitMin   int    `json:"wait_minutes,omitempty"`
	PID       int    `json:"pid,omitempty"`
}

func emitAdmitEvent(jsonOut bool, ev admitEvent) {
	ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	if jsonOut {
		data, err := json.Marshal(ev)
		if err != nil {
			return
		}
		fmt.Fprintln(os.Stderr, string(data))
		return
	}
	fmt.Fprintf(os.Stderr, "admit %s weight=%s slot=%s pid=%d\n", ev.Event, ev.Weight, ev.Slot, ev.PID)
}
