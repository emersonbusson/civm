package runreaper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
)

var ErrRunAlreadyCompleted = errors.New("run already completed per github (list api desync)")

const DefaultMaxCancelPerRepo = 400

type Run struct {
	ID        int64     `json:"id"`
	Repo      string    `json:"repo"`
	Branch    string    `json:"branch"`
	HeadSHA   string    `json:"head_sha,omitempty"`
	Event     string    `json:"event"`
	Status    string    `json:"status"`
	Workflow  string    `json:"workflow"`
	CreatedAt time.Time `json:"created_at"`
}

type Options struct {
	Repos            []string
	Execute          bool
	MaxCancelPerRepo int
	RunFn            func(ctx context.Context, name string, args ...string) ([]byte, error)

	OpenHeadsFn  func(ctx context.Context, repo string) (map[string]string, error)
	ActiveRunsFn func(ctx context.Context, repo string) ([]Run, error)
	CancelFn     func(ctx context.Context, repo string, runID int64) error
	NowFn        func() time.Time
}

type Event struct {
	Event    string `json:"event"`
	Severity string `json:"severity"`
	Repo     string `json:"repo,omitempty"`
	RunID    int64  `json:"run_id,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Executed bool   `json:"executed"`
}

type Report struct {
	Executed   bool     `json:"executed"`
	Repos      []string `json:"repos"`
	Scanned    int      `json:"scanned"`
	Candidates int      `json:"candidates"`
	Cancelled  int      `json:"cancelled"`
	Events     []Event  `json:"events"`
	Exit       int      `json:"exit"`
}

func Reap(ctx context.Context, opts Options) Report {
	applyDefaults(&opts)
	report := Report{Executed: opts.Execute}
	if len(opts.Repos) == 0 {
		report.add(Event{Event: "reap-skipped", Severity: "warning", Reason: "no-repos"})
		report.Exit = 1
		return report
	}
	for _, repo := range opts.Repos {
		if err := civm.ValidateRepo(repo); err != nil {
			report.add(Event{Event: "reap-skipped", Severity: "warning", Repo: repo, Reason: "repo-invalid", Detail: err.Error()})
			report.Exit = maxInt(report.Exit, 1)
			continue
		}
		report.Repos = append(report.Repos, repo)
		reapRepo(ctx, opts, repo, &report)
	}
	return report
}

func reapRepo(ctx context.Context, opts Options, repo string, report *Report) {
	openHeads, err := opts.OpenHeadsFn(ctx, repo)
	if err != nil {
		report.add(Event{Event: "reap-skipped", Severity: "warning", Repo: repo, Reason: "open-prs-failed", Detail: err.Error()})
		report.Exit = maxInt(report.Exit, 1)
		return
	}
	runs, err := opts.ActiveRunsFn(ctx, repo)
	if err != nil {
		report.add(Event{Event: "reap-skipped", Severity: "warning", Repo: repo, Reason: "active-runs-failed", Detail: err.Error()})
		report.Exit = maxInt(report.Exit, 1)
		return
	}
	report.Scanned += len(runs)

	type candidate struct {
		run    Run
		reason string
	}
	candidates := make([]candidate, 0, len(runs))
	for _, run := range runs {
		if !isPullRequestEvent(run.Event) {
			continue
		}
		if run.Branch == "" {
			continue
		}
		currentHead, open := openHeads[run.Branch]
		if !open {
			candidates = append(candidates, candidate{run: run, reason: "pr-not-open"})
			continue
		}

		if run.HeadSHA != "" && currentHead != "" && !shaEqual(run.HeadSHA, currentHead) {
			candidates = append(candidates, candidate{run: run, reason: "superseded-sha"})
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].run.CreatedAt.Before(candidates[j].run.CreatedAt)
	})

	for i, c := range candidates {
		report.Candidates++
		ev := Event{
			Event:    "run-reaped",
			Severity: "info",
			Repo:     repo,
			RunID:    c.run.ID,
			Branch:   c.run.Branch,
			Workflow: c.run.Workflow,
			Reason:   c.reason,
			Executed: opts.Execute,
		}
		if c.reason == "superseded-sha" {
			ev.Detail = fmt.Sprintf("run=%s open=%s", shortSHA(c.run.HeadSHA), shortSHA(openHeads[c.run.Branch]))
		}
		if i >= opts.MaxCancelPerRepo {
			report.add(Event{Event: "reap-capped", Severity: "warning", Repo: repo, Reason: "max-cancel-reached", Detail: fmt.Sprintf("%d candidates, cap %d — remainder deferred to next tick", len(candidates), opts.MaxCancelPerRepo)})
			break
		}
		if !opts.Execute {
			report.add(ev)
			continue
		}
		if err := opts.CancelFn(ctx, repo, c.run.ID); err != nil {
			if errors.Is(err, ErrRunAlreadyCompleted) {

				ev.Severity = "info"
				ev.Reason = "already-completed-ghost"
				ev.Detail = err.Error()
				report.add(ev)
				continue
			}
			ev.Severity = "warning"
			ev.Reason = "cancel-failed"
			ev.Detail = err.Error()
			report.add(ev)
			report.Exit = maxInt(report.Exit, 1)
			continue
		}
		report.Cancelled++
		report.add(ev)
	}
}

func isPullRequestEvent(event string) bool {
	switch event {
	case "pull_request", "pull_request_target":
		return true
	default:
		return false
	}
}

func shaEqual(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func shortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func applyDefaults(opts *Options) {
	if opts.MaxCancelPerRepo <= 0 {
		opts.MaxCancelPerRepo = DefaultMaxCancelPerRepo
	}
	if opts.NowFn == nil {
		opts.NowFn = time.Now
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.OpenHeadsFn == nil {
		opts.OpenHeadsFn = func(ctx context.Context, repo string) (map[string]string, error) {
			return listOpenHeads(ctx, repo, opts.RunFn)
		}
	}
	if opts.ActiveRunsFn == nil {
		opts.ActiveRunsFn = func(ctx context.Context, repo string) ([]Run, error) {
			return listActiveRuns(ctx, repo, opts.RunFn)
		}
	}
	if opts.CancelFn == nil {
		opts.CancelFn = func(ctx context.Context, repo string, runID int64) error {
			return cancelRun(ctx, repo, runID, opts.RunFn)
		}
	}
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err == nil {
		return out, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
		return out, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
	}
	return out, err
}

func listOpenHeads(ctx context.Context, repo string, runFn func(context.Context, string, ...string) ([]byte, error)) (map[string]string, error) {
	out, err := runFn(ctx, "gh", "pr", "list", "--repo", repo, "--state", "open", "--limit", "1000", "--json", "headRefName,headRefOid")
	if err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	var prs []struct {
		HeadRefName string `json:"headRefName"`
		HeadRefOid  string `json:"headRefOid"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return nil, fmt.Errorf("parse gh pr list: %w", err)
	}
	open := make(map[string]string, len(prs))
	for _, pr := range prs {
		if pr.HeadRefName != "" {

			if _, exists := open[pr.HeadRefName]; !exists {
				open[pr.HeadRefName] = pr.HeadRefOid
			}
		}
	}
	return open, nil
}

