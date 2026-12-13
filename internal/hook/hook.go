package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/emersonbusson/civm/internal/cachetrim"
	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/hostdisk"
	"github.com/emersonbusson/civm/internal/idle"
	"github.com/emersonbusson/civm/internal/safedelete"
)

type Event string

const (
	EventJobStarted   Event = "job-started"
	EventJobCompleted Event = "job-completed"
)

type Decision string

const (
	DecisionOK             Decision = "ok"
	DecisionCleanupApplied Decision = "cleanup-applied"
	DecisionRejected       Decision = "rejected"
	DecisionError          Decision = "error"

	DecisionCleanupDegraded Decision = "cleanup-degraded"
)

type Action struct {
	Name       string `json:"name"`
	Path       string `json:"path,omitempty"`
	Executed   bool   `json:"executed"`
	BytesFound int64  `json:"bytes_found,omitempty"`
	BytesFreed int64  `json:"bytes_freed,omitempty"`
	Error      string `json:"error,omitempty"`
	Warning    string `json:"warning,omitempty"`
}

type Result struct {
	Event       Event    `json:"event"`
	Decision    Decision `json:"decision"`
	ExitCode    int      `json:"exit_code"`
	Repository  string   `json:"repository,omitempty"`
	RunID       string   `json:"run_id,omitempty"`
	DiskUsedPct int      `json:"disk_used_pct"`

	WorkRoot string   `json:"work_root,omitempty"`
	Actions  []Action `json:"actions,omitempty"`
	Error    string   `json:"error,omitempty"`

	HostLevel   string `json:"host_level,omitempty"`
	HostVFreeGB int64  `json:"host_v_free_gb,omitempty"`
}

type Options struct {
	Event           Event
	Execute         bool
	PreCleanupPct   int
	HardFailPct     int
	MinFreeGB       int
	FilesystemPath  string
	WorkRoot        string
	RunnerTemp      string
	GitHubWorkspace string
	Repository      string
	RunID           string

	ComposeProject string
	LogPath        string
	Now            time.Time
	RunFn          func(ctx context.Context, name string, args ...string) ([]byte, error)
	RemoveAllFn    func(path string) error

	SafeWorkDeleteFn func(ctx context.Context, path string) safedelete.Result

	SafeWorkChownFn func(ctx context.Context, path string) safedelete.Result
	MkdirAllFn      func(path string, perm os.FileMode) error
	StatfsFn        func(path string) (totalBytes, freeBytes uint64, err error)
	ReadDirFn       func(path string) ([]os.DirEntry, error)
	WalkDirFn       func(root string, fn fs.WalkDirFunc) error

	HostDiskFn func() (hostdisk.Report, error)

	ActivityFn func(ctx context.Context) ([]idle.Activity, error)
}

func DefaultOptionsFromEnv(event Event) Options {
	return Options{
		Event:           event,
		PreCleanupPct:   civm.DefaultPreCleanupPct,
		HardFailPct:     civm.DefaultHardFailPct,
		MinFreeGB:       civm.DefaultMinFreeGB,
		FilesystemPath:  "/",
		RunnerTemp:      os.Getenv("RUNNER_TEMP"),
		GitHubWorkspace: os.Getenv("GITHUB_WORKSPACE"),
		Repository:      os.Getenv("GITHUB_REPOSITORY"),
		RunID:           os.Getenv("GITHUB_RUN_ID"),
		ComposeProject:  composeProjectFromEnv(),
		LogPath:         civm.DefaultHooksLogPath,
		Now:             time.Now(),
		RunFn:           defaultRun,
		RemoveAllFn:     os.RemoveAll,
		MkdirAllFn:      os.MkdirAll,
		StatfsFn:        defaultStatfs,
		ReadDirFn:       os.ReadDir,
		WalkDirFn:       filepath.WalkDir,
		HostDiskFn:      defaultHostDisk,
		ActivityFn:      idle.DefaultActivities,
	}
}

