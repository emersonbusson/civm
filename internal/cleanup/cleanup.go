package cleanup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/cachetrim"
	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/dockerlock"
	"github.com/emersonbusson/civm/internal/idle"
	"github.com/emersonbusson/civm/internal/safedelete"
)

const deferredByDockerHeavyLock = "deferred-by-docker-heavy-lock"

const deferredByHostBusy = "deferred-by-host-busy"

func IsDeferral(name string) bool {
	return strings.HasPrefix(name, "deferred-by-")
}

type deleteCandidate struct {
	path string
	size int64
}

type Activity = idle.Activity

var dangerousAbsoluteRoots = map[string]struct{}{
	"/":     {},
	"/home": {},
	"/root": {},
}

var allowedTopLevelCleanupRoots = map[string]struct{}{
	civm.DefaultTmpDir: {},
}

var protectedWorkCacheDirs = map[string]struct{}{
	"_actions": {},
	"_tool":    {},
}

type Action struct {
	Name       string
	Path       string
	BytesFound int64
	BytesFreed int64
	Executed   bool
	Err        error
}

type Options struct {
	Execute            bool
	WorkDir            string
	TmpDir             string
	CodespaceDir       string
	TmpThreshold       time.Duration
	WorkThreshold      time.Duration
	CodespaceThreshold time.Duration
	DockerPrune        bool

	ManagedVolumePrune bool
	AptClean           bool
	SkipIdleGuard      bool

	EmergencyBypassIdle bool
	IdleProbeDelay      time.Duration
	Now                 time.Time

	WalkFn     func(root string, fn fs.WalkDirFunc) error
	StatFn     func(path string) (fs.FileInfo, error)
	GlobFn     func(pattern string) ([]string, error)
	RunFn      func(ctx context.Context, name string, args ...string) ([]byte, error)
	ActivityFn func(ctx context.Context) ([]Activity, error)

	RemoveAllFn func(path string) error

	LockActiveFn   func() (bool, error)
	ReclaimStaleFn func() (bool, error)
	LockHolderFn   func() string

	SafeDeleteFn func(ctx context.Context, path string) safedelete.Result
}

func DefaultOptions() Options {
	return Options{
		Execute:            false,
		WorkDir:            civm.DefaultWorkDir,
		TmpDir:             civm.DefaultTmpDir,
		CodespaceDir:       "",
		TmpThreshold:       24 * time.Hour,
		WorkThreshold:      3 * 24 * time.Hour,
		CodespaceThreshold: 7 * 24 * time.Hour,
		DockerPrune:        true,
		AptClean:           true,
		IdleProbeDelay:     2 * time.Second,
		Now:                time.Now(),
		WalkFn:             filepath.WalkDir,
		StatFn:             defaultStat,
		GlobFn:             filepath.Glob,
		RemoveAllFn:        os.RemoveAll,
		RunFn:              defaultRun,
		ActivityFn:         defaultActivities,
		LockActiveFn:       defaultLockActive,
		ReclaimStaleFn:     defaultReclaimStale,
		LockHolderFn:       defaultLockHolder,
		SafeDeleteFn:       defaultSafeDelete,
	}
}

func defaultSafeDelete(ctx context.Context, path string) safedelete.Result {
	return safedelete.Remove(ctx, safedelete.Options{GuardFn: cleanupChildGuard}, path)
}

func cleanupChildGuard(path string) error {
	clean := filepath.Clean(path)
	parent := filepath.Dir(clean)
	if _, err := validateCleanupRoot(parent); err != nil {
		return fmt.Errorf("parent %q is not a valid cleanup root: %w", parent, err)
	}
	if filepath.Dir(clean) != parent || filepath.Base(clean) == "" {
		return fmt.Errorf("%q is not a direct child of a cleanup root", clean)
	}
	return nil
}

func defaultLockActive() (bool, error)   { return dockerlock.IsActive(dockerlock.DefaultOptions()) }
func defaultReclaimStale() (bool, error) { return dockerlock.ReclaimStale(dockerlock.DefaultOptions()) }
func defaultLockHolder() string          { return dockerlock.Holder(dockerlock.DefaultOptions()) }

