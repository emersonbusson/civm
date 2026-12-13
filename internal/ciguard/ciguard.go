package ciguard

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Severity string

const (
	SeverityError Severity = "error"

	SeverityWarn Severity = "warn"
)

const (
	ModeReport  = "report"
	ModeEnforce = "enforce"
)

const (
	RuleContainerName  = "R1-container-name"
	RuleStaticHostPort = "R2-static-host-port"
	RuleMissingProject = "R3-missing-project-name"
	RuleUnlockedHeavy  = "R4-unlocked-docker-heavy"
	RuleOrphanWaiver   = "orphan-waiver"
)

const (
	remediationContainerName  = "remove container_name to avoid conflicts between runners"
	remediationStaticHostPort = "use a port offset from CIVM_PORT_BASE or an ephemeral host port"
	remediationMissingProject = "pass -p/--project-name or set COMPOSE_PROJECT_NAME for the step"
	remediationUnlockedHeavy  = "wrap the command with civmctl admit --weight heavy --exclusive docker --exec to coordinate cleanup across repositories"
	remediationOrphanWaiver   = "remove the waiver because its rule found no match on the next line"
)

const waiverPrefix = "civm:ci-guard-allow"

type Finding struct {
	File        string   `json:"file"`
	Line        int      `json:"line"`
	Rule        string   `json:"rule"`
	Severity    Severity `json:"severity"`
	Message     string   `json:"message"`
	Remediation string   `json:"remediation"`
}

type Result struct {
	Findings   []Finding `json:"findings"`
	Violations int       `json:"violations"`
	Mode       string    `json:"mode"`
}

type Options struct {
	RepoRoot   string
	Mode       string
	GlobFn     func(pattern string) ([]string, error)
	ReadFileFn func(path string) ([]byte, error)

	WalkFn func(root string, fn fs.WalkDirFunc) error
}

func DefaultOptions(repoRoot string) Options {
	if strings.TrimSpace(repoRoot) == "" {
		repoRoot = "."
	}
	return Options{
		RepoRoot:   repoRoot,
		Mode:       ModeReport,
		GlobFn:     filepath.Glob,
		ReadFileFn: os.ReadFile,
		WalkFn:     filepath.WalkDir,
	}
}

func applyDefaults(opts *Options) {
	if strings.TrimSpace(opts.RepoRoot) == "" {
		opts.RepoRoot = "."
	}
	if opts.Mode == "" {
		opts.Mode = ModeReport
	}
	if opts.GlobFn == nil {
		opts.GlobFn = filepath.Glob
	}
	if opts.ReadFileFn == nil {
		opts.ReadFileFn = os.ReadFile
	}
	if opts.WalkFn == nil {
		opts.WalkFn = filepath.WalkDir
	}
}

func Scan(opts Options) (Result, error) {
	applyDefaults(&opts)
	result := Result{Mode: opts.Mode}

	composeFiles, err := composePaths(opts)
	if err != nil {
		return result, fmt.Errorf("locate compose files: %w", err)
	}
	workflowFiles, err := workflowPaths(opts)
	if err != nil {
		return result, fmt.Errorf("locate workflow files: %w", err)
	}

	for _, path := range composeFiles {
		findings, scanErr := scanComposeFile(opts, path)
		if scanErr != nil {
			return result, fmt.Errorf("scan compose %s: %w", path, scanErr)
		}
		result.Findings = append(result.Findings, findings...)
	}
	for _, path := range workflowFiles {
		findings, scanErr := scanWorkflowFile(opts, path)
		if scanErr != nil {
			return result, fmt.Errorf("scan workflow %s: %w", path, scanErr)
		}
		result.Findings = append(result.Findings, findings...)
	}

	sort.SliceStable(result.Findings, func(i, j int) bool {
		if result.Findings[i].File == result.Findings[j].File {
			return result.Findings[i].Line < result.Findings[j].Line
		}
		return result.Findings[i].File < result.Findings[j].File
	})
	result.Violations = countViolations(result.Findings)
	return result, nil
}

func countViolations(findings []Finding) int {
	count := 0
	for _, f := range findings {
		if f.Severity == SeverityError {
			count++
		}
	}
	return count
}

func composePaths(opts Options) ([]string, error) {
	seen := map[string]struct{}{}
	var paths []string
	add := func(p string) {
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}

	globPatterns := []string{
		filepath.Join(opts.RepoRoot, "docker-compose*.yml"),
		filepath.Join(opts.RepoRoot, "docker-compose*.yaml"),
		filepath.Join(opts.RepoRoot, "infra", "docker-compose*.yml"),
		filepath.Join(opts.RepoRoot, "infra", "docker-compose*.yaml"),
	}
	for _, pattern := range globPatterns {
		matches, err := opts.GlobFn(pattern)
		if err != nil {
			return nil, err
		}
		sort.Strings(matches)
		for _, m := range matches {
			add(m)
		}
	}

	infraRoot := filepath.Join(opts.RepoRoot, "infra")
	walkErr := opts.WalkFn(infraRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if isComposeFile(d.Name()) {
			add(path)
		}
		return nil
	})
	if walkErr != nil && !os.IsNotExist(walkErr) {
		return nil, walkErr
	}
	sort.Strings(paths)
	return paths, nil
}

