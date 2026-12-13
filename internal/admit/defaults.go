package admit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/emersonbusson/civm/internal/memwatchdog"
)

const backoffStep = 250 * time.Millisecond

const runDirMode os.FileMode = 0o755

func defaultCheck() (memwatchdog.Decision, error) {
	res := memwatchdog.Check(context.Background(), memwatchdog.DefaultOptions())
	if res.Err != "" {
		return memwatchdog.DecisionCritical, errors.New(res.Err)
	}
	return res.Decision, nil
}

func defaultRun(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

func defaultPidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func defaultFlockNB(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), runDirMode); err != nil {
		return nil, fmt.Errorf("admit: create directory %s: %w", filepath.Dir(path), err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, slotRecordMode)
	if err != nil {
		return nil, fmt.Errorf("admit: open slot %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errSlotBusy
		}
		return nil, fmt.Errorf("admit: flock %s: %w", path, err)
	}
	var released bool
	return func() {
		if released {
			return
		}
		released = true
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

var errSlotBusy = errors.New("admit: slot busy")

func defaultWriteFile(path string, data []byte, perm uint32) error {
	return os.WriteFile(path, data, os.FileMode(perm))
}