func defaultHostDisk() (hostdisk.Report, error) {
	return hostdisk.Check(hostdisk.DefaultOptions())
}

func newSafeWorkDelete(removeAllFn func(string) error) func(context.Context, string) safedelete.Result {
	return func(ctx context.Context, path string) safedelete.Result {
		return safedelete.Remove(ctx, safedelete.Options{
			GuardFn:     workChildGuard,
			RemoveAllFn: removeAllFn,
		}, path)
	}
}

func newSafeWorkChown() func(context.Context, string) safedelete.Result {
	return func(ctx context.Context, path string) safedelete.Result {
		return safedelete.Chown(ctx, safedelete.Options{GuardFn: workChildGuard}, path)
	}
}

func workChildGuard(path string) error {
	clean := filepath.Clean(path)
	parent := filepath.Dir(clean)
	if !safeWorkRoot(parent) {
		return fmt.Errorf("parent %q is not a safe _work root", parent)
	}
	if filepath.Base(clean) == "" {
		return fmt.Errorf("%q is not a direct child of a _work root", clean)
	}
	return nil
}

func Run(ctx context.Context, opts Options) Result {
	applyDefaults(&opts)
	res := Result{Event: opts.Event, Repository: opts.Repository, RunID: opts.RunID, WorkRoot: opts.WorkRoot, Decision: DecisionOK, ExitCode: 0}
	usedPct, err := diskUsedPct(opts)
	if err != nil {
		return finish(opts, errorResult(res, err))
	}
	res.DiskUsedPct = usedPct

	switch opts.Event {
	case EventJobStarted:

		host, _ := opts.HostDiskFn()
		res.HostLevel = host.Level
		res.HostVFreeGB = host.VFreeGB

		res.Actions = append(res.Actions, reclaimWorkspaceOwnership(ctx, opts)...)

		res.Actions = append(res.Actions, reapOrphanCIContainers(ctx, opts)...)

		freeGB, freeErr := diskFreeGB(opts)

		if usedPct >= opts.PreCleanupPct || host.WantsCleanup() || (freeErr == nil && freeGB < opts.MinFreeGB) {
			res.Decision = DecisionCleanupApplied

			res.Actions = append(res.Actions, cleanup(opts, ctx, true)...)
			if usedAfter, err := diskUsedPct(opts); err == nil {
				res.DiskUsedPct = usedAfter
			}
			if err := firstActionError(res.Actions); err != nil {
				if onlyIgnorableCacheDeleteRaces(res.Actions) {
					demoteIgnorableCacheDeleteRaces(res.Actions)
				} else {
					return finish(opts, errorResult(res, err))
				}
			}
		}

		switch {
		case res.DiskUsedPct >= opts.HardFailPct:
			res.Decision = DecisionRejected
			res.ExitCode = 75
			res.Error = fmt.Sprintf("disk usage %d%% >= hard fail threshold %d%%", res.DiskUsedPct, opts.HardFailPct)
		case host.Blocks():
			res.Decision = DecisionRejected
			res.ExitCode = 75
			res.Error = fmt.Sprintf("host V: free %dGB at crit floor (level=%s) — refusing job to avoid PausedCritical", host.VFreeGB, host.Level)
		}
	case EventJobCompleted:
		res.Decision = DecisionCleanupApplied

		host, _ := opts.HostDiskFn()
		res.HostLevel = host.Level
		res.HostVFreeGB = host.VFreeGB

		res.Actions = append(res.Actions, cleanup(opts, ctx, false)...)
		if err := firstActionError(res.Actions); err != nil {

			res.Decision = DecisionCleanupDegraded
			res.Error = err.Error()
		}
		if usedAfter, err := diskUsedPct(opts); err == nil {
			res.DiskUsedPct = usedAfter
		}
	default:
		return finish(opts, errorResult(res, fmt.Errorf("unsupported hook event %q", opts.Event)))
	}
	return finish(opts, res)
}

