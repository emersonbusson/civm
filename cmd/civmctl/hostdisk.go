package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/emersonbusson/civm/internal/hostdisk"
)

func runHostDisk(args []string) int {
	fs := flag.NewFlagSet("host-disk", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "JSON output for integrations")
	path := fs.String("path", "", "path to the host JSON file supplied to the guest")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid host-disk arguments:", err)
		return exitUsage
	}
	opts := hostdisk.DefaultOptions()
	if *path != "" {
		opts.Path = *path
	}
	r, err := hostdisk.Check(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning reading host JSON:", err)
	}
	if *jsonOut {
		if jerr := hostdisk.RenderJSON(os.Stdout, r); jerr != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", jerr)
			return 2
		}
	} else {
		hostdisk.RenderText(os.Stdout, r)
	}

	if r.Level == "crit" || r.FreeHeadroomViolation || r.AllocationHeadroomViolation {
		return 1
	}
	return 0
}
