package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var unitScriptRe = regexp.MustCompile(`/usr/local/bin/[A-Za-z0-9._-]+\.sh`)

func checkUnitScriptsInstalled(opts Options) HookCheck {
	const name = "UNIT_SCRIPTS_INSTALLED"
	pattern := filepath.Join(opts.UnitsSourceDir, "civmctl-*.service")
	units, err := opts.GlobFn(pattern)
	if err != nil {
		return HookCheck{Name: name, Severity: SeverityWarning, Detail: fmt.Sprintf("glob %s: %v", pattern, err)}
	}
	if len(units) == 0 {

		return HookCheck{Name: name, Severity: SeverityWarning, Detail: fmt.Sprintf("no civmctl-*.service units in %s", opts.UnitsSourceDir)}
	}
	sort.Strings(units)

	type ref struct{ script, unit string }
	seen := map[ref]bool{}
	var missing []string
	checked := 0
	for _, unitPath := range units {
		data, rerr := opts.ReadFileFn(unitPath)
		if rerr != nil {
			missing = append(missing, fmt.Sprintf("%s unreadable: %v", filepath.Base(unitPath), rerr))
			continue
		}
		unitName := filepath.Base(unitPath)
		for _, script := range extractUnitScripts(string(data)) {
			r := ref{script: script, unit: unitName}
			if seen[r] {
				continue
			}
			seen[r] = true
			checked++
			if _, serr := opts.StatFn(script); serr != nil {
				if os.IsNotExist(serr) {
					missing = append(missing, fmt.Sprintf("%s (referenced by %s) missing — systemd silently skips this unit", script, unitName))
				} else {
					missing = append(missing, fmt.Sprintf("%s (referenced by %s) stat failed: %v", script, unitName, serr))
				}
			}
		}
	}
	if len(missing) > 0 {
		return HookCheck{
			Name:     name,
			Severity: SeverityCritical,
			Detail:   "missing unit scripts (reinstall with civmctl bootstrap): " + strings.Join(missing, "; "),
		}
	}
	if checked == 0 {
		return HookCheck{Name: name, Severity: SeverityOK, Detail: fmt.Sprintf("%d units without /usr/local/bin/*.sh scripts to verify", len(units))}
	}
	return HookCheck{Name: name, Severity: SeverityOK, Detail: fmt.Sprintf("%d installed /usr/local/bin/*.sh scripts referenced by units", checked)}
}

func extractUnitScripts(content string) []string {
	var scripts []string
	seen := map[string]bool{}
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "ExecStart=") && !strings.HasPrefix(trimmed, "ConditionPathExists=") {
			continue
		}
		for _, match := range unitScriptRe.FindAllString(trimmed, -1) {
			if seen[match] {
				continue
			}
			seen[match] = true
			scripts = append(scripts, match)
		}
	}
	return scripts
}