func workflowPaths(opts Options) ([]string, error) {
	var paths []string
	for _, pattern := range []string{
		filepath.Join(opts.RepoRoot, ".github", "workflows", "*.yml"),
		filepath.Join(opts.RepoRoot, ".github", "workflows", "*.yaml"),
	} {
		matches, err := opts.GlobFn(pattern)
		if err != nil {
			return nil, err
		}
		paths = append(paths, matches...)
	}
	sort.Strings(paths)
	return paths, nil
}

func isComposeFile(name string) bool {
	if !strings.HasPrefix(name, "docker-compose") {
		return false
	}
	return strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")
}

var (
	containerNameRe = regexp.MustCompile(`^\s*container_name\s*:`)

	staticHostPortRe = regexp.MustCompile(`^\s*-\s*["']?(\d+):\d+(?:/\w+)?["']?\s*$`)
	composeInvokeRe  = regexp.MustCompile(`docker[\s-]compose\b|docker-compose\b`)

	dockerHeavyUpRe = regexp.MustCompile(`docker[\s-]compose\b.*\bup\b|--build\b|\bmake\s+up\b|\bdevctl\b.*\bci\s+up\b`)
	projectNameRe   = regexp.MustCompile(`-p\b|--project-name\b|COMPOSE_PROJECT_NAME`)

	legacyLockWrapRe   = regexp.MustCompile(`civmctl\s+lock\b`)
	legacyLockSubcmdRe = regexp.MustCompile(`^\s*(?:acquire|release)\b`)
	admitWrapRe        = regexp.MustCompile(`civmctl\s+admit\b`)
	heavyWeightRe      = regexp.MustCompile(`--weight(?:=|\s+)heavy(?:\s|$)`)
	dockerExclusiveRe  = regexp.MustCompile(`--exclusive(?:=|\s+)docker(?:\s|$)`)
	execWrapRe         = regexp.MustCompile(`--exec\b`)
	payloadSeparatorRe = regexp.MustCompile(`(?:^|\s)--(?:\s|$)`)
	shellControlRe     = regexp.MustCompile(`&&|\|\||;|\|`)
)

type waiver struct {
	rule    string
	matched bool
}

func scanComposeFile(opts Options, path string) ([]Finding, error) {
	lines, err := readLines(opts, path)
	if err != nil {
		return nil, err
	}
	waivers := map[int]*waiver{}
	var findings []Finding
	for idx, raw := range lines {
		lineNo := idx + 1
		if w := parseWaiver(raw); w != nil {
			if target := nextSignificantLine(lines, idx); target >= 0 {
				waivers[target] = w
			} else {
				waivers[-1] = w
			}
			continue
		}
		findings = appendIfActive(findings, waivers, Finding{
			File: path, Line: lineNo, Rule: RuleContainerName, Severity: SeverityError,
			Message: "fixed container name conflicts across runners", Remediation: remediationContainerName,
		}, idx, containerNameRe.MatchString(raw))
		findings = appendIfActive(findings, waivers, Finding{
			File: path, Line: lineNo, Rule: RuleStaticHostPort, Severity: SeverityError,
			Message: "static host port conflicts across concurrent projects", Remediation: remediationStaticHostPort,
		}, idx, staticHostPortRe.MatchString(raw))
	}
	findings = append(findings, orphanWaiverFindings(path, lines, waivers)...)
	return findings, nil
}

func scanWorkflowFile(opts Options, path string) ([]Finding, error) {
	lines, err := readLines(opts, path)
	if err != nil {
		return nil, err
	}
	hasProjectScope := fileHasProjectScope(lines)
	waivers := map[int]*waiver{}
	var findings []Finding
	for idx, raw := range lines {
		lineNo := idx + 1
		if w := parseWaiver(raw); w != nil {
			if target := nextSignificantLine(lines, idx); target >= 0 {
				waivers[target] = w
			} else {
				waivers[-1] = w
			}
			continue
		}
		missingProject := composeInvokeRe.MatchString(raw) && !projectNameRe.MatchString(raw) && !hasProjectScope
		findings = appendIfActive(findings, waivers, Finding{
			File: path, Line: lineNo, Rule: RuleMissingProject, Severity: SeverityError,
			Message: "docker compose needs a unique project name per runner", Remediation: remediationMissingProject,
		}, idx, missingProject)
		unlockedHeavy := dockerHeavyUpRe.MatchString(raw) && !protectsDockerHeavy(raw)
		findings = appendIfActive(findings, waivers, Finding{
			File: path, Line: lineNo, Rule: RuleUnlockedHeavy, Severity: SeverityWarn,
			Message: "Docker-intensive step may conflict with other jobs without admission control", Remediation: remediationUnlockedHeavy,
		}, idx, unlockedHeavy)
	}
	findings = append(findings, orphanWaiverFindings(path, lines, waivers)...)
	return findings, nil
}

