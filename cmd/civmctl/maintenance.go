package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/maintenance"
)

func runMaintenance(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: civmctl maintenance <enter|exit> [--execute] [--strict] [--json] [--repos=a,b]")
		return exitUsage
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "enter":
		return runMaintenanceAction(maintenance.Enter, "enter", rest)
	case "exit":
		return runMaintenanceAction(maintenance.Exit, "exit", rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s (use enter|exit)\n", sub)
		return exitUsage
	}
}

func runMaintenanceAction(
	action func(ctx context.Context, opts maintenance.Options) (maintenance.State, error),
	name string,
	args []string,
) int {
	fs := flag.NewFlagSet("maintenance "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	execute := fs.Bool("execute", false, "drain or restore runners (default: dry run)")
	force := fs.Bool("force", false, "enter: drain even when the host is busy")
	strict := fs.Bool("strict", false, "enter: require all runners to stop")
	jsonOut := fs.Bool("json", false, "structured JSON output")
	reposRaw := fs.String("repos", "", "repositories to drain (infer from units or supply a comma-separated owner/repo list)")
	statePath := fs.String("state-path", civm.DefaultMaintenanceStatePath, "drain snapshot file")
	lockPath := fs.String("lock-path", civm.DefaultMaintenanceLockPath, "exclusive lock file")
	timeoutSec := fs.Int("timeout", civm.DefaultRestartTimeoutSeconds, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintf(os.Stderr, "invalid maintenance %s arguments: %v\n", name, err)
		return exitUsage
	}
	if *timeoutSec <= 0 {
		fmt.Fprintf(os.Stderr, "invalid maintenance %s arguments: --timeout must be positive\n", name)
		return exitUsage
	}
	if *strict && name != "enter" {
		fmt.Fprintln(os.Stderr, "maintenance exit: --strict applies only to enter")
		return exitUsage
	}
	if *strict && *force {
		fmt.Fprintln(os.Stderr, "maintenance enter: --strict conflicts with --force")
		return exitUsage
	}

	opts := maintenance.DefaultOptions()
	opts.Execute = *execute
	opts.Force = *force
	opts.RequireStopped = *strict
	opts.StatePath = *statePath
	opts.LockPath = *lockPath
	opts.Repos = splitCSV(*reposRaw)

	if *execute {
		fmt.Fprintf(os.Stderr, "WARNING: --execute will %s runners via systemctl and gh labels.\n", name)
		fmt.Fprintln(os.Stderr, "Press Ctrl+C within 3 seconds to cancel...")
		time.Sleep(3 * time.Second)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	state, err := action(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *jsonOut {
		if err := maintenance.RenderJSON(os.Stdout, state); err != nil {
			fmt.Fprintln(os.Stderr, "cannot generate JSON:", err)
			return 2
		}
	} else {
		maintenance.RenderText(os.Stdout, name, state)
	}
	return 0
}
