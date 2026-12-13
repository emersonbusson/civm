package admit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/memwatchdog"
	"github.com/emersonbusson/civm/internal/procstat"
)

type Weight string

const (
	WeightHeavy Weight = "heavy"

	WeightLight Weight = "light"
)

const slotRecordMode os.FileMode = 0o640

var ErrWaitBudgetExceeded = errors.New("admit: heavy slot wait budget exceeded")

type slotRecord struct {
	Unit          string    `json:"unit"`
	PID           int       `json:"pid"`
	PIDStartTicks uint64    `json:"pid_start_ticks"`
	AcquiredAt    time.Time `json:"acquired_at"`
}

type Options struct {
	MaxHeavy int

	HeavyMaxMB int64

	SlotPrefix string

	DockerSlotPath string

	Weight Weight

	Exclusive string

	WaitBudget time.Duration

	Backoff time.Duration

	FlockFn func(path string) (release func(), err error)

	CheckFn func() (memwatchdog.Decision, error)

	RunFn func(name string, args ...string) ([]byte, error)

	PidAliveFn func(pid int) bool

	PidStartTicksFn func(pid int) (uint64, error)

	ReadFileFn  func(path string) ([]byte, error)
	WriteFileFn func(path string, data []byte, perm uint32) error

	NowFn   func() time.Time
	SleepFn func(time.Duration)
}

type Admission struct {
	opts     Options
	slotPath string
	release  func()
	unit     string
	docker   func()
	done     bool
}

func (a *Admission) HoldsSlot() bool { return a.slotPath != "" }

func (a *Admission) SlotPath() string { return a.slotPath }

func (a *Admission) UnitName() string { return a.unit }

func (a *Admission) Release() error {
	if a.done {
		return nil
	}
	a.done = true
	stopUnit(a.opts, a.unit)
	if a.docker != nil {
		a.docker()
	}
	if a.release != nil {
		a.release()
	}
	return nil
}

func stopUnit(opts Options, unit string) {
	if unit == "" || opts.RunFn == nil {
		return
	}

	if err := civm.ValidateServiceUnit(unit); err != nil {
		slog.Warn("admit_stop_invalid_unit", "event", "admit_stop_invalid_unit", "unit", unit, "err", err.Error())
		return
	}
	if out, err := opts.RunFn("sudo", "systemctl", "stop", "--", unit); err != nil {
		slog.Debug("admit_stop_besteffort", "event", "admit_stop_besteffort",
			"unit", unit, "err", err.Error(), "out", strings.TrimSpace(string(out)))
	}
}

func unitNameFor(slotPath string, pid int) string {
	base := strings.TrimSuffix(filepath.Base(slotPath), ".lock")
	name := fmt.Sprintf("civm-%s-%d.service", base, pid)
	if civm.ValidateServiceUnit(name) != nil {
		return fmt.Sprintf("civm-admit-%d.service", pid)
	}
	return name
}

func Acquire(ctx context.Context, opts Options) (*Admission, error) {
	applyDefaults(&opts)
	if err := validate(opts); err != nil {
		return nil, err
	}
	if opts.Weight == WeightLight {
		return &Admission{opts: opts}, nil
	}
	deadline := opts.NowFn().Add(opts.WaitBudget)
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("admit: %w", err)
		}
		adm, retry, err := tryAcquireHeavy(opts)
		if err != nil {
			return nil, err
		}
		if adm != nil {
			return adm, nil
		}
		if !retry {
			return nil, ErrWaitBudgetExceeded
		}
		if !opts.NowFn().Before(deadline) {
			return nil, ErrWaitBudgetExceeded
		}
		opts.SleepFn(opts.Backoff)
	}
}

func tryAcquireHeavy(opts Options) (*Admission, bool, error) {
	dec, err := opts.CheckFn()
	if err != nil {

		return nil, true, fmt.Errorf("admit: watchdog check failed (fail-closed): %w", err)
	}
	if dec == memwatchdog.DecisionCritical || dec == memwatchdog.DecisionWarn {
		return nil, true, nil
	}
	slotPath, release, ok, err := grabFreeSlot(opts)
	if err != nil {

		return nil, false, err
	}
	if !ok {
		return nil, true, nil
	}
	docker, dockerOK := grabDockerSubSlot(opts)
	if !dockerOK {
		release()
		return nil, true, nil
	}

	unit := unitNameFor(slotPath, os.Getpid())
	adm := &Admission{opts: opts, slotPath: slotPath, release: release, docker: docker, unit: unit}
	if err := writeSlotRecord(opts, slotPath, unit); err != nil {
		_ = adm.Release()
		return nil, false, err
	}
	return adm, false, nil
}

func grabFreeSlot(opts Options) (string, func(), bool, error) {
	for i := 1; i <= opts.MaxHeavy; i++ {
		path := slotPathFor(opts, i)
		release, err := opts.FlockFn(path)
		if err != nil {
			if errors.Is(err, errSlotBusy) {
				continue
			}
			return "", nil, false, fmt.Errorf("admit: slot %s: %w", path, err)
		}
		reapOrphan(opts, path)
		return path, release, true, nil
	}
	return "", nil, false, nil
}