func cacheTrimIsIdle(ctx context.Context, opts Options, ownDirs []string) bool {
	if opts.ActivityFn == nil || len(ownDirs) == 0 {
		return false
	}
	acts, err := opts.ActivityFn(ctx)
	if err != nil {
		return false
	}
	for _, a := range acts {
		own := false
		for _, dir := range ownDirs {
			if strings.Contains(a.Command, dir) {
				own = true
				break
			}
		}
		if !own {
			return false
		}
	}
	return true
}

func cleanup(opts Options, ctx context.Context, purgeCaches bool) []Action {
	roots := workRoots(opts)
	caps := cacheCaps()

	estCap := 3*len(roots) + len(caps) + 10
	actions := make([]Action, 0, estCap)
	for _, root := range roots {

		actions = append(actions, killWorkRootContainers(ctx, opts, root))
		actions = append(actions, cleanWorkRoot(ctx, opts, root, purgeCaches))

		actions = append(actions, ensureWorkspaceStub(opts, root))
	}

	ownDirs := make([]string, 0, len(roots))
	for _, r := range roots {
		ownDirs = append(ownDirs, filepath.Dir(r)+string(os.PathSeparator))
	}
	cleanupIsIdle := cacheTrimIsIdle(ctx, opts, ownDirs)
	if cleanupIsIdle {
		for _, c := range caps {
			if !purgeCaches {
				actions = append(actions, purgeCacheAtIdle(opts, c.path))
				continue
			}
			actions = append(actions, trimCacheByAge(opts, c.path, c.maxBytes, c.minProtect))
		}
	} else {
		actions = append(actions, Action{Name: "cache_trim_deferred_sibling_build", Path: "(another runner's build is active)"})
	}

	if purgeCaches {
		actions = append(actions, commandActionWarn(opts, ctx, "docker_buildx_prune", "docker", "buildx", "prune", "--force", "--all"))
	} else {
		actions = append(actions, commandActionWarn(opts, ctx, "docker_buildx_prune", "docker", "buildx", "prune", "--force", "--filter", civm.DefaultDockerBuildxPruneFilter))
	}
	actions = append(actions, commandActionWarn(opts, ctx, "docker_image_prune", "docker", "image", "prune", "-f"))

	if !purgeCaches {
		actions = append(actions, reapRunContainers(opts, ctx)...)
		actions = append(actions, reapRunImages(opts, ctx)...)

		if cleanupIsIdle {
			actions = append(actions, commandActionWarn(opts, ctx,
				"docker_image_prune_idle", "docker", "image", "prune", "-a", "-f"))
		}
	}
	actions = append(actions, commandActionWarn(opts, ctx, "docker_container_prune", "docker", "container", "prune", "-f"))
	if !purgeCaches && cleanupIsIdle {
		actions = append(actions, commandActionWarn(opts, ctx,
			"docker_volume_prune_idle", "docker", "volume", "prune", "-a", "-f"))
	} else {
		actions = append(actions, commandActionWarn(opts, ctx,
			"docker_volume_prune", "docker", "volume", "prune", "-f"))
	}

	actions = append(actions, commandActionWarn(opts, ctx, "apt_clean", "sudo", "apt-get", "clean"))
	actions = append(actions, commandActionWarn(opts, ctx, "journal_vacuum", "sudo", "journalctl", "--vacuum-time=1d"))
	actions = append(actions, commandActionWarn(opts, ctx, "fstrim", "sudo", "fstrim", "-av"))
	return actions
}

func composeProjectFromEnv() string {
	if slot := strings.TrimSpace(os.Getenv("CIVM_RUNNER_SLOT")); slot != "" {
		return slot
	}
	return strings.TrimSpace(os.Getenv("COMPOSE_PROJECT_NAME"))
}

func runImageReapScopes(opts Options) []string {
	project := strings.TrimSpace(opts.ComposeProject)
	if project == "" {
		return nil
	}
	scopes := []string{project}
	if run := strings.TrimSpace(opts.RunID); run != "" {
		scopes = append(scopes, project+"-"+run)
	}
	return scopes
}

