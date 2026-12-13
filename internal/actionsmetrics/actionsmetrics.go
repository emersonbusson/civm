package actionsmetrics

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/runner"
)

type UsageItem struct {
	Date             time.Time `json:"date"`
	Product          string    `json:"product"`
	SKU              string    `json:"sku"`
	Quantity         float64   `json:"quantity"`
	UnitType         string    `json:"unitType"`
	OrganizationName string    `json:"organizationName"`
	RepositoryName   string    `json:"repositoryName"`
}

type RepoMetric struct {
	Repo           string `json:"repo"`
	HostedMinutes  int64  `json:"hosted_minutes"`
	RunsTotal      int    `json:"runs_total"`
	RunsInPeriod   int    `json:"runs_in_period"`
	StorageGBHours int64  `json:"storage_gb_hours_x1000"`
}

type SKUTotal struct {
	SKU      string  `json:"sku"`
	Minutes  int64   `json:"minutes,omitempty"`
	Storage  float64 `json:"storage_gb_hours,omitempty"`
	UnitType string  `json:"unit_type"`
}

type Report struct {
	CollectedAt  time.Time    `json:"collected_at"`
	StartDate    string       `json:"start_date"`
	EndDate      string       `json:"end_date"`
	Organization string       `json:"organization"`
	TotalMinutes int64        `json:"total_minutes"`
	TotalRuns    int          `json:"total_runs"`
	BySKU        []SKUTotal   `json:"by_sku"`
	ByRepo       []RepoMetric `json:"by_repo"`
	Exit         int          `json:"exit"`
}

type Options struct {
	Organization    string
	Repos           []string
	InferRepos      bool
	StartDate       string
	EndDate         string
	Concurrency     int
	Now             func() time.Time
	RunFn           func(ctx context.Context, name string, args ...string) ([]byte, error)
	SystemRunnersFn func(ctx context.Context) ([]runner.Status, error)
}

func DefaultOptions() Options {
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	return Options{
		StartDate:   start.Format("2006-01-02"),
		EndDate:     now.Format("2006-01-02"),
		Concurrency: 4,
		Now:         time.Now,
		RunFn:       defaultRun,
	}
}

func Collect(ctx context.Context, opts Options) (Report, error) {
	applyDefaults(&opts)
	if err := validateOptions(opts); err != nil {
		return Report{}, err
	}

	repos, err := resolveRepos(ctx, &opts)
	if err != nil {
		return Report{}, err
	}

	report := Report{
		CollectedAt:  opts.Now().UTC(),
		StartDate:    opts.StartDate,
		EndDate:      opts.EndDate,
		Organization: opts.Organization,
		BySKU:        []SKUTotal{},
		ByRepo:       []RepoMetric{},
	}

	exitCode := 0

	usage, err := fetchBillingUsage(ctx, opts)
	if err != nil {
		exitCode = 1
	}
	repoMinutes, repoStorageX1000 := aggregateSKUs(usage, &report)

	if assembleByRepo(ctx, opts, &report, repos, repoMinutes, repoStorageX1000) {
		exitCode = 1
	}
	sort.Slice(report.ByRepo, func(i, j int) bool {
		return report.ByRepo[i].HostedMinutes > report.ByRepo[j].HostedMinutes
	})

	report.Exit = exitCode
	return report, nil
}

func validateOptions(opts Options) error {
	if !validOrg(opts.Organization) {
		return fmt.Errorf("organization must match [A-Za-z0-9-]+, got %q", opts.Organization)
	}
	if !validDate(opts.StartDate) || !validDate(opts.EndDate) {
		return fmt.Errorf("start_date/end_date must use YYYY-MM-DD, got %q/%q", opts.StartDate, opts.EndDate)
	}
	return nil
}

