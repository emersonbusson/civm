package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/memwatchdog"
)

const cgroupControllersPath = "/sys/fs/cgroup/cgroup.controllers"

const meminfoPath = "/proc/meminfo"

const admitProbeMemMB = 64

func collectAdmitChecks(ctx context.Context, opts Options) ([]HostCheck, Severity) {
	user := admitRunnerUser()
	checks := []HostCheck{
		checkAdmitCgroup(opts),
		checkAdmitRunAsUser(ctx, opts, user),
		checkAdmitRAMInvariant(opts),
	}
	worst := SeverityOK
	for _, c := range checks {
		worst = maxSeverity(worst, Severity(c.Severity))
	}
	return checks, worst
}

func checkAdmitCgroup(opts Options) HostCheck {
	data, err := opts.ReadFileFn(cgroupControllersPath)
	if err != nil {
		return HostCheck{
			Name:     "ADMIT_CGROUP",
			Severity: string(SeverityWarning),
			Detail:   fmt.Sprintf("cgroup v2 unavailable (%v), admission relies on the watchdog", err),
		}
	}
	if !hasController(string(data), "memory") {
		return HostCheck{
			Name:     "ADMIT_CGROUP",
			Severity: string(SeverityWarning),
			Detail:   "cgroup v2 lacks the memory controller, admission relies on the watchdog",
		}
	}
	return HostCheck{
		Name:     "ADMIT_CGROUP",
		Severity: string(SeverityOK),
		Detail:   "cgroup v2 memory controller supports MemoryMax",
	}
}

func checkAdmitRunAsUser(ctx context.Context, opts Options, user string) HostCheck {
	out, err := opts.RunFn(ctx, "sudo", "-n", "systemd-run", "--pipe", "--wait",
		"-p", "User="+user, "-p", fmt.Sprintf("MemoryMax=%dM", admitProbeMemMB),
		"-p", "MemorySwapMax=0", "--", "id", "-un")
	if err != nil {
		return HostCheck{
			Name:     "ADMIT_RUN_AS_USER",
			Severity: string(SeverityWarning),
			Detail:   fmt.Sprintf("systemd-run --pipe probe failed (%v), check sudo permissions and systemd-run before running jobs", err),
		}
	}
	got := strings.TrimSpace(string(out))
	if got != user {
		return HostCheck{
			Name:     "ADMIT_RUN_AS_USER",
			Severity: string(SeverityCritical),
			Detail:   fmt.Sprintf("systemd-run --pipe ran as %q, expected %q. Running as root would create root-owned workspace files", got, user),
		}
	}
	return HostCheck{
		Name:     "ADMIT_RUN_AS_USER",
		Severity: string(SeverityOK),
		Detail:   fmt.Sprintf("sudo systemd-run --pipe -p MemoryMax runs as %s with cgroup enforcement", user),
	}
}

func checkAdmitRAMInvariant(opts Options) HostCheck {
	mem, err := memwatchdog.Sample(memwatchdog.Options{
		MeminfoFn: func() (string, error) {
			b, rerr := opts.ReadFileFn(meminfoPath)
			return string(b), rerr
		},
	})
	if err != nil {
		return HostCheck{
			Name:     "ADMIT_RAM_INVARIANT",
			Severity: string(SeverityWarning),
			Detail:   fmt.Sprintf("cannot read MemTotal (%v), memory budget unverified", err),
		}
	}
	effMB := admitEffectiveMemMB(mem.MemTotalMB)
	budget := mem.MemTotalMB - int64(civm.DefaultAdmitHostReserveMB)
	used := int64(civm.DefaultAdmitMaxHeavy) * effMB
	if used > budget {
		return HostCheck{
			Name:     "ADMIT_RAM_INVARIANT",
			Severity: string(SeverityCritical),
			Detail: fmt.Sprintf("MaxHeavy × effective limit = %dMB exceeds usable memory of %dMB. Reduce MaxHeavy or HeavyMaxMB",
				used, budget),
		}
	}
	return HostCheck{
		Name:     "ADMIT_RAM_INVARIANT",
		Severity: string(SeverityOK),
		Detail: fmt.Sprintf("MaxHeavy(%d)×effMB(%dMB)=%dMB <= MemTotal−host=%dMB",
			civm.DefaultAdmitMaxHeavy, effMB, used, budget),
	}
}

func admitEffectiveMemMB(memTotalMB int64) int64 {
	if civm.DefaultAdmitHeavyMaxMB > 0 {
		return civm.DefaultAdmitHeavyMaxMB
	}
	maxHeavy := civm.DefaultAdmitMaxHeavy
	if maxHeavy < 1 {
		maxHeavy = 1
	}
	return (memTotalMB - int64(civm.DefaultAdmitHostReserveMB)) / int64(maxHeavy)
}

func admitRunnerUser() string {
	return civm.ResolveRunnerUser("runner")
}

func hasController(blob, name string) bool {
	for _, f := range strings.Fields(blob) {
		if f == name {
			return true
		}
	}
	return false
}
