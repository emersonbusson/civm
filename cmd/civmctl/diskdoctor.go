package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/diskdoctor"
)

func runDiskDoctor(args []string) int {
	fs := flag.NewFlagSet("disk-doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "JSON output for discard/TRIM diagnostics")
	rootPath := fs.String("root-path", "/", "filesystem to inspect")
	referenceTest := fs.Bool("reference-test", false, "optional delta test: allocate 100 MB, release, run fstrim and measure")
	timeoutSec := fs.Int("timeout", 30, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid disk-doctor arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	opts := diskdoctor.DefaultOptions()
	opts.RootPath = *rootPath
	opts.ReferenceTest = *referenceTest
	report, err := diskdoctor.Diagnose(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "disk-doctor:", err)

		return 0
	}
	if *jsonOut {
		if err := diskdoctor.RenderJSON(os.Stdout, report); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 0
		}
	} else {
		diskdoctor.RenderText(os.Stdout, report)
	}
	return 0
}
