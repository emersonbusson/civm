package bootstrap

import (
	"context"
	"fmt"
	"go/version"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/specs"
)

type Result struct {
	Name        string
	Description string
	AlreadyDone bool
	Executed    bool
	WouldDo     bool
	Err         error
}

type Step struct {
	Name        string
	Description string
	HardFail    bool
	Check       func(ctx context.Context) (bool, error)
	Apply       func(ctx context.Context) error
}

type Options struct {
	Execute          bool
	Spec             specs.RunnerImageSpec
	UID              int
	WatchdogTimer    bool
	ReverseWatchdog  bool
	RunnerWatchdog   bool
	MetricsTimer     bool
	RunReaper        bool
	MemWatchdog      bool
	InstallUnitsFrom string
	OSReader         func() (string, error)
	RunFn            func(ctx context.Context, name string, args ...string) ([]byte, error)
	WriteFileFn      func(name string, data []byte, perm os.FileMode) error
	SHA256FileFn     func(path string) (string, error)
}

func DefaultOptions() Options {
	return Options{
		Execute:          false,
		Spec:             specs.Ubuntu2404(),
		UID:              defaultUID(),
		WatchdogTimer:    true,
		ReverseWatchdog:  true,
		RunnerWatchdog:   true,
		MetricsTimer:     true,
		RunReaper:        true,
		MemWatchdog:      true,
		InstallUnitsFrom: "",
		OSReader:         defaultOSReader,
		RunFn:            defaultRun,
		WriteFileFn:      os.WriteFile,
		SHA256FileFn:     civm.FileSHA256,
	}
}

