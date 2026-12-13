package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/cleanup"
)

func runCleanup(args []string) int {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	execute := fs.Bool("execute", false, "apply changes (default: dry run)")
	dryRun := fs.Bool("dry-run", false, "preview changes (default)")
	workDir := fs.String("work-dir", civm.DefaultWorkDir, "runner directory")
	tmpDir := fs.String("tmp-dir", civm.DefaultTmpDir, "temporary directory")
	codespaceDir := fs.String("codespace-dir", "", "opt in to cleaning a disposable checkout directory")
	noDocker := fs.Bool("no-docker", false, "skip docker prune")
	managedVolumes := fs.Bool(
		"managed-volumes",
		false,
		"remove managed Compose volumes (requires closed admission)",
	)
	noApt := fs.Bool("no-apt", false, "skip apt clean")
	timeoutMin := fs.Int("timeout", civm.DefaultCleanupTimeoutMinutes, "timeout in minutes")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid cleanup arguments:", err)
		return exitUsage
	}
	if *execute && *dryRun {
		fmt.Fprintln(os.Stderr, "error: --execute and --dry-run are mutually exclusive")
		return exitUsage
	}
	if *managedVolumes && *noDocker {
		fmt.Fprintln(os.Stderr, "error: --managed-volumes and --no-docker are mutually exclusive")
		return exitUsage
	}
	if *execute {
		fmt.Fprintln(os.Stderr, "WARNING: --execute deletes files. Press Ctrl+C within 3 seconds to cancel...")
		time.Sleep(3 * time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMin)*time.Minute)
	defer cancel()
	opts := cleanup.DefaultOptions()
	opts.Execute = *execute
	opts.WorkDir = *workDir
	opts.TmpDir = *tmpDir
	opts.CodespaceDir = *codespaceDir
	opts.DockerPrune = !*noDocker
	opts.ManagedVolumePrune = *managedVolumes
	opts.AptClean = !*noApt
	actions := cleanup.Run(ctx, opts)
	cleanup.RenderTable(actions, opts, os.Stdout)
	for _, a := range actions {
		if a.Err != nil {
			return 1
		}
	}
	return 0
}