func grabDockerSubSlot(opts Options) (func(), bool) {
	if opts.Exclusive != "docker" {
		return func() {}, true
	}
	release, err := opts.FlockFn(opts.DockerSlotPath)
	if err != nil {
		return nil, false
	}
	return release, true
}

func reapOrphan(opts Options, slotPath string) {
	rec, ok, err := readSlotRecord(opts, slotPath)
	if err != nil {

		slog.Warn("admit_reap_read_error", "event", "admit_reap_read_error", "slot", slotPath, "err", err.Error())
		return
	}
	if !ok || rec.Unit == "" {
		return
	}
	if isHolderAlive(opts, rec) {
		return
	}
	stopUnit(opts, rec.Unit)

	slog.Info("admit_reaped", "event", "admit_reaped", "slot", slotPath, "unit", rec.Unit, "orphan_pid", rec.PID)
}

func isHolderAlive(opts Options, rec slotRecord) bool {
	if opts.PidAliveFn == nil || !opts.PidAliveFn(rec.PID) {
		return false
	}
	if opts.PidStartTicksFn == nil || rec.PIDStartTicks == 0 {
		return true
	}
	ticks, err := opts.PidStartTicksFn(rec.PID)
	if err != nil {
		return false
	}
	return ticks == rec.PIDStartTicks
}

func readSlotRecord(opts Options, slotPath string) (slotRecord, bool, error) {
	if opts.ReadFileFn == nil {
		return slotRecord{}, false, nil
	}
	data, err := opts.ReadFileFn(slotPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return slotRecord{}, false, nil
		}
		return slotRecord{}, false, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return slotRecord{}, false, nil
	}
	var rec slotRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return slotRecord{}, false, fmt.Errorf("admit: corrupt slot record %s: %w", slotPath, err)
	}
	return rec, true, nil
}

func writeSlotRecord(opts Options, slotPath, unit string) error {
	if opts.WriteFileFn == nil {
		return nil
	}
	var startTicks uint64
	if opts.PidStartTicksFn != nil {
		if t, err := opts.PidStartTicksFn(os.Getpid()); err == nil {
			startTicks = t
		}
	}
	rec := slotRecord{Unit: unit, PID: os.Getpid(), PIDStartTicks: startTicks, AcquiredAt: opts.NowFn().UTC()}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("admit: serialize slot record: %w", err)
	}
	if err := opts.WriteFileFn(slotPath, data, uint32(slotRecordMode)); err != nil {
		return fmt.Errorf("admit: write slot record %s: %w", slotPath, err)
	}
	return nil
}

func slotPathFor(opts Options, i int) string {
	return fmt.Sprintf("%s%d.lock", opts.SlotPrefix, i)
}

func validate(opts Options) error {
	if opts.MaxHeavy < 1 {
		return fmt.Errorf("admit: MaxHeavy must be >=1, got %d", opts.MaxHeavy)
	}
	if opts.Weight != WeightHeavy && opts.Weight != WeightLight {
		return fmt.Errorf("admit: invalid weight %q (use heavy or light)", opts.Weight)
	}
	if opts.Weight == WeightLight {
		return nil
	}
	if err := validateAbsPrefix(opts.SlotPrefix, "slot-prefix"); err != nil {
		return err
	}
	if opts.Exclusive == "docker" {
		if err := validateAbsPrefix(opts.DockerSlotPath, "docker-slot-path"); err != nil {
			return err
		}
	}
	return nil
}

func validateAbsPrefix(path, field string) error {
	if strings.ContainsRune(path, 0) {
		return fmt.Errorf("admit: %s contains a NUL byte", field)
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("admit: %s must be an absolute path, got %q", field, path)
	}
	return nil
}

func applyDefaults(opts *Options) {
	if opts.MaxHeavy == 0 {
		opts.MaxHeavy = civm.DefaultAdmitMaxHeavy
	}
	if opts.SlotPrefix == "" {
		opts.SlotPrefix = civm.DefaultAdmitSlotPathPrefix
	}
	if opts.DockerSlotPath == "" {
		opts.DockerSlotPath = civm.DefaultAdmitDockerSlotPath
	}
	if opts.Weight == "" {
		opts.Weight = WeightHeavy
	}
	if opts.WaitBudget <= 0 {
		opts.WaitBudget = time.Duration(civm.DefaultAdmitWaitMinutes) * time.Minute
	}
	if opts.Backoff <= 0 {
		opts.Backoff = backoffStep
	}
	if opts.NowFn == nil {
		opts.NowFn = time.Now
	}
	if opts.SleepFn == nil {
		opts.SleepFn = time.Sleep
	}
	if opts.CheckFn == nil {
		opts.CheckFn = defaultCheck
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.PidAliveFn == nil {
		opts.PidAliveFn = defaultPidAlive
	}
	if opts.PidStartTicksFn == nil {
		opts.PidStartTicksFn = procstat.PidStartTicks
	}
	if opts.FlockFn == nil {
		opts.FlockFn = defaultFlockNB
	}
	if opts.ReadFileFn == nil {
		opts.ReadFileFn = os.ReadFile
	}
	if opts.WriteFileFn == nil {
		opts.WriteFileFn = defaultWriteFile
	}
}