func reapRunImages(opts Options, ctx context.Context) []Action {
	scopes := runImageReapScopes(opts)
	if len(scopes) == 0 {

		return []Action{{Name: "docker_run_image_reap_skipped", Path: "(no compose project in env)"}}
	}
	actions := make([]Action, 0, len(scopes))
	for _, scope := range scopes {
		actions = append(actions, commandActionWarn(opts, ctx, "docker_run_image_reap",
			"docker", "image", "prune", "-a", "-f",
			"--filter", "label="+civm.DefaultDockerComposeProjectLabel+"="+scope))
	}
	return actions
}

func reapRunContainers(opts Options, ctx context.Context) []Action {
	scopes := runImageReapScopes(opts)
	if len(scopes) == 0 {
		return []Action{{
			Name: "docker_run_container_reap_skipped",
			Path: "(no compose project in env)",
		}}
	}
	a := Action{Name: "docker_run_container_reap", Executed: opts.Execute}
	if !opts.Execute {
		return []Action{a}
	}
	cmdCtx, cancel := context.WithTimeout(ctx,
		time.Duration(civm.DefaultRoutineCleanupCmdTimeoutSecs)*time.Second)
	defer cancel()
	seen := make(map[string]struct{})
	var ids []string
	for _, scope := range scopes {
		out, err := opts.RunFn(cmdCtx, "docker", "ps", "-aq", "--filter",
			"label="+civm.DefaultDockerComposeProjectLabel+"="+scope)
		if err != nil {
			a.Warning = strings.TrimSpace(a.Warning + " list " + scope + ": " + err.Error())
			continue
		}
		for _, id := range strings.Fields(string(out)) {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return []Action{a}
	}
	if _, err := opts.RunFn(cmdCtx, "docker", append([]string{"rm", "-f"}, ids...)...); err != nil {
		a.Warning = strings.TrimSpace(a.Warning + " remove: " + err.Error())
		return []Action{a}
	}
	a.Path = fmt.Sprintf("reaped %d compose container(s)", len(ids))
	return []Action{a}
}

func cleanWorkRoot(ctx context.Context, opts Options, root string, preserveActiveWorkspace bool) Action {
	a := Action{Name: "work_root", Path: root, Executed: opts.Execute}
	if !safeWorkRoot(root) {
		a.Error = "unsafe work root"
		return a
	}

	protected := ""
	if preserveActiveWorkspace {
		protected = activeWorkspaceEntry(root, opts.GitHubWorkspace)
	}
	entries, err := opts.ReadDirFn(root)
	if err != nil {
		if os.IsNotExist(err) {
			return a
		}
		a.Error = err.Error()
		return a
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "_tool" || name == "_actions" {
			continue
		}

		if preserveActiveWorkspace && name == "_temp" {
			continue
		}
		if protected != "" && name == protected {
			continue
		}
		path := filepath.Join(root, name)
		if opts.Execute {

			if res := opts.SafeWorkDeleteFn(ctx, path); res.Err != nil {
				a.Error = res.Err.Error()
				return a
			}
		}
	}
	return a
}

func ensureWorkspaceStub(opts Options, root string) Action {
	a := Action{Name: "workspace_stub", Path: root, Executed: opts.Execute}
	if !safeWorkRoot(root) {
		a.Error = "unsafe work root"
		return a
	}
	repo := strings.TrimSpace(opts.Repository)
	if repo == "" && strings.TrimSpace(opts.GitHubWorkspace) != "" {

		rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(opts.GitHubWorkspace))
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			repo = filepath.ToSlash(rel)
		}
	}
	parts := strings.Split(filepath.ToSlash(repo), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {

		parts = []string{"workspace", "job"}
	}
	path := filepath.Join(root, parts[0], parts[1])
	a.Path = path
	if opts.Execute {
		if err := opts.MkdirAllFn(path, 0o755); err != nil {
			a.Error = err.Error()
		}
	}
	return a
}