func fileHasProjectScope(lines []string) bool {
	for _, raw := range lines {
		if strings.Contains(raw, "COMPOSE_PROJECT_NAME") {
			return true
		}
	}
	return false
}

func protectsDockerHeavy(line string) bool {
	if legacyLockProtectsDockerHeavy(line) {
		return true
	}
	return admitProtectsDockerHeavy(line)
}

func legacyLockProtectsDockerHeavy(line string) bool {
	options, payload, ok := wrapperPayload(line, legacyLockWrapRe)
	if !ok || legacyLockSubcmdRe.MatchString(options) {
		return false
	}
	return execWrapRe.MatchString(options) && payloadStartsWithDockerHeavy(payload)
}

func admitProtectsDockerHeavy(line string) bool {
	options, payload, ok := wrapperPayload(line, admitWrapRe)
	if !ok {
		return false
	}
	return heavyWeightRe.MatchString(options) &&
		dockerExclusiveRe.MatchString(options) &&
		execWrapRe.MatchString(options) &&
		payloadStartsWithDockerHeavy(payload)
}

func wrapperPayload(line string, wrapper *regexp.Regexp) (string, string, bool) {
	match := wrapper.FindStringIndex(line)
	if match == nil {
		return "", "", false
	}
	args := line[match[1]:]
	separator := payloadSeparatorRe.FindStringIndex(args)
	if separator == nil {
		return "", "", false
	}
	return args[:separator[0]], args[separator[1]:], true
}

func payloadStartsWithDockerHeavy(payload string) bool {
	heavy := dockerHeavyUpRe.FindStringIndex(payload)
	if heavy == nil {
		return false
	}
	control := shellControlRe.FindStringIndex(payload)
	return control == nil || heavy[0] < control[0]
}

func appendIfActive(dst []Finding, waivers map[int]*waiver, finding Finding, idx int, matched bool) []Finding {
	if !matched {
		return dst
	}
	if w, ok := waivers[idx]; ok && w.rule == finding.Rule {
		w.matched = true
		return dst
	}
	return append(dst, finding)
}

func orphanWaiverFindings(path string, lines []string, waivers map[int]*waiver) []Finding {
	var findings []Finding
	for target, w := range waivers {
		if w.matched {
			continue
		}
		line := 0
		if target >= 0 && target < len(lines) {
			line = target + 1
		}
		findings = append(findings, Finding{
			File: path, Line: line, Rule: RuleOrphanWaiver, Severity: SeverityWarn,
			Message:     fmt.Sprintf("waiver for %q matched no findings", w.rule),
			Remediation: remediationOrphanWaiver,
		})
	}
	return findings
}

func parseWaiver(line string) *waiver {
	hash := strings.Index(line, "#")
	if hash < 0 {
		return nil
	}
	comment := strings.TrimSpace(line[hash+1:])
	if !strings.HasPrefix(comment, waiverPrefix) {
		return nil
	}
	fields := strings.Fields(comment)
	if len(fields) < 2 {
		return nil
	}
	return &waiver{rule: fields[1]}
}

func nextSignificantLine(lines []string, idx int) int {
	for i := idx + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return i
	}
	return -1
}

func readLines(opts Options, path string) ([]string, error) {
	data, err := opts.ReadFileFn(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return strings.Split(string(data), "\n"), nil
}

func RenderJSON(w io.Writer, r Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func RenderText(w io.Writer, r Result) {
	fmt.Fprintf(w, "ci-guard: mode=%s findings=%d violations=%d\n", r.Mode, len(r.Findings), r.Violations)
	if len(r.Findings) == 0 {
		fmt.Fprintln(w, "OK: no findings.")
		return
	}
	fmt.Fprintf(w, "%-9s %-26s %s\n", "SEVERITY", "RULE", "LOCATION")
	fmt.Fprintln(w, strings.Repeat("-", 72))
	for _, f := range r.Findings {
		fmt.Fprintf(w, "%-9s %-26s %s:%d\n", f.Severity, f.Rule, f.File, f.Line)
		fmt.Fprintf(w, "    %s\n", f.Message)
		fmt.Fprintf(w, "    fix: %s\n", f.Remediation)
	}
}