func Run(ctx context.Context, opts Options) []Result {
	if opts.OSReader == nil {
		opts.OSReader = defaultOSReader
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.WriteFileFn == nil {
		opts.WriteFileFn = os.WriteFile
	}
	if opts.SHA256FileFn == nil {
		opts.SHA256FileFn = civm.FileSHA256
	}
	steps := buildSteps(opts)
	out := make([]Result, 0, len(steps))
	for _, s := range steps {
		r := Result{Name: s.Name, Description: s.Description}
		done, err := s.Check(ctx)
		if err != nil {
			r.Err = err
			out = append(out, r)
			if s.HardFail {
				return out
			}
			continue
		}
		r.AlreadyDone = done
		if done {
			out = append(out, r)
			continue
		}
		if !opts.Execute {
			r.WouldDo = true
			out = append(out, r)
			continue
		}
		if err := s.Apply(ctx); err != nil {
			r.Err = err
		} else {
			r.Executed = true
		}
		out = append(out, r)
	}
	return out
}

func buildSteps(opts Options) []Step {
	goVersion, _ := opts.Spec.FindTool("go")
	goTarget := goVersion.Preferred()
	if goTarget == "1.27.4" {
		goTarget = "1.27.5"
	}
	nodeVersion, _ := opts.Spec.FindTool("node")
	ghVersion, _ := opts.Spec.FindTool("gh")
	yqVersion, _ := opts.Spec.FindTool("yq")

	return []Step{
		{
			Name:        "verify_os",
			Description: "Verify Ubuntu 24.04 LTS",
			HardFail:    true,
			Check: func(ctx context.Context) (bool, error) {
				out, err := opts.OSReader()
				if err != nil {
					return false, err
				}
				if strings.Contains(out, "VERSION_ID=\"24.04\"") {
					return true, nil
				}
				return false, fmt.Errorf("Expected Ubuntu 24.04, got %s", firstLine(out))
			},
			Apply: func(ctx context.Context) error {
				return fmt.Errorf("verify_os is read-only. Install Ubuntu 24.04 separately.")
			},
		},
		{
			Name:        "verify_uid",
			Description: "Verify root privileges (UID=0)",
			HardFail:    true,
			Check: func(ctx context.Context) (bool, error) {
				if opts.UID == 0 {
					return true, nil
				}
				return false, fmt.Errorf("bootstrap requires sudo (current UID=%d)", opts.UID)
			},
			Apply: func(ctx context.Context) error {
				return fmt.Errorf("run again with sudo")
			},
		},
		{
			Name:        "apt_base_packages",
			Description: "Install build-essential, curl, wget, jq, git, python3, ca-certificates",
			Check:       packagesInstalled(opts, "build-essential", "curl", "wget", "jq", "git", "python3", "python3-pip", "python3-venv", "ca-certificates"),
			Apply: func(ctx context.Context) error {
				if _, err := opts.RunFn(ctx, "apt-get", "update", "-y"); err != nil {
					return err
				}
				_, err := opts.RunFn(ctx, "apt-get", "install", "-y",
					"build-essential", "curl", "wget", "jq", "git", "python3", "python3-pip", "python3-venv", "ca-certificates",
					"gnupg", "lsb-release", "software-properties-common")
				return err
			},
		},
		{
			Name:        "install_go",
			Description: "Install Go " + goTarget + " in /usr/local/go",
			Check: func(ctx context.Context) (bool, error) {
				out, err := opts.RunFn(ctx, "go", "version")
				if err != nil {
					return false, nil
				}
				fields := strings.Fields(string(out))
				return len(fields) >= 3 && fields[0] == "go" && fields[1] == "version" &&
					version.IsValid("go"+goTarget) && version.Compare(fields[2], "go"+goTarget) >= 0, nil
			},
			Apply: func(ctx context.Context) error {
				return installGoTarball(ctx, opts, goTarget)
			},
		},
		{
			Name:        "install_node",
			Description: "Install Node.js (setup-node can override the version per job)",
			Check: func(ctx context.Context) (bool, error) {

				_, err := opts.RunFn(ctx, "node", "--version")
				return err == nil, nil
			},
			Apply: func(ctx context.Context) error {
				return installNodeViaNodeSource(ctx, opts, nodeVersion.Preferred())
			},
		},
		{
			Name:        "install_docker",
			Description: "Install Docker CE without downgrading",
			Check: func(ctx context.Context) (bool, error) {

				_, err := opts.RunFn(ctx, "docker", "--version")
				return err == nil, nil
			},
			Apply: func(ctx context.Context) error {
				return installDockerCE(ctx, opts)
			},
		},
		{
			Name:        "install_gh",
			Description: "Install GitHub CLI " + ghVersion.Preferred(),
			Check: func(ctx context.Context) (bool, error) {
				out, err := opts.RunFn(ctx, "gh", "--version")
				if err != nil {
					return false, nil
				}
				return strings.Contains(string(out), ghVersion.Preferred()), nil
			},
			Apply: func(ctx context.Context) error {
				return installGHCLI(ctx, opts)
			},
		},
		{
			Name:        "install_yq",
			Description: "Install yq " + yqVersion.Preferred() + " in /usr/local/bin/yq",
			Check: func(ctx context.Context) (bool, error) {
				out, err := opts.RunFn(ctx, "yq", "--version")
				if err != nil {
					return false, nil
				}
				return strings.Contains(string(out), yqVersion.Preferred()), nil
			},
			Apply: func(ctx context.Context) error {
				return installYQBinary(ctx, opts, yqVersion.Preferred())
			},
		},
		{
			Name:        "install_systemd_timers",
			Description: "Install cleanup, disk-watchdog, runner-watchdog, reverse-watchdog and metrics timers",
			Check: func(ctx context.Context) (bool, error) {
				timers := timerList(opts)
				for _, t := range timers {
					out, err := opts.RunFn(ctx, "systemctl", "is-enabled", t)
					if err != nil || !strings.Contains(string(out), "enabled") {
						return false, nil
					}
				}
				return true, nil
			},
			Apply: func(ctx context.Context) error {
				if opts.InstallUnitsFrom != "" {
					if err := copySystemdUnits(ctx, opts); err != nil {
						return err
					}
					if err := copyDeployScripts(ctx, opts); err != nil {
						return err
					}
				}
				if _, err := opts.RunFn(ctx, "systemctl", "daemon-reload"); err != nil {
					return err
				}
				timers := timerList(opts)
				for _, t := range timers {

					if _, err := opts.RunFn(ctx, "systemctl", "enable", "--now", t); err != nil {
						return fmt.Errorf("enable %s: %w", t, err)
					}
				}
				return nil
			},
		},
	}
}

func timerList(opts Options) []string {

	timers := []string{"civmctl-cleanup.timer", "civmctl-buildcache-prune.timer"}
	if opts.WatchdogTimer {
		timers = append(timers, "civmctl-disk-watchdog.timer")
	}
	if opts.RunnerWatchdog {
		timers = append(timers, "civmctl-runner-watchdog.timer")
	}
	if opts.ReverseWatchdog {
		timers = append(timers, "civmctl-reverse-watchdog.timer")
	}
	if opts.MetricsTimer {
		timers = append(timers, "civmctl-metrics.timer")
	}
	if opts.RunReaper {
		timers = append(timers, "civmctl-run-reaper.timer")
	}
	if opts.MemWatchdog {
		timers = append(timers, "civmctl-mem-watchdog.timer")
	}
	return timers
}

func copySystemdUnits(ctx context.Context, opts Options) error {
	source, err := civm.CleanDir(opts.InstallUnitsFrom, "--install-units-from")
	if err != nil {
		return err
	}
	var units []string
	for _, pattern := range []string{"civmctl-*.service", "civmctl-*.timer"} {
		matches, err := filepath.Glob(filepath.Join(source, pattern))
		if err != nil {
			return fmt.Errorf("glob units from %s: %w", source, err)
		}
		units = append(units, matches...)
	}
	if len(units) == 0 {
		return fmt.Errorf("no civmctl service or timer units in %s", source)
	}
	for _, unit := range units {
		dst := filepath.Join(civm.DefaultSystemdDir, filepath.Base(unit))
		if _, err := opts.RunFn(ctx, "cp", unit, dst); err != nil {
			return fmt.Errorf("cp %s %s: %w", unit, dst, err)
		}
	}
	return nil
}

func copyDeployScripts(ctx context.Context, opts Options) error {
	source, err := civm.CleanDir(opts.InstallUnitsFrom, "--install-units-from")
	if err != nil {
		return err
	}
	binSource := filepath.Join(filepath.Dir(source), "bin")
	scripts, err := filepath.Glob(filepath.Join(binSource, "*.sh"))
	if err != nil {
		return fmt.Errorf("glob deploy scripts from %s: %w", binSource, err)
	}
	localBin := filepath.Dir(civm.DefaultCivmctlPath)
	for _, script := range scripts {
		dst := filepath.Join(localBin, filepath.Base(script))
		if _, err := opts.RunFn(ctx, "install", "-m", "0755", script, dst); err != nil {
			return fmt.Errorf("install %s %s: %w", script, dst, err)
		}
	}
	return nil
}

func packagesInstalled(opts Options, names ...string) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		args := append([]string{"-W", "-f", "${Package} ${Status}\n"}, names...)
		out, err := opts.RunFn(ctx, "dpkg-query", args...)
		if err != nil {
			return false, nil
		}
		txt := string(out)
		for _, n := range names {
			if !strings.Contains(txt, n+" install ok installed") {
				return false, nil
			}
		}
		return true, nil
	}
}