func activeWorkspaceEntry(root, workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(workspace))
	if err != nil {
		return ""
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	parts := strings.SplitN(rel, string(filepath.Separator), 2)
	if parts[0] == "" {
		return ""
	}
	return parts[0]
}

func killWorkRootContainers(ctx context.Context, opts Options, root string) Action {
	a := Action{Name: "docker_kill_workroot", Path: root, Executed: opts.Execute}
	if !opts.Execute {
		return a
	}
	cmdCtx, cancel := context.WithTimeout(ctx, time.Duration(civm.DefaultRoutineCleanupCmdTimeoutSecs)*time.Second)
	defer cancel()
	out, err := opts.RunFn(cmdCtx, "docker", "ps", "-q")
	if err != nil {
		a.Warning = "docker ps: " + err.Error()
		return a
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return a
	}
	inspectArgs := append([]string{"inspect", "--format",
		`{{.Id}}{{range .Mounts}} {{.Source}}{{end}}`}, ids...)
	out, err = opts.RunFn(cmdCtx, "docker", inspectArgs...)
	if err != nil {
		a.Warning = "docker inspect: " + err.Error()
		return a
	}
	prefix := filepath.Clean(root) + string(filepath.Separator)
	var orphans []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		for _, src := range fields[1:] {

			if clean := filepath.Clean(src); clean == filepath.Clean(root) ||
				strings.HasPrefix(clean+string(filepath.Separator), prefix) {
				orphans = append(orphans, fields[0])
				break
			}
		}
	}
	if len(orphans) == 0 {
		return a
	}
	if _, err := opts.RunFn(cmdCtx, "docker", append([]string{"kill"}, orphans...)...); err != nil {
		a.Warning = fmt.Sprintf("docker kill %d orphan(s): %s", len(orphans), err.Error())
		return a
	}
	a.Path = fmt.Sprintf("%s (killed %d orphan container(s))", root, len(orphans))
	return a
}

const orphanInspectFormat = `{{.Id}}|{{index .Config.Labels "com.docker.compose.project"}}|` +
	`{{index .Config.Labels "org.testcontainers"}}|` +
	`{{range $p, $b := .HostConfig.PortBindings}}{{range $b}}{{.HostPort}} {{end}}{{end}}`

func reapOrphanCIContainers(ctx context.Context, opts Options) []Action {
	a := Action{Name: "docker_reap_orphan_ci", Executed: opts.Execute}
	if !opts.Execute {
		return []Action{a}
	}
	cmdCtx, cancel := context.WithTimeout(ctx, time.Duration(civm.DefaultRoutineCleanupCmdTimeoutSecs)*time.Second)
	defer cancel()
	out, err := opts.RunFn(cmdCtx, "docker", "ps", "-q")
	if err != nil {
		a.Warning = "docker ps: " + err.Error()
		return []Action{a}
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return []Action{a}
	}
	inspectArgs := append([]string{"inspect", "--format", orphanInspectFormat}, ids...)
	out, err = opts.RunFn(cmdCtx, "docker", inspectArgs...)
	if err != nil {
		a.Warning = "docker inspect: " + err.Error()
		return []Action{a}
	}
	orphans := orphanIDsFromInspect(string(out))
	if len(orphans) == 0 {
		return []Action{a}
	}

	if _, err := opts.RunFn(cmdCtx, "docker", append([]string{"stop", "--time", "5"}, orphans...)...); err != nil {
		a.Warning = fmt.Sprintf("docker stop %d orphan(s): %s", len(orphans), err.Error())
	}
	if _, err := opts.RunFn(cmdCtx, "docker", append([]string{"rm", "-f"}, orphans...)...); err != nil {

		a.Warning = strings.TrimSpace(a.Warning + fmt.Sprintf(" docker rm %d orphan(s): %s", len(orphans), err.Error()))
		return []Action{a}
	}
	a.Path = fmt.Sprintf("reaped %d orphan CI container(s)", len(orphans))
	return []Action{a}
}

