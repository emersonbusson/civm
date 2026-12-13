package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
)

type Status string

const (
	StatusOK Status = "ok"

	StatusBlocked Status = "blocked"

	StatusUnknown Status = "unknown"
)

func (s Status) ExitCode() int {
	switch s {
	case StatusOK:
		return 0
	case StatusBlocked:
		return 1
	}
	return 2
}

type Run struct {
	DatabaseID int64     `json:"databaseId"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	StartedAt  time.Time `json:"startedAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type Options struct {
	Repo         string
	WorkflowFile string
	Limit        int
	Threshold    time.Duration
	MinBlocked   int
	RunFn        func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func DefaultOptions() Options {
	return Options{
		WorkflowFile: "ci.yml",
		Limit:        5,
		Threshold:    10 * time.Second,
		MinBlocked:   3,
		RunFn:        defaultRun,
	}
}

func Detect(ctx context.Context, opts Options) (Status, []Run, error) {
	if err := validateOptions(opts); err != nil {
		return StatusUnknown, nil, err
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	args := []string{
		"run", "list",
		"--repo", opts.Repo,
		"--workflow", opts.WorkflowFile,
		"--limit", fmt.Sprintf("%d", opts.Limit),
		"--json", "databaseId,status,conclusion,startedAt,updatedAt",
	}
	out, err := opts.RunFn(ctx, "gh", args...)
	if err != nil {
		return StatusUnknown, nil, fmt.Errorf("gh run list: %w", err)
	}
	var runs []Run
	if err := json.Unmarshal(out, &runs); err != nil {
		return StatusUnknown, nil, fmt.Errorf("parse gh output: %w", err)
	}
	return classifyRuns(runs, opts), runs, nil
}

func classifyRuns(runs []Run, opts Options) Status {
	considered := make([]Run, 0, len(runs))
	for _, r := range runs {
		if r.StartedAt.IsZero() {
			continue
		}
		considered = append(considered, r)
		if len(considered) == opts.MinBlocked {
			break
		}
	}
	if len(considered) < opts.MinBlocked {
		return StatusUnknown
	}
	blockedCount := 0
	for _, r := range considered {
		if r.Conclusion != "failure" {
			return StatusOK
		}
		duration := r.UpdatedAt.Sub(r.StartedAt)
		if duration < opts.Threshold {
			blockedCount++
		} else {
			return StatusOK
		}
	}
	if blockedCount >= opts.MinBlocked {
		return StatusBlocked
	}
	return StatusOK
}

func validateOptions(opts Options) error {
	if err := civm.ValidateRepo(opts.Repo); err != nil {
		return err
	}
	if err := civm.ValidateWorkflowFile(opts.WorkflowFile); err != nil {
		return err
	}
	if opts.Limit < 3 {
		return fmt.Errorf("--limit must be >= 3, got %d", opts.Limit)
	}
	if opts.MinBlocked < 1 {
		return fmt.Errorf("--min-blocked must be >= 1, got %d", opts.MinBlocked)
	}
	return nil
}

func Render(status Status, runs []Run, opts Options, w io.Writer) {
	fmt.Fprintf(w, "Repo: %s | Workflow: %s | Status: %s (exit %d)\n",
		opts.Repo, opts.WorkflowFile, status, status.ExitCode())
	_, _ = fmt.Fprintln(w)
	switch status {
	case StatusOK:
		fmt.Fprintln(w, "[billing] ok — recent runs are executing normally")
	case StatusBlocked:
		fmt.Fprintln(w, "[billing] blocked — at least three consecutive runs ended in under 10s")
		fmt.Fprintln(w, "[billing]   possible cause: spending limit or payment failure")
		fmt.Fprintln(w, "[billing]   check GitHub Settings > Billing & plans")
		fmt.Fprintln(w, "[billing]   fallback: self-hosted runners can pick up jobs labeled civm")
	case StatusUnknown:
		fmt.Fprintln(w, "[billing] unknown — inspection failed")
		fmt.Fprintln(w, "[billing]   check gh availability, run history, output format and authentication")
		fmt.Fprintln(w, "[billing]   locally: run 'gh auth login' once")
		fmt.Fprintln(w, "[billing]   workflows: check the GH_TOKEN environment variable")
	}
	if len(runs) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "Recent runs (limit=%d):\n", opts.Limit)
		for i, r := range runs {
			if i >= opts.MinBlocked && status != StatusUnknown {
				break
			}
			dur := "?"
			if !r.StartedAt.IsZero() && !r.UpdatedAt.IsZero() {
				dur = r.UpdatedAt.Sub(r.StartedAt).Round(time.Second).String()
			}
			fmt.Fprintf(w, "  [%d] id=%d conclusion=%s duration=%s\n",
				i+1, r.DatabaseID, r.Conclusion, dur)
		}
	}
}

func RenderJSON(status Status, runs []Run, opts Options, w io.Writer) error {
	type out struct {
		Repo         string `json:"repo"`
		WorkflowFile string `json:"workflow_file"`
		Status       string `json:"status"`
		ExitCode     int    `json:"exit_code"`
		RunsAnalyzed []Run  `json:"runs_analyzed"`
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out{
		Repo:         opts.Repo,
		WorkflowFile: opts.WorkflowFile,
		Status:       string(status),
		ExitCode:     status.ExitCode(),
		RunsAnalyzed: runs,
	})
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}
