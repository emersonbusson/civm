package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/activeruns"
)

func runActiveRuns(args []string) int {
	fs := flag.NewFlagSet("active-runs", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	reposRaw := fs.String("repos", "auto", "repositories: auto (discover via systemd), none, or a comma-separated owner/repo list")
	includeETA := fs.Bool("include-eta", true, "estimate avg_duration_sec per workflow (one extra gh call per active workflow)")
	limit := fs.Int("limit", 5, "maximum runs per repository and status")
	historyLimit := fs.Int("history-limit", 10, "maximum successful runs used to estimate each workflow's ETA")
	concurrency := fs.Int("concurrency", 8, "maximum concurrent gh calls")
	jsonOut := fs.Bool("json", false, "structured JSON output")
	timeoutSec := fs.Int("timeout", 30, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid active-runs arguments:", err)
		return exitUsage
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()

	opts := activeruns.DefaultOptions()
	opts.IncludeETA = *includeETA
	opts.Limit = *limit
	opts.HistoryLimit = *historyLimit
	opts.Concurrency = *concurrency
	if err := configureActiveRunsRepos(*reposRaw, &opts); err != nil {
		fmt.Fprintln(os.Stderr, "invalid active-runs arguments:", err)
		return exitUsage
	}

	report, err := activeruns.Collect(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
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

func configureActiveRunsRepos(raw string, opts *activeruns.Options) error {
	mode := strings.TrimSpace(raw)
	switch mode {
	case "auto":
		opts.InferRepos = true
		opts.Repos = nil
	case "", "none":
		opts.InferRepos = false
		opts.Repos = nil
	default:
		opts.InferRepos = false
		opts.Repos = splitCSV(raw)
	}
	return nil
}