func listActiveRuns(ctx context.Context, repo string, runFn func(context.Context, string, ...string) ([]byte, error)) ([]Run, error) {
	var all []Run
	for _, status := range []string{"queued", "in_progress"} {
		endpoint := fmt.Sprintf("/repos/%s/actions/runs?status=%s&per_page=100", repo, status)
		out, err := runFn(ctx, "gh", "api", "--paginate", endpoint)
		if err != nil {
			return nil, fmt.Errorf("gh api actions/runs?status=%s: %w", status, err)
		}
		runs, err := parseActiveRuns(out, repo)
		if err != nil {
			return nil, err
		}
		all = append(all, runs...)
	}
	return all, nil
}

func parseActiveRuns(out []byte, repo string) ([]Run, error) {
	dec := json.NewDecoder(strings.NewReader(string(out)))
	var runs []Run
	for {
		var page struct {
			WorkflowRuns []struct {
				ID         int64     `json:"id"`
				HeadBranch string    `json:"head_branch"`
				HeadSHA    string    `json:"head_sha"`
				Event      string    `json:"event"`
				Status     string    `json:"status"`
				Name       string    `json:"name"`
				CreatedAt  time.Time `json:"created_at"`
			} `json:"workflow_runs"`
		}
		if err := dec.Decode(&page); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("parse gh runs: %w", err)
		}
		for _, r := range page.WorkflowRuns {
			runs = append(runs, Run{
				ID:        r.ID,
				Repo:      repo,
				Branch:    r.HeadBranch,
				HeadSHA:   r.HeadSHA,
				Event:     r.Event,
				Status:    r.Status,
				Workflow:  r.Name,
				CreatedAt: r.CreatedAt,
			})
		}
	}
	return runs, nil
}

func cancelRun(ctx context.Context, repo string, runID int64, runFn func(context.Context, string, ...string) ([]byte, error)) error {
	id := strconv.FormatInt(runID, 10)
	force := fmt.Sprintf("/repos/%s/actions/runs/%s/force-cancel", repo, id)
	_, forceErr := runFn(ctx, "gh", "api", "-X", "POST", force, "--silent")
	if forceErr == nil {
		return nil
	}
	normal := fmt.Sprintf("/repos/%s/actions/runs/%s/cancel", repo, id)
	_, normalErr := runFn(ctx, "gh", "api", "-X", "POST", normal, "--silent")
	if normalErr == nil {
		return nil
	}
	if isAlreadyCompletedError(forceErr) || isAlreadyCompletedError(normalErr) {
		return fmt.Errorf("%w (force-cancel: %s; cancel: %s)", ErrRunAlreadyCompleted, forceErr.Error(), normalErr.Error())
	}
	return fmt.Errorf("gh api cancel/force-cancel run %s: %w", id, normalErr)
}

func isAlreadyCompletedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "cannot cancel a run that is completed") ||
		strings.Contains(msg, "cannot cancel a workflow run that is completed") ||
		strings.Contains(msg, "cannot cancel a workflow re-run that has not yet queued")
}

func maxInt(a, b int) int {
	if b > a {
		return b
	}
	return a
}

func (r *Report) add(ev Event) {
	if ev.Severity == "" {
		ev.Severity = "info"
	}
	r.Events = append(r.Events, ev)
}

func (r Report) RenderJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func (r Report) Render(w io.Writer) {
	mode := "DRY-RUN"
	if r.Executed {
		mode = "EXECUTE"
	}
	fmt.Fprintf(w, "civmctl reap-runs: %s | exit=%d | scanned=%d candidates=%d cancelled=%d\n", mode, r.Exit, r.Scanned, r.Candidates, r.Cancelled)
	if len(r.Repos) > 0 {
		fmt.Fprintf(w, "Repos: %s\n", strings.Join(r.Repos, ","))
	}
	for _, ev := range r.Events {
		target := ev.Repo
		if ev.RunID != 0 {
			target = fmt.Sprintf("%s run=%d", target, ev.RunID)
		}
		detail := ev.Reason
		if ev.Detail != "" {
			detail += ": " + ev.Detail
		}
		if ev.Branch != "" {
			detail = fmt.Sprintf("%s [%s]", detail, ev.Branch)
		}
		fmt.Fprintf(w, "  %-14s %-8s %-40s %s\n", ev.Event, ev.Severity, target, detail)
	}
}