func orphanIDsFromInspect(inspectOut string) []string {
	var orphans []string
	for _, line := range strings.Split(inspectOut, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 4)
		if len(parts) < 4 {
			continue
		}
		id := strings.TrimSpace(parts[0])
		project := strings.TrimSpace(parts[1])
		testcontainers := strings.TrimSpace(parts[2])
		ports := strings.Fields(parts[3])
		if id == "" {
			continue
		}
		if isCIOrphan(project, testcontainers, ports) {
			orphans = append(orphans, id)
		}
	}
	return orphans
}

func isCIOrphan(project, testcontainers string, hostPorts []string) bool {
	if p := strings.ToLower(strings.TrimSpace(project)); p != "" && p != "<no value>" &&
		strings.HasPrefix(p, civm.DefaultCIOrphanProjectPrefix) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(testcontainers), "true") {
		return true
	}
	for _, hp := range hostPorts {
		port, err := strconv.Atoi(strings.TrimSpace(hp))
		if err != nil {
			continue
		}
		for _, fixed := range civm.DefaultCIFixedHostPorts {
			if port == fixed {
				return true
			}
		}
	}
	return false
}

func reclaimWorkspaceOwnership(ctx context.Context, opts Options) []Action {
	if !opts.Execute {
		return nil
	}
	var actions []Action
	for _, root := range workRoots(opts) {
		ws := activeWorkspaceEntry(root, opts.GitHubWorkspace)
		if ws == "" {
			continue
		}
		path := filepath.Join(root, ws)
		a := Action{Name: "workspace_chown", Path: path, Executed: true}
		if res := opts.SafeWorkChownFn(ctx, path); res.Err != nil {
			a.Warning = res.Err.Error()
		}
		actions = append(actions, a)
	}
	return actions
}

func removePath(opts Options, path, name string) Action {
	a := Action{Name: name, Path: path, Executed: opts.Execute}
	if strings.TrimSpace(path) == "" || path == "/" || path == os.Getenv("HOME") {
		a.Error = "unsafe cache path"
		return a
	}
	if opts.Execute {
		if err := opts.RemoveAllFn(path); err != nil {
			a.Error = err.Error()
		}
	}
	return a
}

type cacheCap struct {
	path       string
	maxBytes   int64
	minProtect time.Duration
}

func cacheCaps() []cacheCap {
	shared := cachetrim.Caps([]string{os.Getenv("HOME")}, cachetrim.Deps{})
	out := make([]cacheCap, len(shared))
	for i, c := range shared {
		out[i] = cacheCap{path: c.Path, maxBytes: c.MaxBytes, minProtect: c.MinProtect}
	}
	return out
}

func trimCacheByAge(opts Options, root string, maxBytes int64, minProtect time.Duration) Action {
	r := cachetrim.TrimByAge(cachetrim.Options{
		Execute:     opts.Execute,
		Now:         opts.Now,
		WalkDirFn:   opts.WalkDirFn,
		RemoveAllFn: opts.RemoveAllFn,
	}, cachetrim.Cap{Path: root, MaxBytes: maxBytes, MinProtect: minProtect})
	a := Action{Name: "cache_trim", Path: r.Path, BytesFound: r.BytesFound, BytesFreed: r.BytesFreed, Executed: r.Executed}
	if r.Err != nil {
		a.Error = r.Err.Error()
	}
	return a
}

func purgeCacheAtIdle(opts Options, path string) Action {
	a := Action{Name: "cache_purge_idle", Path: path, Executed: opts.Execute}
	home := filepath.Clean(os.Getenv("HOME"))
	clean := filepath.Clean(path)
	rel, err := filepath.Rel(home, clean)
	if err != nil || home == "." || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		a.Error = "unsafe cache path outside HOME"
		return a
	}
	if !opts.Execute {
		return a
	}
	if err := opts.RemoveAllFn(clean); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.Error = err.Error()
	}
	return a
}

