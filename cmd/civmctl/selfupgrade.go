package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/selfupgrade"
)

func runSelfUpgrade(args []string) int {
	fs := flag.NewFlagSet("self-upgrade", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	source := fs.String("source", "/opt/civm", "source checkout directory")
	target := fs.String("target", "/usr/local/bin/civmctl", "destination binary path")
	execute := fs.Bool("execute", false, "replace the binary (default: dry run)")
	jsonOut := fs.Bool("json", false, "JSON output")
	timeoutMin := fs.Int("timeout", 5, "build timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid self-upgrade arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	opts := selfupgrade.DefaultOptions()
	opts.SourceDir = *source
	opts.Target = *target
	opts.Execute = *execute
	opts.Timeout = time.Duration(*timeoutMin) * time.Minute
	res := selfupgrade.Run(ctx, opts)
	if *jsonOut {
		if err := selfupgrade.RenderJSON(os.Stdout, res); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		selfupgrade.RenderText(os.Stdout, res)
	}
	if res.Error != "" {
		return 1
	}
	return 0
}
