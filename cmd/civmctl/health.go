package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/health"
)

func runHealth(args []string) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	workDir := fs.String("work-dir", civm.DefaultHealthDiskPath, "path or filesystem to check")
	jsonOut := fs.Bool("json", false, "structured JSON output for monitoring")
	timeoutSec := fs.Int("timeout", civm.DefaultHealthTimeoutSeconds, "collection timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid health arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	c := health.NewDefaultCollector(*workDir)
	r := c.Collect(ctx)
	if *jsonOut {
		if err := r.RenderJSON(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		r.Render(os.Stdout)
	}
	return r.Exit()
}