func Run(ctx context.Context, opts Options) []Action {
	applyDefaults(&opts)

	if opts.Execute {
		if active, err := opts.LockActiveFn(); err == nil && active {
			return []Action{{Name: deferredByDockerHeavyLock, Path: opts.LockHolderFn()}}
		}
		_, _ = opts.ReclaimStaleFn()
	}
	if opts.Execute && !opts.SkipIdleGuard {
		if err := ensureIdle(ctx, opts); err != nil {

			var out []Action
			if opts.DockerPrune {
				out = append(out, dockerPruneSafe(ctx, opts))
				out = append(out, dockerVolumePruneSafe(ctx, opts))
			}
			if opts.EmergencyBypassIdle {

				out = append(out, scanAndMaybeDelete(ctx, opts, "tmp_old", opts.TmpDir, opts.TmpThreshold))
				out = append(out, cacheTrimActions(opts)...)
				out = append(out, Action{Name: "emergency-bypass-idle", Path: "(disk emergency: safe reclaim while busy)"})
				return out
			}
			out = append(out, Action{Name: deferredByHostBusy, Path: "(runner/build activity)"})
			return out
		}
	}
	var out []Action
	out = append(out, scanAndMaybeDelete(ctx, opts, "tmp_old", opts.TmpDir, opts.TmpThreshold))
	out = append(out, scanWorkAndMaybeDelete(ctx, opts))

	out = append(out, scanCodespaceAndMaybeDelete(ctx, opts))

	out = append(out, cacheTrimActions(opts)...)
	if opts.DockerPrune {
		out = append(out, dockerPrune(ctx, opts))
	}
	if opts.ManagedVolumePrune {
		out = append(out, dockerManagedVolumePrune(ctx, opts))
	}
	if opts.AptClean {
		out = append(out, aptClean(ctx, opts))
	}
	return out
}

