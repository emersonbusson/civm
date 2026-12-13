package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/idle"
)

func runIdleCheck(args []string) int {
	fs := flag.NewFlagSet("idle-check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "structured JSON output")
	timeoutSec := fs.Int("timeout", 5, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid idle-check arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	result := idle.Check(ctx, idle.DefaultOptions())
	if *jsonOut {
		if err := result.RenderJSON(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		result.Render(os.Stdout)
	}
	return result.ExitCode
}
