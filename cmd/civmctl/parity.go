package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/parity"
	"github.com/emersonbusson/civm/internal/specs"
)

func runParity(args []string) int {
	fs := flag.NewFlagSet("parity", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "structured JSON output")
	timeoutSec := fs.Int("timeout", 5, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid parity arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	report := parity.Check(ctx, parity.Options{
		Spec:    specs.Ubuntu2404(),
		Timeout: time.Duration(*timeoutSec) * time.Second,
	})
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
