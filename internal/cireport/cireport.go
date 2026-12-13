package cireport

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

type State string

const (
	StateSuccess State = "success"
	StateFailure State = "failure"
	StatePending State = "pending"
	StateError   State = "error"
)

func (s State) Valid() bool {
	switch s {
	case StateSuccess, StateFailure, StatePending, StateError:
		return true
	}
	return false
}

type Options struct {
	Repo        string
	SHA         string
	State       State
	Context     string
	Description string
	TargetURL   string
	RunFn       func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func DefaultOptions() Options {
	return Options{
		Context: "civm fallback",
		RunFn:   defaultRun,
	}
}

func Post(ctx context.Context, opts Options) ([]byte, error) {
	if err := validateOptions(opts); err != nil {
		return nil, err
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	endpoint := fmt.Sprintf("/repos/%s/statuses/%s", opts.Repo, opts.SHA)
	args := []string{
		"api", "-X", "POST", endpoint,
		"-f", "state=" + string(opts.State),
		"-f", "context=" + opts.Context,
	}
	if opts.Description != "" {
		args = append(args, "-f", "description="+truncate(opts.Description, 140))
	}
	if opts.TargetURL != "" {
		args = append(args, "-f", "target_url="+opts.TargetURL)
	}
	out, err := opts.RunFn(ctx, "gh", args...)
	if err != nil {
		return out, fmt.Errorf("gh api POST: %w", err)
	}
	return out, nil
}

func validateOptions(opts Options) error {
	if opts.Repo == "" {
		return fmt.Errorf("--repo is required (format: owner/repo)")
	}
	if !strings.Contains(opts.Repo, "/") {
		return fmt.Errorf("--repo must use owner/repo format, got %q", opts.Repo)
	}
	if opts.SHA == "" {
		return fmt.Errorf("--sha is required")
	}
	if !opts.State.Valid() {
		return fmt.Errorf("invalid --state %q (use success, failure, pending or error)", opts.State)
	}
	if opts.Context == "" {
		return fmt.Errorf("--context is required (example: 'civm fallback')")
	}
	return nil
}

func Render(opts Options, response []byte, w io.Writer) {
	fmt.Fprintf(w, "Repo:        %s\n", opts.Repo)
	fmt.Fprintf(w, "SHA:         %s\n", opts.SHA)
	fmt.Fprintf(w, "State:       %s\n", opts.State)
	fmt.Fprintf(w, "Context:     %s\n", opts.Context)
	if opts.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", opts.Description)
	}
	if opts.TargetURL != "" {
		fmt.Fprintf(w, "Target URL:  %s\n", opts.TargetURL)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Status posted via GitHub Statuses API.")
	fmt.Fprintln(w, "Verify at: https://github.com/"+opts.Repo+"/commit/"+opts.SHA)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < 4 {
		return s[:n]
	}
	return s[:n-3] + "..."
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}