func aggregateSKUs(usage []UsageItem, report *Report) (repoMinutes, repoStorageX1000 map[string]int64) {
	skuTotals := map[string]*SKUTotal{}
	repoMinutes = map[string]int64{}
	repoStorageX1000 = map[string]int64{}
	for _, it := range usage {
		if it.Product != "actions" {
			continue
		}
		t, ok := skuTotals[it.SKU]
		if !ok {
			t = &SKUTotal{SKU: it.SKU, UnitType: it.UnitType}
			skuTotals[it.SKU] = t
		}
		switch it.UnitType {
		case "Minutes":
			minutes := int64(it.Quantity)
			t.Minutes += minutes
			report.TotalMinutes += minutes
			if it.RepositoryName != "" {
				repoMinutes[it.RepositoryName] += minutes
			}
		case "GigabyteHours":
			t.Storage += it.Quantity
			if it.RepositoryName != "" {
				repoStorageX1000[it.RepositoryName] += int64(it.Quantity * 1000)
			}
		}
	}
	for _, t := range skuTotals {
		report.BySKU = append(report.BySKU, *t)
	}
	sort.Slice(report.BySKU, func(i, j int) bool { return report.BySKU[i].Minutes > report.BySKU[j].Minutes })
	return repoMinutes, repoStorageX1000
}

func assembleByRepo(ctx context.Context, opts Options, report *Report, repos []string, repoMinutes, repoStorageX1000 map[string]int64) bool {
	if len(repos) == 0 {

		for repoName, m := range repoMinutes {
			report.ByRepo = append(report.ByRepo, RepoMetric{
				Repo:           opts.Organization + "/" + repoName,
				HostedMinutes:  m,
				StorageGBHours: repoStorageX1000[repoName],
			})
		}
		return false
	}

	repoRuns, failed := fetchRunCounts(ctx, opts, repos)
	for _, repo := range repos {
		parts := strings.SplitN(repo, "/", 2)
		repoName := parts[len(parts)-1]
		report.ByRepo = append(report.ByRepo, RepoMetric{
			Repo:           repo,
			HostedMinutes:  repoMinutes[repoName],
			RunsTotal:      repoRuns[repo],
			RunsInPeriod:   repoRuns[repo],
			StorageGBHours: repoStorageX1000[repoName],
		})
		report.TotalRuns += repoRuns[repo]
	}
	return failed
}

func fetchRunCounts(ctx context.Context, opts Options, repos []string) (map[string]int, bool) {
	type runCountResult struct {
		repo  string
		count int
		err   error
	}
	results := make([]runCountResult, len(repos))
	runJobs(ctx, opts.Concurrency, len(repos), func(i int) {
		c, err := fetchRunCount(ctx, opts, repos[i])
		results[i] = runCountResult{repo: repos[i], count: c, err: err}
	})
	repoRuns := make(map[string]int, len(repos))
	failed := false
	for _, r := range results {
		if r.err != nil {
			failed = true
		}
		repoRuns[r.repo] = r.count
	}
	return repoRuns, failed
}

func resolveRepos(ctx context.Context, opts *Options) ([]string, error) {
	repos := append([]string(nil), opts.Repos...)
	if opts.InferRepos && len(repos) == 0 {
		if opts.SystemRunnersFn == nil {
			opts.SystemRunnersFn = func(ctx context.Context) ([]runner.Status, error) {
				lo := runner.DefaultListOptions()
				lo.RunFn = opts.RunFn
				return runner.List(ctx, lo)
			}
		}
		systemd, err := opts.SystemRunnersFn(ctx)
		if err != nil {
			return nil, fmt.Errorf("infer repos: %w", err)
		}
		repos = inferReposFromSystemd(systemd)
	}
	if err := validateRepos(repos); err != nil {
		return nil, err
	}
	return repos, nil
}

func fetchBillingUsage(ctx context.Context, opts Options) ([]UsageItem, error) {
	endpoint := fmt.Sprintf(
		"organizations/%s/settings/billing/usage?start_date=%s&end_date=%s",
		opts.Organization, opts.StartDate, opts.EndDate,
	)
	out, err := opts.RunFn(ctx, "gh", "api", endpoint)
	if err != nil {
		return nil, fmt.Errorf("gh api billing/usage: %w", err)
	}
	var body struct {
		UsageItems []UsageItem `json:"usageItems"`
	}
	if err := json.Unmarshal(out, &body); err != nil {
		return nil, fmt.Errorf("parse billing/usage: %w", err)
	}
	return body.UsageItems, nil
}