func commandActionWarn(opts Options, ctx context.Context, actionName, name string, args ...string) Action {
	return runWithTimeout(opts, ctx, actionName, true, name, args...)
}

func runWithTimeout(opts Options, ctx context.Context, actionName string, errorAsWarning bool, name string, args ...string) Action {
	a := Action{Name: actionName, Executed: opts.Execute}
	if !opts.Execute {
		return a
	}
	cmdCtx, cancel := context.WithTimeout(ctx, time.Duration(civm.DefaultRoutineCleanupCmdTimeoutSecs)*time.Second)
	defer cancel()
	if _, err := opts.RunFn(cmdCtx, name, args...); err != nil {
		msg := err.Error()
		if errorAsWarning {
			a.Warning = msg
		} else {
			a.Error = msg
		}
	}
	return a
}

func workRoots(opts Options) []string {
	seen := map[string]struct{}{}
	var roots []string
	add := func(root string) {
		root = filepath.Clean(strings.TrimSpace(root))
		if safeWorkRoot(root) {
			if _, ok := seen[root]; !ok {
				seen[root] = struct{}{}
				roots = append(roots, root)
			}
		}
	}
	if opts.WorkRoot != "" {
		add(opts.WorkRoot)
	}
	if opts.RunnerTemp != "" {
		add(filepath.Dir(opts.RunnerTemp))
	}
	if opts.GitHubWorkspace != "" {
		add(filepath.Dir(filepath.Dir(opts.GitHubWorkspace)))
	}

	sort.Strings(roots)
	return roots
}

const workRootGlob = "/home/*/actions-runner*/_work"

func safeWorkRoot(root string) bool {
	clean := filepath.Clean(root)
	if !filepath.IsAbs(clean) {
		return false
	}
	ok, err := filepath.Match(workRootGlob, clean)
	return err == nil && ok
}

func cachePaths() []string {
	caps := cacheCaps()
	if len(caps) == 0 {
		return nil
	}
	paths := make([]string, len(caps))
	for i, c := range caps {
		paths[i] = c.path
	}
	return paths
}

func diskUsedPct(opts Options) (int, error) {
	total, free, err := opts.StatfsFn(opts.FilesystemPath)
	if err != nil {
		return 0, err
	}
	if total == 0 {
		return 0, fmt.Errorf("statfs total = 0")
	}
	return int((total - free) * 100 / total), nil
}

func diskFreeGB(opts Options) (int, error) {
	_, free, err := opts.StatfsFn(opts.FilesystemPath)
	if err != nil {
		return 0, err
	}
	return int(free / (1024 * 1024 * 1024)), nil
}

func JobVDrainGB(vStartedGB, vCompletedGB int64) (int64, bool) {
	if vStartedGB <= 0 || vCompletedGB <= 0 {
		return 0, false
	}
	drain := vStartedGB - vCompletedGB
	if drain < 0 {
		return 0, true
	}
	return drain, true
}

func finish(opts Options, res Result) Result {
	if res.ExitCode == 0 && (res.Decision == DecisionError || res.Decision == DecisionRejected) {
		res.ExitCode = 1
	}
	_ = appendLog(opts, res)
	return res
}

func errorResult(res Result, err error) Result {
	res.Decision = DecisionError
	res.ExitCode = 1
	if err != nil {
		res.Error = err.Error()
	}
	return res
}

func firstActionError(actions []Action) error {
	for _, a := range actions {
		if a.Error != "" {
			return fmt.Errorf("%s: %s", a.Name, a.Error)
		}
	}
	return nil
}

func onlyIgnorableCacheDeleteRaces(actions []Action) bool {
	hasIgnorable := false
	for _, a := range actions {
		if a.Error == "" {
			continue
		}
		if !isIgnorableCacheDeleteRace(a) {
			return false
		}
		hasIgnorable = true
	}
	return hasIgnorable
}

