package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/runreaper"
)

func runReapRuns(args []string) int {
	fs := flag.NewFlagSet("reap-runs", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	reposRaw := fs.String("repos", "", "comma-separated owner/repo list (required)")
	execute := fs.Bool("execute", false, "cancel runs (default: dry run)")
	maxCancel := fs.Int("max-cancel", runreaper.DefaultMaxCancelPerRepo, "maximum cancellations per repository per invocation")
	jsonOut := fs.Bool("json", false, "JSON output")
	timeout := fs.Duration("timeout", 120*time.Second, "total timeout")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid reap-runs arguments:", err)
		return exitUsage
	}
	repos := splitCSV(*reposRaw)
	if len(repos) == 0 {
		fmt.Fprintln(os.Stderr, "reap-runs: --repos must specify at least one owner/repo")
		return exitUsage
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	opts := runreaper.Options{
		Repos:            repos,
		Execute:          *execute,
		MaxCancelPerRepo: *maxCancel,
	}
	report := runreaper.Reap(ctx, opts)
	if *jsonOut {
		if err := report.RenderJSON(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "serialization failed:", err)
			return 2
		}
	} else {
		report.Render(os.Stdout)
	}
	return report.Exit
}
