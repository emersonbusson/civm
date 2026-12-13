package diskdoctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	ControllerSCSI    = "scsi"
	ControllerIDE     = "ide"
	ControllerVirtio  = "virtio"
	ControllerUnknown = "unknown"
)

const (
	rootCauseDiscardDisabled   = "discard disabled on mount"
	rootCauseIDEController     = "IDE controller does not propagate UNMAP"
	rootCauseTrimNotAdvertised = "TRIM not advertised"
	rootCauseTrimSupported     = "TRIM supported, online shrink expected"
)

const (
	defaultRootPath = "/"
	procMountsPath  = "/proc/mounts"
	discardOption   = "discard"
)

type Report struct {
	Device                string `json:"device"`
	Controller            string `json:"controller"`
	MountDiscard          bool   `json:"mount_discard"`
	DiscGranBytes         int64  `json:"disc_gran_bytes"`
	DiscMaxBytes          int64  `json:"disc_max_bytes"`
	TrimEffective         bool   `json:"trim_effective"`
	RootCause             string `json:"root_cause"`
	HostHeadroomViolation bool   `json:"host_headroom_violation,omitempty"`

	ReferenceDeltaBytes int64 `json:"reference_delta_bytes,omitempty"`
}

type Options struct {
	RootPath        string
	HostMetricsPath string

	HostHeadroomGB int64

	ReferenceTest bool

	ReadFileFn func(path string) ([]byte, error)
	RunFn      func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func DefaultOptions() Options {
	return Options{
		RootPath:   defaultRootPath,
		ReadFileFn: os.ReadFile,
		RunFn:      defaultRun,
	}
}

type hostMetrics struct {
	VFreeGB int64 `json:"v_free_gb"`
}

type findmntOutput struct {
	Filesystems []findmntFilesystem `json:"filesystems"`
}

type findmntFilesystem struct {
	Target  string `json:"target"`
	Source  string `json:"source"`
	FsType  string `json:"fstype"`
	Options string `json:"options"`
}

func Diagnose(ctx context.Context, opts Options) (Report, error) {
	applyDefaults(&opts)

	device, err := resolveDevice(ctx, opts)
	if err != nil {
		return Report{}, err
	}
	report := Report{Device: device}
	report.MountDiscard = mountHasDiscard(opts, device)
	report.Controller = classifyController(ctx, opts, device)
	report.DiscGranBytes, report.DiscMaxBytes = discardLimits(ctx, opts, device)
	report.TrimEffective = report.DiscMaxBytes > 0
	report.RootCause = composeRootCause(report)
	report.HostHeadroomViolation = hostHeadroomViolation(opts)

	if opts.ReferenceTest {
		report.ReferenceDeltaBytes = referenceDelta(ctx, opts)
	}
	return report, nil
}

func applyDefaults(opts *Options) {
	if strings.TrimSpace(opts.RootPath) == "" {
		opts.RootPath = defaultRootPath
	}
	if opts.ReadFileFn == nil {
		opts.ReadFileFn = os.ReadFile
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
}

func resolveDevice(ctx context.Context, opts Options) (string, error) {
	out, err := opts.RunFn(ctx, "findmnt", "--json", "--target", opts.RootPath)
	if err != nil {
		return "", fmt.Errorf("findmnt %q: %w", opts.RootPath, err)
	}
	var parsed findmntOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return "", fmt.Errorf("parse findmnt output for %q: %w", opts.RootPath, err)
	}
	for _, fs := range parsed.Filesystems {
		if fs.Target == opts.RootPath && strings.TrimSpace(fs.Source) != "" {
			return strings.TrimSpace(fs.Source), nil
		}
	}

	for _, fs := range parsed.Filesystems {
		if strings.TrimSpace(fs.Source) != "" {
			return strings.TrimSpace(fs.Source), nil
		}
	}
	return "", fmt.Errorf("device not mounted on %q", opts.RootPath)
}

func mountHasDiscard(opts Options, device string) bool {
	data, err := opts.ReadFileFn(procMountsPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if fields[0] != device {
			continue
		}
		for _, opt := range strings.Split(fields[3], ",") {
			if opt == discardOption {
				return true
			}
		}
	}
	return false
}

func classifyController(ctx context.Context, opts Options, device string) string {
	base := deviceBaseName(device)
	if tran := lsblkTransport(ctx, opts, base); tran != "" {
		if c := normalizeTransport(tran); c != ControllerUnknown {
			return c
		}
	}
	if c := sysBlockController(opts, base); c != ControllerUnknown {
		return c
	}
	return ControllerUnknown
}

func lsblkTransport(ctx context.Context, opts Options, base string) string {
	out, err := opts.RunFn(ctx, "lsblk", "-dno", "TRAN", filepath.Join("/dev", base))
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(out)))
}

