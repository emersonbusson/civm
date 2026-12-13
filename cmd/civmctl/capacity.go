package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/capacity"
	"github.com/emersonbusson/civm/internal/civm"
)

func runCapacity(args []string) int {
	fs := flag.NewFlagSet("capacity", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "JSON output for integrations")
	path := fs.String("path", "/", "filesystem to measure")
	maxDiskPct := fs.Int("max-disk-pct", civm.DefaultCapacityMaxDiskPct, "set accepting_jobs=false when disk usage reaches this percentage")
	timeoutSec := fs.Int("timeout", civm.DefaultHealthTimeoutSeconds, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid capacity arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	opts := capacity.DefaultOptions()
	opts.Path = *path
	opts.MaxDiskPct = *maxDiskPct
	r := capacity.Check(ctx, opts)
	if *jsonOut {
		if err := capacity.RenderJSON(os.Stdout, r); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		capacity.RenderText(os.Stdout, r)
	}
	if !r.AcceptingJobs {
		return 1
	}
	return 0
}
