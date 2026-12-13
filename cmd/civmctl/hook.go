package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/hook"
	"github.com/emersonbusson/civm/internal/hostdisk"
)

func runHook(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: civmctl hook <install|job-started|job-completed> [flags]")
		return exitUsage
	}
	if args[0] == "install" {
		return runHookInstall(args[1:])
	}
	return runHookEvent(args)
}

func runHookEvent(args []string) int {
	event := hook.Event(args[0])
	fs := flag.NewFlagSet("hook "+string(event), flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	execute := fs.Bool("execute", false, "apply cleanup (ACTIONS_RUNNER_HOOK_* wrappers use true)")
	jsonOut := fs.Bool("json", false, "JSON output")
	preCleanupPct := fs.Int("pre-cleanup-pct", civm.DefaultPreCleanupPct, "job-started: clean at or above this disk usage percentage")
	hardFailPct := fs.Int("hard-fail-pct", civm.DefaultHardFailPct, "job-started: reject jobs if disk usage remains at or above this percentage after cleanup")
	minFreeGB := fs.Int("min-free-gb", civm.DefaultMinFreeGB, "job-started: run full cleanup below this many free GB (0 disables)")
	hostMetricsPath := fs.String("host-metrics-path", civm.DefaultHostMetricsPath, "host metrics snapshot for admission checks")
	timeoutMin := fs.Int("timeout", civm.DefaultCleanupTimeoutMinutes, "timeout in minutes")
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid hook arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	opts := hook.DefaultOptionsFromEnv(event)
	opts.Execute = *execute
	opts.PreCleanupPct = *preCleanupPct
	opts.HardFailPct = *hardFailPct
	opts.MinFreeGB = *minFreeGB
	opts.HostDiskFn = func() (hostdisk.Report, error) {
		o := hostdisk.DefaultOptions()
		o.Path = *hostMetricsPath
		return hostdisk.Check(o)
	}
	res := hook.Run(ctx, opts)
	if *jsonOut {
		if err := hook.RenderJSON(os.Stdout, res); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		hook.RenderText(os.Stdout, res)
	}
	return res.ExitCode
}

func runHookInstall(args []string) int {
	fs := flag.NewFlagSet("hook install", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	defaults := hook.DefaultInstallOptions()
	execute := fs.Bool("execute", false, "install wrappers and update runner .env files")
	jsonOut := fs.Bool("json", false, "JSON output")
	hooksDir := fs.String("hooks-dir", defaults.HooksDir, "ACTIONS_RUNNER_HOOK_* directory")
	civmctlPath := fs.String("civmctl-path", defaults.CivmctlPath, "binary invoked by hook scripts")
	runnerGlob := fs.String("runner-glob", defaults.RunnerGlob, "glob for actions-runner* directories")
	deploySource := fs.String("deploy-source", defaults.DeploySourceDir, "directory containing deploy/bin/civm-safedelete and deploy/sudoers.d/civm-cleanup")
	noRestart := fs.Bool("no-restart", false, "skip restarting actions.runner.* services")
	timeoutMin := fs.Int("timeout", civm.DefaultRunnerTimeoutMinutes, "timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid hook install arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	opts := defaults
	opts.Execute = *execute
	opts.HooksDir = *hooksDir
	opts.CivmctlPath = *civmctlPath
	opts.RunnerGlob = *runnerGlob
	opts.DeploySourceDir = *deploySource
	opts.RestartRunners = !*noRestart
	res := hook.Install(ctx, opts)
	if *jsonOut {
		if err := hook.RenderInstallJSON(os.Stdout, res); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		hook.RenderInstallText(os.Stdout, res)
	}
	if res.Error != "" {
		return 1
	}
	return 0
}
