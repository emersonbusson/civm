package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const version = "1.0.2"

const exitUsage = 64

const (
	exitLockWaitTimeout = 75
	exitLockInternal    = 77
)

func hookEventFromArgv0(arg0 string) (string, bool) {
	base := strings.TrimSuffix(filepath.Base(arg0), ".sh")
	switch base {
	case "job-started", "job-completed":
		return base, true
	}
	return "", false
}

func main() {

	if event, ok := hookEventFromArgv0(os.Args[0]); ok {
		os.Exit(runHook(append([]string{event, "--execute"}, os.Args[1:]...)))
	}
	if len(os.Args) < 2 {
		printHelp()
		os.Exit(exitUsage)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	switch cmd {
	case "capability":
		os.Exit(runCapability(args))
	case "version-pins":
		os.Exit(runVersionPins(args))
	case "parity":
		os.Exit(runParity(args))
	case "health":
		os.Exit(runHealth(args))
	case "doctor":
		os.Exit(runDoctor(args))
	case "cleanup":
		os.Exit(runCleanup(args))
	case "bootstrap":
		os.Exit(runBootstrap(args))
	case "runner":
		os.Exit(runRunner(args))
	case "drift":
		os.Exit(runDrift(args))
	case "billing-status":
		os.Exit(runBilling(args))
	case "disk-watchdog":
		os.Exit(runDiskWatchdog(args))
	case "disk-audit":
		os.Exit(runDiskAudit(args))
	case "idle-check":
		os.Exit(runIdleCheck(args))
	case "ci":
		os.Exit(runCI(args))
	case "hook":
		os.Exit(runHook(args))
	case "capacity":
		os.Exit(runCapacity(args))
	case "host-disk":
		os.Exit(runHostDisk(args))
	case "maintenance":
		os.Exit(runMaintenance(args))
	case "disk-doctor":
		os.Exit(runDiskDoctor(args))
	case "metrics":
		os.Exit(runMetrics(args))
	case "reverse-watchdog":
		os.Exit(runReverseWatchdog(args))
	case "mem-watchdog":
		os.Exit(runMemWatchdog(args))
	case "bootstrap-everything":
		os.Exit(runBootstrapEverything(args))
	case "peer-status":
		os.Exit(runPeerStatus(args))
	case "active-runs":
		os.Exit(runActiveRuns(args))
	case "actions-metrics":
		os.Exit(runActionsMetrics(args))
	case "self-upgrade":
		os.Exit(runSelfUpgrade(args))
	case "ci-guard":
		os.Exit(runCIGuard(args))
	case "reap-runs":
		os.Exit(runReapRuns(args))
	case "lock":
		os.Exit(runLock(args))
	case "admit":
		os.Exit(runAdmit(args))
	case "jit-dispatch":
		os.Exit(runJITDispatch(args))
	case "__jit-lease-hold":
		os.Exit(runJITLeaseHold(args))
	case "-h", "--help", "help":
		printHelp()
		os.Exit(0)
	case "-v", "--version":
		fmt.Println("civmctl", version)
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", cmd)
		printHelp()
		os.Exit(exitUsage)
	}
}

func printHelp() {
	fmt.Print(`civmctl  |  Manage self-hosted GitHub Actions runners on Linux

Usage
  civmctl <command> [flags]

Inspect the host
  version-pins     Show the Ubuntu 24.04 reference versions
  parity           Compare installed tools with the reference
  drift            Compare reference versions with the upstream image
  health           Check disk, memory, runners and cleanup timers
  doctor           Inspect the host and GitHub runner registrations
  capacity         Check disk headroom and job admission
  idle-check       Check for running jobs or builds (0 idle, 1 busy, 2 unknown)
  disk-audit       List storage consumers without deleting files
  disk-doctor      Check discard and TRIM support
  host-disk        Read a host disk snapshot
  capability       Check support for a versioned capability

Review CI activity
  active-runs      List queued and running workflows with estimated run times
  actions-metrics  Summarize Actions usage by organization
  peer-status      Review billing, runners and the latest run per repository
  billing-status   Look for early failures that may indicate billing limits
  ci-guard         Check workflow and Compose isolation
  ci               Report a local result to GitHub
  metrics          Export Prometheus metrics

Manage runners and jobs
  runner           Add, list, remove, restart, upgrade or monitor runners
  hook             Install hooks or handle job lifecycle events
  maintenance      Drain or restore runners
  reap-runs        Review or cancel obsolete workflow runs
  lock             Serialize jobs that share Docker
  admit            Apply memory and concurrency limits to a command
  jit-dispatch     Request a single just-in-time runner

Maintain the system
  bootstrap        Plan or install tools for Ubuntu 24.04
  bootstrap-everything  Install units and provision tools
  cleanup          Preview or remove unused files and caches
  disk-watchdog    Check disk pressure and plan cleanup
  reverse-watchdog Check when the disk watchdog last ran
  mem-watchdog     Check memory pressure (0 healthy, 1 warning, 2 critical)
  self-upgrade     Build and replace the CLI from a local checkout

Start with read-only checks
  civmctl version-pins
  civmctl parity
  civmctl capacity --json
  civmctl disk-audit --limit 5
  civmctl cleanup --dry-run

Run a Docker-intensive build with exclusive access
  civmctl admit --weight heavy --exclusive docker --wait-minutes 30 --exec -- make up-local

Review command flags and paths before applying changes.
`)
}
