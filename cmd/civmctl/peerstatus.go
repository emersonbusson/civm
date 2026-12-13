package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/peerstatus"
)

func runPeerStatus(args []string) int {
	fs := flag.NewFlagSet("peer-status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "owner/repo (example: owner/repo)")
	reposRaw := fs.String("repos", "", "comma-separated owner/repo list")
	workflow := fs.String("workflow", "ci.yml", "workflow filename")
	jsonOut := fs.Bool("json", false, "JSON output")
	timeoutSec := fs.Int("timeout", 20, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid peer-status arguments:", err)
		return exitUsage
	}
	if *repo != "" && *reposRaw != "" {
		fmt.Fprintln(os.Stderr, "error: specify either --repo or --repos")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	if *reposRaw != "" {
		opts := peerstatus.DefaultFleetOptions()
		opts.Repos = splitCSV(*reposRaw)
		opts.WorkflowFile = *workflow
		report, err := peerstatus.CollectFleet(ctx, opts)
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

	opts := peerstatus.DefaultOptions()
	opts.Repo = *repo
	opts.WorkflowFile = *workflow
	s, err := peerstatus.Collect(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	if *jsonOut {
		if err := s.RenderJSON(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		s.Render(os.Stdout)
	}
	return s.Severity().ExitCode()
}
