package idle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type Status string

const (
	StatusIdle    Status = "idle"
	StatusBusy    Status = "busy"
	StatusUnknown Status = "unknown"
)

func (s Status) ExitCode() int {
	switch s {
	case StatusIdle:
		return 0
	case StatusBusy:
		return 1
	default:
		return 2
	}
}

type Activity struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
}

type Result struct {
	Status     Status     `json:"status"`
	ExitCode   int        `json:"exit_code"`
	Activities []Activity `json:"activities,omitempty"`
	Error      string     `json:"error,omitempty"`
}

type Options struct {
	ProbeDelay time.Duration
	ActivityFn func(ctx context.Context) ([]Activity, error)
}

func DefaultOptions() Options {
	return Options{
		ProbeDelay: 2 * time.Second,
		ActivityFn: DefaultActivities,
	}
}

func Check(ctx context.Context, opts Options) Result {
	if opts.ActivityFn == nil {
		opts.ActivityFn = DefaultActivities
	}
	first, err := opts.ActivityFn(ctx)
	if err != nil {
		return unknownResult(err)
	}
	if len(first) > 0 {
		return busyResult(first)
	}
	if opts.ProbeDelay <= 0 {
		return idleResult()
	}
	timer := time.NewTimer(opts.ProbeDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return unknownResult(ctx.Err())
	case <-timer.C:
	}
	second, err := opts.ActivityFn(ctx)
	if err != nil {
		return unknownResult(err)
	}
	if len(second) > 0 {
		return busyResult(second)
	}
	return idleResult()
}

func Ensure(ctx context.Context, opts Options, action string) error {
	if strings.TrimSpace(action) == "" {
		action = "operation"
	}
	result := Check(ctx, opts)
	switch result.Status {
	case StatusIdle:
		return nil
	case StatusBusy:
		return fmt.Errorf("%s aborted: host is busy (%s)", action, FormatActivities(result.Activities))
	default:
		return fmt.Errorf("%s aborted: cannot verify host is idle: %s", action, result.Error)
	}
}

func DefaultActivities(ctx context.Context) ([]Activity, error) {
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,comm=,args=").Output()
	if err != nil {
		return nil, err
	}
	return ParseActiveProcesses(string(out), os.Getpid()), nil
}

func ParseActiveProcesses(psOutput string, currentPID int) []Activity {
	var activities []Activity
	for _, line := range strings.Split(psOutput, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid == currentPID {
			continue
		}
		comm := fields[2]
		args := strings.Join(fields[3:], " ")
		if IsActiveBuildProcess(comm, args) {
			activities = append(activities, Activity{PID: pid, Command: args})
		}
	}
	return activities
}

func IsActiveBuildProcess(comm, args string) bool {
	if strings.Contains(args, "civmctl cleanup") ||
		strings.Contains(args, "civmctl disk-watchdog") ||
		strings.Contains(args, "civmctl idle-check") {
		return false
	}
	switch {
	case strings.Contains(comm, "Runner.Worker"), strings.Contains(args, "Runner.Worker"):
		return true
	case strings.Contains(args, "Runner.PluginHost"):
		return true
	case strings.Contains(args, "/_work/"):
		return true
	case strings.Contains(args, "docker build"), strings.Contains(args, "docker compose"):
		return true
	case strings.Contains(args, "docker-compose"), strings.Contains(args, "buildx build"):
		return true
	case strings.Contains(args, "buildctl "):
		return true
	}
	return false
}

func FormatActivities(activities []Activity) string {
	limit := len(activities)
	if limit > 3 {
		limit = 3
	}
	parts := make([]string, 0, limit+1)
	for _, a := range activities[:limit] {
		cmd := a.Command
		if len(cmd) > 90 {
			cmd = cmd[:89] + "..."
		}
		parts = append(parts, fmt.Sprintf("pid=%d %s", a.PID, cmd))
	}
	if len(activities) > limit {
		parts = append(parts, fmt.Sprintf("+%d more", len(activities)-limit))
	}
	return strings.Join(parts, "; ")
}

func (r Result) Render(w io.Writer) {
	fmt.Fprintf(w, "Host idle-check: %s (exit %d)\n", r.Status, r.ExitCode)
	if r.Error != "" {
		fmt.Fprintf(w, "Error: %s\n", r.Error)
	}
	if len(r.Activities) > 0 {
		fmt.Fprintln(w, "Activity detected:")
		for _, a := range r.Activities {
			fmt.Fprintf(w, "  pid=%d %s\n", a.PID, a.Command)
		}
	}
}

func (r Result) RenderJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func idleResult() Result {
	return Result{Status: StatusIdle, ExitCode: StatusIdle.ExitCode()}
}

func busyResult(activities []Activity) Result {
	return Result{Status: StatusBusy, ExitCode: StatusBusy.ExitCode(), Activities: activities}
}

func unknownResult(err error) Result {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return Result{Status: StatusUnknown, ExitCode: StatusUnknown.ExitCode(), Error: msg}
}