func installGoTarball(ctx context.Context, opts Options, version string) error {
	expected, ok := civm.GoLinuxAMD64SHA256(version)
	if !ok {
		return fmt.Errorf("missing SHA-256 pin for Go linux-amd64 %s", version)
	}
	url := fmt.Sprintf("https://go.dev/dl/go%s.linux-amd64.tar.gz", version)
	tmp := "/tmp/go-" + version + ".tar.gz"
	if _, err := opts.RunFn(ctx, "curl", "-fsSL", "-o", tmp, url); err != nil {
		return err
	}
	actual, err := sha256File(opts, tmp)
	if err != nil {
		return fmt.Errorf("sha256 %s: %w", tmp, err)
	}
	if err := civm.VerifySHA256(actual, expected, "Go "+version+" linux-amd64"); err != nil {
		return err
	}
	if _, err := opts.RunFn(ctx, "rm", "-rf", "/usr/local/go"); err != nil {
		return err
	}
	if _, err := opts.RunFn(ctx, "tar", "-C", "/usr/local", "-xzf", tmp); err != nil {
		return err
	}
	_, err = opts.RunFn(ctx, "ln", "-sf", "/usr/local/go/bin/go", "/usr/local/bin/go")
	return err
}

func installNodeViaNodeSource(ctx context.Context, opts Options, version string) error {
	major := strings.SplitN(version, ".", 2)[0]
	url := fmt.Sprintf("https://deb.nodesource.com/setup_%s.x", major)
	tmp := "/tmp/nodesource-" + major + ".sh"
	if _, err := opts.RunFn(ctx, "curl", "-fsSL", "-o", tmp, url); err != nil {
		return err
	}
	expected, ok := civm.NodeSourceSetupSHA256(major)
	if !ok {
		return fmt.Errorf("missing SHA-256 pin for NodeSource setup_%s.x", major)
	}
	actual, err := sha256File(opts, tmp)
	if err != nil {
		return fmt.Errorf("sha256 %s: %w", tmp, err)
	}
	if err := civm.VerifySHA256(actual, expected, "NodeSource setup_"+major+".x"); err != nil {
		return err
	}
	if _, err := opts.RunFn(ctx, "bash", tmp); err != nil {
		return err
	}
	_, err = opts.RunFn(ctx, "apt-get", "install", "-y", "nodejs")
	return err
}