func fetchRunCount(ctx context.Context, opts Options, repo string) (int, error) {
	endpoint := fmt.Sprintf(
		"repos/%s/actions/runs?created=%s..%s&per_page=1",
		repo, opts.StartDate, opts.EndDate,
	)
	out, err := opts.RunFn(ctx, "gh", "api", endpoint)
	if err != nil {
		return 0, fmt.Errorf("gh api runs %s: %w", repo, err)
	}
	var body struct {
		TotalCount int `json:"total_count"`
	}
	if err := json.Unmarshal(out, &body); err != nil {
		return 0, fmt.Errorf("parse runs %s: %w", repo, err)
	}
	return body.TotalCount, nil
}

func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func inferReposFromSystemd(systemd []runner.Status) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range systemd {
		repo := s.Repo
		if repo == "" || !strings.Contains(repo, "/") {
			continue
		}
		if _, ok := seen[repo]; ok {
			continue
		}
		seen[repo] = struct{}{}
		out = append(out, repo)
	}
	sort.Strings(out)
	return out
}

func validateRepos(repos []string) error {
	for _, r := range repos {
		if err := civm.ValidateRepo(r); err != nil {
			return err
		}
	}
	return nil
}

func runJobs(ctx context.Context, concurrency, n int, fn func(i int)) {
	if n == 0 {
		return
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	if concurrency > n {
		concurrency = n
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		select {
		case <-ctx.Done():
			return
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(idx)
		}(i)
	}
	wg.Wait()
}

func applyDefaults(opts *Options) {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.StartDate == "" || opts.EndDate == "" {
		now := opts.Now().UTC()
		start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		if opts.StartDate == "" {
			opts.StartDate = start.Format("2006-01-02")
		}
		if opts.EndDate == "" {
			opts.EndDate = now.Format("2006-01-02")
		}
	}
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func (r Report) Render(w io.Writer) {
	fmt.Fprintf(w, "civm actions-metrics | org=%s | %s..%s\n",
		r.Organization, r.StartDate, r.EndDate)
	fmt.Fprintf(w, "Totals: %d billable minutes | %d runs\n\n",
		r.TotalMinutes, r.TotalRuns)
	if len(r.BySKU) > 0 {
		fmt.Fprintln(w, "By SKU:")
		for _, t := range r.BySKU {
			if t.UnitType == "Minutes" {
				fmt.Fprintf(w, "  %-24s %8d min\n", t.SKU, t.Minutes)
			} else {
				fmt.Fprintf(w, "  %-24s %8.4f GB-h\n", t.SKU, t.Storage)
			}
		}
		fmt.Fprintln(w)
	}
	if len(r.ByRepo) > 0 {
		fmt.Fprintf(w, "%-32s %10s %10s\n", "REPO", "MIN(hosted)", "RUNS")
		for _, m := range r.ByRepo {
			fmt.Fprintf(w, "%-32s %10d %10d\n", m.Repo, m.HostedMinutes, m.RunsTotal)
		}
	}
}

func (r Report) RenderJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func Period(name string, now time.Time) (start, end string, err error) {
	now = now.UTC()
	switch name {
	case "", "month", "current-month":
		s := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		return s.Format("2006-01-02"), now.Format("2006-01-02"), nil
	case "last-month":
		first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		lastEnd := first.AddDate(0, 0, -1)
		lastStart := time.Date(lastEnd.Year(), lastEnd.Month(), 1, 0, 0, 0, 0, time.UTC)
		return lastStart.Format("2006-01-02"), lastEnd.Format("2006-01-02"), nil
	case "week", "current-week":

		offset := int(now.Weekday()) - 1
		if offset < 0 {
			offset = 6
		}
		s := now.AddDate(0, 0, -offset)
		return s.Format("2006-01-02"), now.Format("2006-01-02"), nil
	case "day", "today":
		return now.Format("2006-01-02"), now.Format("2006-01-02"), nil
	default:

		parts := strings.SplitN(name, "..", 2)
		if len(parts) == 2 && validDate(parts[0]) && validDate(parts[1]) {
			return parts[0], parts[1], nil
		}
		return "", "", fmt.Errorf("invalid period: %q (use month|last-month|week|day|YYYY-MM-DD..YYYY-MM-DD)", name)
	}
}

var orgSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)

func validOrg(s string) bool {
	return s != "" && len(s) <= 64 && orgSlug.MatchString(s)
}
