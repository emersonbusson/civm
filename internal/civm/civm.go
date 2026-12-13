package civm

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	osuser "os/user"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	DefaultWorkDir        = "/home/runner/_work"
	DefaultHealthDiskPath = "/"
	DefaultTmpDir         = "/tmp"

	DefaultCodespaceDir   = "/home/runner/codespace"
	DefaultSystemdDir     = "/etc/systemd/system"
	DefaultUnitsSourceDir = "/opt/civm/deploy/systemd"
	DefaultCivmctlPath    = "/usr/local/bin/civmctl"
	DefaultRunnerVersion  = "2.339.0"

	DefaultGoLinuxAMD64SHA256      = "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
	DefaultRunnerLinuxX64SHA256    = "f0838d46be1acab720e7d01fdb60ff7b3b5b6c763c3de9d045aadfcbbb4a1599"
	DefaultNodeSourceSetup24SHA256 = "6e3d580f5bd7ccf2aa1e8df8d35c60d78e873c3ff8beb282c9bebd914904ad72"
	DefaultYQLinuxAMD64SHA256      = "129534601871538efe0ba4c5e62a34fb1d5f469bcb975c4fddeb467d82974973"
	DefaultDockerGPGFingerprint    = "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"
	DefaultGitHubCLIGPGFingerprint = "2C6106201985B60E6C7AC87323F3D4EA75716059"

	DefaultCleanupTimeoutMinutes      = 30
	DefaultRunnerTimeoutMinutes       = 10
	DefaultRunnerRemoveTimeoutMinutes = 5
	DefaultRestartTimeoutSeconds      = 30
	DefaultHealthTimeoutSeconds       = 5
	DefaultBillingTimeoutSeconds      = 15
	DefaultPreCleanupPct              = 60
	DefaultHardFailPct                = 90
	DefaultWatchdogThresholdPct       = DefaultPreCleanupPct
	DefaultCapacityMaxDiskPct         = DefaultHardFailPct

	DefaultMinFreeGB = 58

	DefaultEmergencyBypassPct   = 75
	DefaultReverseMaxAgeHours   = 2
	DefaultRestartVerifySeconds = 3
	DefaultUpgradeVerifySeconds = 5

	DefaultRunnerAutoRestartPerHour = 3
	DefaultRunnerWatchdogMarkerPath = "/var/lib/civm/runner-watchdog-reruns.json"

	DefaultHooksLogPath = "/var/log/civm/hooks.jsonl"

	DefaultCacheTrimMinProtectHours = 24

	DefaultCacheInFlightFloorMinutes = 15

	DefaultCacheGoBuildMaxGB = 12
	DefaultCacheNPMMaxGB     = 3

	DefaultCacheYarnMaxGB         = 12
	DefaultCachePNPMMaxGB         = 5
	DefaultCacheGolangciLintMaxGB = 2

	DefaultCachePlaywrightMaxGB = 2

	DefaultDockerBuildxPruneFilter = "until=24h"

	DefaultDockerComposeProjectLabel = "com.docker.compose.project"

	DefaultRoutineCleanupCmdTimeoutSecs = 120

	DefaultHostVolumeWarnFreeGB = 30
	DefaultHostVolumeCritFreeGB = 10

	DefaultHostVolumeHeadroomGB      = 8
	DefaultHostMetricsPath           = "/var/lib/civm/host-metrics.json"
	DefaultHostMetricsMaxAgeMinutes  = 30
	DefaultHostMetricsFileNameOnHost = "civm-host-metrics.json"
	DefaultMaintenanceStatePath      = "/var/lib/civm/maintenance.json"
	DefaultMaintenanceLockPath       = "/var/lib/civm/maintenance.lock"

	DefaultHostVolumeHardFloorGB     = 1
	DefaultHostVolumeScratchBudgetGB = 11
	DefaultAutoreclaimPressureGB     = 25
	DefaultReclaimMinIntervalMin     = 30

	DefaultRunnerPortBlockStart = 20000
	DefaultRunnerPortBlockSize  = 64
	DefaultRunnerPortWindowEnd  = 32000
	DefaultPortBlockStatePath   = "/var/lib/civm/port-blocks.json"

	DefaultCIOrphanProjectPrefix = "civm-run"
)

var DefaultCIFixedHostPorts = []int{
	81,
	3010,
	3011,
	5433,
	5443,
	6389,
	8088,
	8101,
	8102,
	8103,
	8104,
	8105,
	8106,
	8107,
	8108,
	8109,
	8110,
	8111,
	9020,
	9021,
	9100,
}

const (
	DefaultDockerHeavyLockPath = "/run/civm/docker-heavy.lock"

	DefaultDockerHeavyLockBudgetMinutes = 50

	DefaultDockerHeavyLockWaitMinutes = 75

	DefaultDockerHeavyHeartbeatSeconds = 30

	DefaultAdmitMaxHeavy = 2

	DefaultAdmitHostReserveMB = 2048

	DefaultAdmitHeavyMaxMB = 0

	DefaultAdmitWaitMinutes = 30

	DefaultAdmitSlotPathPrefix = "/run/civm/admit-heavy-"

	DefaultAdmitDockerSlotPath = "/run/civm/admit-docker.lock"

	DefaultSafeDeleteWrapperPath = "/usr/local/bin/civm-safedelete"

	DefaultGenerationBoundaryWrapperPath = "/usr/local/bin/civm-generation-boundary"

	DefaultDeploySourceDir = "/opt/civm/deploy"

	DefaultSafeDeleteWrapperSource         = "bin/civm-safedelete"
	DefaultGenerationBoundaryWrapperSource = "bin/civm-generation-boundary"

	DefaultScopedSudoersSource = "sudoers.d/civm-cleanup"

	DefaultScopedSudoersDropIn = "/etc/sudoers.d/civm-cleanup"

	GenerationCleanBoundaryCapability = "generation-clean-boundary"
	GenerationCleanBoundaryMarker     = "civm-generation-boundary/v1"
)

