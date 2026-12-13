package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/diskaudit"
)

func runDiskAudit(args []string) int {
	fs := flag.NewFlagSet("disk-audit", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "JSON output")
	home := fs.String("home", "", "home directory for .cache/go/pkg/codespace (default: current user)")
	limit := fs.Int("limit", 20, "maximum number of entries")
	noDocker := fs.Bool("no-docker", false, "skip docker system df")
	noSystem := fs.Bool("no-system", false, "skip /var/log and /var/cache")
	timeoutSec := fs.Int("timeout", 120, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid disk-audit arguments:", err)
		return exitUsage
	}
	if *limit < 1 {
		fmt.Fprintln(os.Stderr, "error: --limit must be >= 1")
		return exitUsage
	}
	if *timeoutSec < 1 {
		fmt.Fprintln(os.Stderr, "error: --timeout must be >= 1")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()

	opts := diskaudit.DefaultOptions()
	if *home != "" {
		opts.HomeDir = *home
	}
	opts.Limit = *limit
	opts.IncludeDocker = !*noDocker
	opts.IncludeSystem = !*noSystem
	report := diskaudit.Collect(ctx, opts)
	if *jsonOut {
		if err := diskaudit.RenderJSON(os.Stdout, report); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
		return 0
	}
	diskaudit.RenderText(os.Stdout, report)
	return 0
}
