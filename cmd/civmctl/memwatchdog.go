package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/memwatchdog"
)

func runMemWatchdog(args []string) int {
	fs := flag.NewFlagSet("mem-watchdog", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "JSON output (one journal entry per tick)")
	warnPct := fs.Int("warn-pct", 0, "warn below this percentage of available memory (default 15)")
	critPct := fs.Int("crit-pct", 0, "critical below this percentage of available memory (default 8)")
	warnSwap := fs.Int64("warn-swap-mb", 0, "warn above this many MB of swap usage (default 512)")
	critSwap := fs.Int64("crit-swap-mb", 0, "critical above this many MB of swap usage (default 1536)")
	timeoutSec := fs.Int("timeout", 5, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid mem-watchdog arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()

	opts := memwatchdog.DefaultOptions()
	if *warnPct > 0 {
		opts.WarnAvailPct = *warnPct
	}
	if *critPct > 0 {
		opts.CritAvailPct = *critPct
	}
	if *warnSwap > 0 {
		opts.WarnSwapMB = *warnSwap
	}
	if *critSwap > 0 {
		opts.CritSwapMB = *critSwap
	}

	res := memwatchdog.Check(ctx, opts)
	if *jsonOut {
		if err := res.RenderJSON(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "serialization failed:", err)
			return 2
		}
	} else {
		res.Render(os.Stdout)
	}
	return res.Decision.ExitCode()
}