var (
	goLinuxAMD64SHA256 = map[string]string{
		"1.27.5": DefaultGoLinuxAMD64SHA256,
	}
	runnerLinuxX64SHA256 = map[string]string{
		DefaultRunnerVersion: DefaultRunnerLinuxX64SHA256,
	}
	nodeSourceSetupSHA256 = map[string]string{
		"24": DefaultNodeSourceSetup24SHA256,
	}
	yqLinuxAMD64SHA256 = map[string]string{
		"4.54.3": DefaultYQLinuxAMD64SHA256,
	}
)

var (
	repoRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)
	shortRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	labelRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	semverRe   = regexp.MustCompile(`^[0-9]+[.][0-9]+[.][0-9]+$`)
	unitRe     = regexp.MustCompile(`^[A-Za-z0-9_.@-]+[.]service$`)
	userRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
	workflowRe = regexp.MustCompile(`^[A-Za-z0-9.][A-Za-z0-9._/-]{0,127}[.]ya?ml$`)
)

func ValidateRepo(repo string) error {
	if !repoRe.MatchString(repo) {
		return fmt.Errorf("repo must be a valid owner/repo, got %q", repo)
	}
	return nil
}

func ValidateShort(short string) error {
	if !shortRe.MatchString(short) {
		return fmt.Errorf("short must contain only letters, numbers, _ or -, got %q", short)
	}
	return nil
}

func ValidateLabels(labels string) error {
	if labels == "" {
		return fmt.Errorf("label is required")
	}
	for _, label := range strings.Split(labels, ",") {
		label = strings.TrimSpace(label)
		if !labelRe.MatchString(label) {
			return fmt.Errorf("invalid label %q", label)
		}
	}
	return nil
}

func ValidateSemver(value, field string) error {
	if !semverRe.MatchString(value) {
		return fmt.Errorf("%s must use semantic version x.y.z, got %q", field, value)
	}
	return nil
}

func ValidateServiceUnit(unit string) error {
	if !unitRe.MatchString(unit) || strings.Contains(unit, "..") {
		return fmt.Errorf("invalid unit: %q", unit)
	}
	return nil
}

func ValidateUserName(name string) error {
	if !userRe.MatchString(name) {
		return fmt.Errorf("invalid run-as: %q", name)
	}
	return nil
}

func ResolveRunnerUser(fallback string) string {
	if u := strings.TrimSpace(os.Getenv("SUDO_USER")); u != "" && ValidateUserName(u) == nil {
		return u
	}
	if u, err := osuser.Current(); err == nil {
		name := strings.TrimSpace(u.Username)
		if idx := strings.LastIndexAny(name, `\`); idx >= 0 {
			name = name[idx+1:]
		}
		if name != "" && ValidateUserName(name) == nil {
			return name
		}
	}
	if u := strings.TrimSpace(os.Getenv("USER")); u != "" && ValidateUserName(u) == nil {
		return u
	}
	return fallback
}

func ValidateWorkflowFile(workflow string) error {
	if !workflowRe.MatchString(workflow) ||
		strings.HasPrefix(workflow, "/") ||
		strings.Contains(workflow, "..") {
		return fmt.Errorf("workflow must be a safe .yml or .yaml filename, got %q", workflow)
	}
	return nil
}

func CleanDir(path, field string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%s contains a NUL byte", field)
	}
	clean := filepath.Clean(path)
	if clean == "." {
		return "", fmt.Errorf("%s cannot be the current directory", field)
	}
	return clean, nil
}

func GoLinuxAMD64SHA256(version string) (string, bool) {
	value, ok := goLinuxAMD64SHA256[version]
	return value, ok
}

func RunnerLinuxX64SHA256(version string) (string, bool) {
	value, ok := runnerLinuxX64SHA256[version]
	return value, ok
}

func NodeSourceSetupSHA256(major string) (string, bool) {
	value, ok := nodeSourceSetupSHA256[major]
	return value, ok
}

func YQLinuxAMD64SHA256(version string) (string, bool) {
	value, ok := yqLinuxAMD64SHA256[version]
	return value, ok
}

func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func VerifySHA256(actual, expected, label string) error {
	actual = strings.ToLower(strings.TrimSpace(actual))
	expected = strings.ToLower(strings.TrimSpace(expected))
	if expected == "" {
		return fmt.Errorf("missing expected SHA-256 for %s", label)
	}
	if actual != expected {
		return fmt.Errorf("sha256 mismatch for %s: got %s want %s", label, actual, expected)
	}
	return nil
}

func VerifyGPGFingerprint(output, expected, label string) error {
	actual := normalizeFingerprint(output)
	expected = normalizeFingerprint(expected)
	if expected == "" {
		return fmt.Errorf("missing expected fingerprint for %s", label)
	}
	if !strings.Contains(actual, expected) {
		return fmt.Errorf("fingerprint mismatch for %s: got output without %s", label, expected)
	}
	return nil
}

func normalizeFingerprint(value string) string {
	value = strings.ToUpper(value)
	return strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, value)
}