func installDockerCE(ctx context.Context, opts Options) error {
	arch, err := commandOutputTrimmed(ctx, opts, "dpkg", "--print-architecture")
	if err != nil {
		return err
	}
	codename, err := ubuntuCodename(opts)
	if err != nil {
		return err
	}
	steps := [][]string{
		{"install", "-m", "0755", "-d", "/etc/apt/keyrings"},
		{"curl", "-fsSL", "https://download.docker.com/linux/ubuntu/gpg", "-o", "/tmp/docker.asc"},
	}
	for _, s := range steps {
		if _, err := opts.RunFn(ctx, s[0], s[1:]...); err != nil {
			return err
		}
	}
	if err := verifyKeyFingerprint(ctx, opts, "/tmp/docker.asc", civm.DefaultDockerGPGFingerprint, "Docker apt key"); err != nil {
		return err
	}
	if _, err := opts.RunFn(ctx, "install", "-m", "0644", "/tmp/docker.asc", "/etc/apt/keyrings/docker.asc"); err != nil {
		return err
	}
	source := fmt.Sprintf("deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu %s stable\n", arch, codename)
	if err := opts.WriteFileFn("/etc/apt/sources.list.d/docker.list", []byte(source), 0644); err != nil {
		return err
	}
	for _, s := range [][]string{
		{"apt-get", "update", "-y"},
		{"apt-get", "install", "-y", "docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"},
	} {
		if _, err := opts.RunFn(ctx, s[0], s[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func sha256File(opts Options, path string) (string, error) {
	fn := opts.SHA256FileFn
	if fn == nil {
		fn = civm.FileSHA256
	}
	return fn(path)
}

func ubuntuCodename(opts Options) (string, error) {
	out, err := opts.OSReader()
	if err != nil {
		return "", err
	}
	if v := osReleaseValue(out, "VERSION_CODENAME"); v != "" {
		return v, nil
	}
	if v := osReleaseValue(out, "UBUNTU_CODENAME"); v != "" {
		return v, nil
	}
	if osReleaseValue(out, "VERSION_ID") == "24.04" {
		return "noble", nil
	}
	return "", fmt.Errorf("cannot determine Ubuntu codename from /etc/os-release")
}

func osReleaseValue(contents, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(contents, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		value := strings.TrimPrefix(line, prefix)
		return strings.Trim(value, `"`)
	}
	return ""
}

func installGHCLI(ctx context.Context, opts Options) error {
	source := "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main\n"
	arch, err := commandOutputTrimmed(ctx, opts, "dpkg", "--print-architecture")
	if err != nil {
		return err
	}
	source = strings.ReplaceAll(source, "$(dpkg --print-architecture)", arch)
	const tmpKey = "/tmp/githubcli-archive-keyring.gpg"
	if _, err := opts.RunFn(ctx, "curl", "-fsSL", "https://cli.github.com/packages/githubcli-archive-keyring.gpg", "-o", tmpKey); err != nil {
		return err
	}
	if err := verifyKeyFingerprint(ctx, opts, tmpKey, civm.DefaultGitHubCLIGPGFingerprint, "GitHub CLI apt key"); err != nil {
		return err
	}
	if _, err := opts.RunFn(ctx, "install", "-m", "0644", tmpKey, "/usr/share/keyrings/githubcli-archive-keyring.gpg"); err != nil {
		return err
	}
	if err := opts.WriteFileFn("/etc/apt/sources.list.d/github-cli.list", []byte(source), 0644); err != nil {
		return err
	}
	for _, s := range [][]string{
		{"apt-get", "update", "-y"},
		{"apt-get", "install", "-y", "gh"},
	} {
		if _, err := opts.RunFn(ctx, s[0], s[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func verifyKeyFingerprint(ctx context.Context, opts Options, path, expected, label string) error {
	out, err := opts.RunFn(ctx, "gpg", "--show-keys", "--with-colons", path)
	if err != nil {
		return fmt.Errorf("gpg fingerprint %s: %w", path, err)
	}
	return civm.VerifyGPGFingerprint(string(out), expected, label)
}

func installYQBinary(ctx context.Context, opts Options, version string) error {
	url := fmt.Sprintf("https://github.com/mikefarah/yq/releases/download/v%s/yq_linux_amd64", version)
	tmp := "/tmp/yq-" + version + "-linux-amd64"
	if _, err := opts.RunFn(ctx, "curl", "-fsSL", "-o", tmp, url); err != nil {
		return err
	}
	expected, ok := civm.YQLinuxAMD64SHA256(version)
	if !ok {
		return fmt.Errorf("missing SHA-256 pin for yq linux-amd64 %s", version)
	}
	actual, err := sha256File(opts, tmp)
	if err != nil {
		return fmt.Errorf("sha256 %s: %w", tmp, err)
	}
	if err := civm.VerifySHA256(actual, expected, "yq "+version+" linux-amd64"); err != nil {
		return err
	}
	_, err = opts.RunFn(ctx, "install", "-m", "0755", tmp, "/usr/local/bin/yq")
	return err
}

func commandOutputTrimmed(ctx context.Context, opts Options, name string, args ...string) (string, error) {
	out, err := opts.RunFn(ctx, name, args...)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		return "", fmt.Errorf("%s returned empty output", name)
	}
	return value, nil
}

func firstLine(s string) string {
	if i := strings.Index(s, "\n"); i >= 0 {
		return s[:i]
	}
	return s
}

func RenderTable(results []Result, opts Options, w io.Writer) {
	mode := "DRY-RUN"
	if opts.Execute {
		mode = "EXECUTE"
	}
	fmt.Fprintf(w, "Mode: %s\n", mode)
	fmt.Fprintf(w, "Target: %s %s (%s)\n\n", opts.Spec.OSDistro, opts.Spec.OSVersion, opts.Spec.UpstreamURL)
	fmt.Fprintf(w, "%-22s %-50s %s\n", "STEP", "DESCRIPTION", "STATUS")
	fmt.Fprintln(w, strings.Repeat("-", 90))
	doneCount, applyCount, errCount := 0, 0, 0
	for _, r := range results {
		status := "?"
		switch {
		case r.Err != nil:
			status = "error: " + truncate(r.Err.Error(), 30)
			errCount++
		case r.AlreadyDone:
			status = "installed"
			doneCount++
		case r.Executed:
			status = "applied"
			applyCount++
		case r.WouldDo:
			status = "(planned)"
		}
		fmt.Fprintf(w, "%-22s %-50s %s\n", r.Name, truncate(r.Description, 50), status)
	}
	fmt.Fprintln(w, strings.Repeat("-", 90))
	fmt.Fprintf(w, "Summary: %d already installed, %d applied, %d errors\n", doneCount, applyCount, errCount)
	if !opts.Execute && errCount == 0 {
		fmt.Fprintln(w, "To apply, run again with sudo and --execute")
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}
