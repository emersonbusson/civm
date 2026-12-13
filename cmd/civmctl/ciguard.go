package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/emersonbusson/civm/internal/ciguard"
)

func runCIGuard(args []string) int {
	fs := flag.NewFlagSet("ci-guard", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repoRoot := fs.String("repo-root", ".", "repository root to audit")
	mode := fs.String("mode", ciguard.ModeReport, "report|enforce")
	jsonOut := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid ci-guard arguments:", err)
		return exitUsage
	}
	if *mode != ciguard.ModeReport && *mode != ciguard.ModeEnforce {
		fmt.Fprintf(os.Stderr, "error: invalid --mode %q (use report|enforce)\n", *mode)
		return exitUsage
	}

	opts := ciguard.DefaultOptions(*repoRoot)
	opts.Mode = *mode
	result, err := ciguard.Scan(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot scan repository:", err)
		return 1
	}
	if *jsonOut {
		if err := ciguard.RenderJSON(os.Stdout, result); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		ciguard.RenderText(os.Stdout, result)
	}
	if result.Mode == ciguard.ModeEnforce && result.Violations > 0 {
		return 1
	}
	return 0
}
