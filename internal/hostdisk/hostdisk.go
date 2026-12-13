package hostdisk

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
)

const (
	levelOK   = "ok"
	levelWarn = "warn"
	levelCrit = "crit"

	deliveryFailed = "failed"

	reasonFileAbsent     = "host metrics file absent; delivery not yet observed on guest"
	reasonStale          = "host metrics stale; freshness not guaranteed"
	reasonDeliveryFailed = "host metrics delivery failed; host-only snapshot, guest values unavailable"
	reasonReadFailed     = "host metrics read failed"
	reasonParseFailed    = "host metrics parse failed"
	reasonTimestampParse = "host metrics timestamp not RFC3339"
	reasonMissingTime    = "host metrics missing timestamp"
)

type Metrics struct {
	VFreeGB int64 `json:"v_free_gb"`

	VSizeGB int64 `json:"v_size_gb"`

	VHDXFileSizeGB int64 `json:"vhdx_file_size_gb"`

	VHDXMinSizeGB int64 `json:"vhdx_min_size_gb"`

	VHDXMaxSizeGB int64 `json:"vhdx_max_size_gb"`

	VHDXBlockSizeBytes int64 `json:"vhdx_block_size_bytes,omitempty"`

	GuestFreeGB int64 `json:"guest_free_gb"`

	GapGB int64 `json:"gap_gb"`

	Timestamp string `json:"timestamp"`

	DeliveryStatus string `json:"delivery_status,omitempty"`
}

type Report struct {
	Metrics

	Stale bool `json:"stale"`

	Level string `json:"level"`

	FreeHeadroomViolation bool `json:"free_headroom_violation"`

	AllocationHeadroomViolation bool `json:"allocation_headroom_violation"`

	Reason string `json:"reason,omitempty"`
}

type Options struct {
	Path       string
	MaxAge     time.Duration
	WarnFreeGB int64
	CritFreeGB int64
	HeadroomGB int64
	ReadFileFn func(path string) ([]byte, error)
	NowFn      func() time.Time
}

func DefaultOptions() Options {
	return Options{
		Path:       civm.DefaultHostMetricsPath,
		MaxAge:     time.Duration(civm.DefaultHostMetricsMaxAgeMinutes) * time.Minute,
		WarnFreeGB: civm.DefaultHostVolumeWarnFreeGB,
		CritFreeGB: civm.DefaultHostVolumeCritFreeGB,
		HeadroomGB: civm.DefaultHostVolumeHeadroomGB,
		ReadFileFn: os.ReadFile,
		NowFn:      time.Now,
	}
}

func applyDefaults(opts *Options) {
	if opts.Path == "" {
		opts.Path = civm.DefaultHostMetricsPath
	}
	if opts.MaxAge <= 0 {
		opts.MaxAge = time.Duration(civm.DefaultHostMetricsMaxAgeMinutes) * time.Minute
	}
	if opts.WarnFreeGB == 0 {
		opts.WarnFreeGB = civm.DefaultHostVolumeWarnFreeGB
	}
	if opts.CritFreeGB == 0 {
		opts.CritFreeGB = civm.DefaultHostVolumeCritFreeGB
	}
	if opts.HeadroomGB == 0 {
		opts.HeadroomGB = civm.DefaultHostVolumeHeadroomGB
	}
	if opts.ReadFileFn == nil {
		opts.ReadFileFn = os.ReadFile
	}
	if opts.NowFn == nil {
		opts.NowFn = time.Now
	}
}

func Check(opts Options) (Report, error) {
	applyDefaults(&opts)

	data, err := opts.ReadFileFn(opts.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return staleReport(Metrics{}, reasonFileAbsent), nil
		}
		return staleReport(Metrics{}, reasonReadFailed), fmt.Errorf("read host metrics %q: %w", opts.Path, err)
	}

	var m Metrics
	if err := json.Unmarshal(data, &m); err != nil {
		return staleReport(Metrics{}, reasonParseFailed), fmt.Errorf("parse host metrics %q: %w", opts.Path, err)
	}

	r := Report{Metrics: m}
	r.FreeHeadroomViolation = m.VFreeGB < opts.HeadroomGB
	r.AllocationHeadroomViolation = m.VSizeGB-m.VHDXMaxSizeGB < opts.HeadroomGB

	stale, staleReason := evaluateFreshness(m, opts)
	r.Stale = stale

	switch {
	case stale:
		r.Level = levelCrit
		r.Reason = staleReason
	case m.DeliveryStatus == deliveryFailed:
		r.Level = levelCrit
		r.Reason = reasonDeliveryFailed
	default:
		r.Level = levelByFree(m.VFreeGB, opts)
		switch r.Level {
		case levelCrit:
			r.Reason = fmt.Sprintf("v_free_gb=%d below crit floor %dGB", m.VFreeGB, opts.CritFreeGB)
		case levelWarn:
			r.Reason = fmt.Sprintf("v_free_gb=%d below warn floor %dGB", m.VFreeGB, opts.WarnFreeGB)
		}
	}
	return r, nil
}

func evaluateFreshness(m Metrics, opts Options) (bool, string) {
	if m.Timestamp == "" {
		return true, reasonMissingTime
	}
	ts, err := time.Parse(time.RFC3339, m.Timestamp)
	if err != nil {
		return true, reasonTimestampParse
	}
	if opts.NowFn().Sub(ts) > opts.MaxAge {
		return true, reasonStale
	}
	return false, ""
}

func levelByFree(freeGB int64, opts Options) string {
	switch {
	case freeGB <= opts.CritFreeGB:
		return levelCrit
	case freeGB <= opts.WarnFreeGB:
		return levelWarn
	default:
		return levelOK
	}
}

func staleReport(m Metrics, reason string) Report {
	return Report{Metrics: m, Stale: true, Level: levelCrit, Reason: reason}
}

func (r Report) WantsCleanup() bool {
	return r.Level == levelWarn || r.Level == levelCrit
}

func (r Report) Blocks() bool {
	return r.Level == levelCrit && !r.Stale
}

func RenderJSON(w io.Writer, r Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func RenderText(w io.Writer, r Report) {
	fmt.Fprintf(w, "Host disk: level=%s stale=%t v_free=%dGB/%dGB vhdx_file=%dGB vhdx_max=%dGB guest_free=%dGB gap=%dGB\n",
		r.Level, r.Stale, r.VFreeGB, r.VSizeGB, r.VHDXFileSizeGB, r.VHDXMaxSizeGB, r.GuestFreeGB, r.GapGB)
	if r.VHDXBlockSizeBytes > 0 {
		fmt.Fprintf(w, "VHDXBlockSizeBytes: %d\n", r.VHDXBlockSizeBytes)
	}
	if r.FreeHeadroomViolation {
		fmt.Fprintln(w, "FreeHeadroomViolation: v_free below Optimize-VHD scratch headroom")
	}
	if r.AllocationHeadroomViolation {
		fmt.Fprintln(w, "AllocationHeadroomViolation: V: cannot absorb VHDX growth to configured max")
	}
	if r.Reason != "" {
		fmt.Fprintf(w, "Reason: %s\n", r.Reason)
	}
}