func applyDefaults(opts *Options) {
	if opts.WalkFn == nil {
		opts.WalkFn = filepath.WalkDir
	}
	if opts.StatFn == nil {
		opts.StatFn = defaultStat
	}
	if opts.GlobFn == nil {
		opts.GlobFn = filepath.Glob
	}
	if opts.RemoveAllFn == nil {
		opts.RemoveAllFn = os.RemoveAll
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.ActivityFn == nil {
		opts.ActivityFn = defaultActivities
	}
	if opts.LockActiveFn == nil {
		opts.LockActiveFn = defaultLockActive
	}
	if opts.ReclaimStaleFn == nil {
		opts.ReclaimStaleFn = defaultReclaimStale
	}
	if opts.LockHolderFn == nil {
		opts.LockHolderFn = defaultLockHolder
	}
	if opts.SafeDeleteFn == nil {
		opts.SafeDeleteFn = defaultSafeDelete
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
}

func scanWorkAndMaybeDelete(ctx context.Context, opts Options) Action {
	roots := workCleanupRoots(opts)
	if len(roots) == 1 {
		return scanAndMaybeDelete(ctx, opts, "work_old", roots[0], opts.WorkThreshold)
	}
	a := Action{Name: "work_old", Path: strings.Join(roots, ", ")}
	for _, root := range roots {
		part := scanAndMaybeDelete(ctx, opts, "work_old", root, opts.WorkThreshold)
		a.BytesFound += part.BytesFound
		a.BytesFreed += part.BytesFreed
		a.Executed = a.Executed || part.Executed
		if part.Err != nil && a.Err == nil {
			a.Err = part.Err
		}
	}
	return a
}

func workCleanupRoots(opts Options) []string {
	workDir := filepath.Clean(opts.WorkDir)
	if workDir != filepath.Clean(civm.DefaultWorkDir) {
		return []string{opts.WorkDir}
	}
	matches, err := opts.GlobFn("/home/*/actions-runner-*/_work")
	if err != nil || len(matches) == 0 {
		return []string{opts.WorkDir}
	}
	sort.Strings(matches)
	return matches
}

func scanCodespaceAndMaybeDelete(ctx context.Context, opts Options) Action {
	if opts.CodespaceDir == "" {
		return Action{Name: "codespace_stale", Path: "(disabled)"}
	}
	return scanAndMaybeDelete(ctx, opts, "codespace_stale", opts.CodespaceDir, opts.CodespaceThreshold)
}

func cacheHomeRoots(opts Options) []string {
	roots := workCleanupRoots(opts)
	seen := make(map[string]struct{}, len(roots))
	var homes []string
	for _, r := range roots {
		home := filepath.Dir(filepath.Dir(r))
		if home == "" || home == "/" || home == "." {
			continue
		}
		if _, ok := seen[home]; ok {
			continue
		}
		seen[home] = struct{}{}
		homes = append(homes, home)
	}
	return homes
}

func cacheTrimActions(opts Options) []Action {
	caps := cachetrim.Caps(cacheHomeRoots(opts), cachetrim.Deps{GlobFn: opts.GlobFn, StatFn: opts.StatFn})
	if len(caps) == 0 {
		return nil
	}
	trimOpts := cachetrim.Options{Execute: opts.Execute, Now: opts.Now, WalkDirFn: opts.WalkFn, RemoveAllFn: opts.RemoveAllFn}
	if opts.EmergencyBypassIdle {

		trimOpts.InFlightFloor = time.Duration(civm.DefaultCacheInFlightFloorMinutes) * time.Minute
	}
	out := make([]Action, 0, len(caps))
	for _, c := range caps {
		if opts.EmergencyBypassIdle && c.WipeWhole {

			c.MaxBytes = 0
		}
		r := cachetrim.TrimByAge(trimOpts, c)
		a := Action{Name: "cache_trim", Path: r.Path, BytesFound: r.BytesFound, BytesFreed: r.BytesFreed, Executed: r.Executed, Err: r.Err}
		if r.SkippedInFlight {
			a.Path = r.Path + " (skipped: in-flight install)"
		}
		out = append(out, a)
	}
	return out
}

func scanAndMaybeDelete(ctx context.Context, opts Options, name, root string, threshold time.Duration) Action {
	a := Action{Name: name, Path: root}
	cleanRoot, err := validateCleanupRoot(root)
	if err != nil {
		a.Err = err
		return a
	}
	root = cleanRoot
	a.Path = cleanRoot
	cutoff := opts.Now.Add(-threshold)
	var toDelete []deleteCandidate
	err = opts.WalkFn(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == root {
			return nil
		}
		if name == "work_old" && isProtectedWorkCacheDir(root, path) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().After(cutoff) {
			return nil
		}

		if opts.Now.Sub(info.ModTime()) < 2*time.Hour {
			return nil
		}
		size := dirSize(opts, path, info)
		a.BytesFound += size
		toDelete = append(toDelete, deleteCandidate{path: path, size: size})
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		a.Err = err
		return a
	}
	if !opts.Execute {
		return a
	}

	if !opts.EmergencyBypassIdle {
		if err := ensureIdle(ctx, opts); err != nil {
			a.Err = err
			return a
		}
	}
	for _, candidate := range toDelete {

		res := opts.SafeDeleteFn(ctx, candidate.path)
		if res.Err != nil {

			if errors.Is(res.Err, safedelete.ErrUnsafePath) {
				continue
			}
			if a.Err == nil {
				a.Err = res.Err
			}
			continue
		}
		a.BytesFreed += candidate.size
	}
	a.Executed = true
	return a
}

func isProtectedWorkCacheDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == "" {
		return false
	}
	first := strings.Split(filepath.ToSlash(rel), "/")[0]
	_, ok := protectedWorkCacheDirs[first]
	return ok
}

func validateCleanupRoot(root string) (string, error) {
	clean, err := civm.CleanDir(root, "cleanup root")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(clean) {
		return clean, nil
	}
	if _, ok := allowedTopLevelCleanupRoots[clean]; ok {
		return clean, nil
	}
	if _, ok := dangerousAbsoluteRoots[clean]; ok {
		return "", fmt.Errorf("unsafe cleanup root: %s", clean)
	}
	if home, err := os.UserHomeDir(); err == nil && clean == filepath.Clean(home) {
		return "", fmt.Errorf("cleanup root cannot cover an entire home directory: %s", clean)
	}
	if strings.HasPrefix(clean, "/home/") && strings.Count(strings.Trim(clean, "/"), "/") == 1 {
		return "", fmt.Errorf("cleanup root cannot cover an entire home directory: %s", clean)
	}
	return clean, nil
}

func dirSize(opts Options, root string, info fs.FileInfo) int64 {
	if !info.IsDir() {
		return info.Size()
	}
	var total int64
	_ = opts.WalkFn(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if !fi.IsDir() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func dockerPrune(ctx context.Context, opts Options) Action {
	a := Action{Name: "docker_prune", Path: "(docker daemon)"}
	if !opts.Execute {

		out, err := opts.RunFn(ctx, "docker", "system", "df", "--format", "{{.Reclaimable}}")
		if err == nil {
			a.BytesFound = parseReclaimable(string(out))
		}
		return a
	}
	if err := ensureIdle(ctx, opts); err != nil {
		a.Err = err
		return a
	}
	out, err := opts.RunFn(ctx, "docker", "system", "prune", "-f", "--volumes")
	if err != nil {
		a.Err = err
		return a
	}
	a.BytesFreed = parseTotalReclaimed(string(out))
	a.Executed = true
	return a
}

func dockerPruneSafe(ctx context.Context, opts Options) Action {
	a := Action{Name: "docker_prune_safe", Path: "(docker unused: dangling images + all unused build cache)"}
	images, err := opts.RunFn(ctx, "docker", "image", "prune", "-f")
	if err != nil {
		a.Err = err
		return a
	}
	cache, err := opts.RunFn(ctx, "docker", "builder", "prune", "-f", "-a")
	if err != nil {
		a.Err = err
		return a
	}
	a.BytesFreed = parseTotalReclaimed(string(images)) + parseTotalReclaimed(string(cache))
	a.Executed = true
	return a
}

func dockerVolumePruneSafe(ctx context.Context, opts Options) Action {
	a := Action{Name: "docker_volume_prune", Path: "(docker unused volumes)"}
	out, err := opts.RunFn(ctx, "docker", "volume", "prune", "-f")
	if err != nil {
		a.Err = err
		return a
	}
	a.BytesFreed = parseTotalReclaimed(string(out))
	a.Executed = true
	return a
}

var (
	managedComposeProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*-[1-9][0-9]{5,}$`)
	dockerVolumeNamePattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]+$`)
)

type dockerVolumeMetadata struct {
	Name   string            `json:"Name"`
	Driver string            `json:"Driver"`
	Scope  string            `json:"Scope"`
	Labels map[string]string `json:"Labels"`
}

type dockerSystemDFRow struct {
	Type        string `json:"Type"`
	Reclaimable string `json:"Reclaimable"`
}

func managedComposeVolumeNames(payload []byte) ([]string, error) {
	var volumes []dockerVolumeMetadata
	if err := json.Unmarshal(payload, &volumes); err != nil {
		return nil, fmt.Errorf("parse docker volume inspect: %w", err)
	}

	names := make([]string, 0, len(volumes))
	seen := make(map[string]struct{}, len(volumes))
	for _, volume := range volumes {
		project := volume.Labels["com.docker.compose.project"]
		composeVolume := volume.Labels["com.docker.compose.volume"]
		if volume.Driver != "local" || volume.Scope != "local" ||
			!managedComposeProjectPattern.MatchString(project) ||
			volume.Labels["com.docker.compose.config-hash"] == "" ||
			volume.Labels["com.docker.compose.version"] == "" ||
			composeVolume == "" ||
			!dockerVolumeNamePattern.MatchString(volume.Name) ||
			volume.Name != project+"_"+composeVolume {
			continue
		}
		if _, duplicate := seen[volume.Name]; duplicate {
			continue
		}
		seen[volume.Name] = struct{}{}
		names = append(names, volume.Name)
	}
	sort.Strings(names)
	return names, nil
}

func listComposeVolumes(ctx context.Context, opts Options) ([]string, error) {
	out, err := opts.RunFn(
		ctx,
		"docker",
		"volume",
		"ls",
		"--filter",
		"dangling=true",
		"--filter",
		"label=com.docker.compose.project",
		"--format",
		"{{.Name}}",
	)
	if err != nil {
		return nil, fmt.Errorf("list compose volumes: %w", err)
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		if !dockerVolumeNamePattern.MatchString(name) {
			return nil, fmt.Errorf("docker returned unsafe volume name %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func inspectManagedComposeVolumes(ctx context.Context, opts Options, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := append([]string{"volume", "inspect"}, names...)
	out, err := opts.RunFn(ctx, "docker", args...)
	if err != nil {
		return nil, fmt.Errorf("inspect compose volumes: %w", err)
	}
	return managedComposeVolumeNames(out)
}

func dockerLocalVolumeReclaimable(ctx context.Context, opts Options) (int64, error) {
	out, err := opts.RunFn(ctx, "docker", "system", "df", "--format", "{{json .}}")
	if err != nil {
		return 0, fmt.Errorf("measure local volume reclaimable: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row dockerSystemDFRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return 0, fmt.Errorf("parse docker system df: %w", err)
		}
		if row.Type == "Local Volumes" {
			fields := strings.Fields(row.Reclaimable)
			if len(fields) == 0 {
				return 0, errors.New("docker system df returned empty local volume size")
			}
			return parseHumanBytes(fields[0]), nil
		}
	}
	return 0, errors.New("docker system df omitted Local Volumes")
}

func dockerManagedVolumePrune(ctx context.Context, opts Options) Action {
	a := Action{Name: "docker_managed_volumes", Path: "(docker managed compose volumes)"}
	beforeBytes, err := dockerLocalVolumeReclaimable(ctx, opts)
	if err != nil {
		a.Err = err
		return a
	}
	a.BytesFound = beforeBytes
	listed, err := listComposeVolumes(ctx, opts)
	if err != nil {
		a.Err = err
		return a
	}
	targets, err := inspectManagedComposeVolumes(ctx, opts, listed)
	if err != nil {
		a.Err = err
		return a
	}
	a.Path = fmt.Sprintf("(docker managed compose volumes: %d)", len(targets))
	if !opts.Execute {
		return a
	}
	if len(targets) == 0 {
		a.Executed = true
		return a
	}

	if err := ensureIdle(ctx, opts); err != nil {
		a.Err = fmt.Errorf("managed volume prune idle recheck: %w", err)
		return a
	}
	if active, err := opts.LockActiveFn(); err != nil {
		a.Err = fmt.Errorf("managed volume prune lock recheck: %w", err)
		return a
	} else if active {
		a.Err = errors.New("managed volume prune blocked by docker-heavy lock")
		return a
	}

	args := append([]string{"volume", "rm"}, targets...)
	if _, err := opts.RunFn(ctx, "docker", args...); err != nil {
		a.Err = fmt.Errorf("remove managed compose volumes: %w", err)
		return a
	}

	remaining, err := listComposeVolumes(ctx, opts)
	if err != nil {
		a.Err = fmt.Errorf("managed volume postcondition: %w", err)
		return a
	}
	remainingSet := make(map[string]struct{}, len(remaining))
	for _, name := range remaining {
		remainingSet[name] = struct{}{}
	}
	for _, target := range targets {
		if _, found := remainingSet[target]; found {
			a.Err = fmt.Errorf("managed volume postcondition: %q still exists", target)
			return a
		}
	}
	afterBytes, err := dockerLocalVolumeReclaimable(ctx, opts)
	if err != nil {
		a.Err = fmt.Errorf("managed volume byte postcondition: %w", err)
		return a
	}
	if afterBytes > beforeBytes {
		a.Err = fmt.Errorf(
			"managed volume byte postcondition: reclaimable grew from %d to %d",
			beforeBytes,
			afterBytes,
		)
		return a
	}
	a.BytesFreed = beforeBytes - afterBytes
	a.Executed = true
	return a
}

func aptClean(ctx context.Context, opts Options) Action {
	a := Action{Name: "apt_cache", Path: "/var/cache/apt"}
	if !opts.Execute {
		return a
	}
	if err := ensureIdle(ctx, opts); err != nil {
		a.Err = err
		return a
	}
	if _, err := opts.RunFn(ctx, "apt-get", "clean"); err != nil {
		a.Err = err
		return a
	}
	if _, err := opts.RunFn(ctx, "apt-get", "autoremove", "-y"); err != nil {
		a.Err = err
		return a
	}
	a.Executed = true
	return a
}

func ensureIdle(ctx context.Context, opts Options) error {
	if opts.SkipIdleGuard || !opts.Execute {
		return nil
	}
	idleOpts := idle.DefaultOptions()
	idleOpts.ActivityFn = opts.ActivityFn
	idleOpts.ProbeDelay = opts.IdleProbeDelay
	return idle.Ensure(ctx, idleOpts, "cleanup")
}

func formatActivities(activities []Activity) string {
	return idle.FormatActivities(activities)
}

func defaultActivities(ctx context.Context) ([]Activity, error) {
	return idle.DefaultActivities(ctx)
}

func parseActiveProcesses(psOutput string, currentPID int) []Activity {
	return idle.ParseActiveProcesses(psOutput, currentPID)
}

func isActiveBuildProcess(comm, args string) bool {
	return idle.IsActiveBuildProcess(comm, args)
}

func parseReclaimable(s string) int64 {
	var total int64
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		total += parseHumanBytes(fields[0])
	}
	return total
}

func parseTotalReclaimed(s string) int64 {
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.Contains(trimmed, "reclaimed space:") && !strings.HasPrefix(trimmed, "Total:") {
			continue
		}
		idx := strings.LastIndex(trimmed, ":")
		if idx == -1 {
			continue
		}
		return parseHumanBytes(strings.TrimSpace(trimmed[idx+1:]))
	}
	return 0
}

func parseHumanBytes(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "GB"):
		mult = 1 << 30
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		mult = 1 << 20
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "kB"), strings.HasSuffix(s, "KB"):
		mult = 1 << 10
		s = s[:len(s)-2]
	case strings.HasSuffix(s, "B"):
		s = strings.TrimSuffix(s, "B")
	}
	var f float64
	_, err := fmt.Sscanf(s, "%f", &f)
	if err != nil {
		return 0
	}
	return int64(f * float64(mult))
}

func FormatBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f kB", float64(b)/float64(1<<10))
	}
	return fmt.Sprintf("%d B", b)
}

func RenderTable(actions []Action, opts Options, w io.Writer) {
	mode := "DRY-RUN"
	if opts.Execute {
		mode = "EXECUTE"
	}
	fmt.Fprintf(w, "Mode: %s\n", mode)
	fmt.Fprintf(w, "%-14s %-30s %-12s %-12s %s\n", "ACTION", "PATH", "FOUND", "FREED", "STATUS")
	fmt.Fprintln(w, strings.Repeat("-", 80))
	var totalFound, totalFreed int64
	for _, a := range actions {
		status := "ok"
		if a.Err != nil {
			status = "error: " + a.Err.Error()
		} else if IsDeferral(a.Name) {
			status = "deferred"
		} else if !a.Executed && opts.Execute {
			status = "skip"
		} else if !opts.Execute {
			status = "(dry-run)"
		}
		fmt.Fprintf(w, "%-14s %-30s %-12s %-12s %s\n", a.Name, truncatePath(a.Path, 30), FormatBytes(a.BytesFound), FormatBytes(a.BytesFreed), status)
		totalFound += a.BytesFound
		totalFreed += a.BytesFreed
	}
	fmt.Fprintln(w, strings.Repeat("-", 80))
	fmt.Fprintf(w, "TOTAL          %-30s %-12s %s\n", "", FormatBytes(totalFound), FormatBytes(totalFreed))
	if !opts.Execute {
		fmt.Fprintln(w, "To apply, run again with --execute")
	}
}

func truncatePath(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n+1:]
}

func defaultStat(path string) (fs.FileInfo, error) {
	return defaultStatImpl(path)
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}
