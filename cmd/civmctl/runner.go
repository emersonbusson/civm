package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/hook"
	"github.com/emersonbusson/civm/internal/runner"
)

func runRunner(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: civmctl runner <add|list|remove|restart|upgrade|watchdog> [flags]")
		return exitUsage
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "add":
		return runRunnerAdd(rest)
	case "list":
		return runRunnerList(rest)
	case "remove":
		return runRunnerRemove(rest)
	case "restart":
		return runRunnerRestart(rest)
	case "upgrade":
		return runRunnerUpgrade(rest)
	case "watchdog":
		return runRunnerWatchdog(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", sub)
		return exitUsage
	}
}

func runRunnerWatchdog(args []string) int {
	fs := flag.NewFlagSet("runner watchdog", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	execute := fs.Bool("execute", false, "apply repairs and safe retries (default: dry run)")
	reposRaw := fs.String("repos", "auto", "allowed repositories: auto or comma-separated owner/repo list")
	rerunNetworkFailures := fs.Bool("rerun-network-failures", false, "retry transient network or checkout failures once")
	maxRunAge := fs.Duration("max-run-age", runner.DefaultWatchdogMaxRunAge, "maximum age of runs eligible for retry")
	networkTimeout := fs.Duration("network-timeout", 10*time.Second, "GitHub connectivity check timeout")
	restartDelay := fs.Duration("restart-delay", 10*time.Second, "delay between systemd restart and is-active")
	queueStallDwell := fs.Duration(
		"queue-stall-dwell",
		runner.DefaultQueueStallDwell,
		"minimum queue stall before restarting an idle online session",
	)
	markerPath := fs.String("marker-path", runner.DefaultWatchdogMarkerPath, "local retry guard file")
	hooksDir := fs.String("hooks-dir", hook.DefaultHooksDir, "managed hooks directory")
	runnerGlob := fs.String("runner-glob", hook.DefaultRunnerGlob, "glob for actions-runner* directories")
	civmctlPath := fs.String("civmctl-path", hook.DefaultCivmctlBin, "binary used by hook scripts")
	jsonOut := fs.Bool("json", false, "structured JSON output")
	timeout := fs.Duration("timeout", 90*time.Second, "total watchdog timeout")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid runner watchdog arguments:", err)
		return exitUsage
	}
	if *maxRunAge <= 0 {
		fmt.Fprintln(os.Stderr, "runner watchdog: --max-run-age must be positive")
		return exitUsage
	}
	if *queueStallDwell <= 0 {
		fmt.Fprintln(os.Stderr, "runner watchdog: --queue-stall-dwell must be positive")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	opts := runner.DefaultWatchdogOptions()
	opts.Execute = *execute
	opts.RerunNetworkFailures = *rerunNetworkFailures
	opts.MaxRunAge = *maxRunAge
	opts.NetworkTimeout = *networkTimeout
	opts.RestartDelay = *restartDelay
	opts.QueueStallDwell = *queueStallDwell
	opts.MarkerPath = *markerPath
	opts.HooksDir = *hooksDir
	opts.RunnerGlob = *runnerGlob
	opts.CivmctlPath = *civmctlPath
	if err := configureRunnerWatchdogRepos(*reposRaw, &opts); err != nil {
		fmt.Fprintln(os.Stderr, "invalid runner watchdog arguments:", err)
		return exitUsage
	}
	report := runner.Watchdog(ctx, opts)
	if *jsonOut {
		if err := report.RenderJSON(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		report.Render(os.Stdout)
	}
	return report.Exit
}

func runRunnerUpgrade(args []string) int {
	fs := flag.NewFlagSet("runner upgrade", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	short := fs.String("short", "", "short suffix (example: api, web, worker)")
	unit := fs.String("unit", "", "explicit unit name (overrides --short)")
	dir := fs.String("dir", "", "explicit runner directory (overrides BaseDir/actions-runner-Short)")
	newVersion := fs.String("new-version", "", "new version (example: 2.339.0)")
	runnerSHA256 := fs.String("runner-sha256", "", "actions-runner-linux-x64 tarball SHA-256 (defaults to known digest)")
	baseDir := fs.String("base-dir", "", "base dir (default: $HOME)")
	verifySec := fs.Int("verify-delay", civm.DefaultUpgradeVerifySeconds, "seconds between start and is-active")
	execute := fs.Bool("execute", false, "apply changes (default: dry run)")
	timeoutMin := fs.Int("timeout", civm.DefaultRunnerTimeoutMinutes, "timeout in minutes including download")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid runner upgrade arguments:", err)
		return exitUsage
	}
	if *baseDir == "" {
		*baseDir = userHomeOrDefault()
	}
	opts := runner.DefaultUpgradeOptions()
	opts.Short = *short
	opts.Unit = *unit
	opts.Dir = *dir
	opts.NewVersion = *newVersion
	opts.RunnerSHA256 = *runnerSHA256
	opts.BaseDir = *baseDir
	opts.VerifyDelay = time.Duration(*verifySec) * time.Second
	opts.Execute = *execute
	if *execute {
		fmt.Fprintln(os.Stderr, "WARNING: --execute stops the runner, downloads the archive, replaces binaries and restarts the service.")
		fmt.Fprintln(os.Stderr, "Active jobs or builds prevent changes.")
		fmt.Fprintln(os.Stderr, "Press Ctrl+C within 5 seconds to cancel...")
		time.Sleep(5 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	r, err := runner.Upgrade(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	runner.RenderUpgradeTable(r, opts, os.Stdout)
	if r.Err != nil {
		return 1
	}
	return 0
}

func runRunnerRestart(args []string) int {
	fs := flag.NewFlagSet("runner restart", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	short := fs.String("short", "", "short suffix (example: api, web, worker)")
	unit := fs.String("unit", "", "explicit unit name (overrides --short)")
	verifySec := fs.Int("verify-delay", civm.DefaultRestartVerifySeconds, "seconds between restart and is-active")
	execute := fs.Bool("execute", false, "apply changes (default: dry run)")
	timeoutSec := fs.Int("timeout", civm.DefaultRestartTimeoutSeconds, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid runner restart arguments:", err)
		return exitUsage
	}
	opts := runner.DefaultRestartOptions()
	opts.Short = *short
	opts.Unit = *unit
	opts.VerifyDelay = time.Duration(*verifySec) * time.Second
	opts.Execute = *execute
	if *execute {
		fmt.Fprintln(os.Stderr, "WARNING: --execute stops and restarts the systemd runner service.")
		fmt.Fprintln(os.Stderr, "Active jobs or builds prevent changes.")
		fmt.Fprintln(os.Stderr, "Press Ctrl+C within 3 seconds to cancel...")
		time.Sleep(3 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	r, err := runner.Restart(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	runner.RenderRestartTable(r, opts, os.Stdout)
	if r.Err != nil {
		return 1
	}
	return 0
}

func runRunnerAdd(args []string) int {
	fs := flag.NewFlagSet("runner add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "owner/repo (example: owner/repo)")
	token := fs.String("token", "", "registration token (short-lived, obtained via gh api)")
	short := fs.String("short", "", "short directory suffix (example: api, web)")
	label := fs.String("label", "civm", "labels CSV")
	runnerVersion := fs.String("runner-version", civm.DefaultRunnerVersion, "actions/runner version")
	runnerSHA256 := fs.String("runner-sha256", "", "actions-runner-linux-x64 tarball SHA-256 (defaults to known digest)")
	baseDir := fs.String("base-dir", "", "base directory (default: current user's home)")
	runAs := fs.String("run-as", "", "service account (default: current user)")
	execute := fs.Bool("execute", false, "apply changes (default: dry run)")
	timeoutMin := fs.Int("timeout", civm.DefaultRunnerTimeoutMinutes, "total timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid runner add arguments:", err)
		return exitUsage
	}
	if *baseDir == "" {
		*baseDir = userHomeOrDefault()
	}
	if *runAs == "" {
		*runAs = userNameOrDefault()
	}
	opts := runner.DefaultOptions()
	opts.Repo = *repo
	opts.Token = *token
	opts.Short = *short
	opts.Label = *label
	opts.RunnerVersion = *runnerVersion
	opts.RunnerSHA256 = *runnerSHA256
	opts.BaseDir = *baseDir
	opts.RunAsUser = *runAs
	opts.Execute = *execute
	if *execute {
		fmt.Fprintln(os.Stderr, "WARNING: --execute changes the system using mkdir, curl, tar and sudo svc.sh.")
		fmt.Fprintln(os.Stderr, "Press Ctrl+C within 3 seconds to cancel...")
		time.Sleep(3 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	results, err := runner.Add(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	runner.RenderTable(results, opts, os.Stdout)
	for _, r := range results {
		if r.Err != nil {
			return 1
		}
	}
	return 0
}

func runRunnerList(args []string) int {
	fs := flag.NewFlagSet("runner list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "structured JSON output")
	timeoutSec := fs.Int("timeout", 5, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid runner list arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	items, err := runner.List(ctx, runner.DefaultListOptions())
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *jsonOut {
		if err := runner.RenderListJSON(items, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		runner.RenderListTable(items, os.Stdout)
	}
	if len(items) == 0 {
		return 1
	}
	return 0
}

func runRunnerRemove(args []string) int {
	fs := flag.NewFlagSet("runner remove", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	short := fs.String("short", "", "short suffix (example: api, web, worker)")
	token := fs.String("token", "", "remove-token (gh api -X POST /repos/.../actions/runners/remove-token)")
	baseDir := fs.String("base-dir", "", "base dir (default: $HOME)")
	execute := fs.Bool("execute", false, "apply changes (default: dry run)")
	timeoutMin := fs.Int("timeout", civm.DefaultRunnerRemoveTimeoutMinutes, "timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid runner remove arguments:", err)
		return exitUsage
	}
	if *baseDir == "" {
		*baseDir = userHomeOrDefault()
	}
	opts := runner.DefaultRemoveOptions()
	opts.Short = *short
	opts.Token = *token
	opts.BaseDir = *baseDir
	opts.Execute = *execute
	if *execute {
		fmt.Fprintln(os.Stderr, "WARNING: --execute stops the service and removes its directory.")
		fmt.Fprintln(os.Stderr, "Active jobs or builds prevent changes.")
		fmt.Fprintln(os.Stderr, "Press Ctrl+C within 3 seconds to cancel...")
		time.Sleep(3 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	results, err := runner.Remove(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	runner.RenderRemoveTable(results, opts, os.Stdout)
	for _, r := range results {
		if r.Err != nil {
			return 1
		}
	}
	return 0
}

func configureRunnerWatchdogRepos(raw string, opts *runner.WatchdogOptions) error {
	mode := strings.TrimSpace(raw)
	switch mode {
	case "auto":
		opts.InferRepos = true
		opts.Repos = nil
	case "":
		return fmt.Errorf("--repos must be auto or owner/repo")
	default:
		opts.InferRepos = false
		opts.Repos = splitCSV(raw)
		if len(opts.Repos) == 0 {
			return fmt.Errorf("--repos must specify at least one repository")
		}
	}
	return nil
}

func userHomeOrDefault() string {
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	return "/home/runner"
}

func userNameOrDefault() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if h := os.Getenv("USER"); h != "" {
		return h
	}
	return "runner"
}
