package runner

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/idle"
)

type RestartOptions struct {
	Short          string
	Unit           string
	VerifyDelay    time.Duration
	IdleProbeDelay time.Duration
	Execute        bool
	RunFn          func(ctx context.Context, name string, args ...string) ([]byte, error)
	ActivityFn     func(ctx context.Context) ([]idle.Activity, error)
	SleepFn        func(d time.Duration)
}

func DefaultRestartOptions() RestartOptions {
	return RestartOptions{
		VerifyDelay:    time.Duration(civm.DefaultRestartVerifySeconds) * time.Second,
		IdleProbeDelay: 2 * time.Second,
		Execute:        false,
		RunFn:          defaultRun,
		ActivityFn:     idle.DefaultActivities,
		SleepFn:        time.Sleep,
	}
}

type RestartResult struct {
	UnitResolved string
	RestartedOK  bool
	ActiveAfter  bool
	WouldDo      string
	Err          error
}

func Restart(ctx context.Context, opts RestartOptions) (RestartResult, error) {
	if err := validateRestartOptions(opts); err != nil {
		return RestartResult{}, err
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.ActivityFn == nil {
		opts.ActivityFn = idle.DefaultActivities
	}
	if opts.SleepFn == nil {
		opts.SleepFn = time.Sleep
	}
	if opts.VerifyDelay == 0 {
		opts.VerifyDelay = time.Duration(civm.DefaultRestartVerifySeconds) * time.Second
	}
	r := RestartResult{}

	if opts.Unit != "" {
		r.UnitResolved = opts.Unit
	} else {
		unit, err := resolveUnitByShort(ctx, opts)
		if err != nil {
			r.Err = err
			return r, nil
		}
		r.UnitResolved = unit
	}

	r.WouldDo = fmt.Sprintf("sudo systemctl restart %s && sleep %s && systemctl is-active %s",
		r.UnitResolved, opts.VerifyDelay, r.UnitResolved)

	if !opts.Execute {
		return r, nil
	}
	if err := ensureMutationIdle(ctx, opts.ActivityFn, opts.IdleProbeDelay); err != nil {
		r.Err = err
		return r, nil
	}

	if _, err := opts.RunFn(ctx, "sudo", "systemctl", "restart", r.UnitResolved); err != nil {
		r.Err = fmt.Errorf("systemctl restart: %w", err)
		return r, nil
	}
	r.RestartedOK = true

	opts.SleepFn(opts.VerifyDelay)

	out, _ := opts.RunFn(ctx, "systemctl", "is-active", r.UnitResolved)
	r.ActiveAfter = strings.TrimSpace(string(out)) == "active"
	if !r.ActiveAfter {
		r.Err = fmt.Errorf("runner did not become active after %s (got %q)",
			opts.VerifyDelay, strings.TrimSpace(string(out)))
	}
	return r, nil
}

func validateRestartOptions(opts RestartOptions) error {
	if opts.Short == "" && opts.Unit == "" {
		return fmt.Errorf("--short or --unit required")
	}
	if opts.Short != "" {
		if err := civm.ValidateShort(opts.Short); err != nil {
			return err
		}
	}
	if opts.Unit != "" {
		if err := civm.ValidateServiceUnit(opts.Unit); err != nil {
			return err
		}
	}
	return nil
}

func resolveUnitByShort(ctx context.Context, opts RestartOptions) (string, error) {
	listOpts := DefaultListOptions()
	listOpts.RunFn = opts.RunFn
	items, err := List(ctx, listOpts)
	if err != nil {
		return "", fmt.Errorf("list units: %w", err)
	}
	var matches []string
	for _, s := range items {
		if s.Name == opts.Short || strings.Contains(s.UnitName, "."+opts.Short+".") {
			matches = append(matches, s.UnitName)
		}
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no runner with short=%q (run civmctl runner list to see available runners)", opts.Short)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("short=%q is ambiguous, %d matches: %s (specify --unit)",
			opts.Short, len(matches), strings.Join(matches, ", "))
	}
	return matches[0], nil
}

func RenderRestartTable(r RestartResult, opts RestartOptions, w io.Writer) {
	mode := "DRY-RUN"
	if opts.Execute {
		mode = "EXECUTE"
	}
	fmt.Fprintf(w, "Mode: %s\n", mode)
	fmt.Fprintf(w, "Resolved unit: %s\n", r.UnitResolved)
	if r.Err != nil {
		fmt.Fprintf(w, "Error: %s\n", r.Err)
		return
	}
	if !opts.Execute {
		fmt.Fprintf(w, "Planned command: %s\n", r.WouldDo)
		fmt.Fprintln(w, "To apply, run again with --execute")
		return
	}
	fmt.Fprintf(w, "Restart: %v | Active after delay: %v\n", r.RestartedOK, r.ActiveAfter)
	if r.RestartedOK && r.ActiveAfter {
		fmt.Fprintln(w, "OK — runner back online.")
	}
}
