package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/drift"
)

func runDrift(args []string) int {
	fs := flag.NewFlagSet("drift", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	timeoutSec := fs.Int("timeout", 15, "upstream fetch timeout in seconds")
	urlFlag := fs.String("url", "", "alternate upstream URL (default: spec.UpstreamURL)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid drift arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	opts := drift.DefaultOptions()
	if *urlFlag != "" {
		opts.UpstreamURL = *urlFlag
	}
	report, err := drift.Detect(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "drift detection failed:", err)
		return 2
	}
	report.Render(os.Stdout)
	if report.HasBehind() {
		return 1
	}
	return 0
}
