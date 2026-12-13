package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/billing"
	"github.com/emersonbusson/civm/internal/civm"
)

func runBilling(args []string) int {
	fs := flag.NewFlagSet("billing-status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "owner/repo (example: owner/repo)")
	workflow := fs.String("workflow", "ci.yml", "workflow filename (example: ci.yml)")
	limit := fs.Int("limit", 5, "number of runs to fetch")
	thresholdSec := fs.Int("threshold-sec", 10, "maximum duration in seconds for early failure")
	minBlocked := fs.Int("min-blocked", 3, "minimum consecutive blocked runs for StatusBlocked")
	jsonOut := fs.Bool("json", false, "JSON output")
	timeoutSec := fs.Int("timeout", civm.DefaultBillingTimeoutSeconds, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid billing-status arguments:", err)
		return exitUsage
	}
	opts := billing.DefaultOptions()
	opts.Repo = *repo
	opts.WorkflowFile = *workflow
	opts.Limit = *limit
	opts.Threshold = time.Duration(*thresholdSec) * time.Second
	opts.MinBlocked = *minBlocked
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	status, runs, err := billing.Detect(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return status.ExitCode()
	}
	if *jsonOut {
		if err := billing.RenderJSON(status, runs, opts, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		billing.Render(status, runs, opts, os.Stdout)
	}
	return status.ExitCode()
}
