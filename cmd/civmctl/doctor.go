package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/doctor"
)

func runDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	defaults := defaultDoctorCLIOptions()
	reposRaw := fs.String("repos", "auto", "repositories: auto, default, none or a comma-separated owner/repo list")
	workflow := fs.String("workflow", "ci.yml", "workflow filename")
	hooksDir := fs.String("hooks-dir", defaults.HooksDir, "ACTIONS_RUNNER_HOOK_* directory")
	civmctlPath := fs.String("civmctl-path", defaults.CivmctlPath, "binary expected in hook scripts")
	runnerGlob := fs.String("runner-glob", defaults.RunnerGlob, "glob for actions-runner* directories")
	jsonOut := fs.Bool("json", false, "structured JSON output")
	timeoutSec := fs.Int("timeout", 20, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid doctor arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()
	opts := defaults
	if err := configureDoctorRepos(*reposRaw, &opts); err != nil {
		fmt.Fprintln(os.Stderr, "invalid doctor arguments:", err)
		return exitUsage
	}
	opts.WorkflowFile = *workflow
	opts.HooksDir = *hooksDir
	opts.CivmctlPath = *civmctlPath
	opts.RunnerGlob = *runnerGlob
	report, err := doctor.Collect(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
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

func defaultDoctorCLIOptions() doctor.Options {
	return doctor.DefaultOptions()
}

func configureDoctorRepos(raw string, opts *doctor.Options) error {
	mode := strings.TrimSpace(raw)
	switch mode {
	case "auto":
		opts.InferRepos = true
		opts.Repos = nil
	case "", "none":
		opts.InferRepos = false
		opts.Repos = nil
	case "default":
		opts.InferRepos = false
		opts.Repos = append([]string(nil), doctor.DefaultRepos...)
	default:
		opts.InferRepos = false
		opts.Repos = splitCSV(raw)
	}
	return nil
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