func normalizeTransport(tran string) string {
	switch tran {
	case "sata", "scsi", "sas":
		return ControllerSCSI
	case "ata", "ide":
		return ControllerIDE
	case "virtio":
		return ControllerVirtio
	}
	return ControllerUnknown
}

func sysBlockController(opts Options, base string) string {
	data, err := opts.ReadFileFn(filepath.Join("/sys/block", base, "device", "modalias"))
	if err != nil {
		return ControllerUnknown
	}
	modalias := strings.ToLower(string(data))
	switch {
	case strings.Contains(modalias, "virtio"):
		return ControllerVirtio
	case strings.Contains(modalias, "scsi"):
		return ControllerSCSI
	case strings.Contains(modalias, "ide"), strings.Contains(modalias, "ata"):
		return ControllerIDE
	}
	return ControllerUnknown
}

func discardLimits(ctx context.Context, opts Options, device string) (gran, max int64) {
	base := deviceBaseName(device)
	out, err := opts.RunFn(ctx, "lsblk", "-D", "-b", "-n", "-o", "NAME,DISC-GRAN,DISC-MAX", filepath.Join("/dev", base))
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if strings.TrimPrefix(fields[0], "/dev/") != base && fields[0] != base {
			continue
		}
		gran = parseInt64(fields[1])
		max = parseInt64(fields[2])
		return gran, max
	}
	return 0, 0
}

func composeRootCause(r Report) string {
	if !r.MountDiscard {
		return rootCauseDiscardDisabled
	}
	if r.Controller == ControllerIDE {
		return rootCauseIDEController
	}
	if r.DiscMaxBytes == 0 {
		return rootCauseTrimNotAdvertised
	}
	return rootCauseTrimSupported
}

func hostHeadroomViolation(opts Options) bool {
	if opts.HostHeadroomGB <= 0 || strings.TrimSpace(opts.HostMetricsPath) == "" {
		return false
	}
	data, err := opts.ReadFileFn(opts.HostMetricsPath)
	if err != nil {
		return false
	}
	var m hostMetrics
	if err := json.Unmarshal(data, &m); err != nil {
		return false
	}
	return m.VFreeGB < opts.HostHeadroomGB
}

func referenceDelta(ctx context.Context, opts Options) int64 {
	out, err := opts.RunFn(ctx, "civm-reference-test")
	if err != nil {
		return 0
	}
	return parseInt64(strings.TrimSpace(string(out)))
}

func deviceBaseName(device string) string {
	return filepath.Base(strings.TrimSpace(device))
}

func parseInt64(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func RenderJSON(w io.Writer, r Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func RenderText(w io.Writer, r Report) {
	fmt.Fprintf(w, "Disk-doctor: device=%s controller=%s discard=%v trim_effective=%v\n",
		r.Device, r.Controller, r.MountDiscard, r.TrimEffective)
	fmt.Fprintf(w, "  disc-gran=%d bytes  disc-max=%d bytes\n", r.DiscGranBytes, r.DiscMaxBytes)
	fmt.Fprintf(w, "  root_cause: %s\n", r.RootCause)
	if r.HostHeadroomViolation {
		fmt.Fprintln(w, "  host_headroom_violation: true")
	}
	if r.ReferenceDeltaBytes > 0 {
		fmt.Fprintf(w, "  reference_delta: %d bytes\n", r.ReferenceDeltaBytes)
	}
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}
