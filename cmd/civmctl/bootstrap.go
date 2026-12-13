package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/bootstrap"
)

func runBootstrap(args []string) int {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	execute := fs.Bool("execute", false, "apply changes (default: dry run)")
	dryRun := fs.Bool("dry-run", false, "preview changes (default)")
	watchdog := fs.Bool("watchdog", true, "install hourly civmctl-disk-watchdog.timer alongside cleanup.timer")
	runnerWatchdog := fs.Bool("runner-watchdog", true, "install civmctl-runner-watchdog.timer for automatic runner repair")
	reverseWatchdog := fs.Bool("reverse-watchdog", true, "install civmctl-reverse-watchdog.timer to detect missed checks")
	metricsTimer := fs.Bool("metrics-timer", true, "install civmctl-metrics.timer (Prometheus textfile)")
	timeoutMin := fs.Int("timeout", 30, "timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid bootstrap arguments:", err)
		return exitUsage
	}
	if *execute && *dryRun {
		fmt.Fprintln(os.Stderr, "error: --execute and --dry-run are mutually exclusive")
		return exitUsage
	}
	if *execute {
		fmt.Fprintln(os.Stderr, "WARNING: --execute changes the system, including apt packages and /usr/local/go.")
		fmt.Fprintln(os.Stderr, "Press Ctrl+C within 5 seconds to cancel...")
		time.Sleep(5 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	opts := bootstrap.DefaultOptions()
	opts.Execute = *execute
	opts.WatchdogTimer = *watchdog
	opts.RunnerWatchdog = *runnerWatchdog
	opts.ReverseWatchdog = *reverseWatchdog
	opts.MetricsTimer = *metricsTimer
	results := bootstrap.Run(ctx, opts)
	bootstrap.RenderTable(results, opts, os.Stdout)
	for _, r := range results {
		if r.Err != nil {
			return 1
		}
	}
	return 0
}
