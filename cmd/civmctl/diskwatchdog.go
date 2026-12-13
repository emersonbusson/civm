package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/diskwatchdog"
)

func runDiskWatchdog(args []string) int {
	fs := flag.NewFlagSet("disk-watchdog", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	path := fs.String("path", "/", "filesystem to monitor")
	thresholdPct := fs.Int("threshold-pct", civm.DefaultWatchdogThresholdPct, "start cleanup when disk usage exceeds the threshold")
	workDir := fs.String("work-dir", civm.DefaultWorkDir, "runner directory")
	tmpDir := fs.String("tmp-dir", civm.DefaultTmpDir, "temporary directory")
	execute := fs.Bool("execute", false, "apply cleanup (default: dry run)")
	timeoutMin := fs.Int("timeout", civm.DefaultCleanupTimeoutMinutes, "timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid disk-watchdog arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	opts := diskwatchdog.DefaultOptions()
	opts.Path = *path
	opts.ThresholdPct = *thresholdPct
	opts.WorkDir = *workDir
	opts.TmpDir = *tmpDir
	opts.Execute = *execute
	r := diskwatchdog.Check(ctx, opts)
	r.Render(os.Stdout)
	return r.ExitCode()
}
