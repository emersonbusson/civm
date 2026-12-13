package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/reversewatchdog"
)

func runReverseWatchdog(args []string) int {
	fs := flag.NewFlagSet("reverse-watchdog", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	unit := fs.String("unit", "civmctl-disk-watchdog.service", "unit to monitor")
	maxAgeHours := fs.Int("max-age-hours", civm.DefaultReverseMaxAgeHours, "alert if the last run is older than MaxAge")
	timeoutSec := fs.Int("timeout", 10, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid reverse-watchdog arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	opts := reversewatchdog.DefaultOptions()
	opts.Unit = *unit
	opts.MaxAge = time.Duration(*maxAgeHours) * time.Hour
	r := reversewatchdog.Check(ctx, opts)
	r.Render(os.Stdout)
	return r.Status.ExitCode()
}