func demoteIgnorableCacheDeleteRaces(actions []Action) {
	for i := range actions {
		if isIgnorableCacheDeleteRace(actions[i]) {
			actions[i].Warning = actions[i].Error
			actions[i].Error = ""
		}
	}
}

func isIgnorableCacheDeleteRace(a Action) bool {
	if a.Name != "cache" && a.Name != "cache_trim" {
		return false
	}
	return strings.Contains(strings.ToLower(a.Error), "directory not empty")
}

func appendLog(opts Options, res Result) error {
	if opts.LogPath == "" || !opts.Execute {
		return nil
	}
	if err := opts.MkdirAllFn(filepath.Dir(opts.LogPath), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(opts.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	logger := slog.New(slog.NewJSONHandler(f, &slog.HandlerOptions{Level: slog.LevelInfo}))
	level := slog.LevelInfo
	switch res.Decision {
	case DecisionError:
		level = slog.LevelError
	case DecisionRejected, DecisionCleanupDegraded:
		level = slog.LevelWarn
	}

	logger.LogAttrs(context.Background(), level, "hook event",
		slog.String("event", string(res.Event)),
		slog.String("decision", string(res.Decision)),
		slog.Int("exit_code", res.ExitCode),
		slog.Int("disk_used_pct", res.DiskUsedPct),
		slog.String("repository", res.Repository),
		slog.String("run_id", res.RunID),
		slog.String("work_root", res.WorkRoot),
		slog.String("host_level", res.HostLevel),
		slog.Int64("host_v_free_gb", res.HostVFreeGB),
		slog.String("error", res.Error),
		slog.Any("actions", res.Actions),
	)
	return nil
}

func RenderJSON(w io.Writer, res Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(res)
}

func RenderText(w io.Writer, res Result) {
	fmt.Fprintf(w, "civm hook %s: %s (exit %d, disk=%d%%)\n", res.Event, res.Decision, res.ExitCode, res.DiskUsedPct)
	if res.Error != "" {
		fmt.Fprintf(w, "Error: %s\n", res.Error)
	}
	for _, a := range res.Actions {
		status := "dry-run"
		if a.Executed {
			status = "ok"
		}
		if a.Error != "" {
			status = "error: " + a.Error
		} else if a.Warning != "" {
			status = "warn: " + a.Warning
		}
		fmt.Fprintf(w, "  %-14s %-50s %s\n", a.Name, a.Path, status)
	}
}

func applyDefaults(opts *Options) {
	if opts.PreCleanupPct == 0 {
		opts.PreCleanupPct = civm.DefaultPreCleanupPct
	}
	if opts.HardFailPct == 0 {
		opts.HardFailPct = civm.DefaultHardFailPct
	}

	if opts.FilesystemPath == "" {
		opts.FilesystemPath = "/"
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.RemoveAllFn == nil {
		opts.RemoveAllFn = os.RemoveAll
	}
	if opts.SafeWorkDeleteFn == nil {
		opts.SafeWorkDeleteFn = newSafeWorkDelete(opts.RemoveAllFn)
	}
	if opts.SafeWorkChownFn == nil {
		opts.SafeWorkChownFn = newSafeWorkChown()
	}
	if opts.MkdirAllFn == nil {
		opts.MkdirAllFn = os.MkdirAll
	}
	if opts.StatfsFn == nil {
		opts.StatfsFn = defaultStatfs
	}
	if opts.ReadDirFn == nil {
		opts.ReadDirFn = os.ReadDir
	}
	if opts.WalkDirFn == nil {
		opts.WalkDirFn = filepath.WalkDir
	}
	if opts.HostDiskFn == nil {
		opts.HostDiskFn = defaultHostDisk
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func defaultStatfs(path string) (uint64, uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Blocks) * uint64(st.Bsize), uint64(st.Bavail) * uint64(st.Bsize), nil
}
