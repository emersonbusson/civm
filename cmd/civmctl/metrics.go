package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/emersonbusson/civm/internal/capacity"
	"github.com/emersonbusson/civm/internal/civm"
	"github.com/emersonbusson/civm/internal/memwatchdog"
	"github.com/emersonbusson/civm/internal/metrics"
)

const defaultMetricsPath = "/var/lib/node_exporter/textfile_collector/civm.prom"

func runMetrics(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: civmctl metrics dump [--out=path]")
		return exitUsage
	}
	if args[0] == "dump" {
		return runMetricsDump(args[1:])
	}
	fmt.Fprintf(os.Stderr, "metrics: unknown subcommand %q\n", args[0])
	return exitUsage
}

func runMetricsDump(args []string) int {
	fs := flag.NewFlagSet("metrics dump", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("out", defaultMetricsPath, "Prometheus textfile path")
	stdout := fs.Bool("stdout", false, "write to stdout instead of a file")
	timeoutSec := fs.Int("timeout", civm.DefaultHealthTimeoutSeconds, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(os.Stderr, "invalid metrics dump arguments:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()

	r := capacity.Check(ctx, capacity.DefaultOptions())
	mem := memwatchdog.Check(ctx, memwatchdog.DefaultOptions())
	samples := buildSamples(r, mem)
	if *stdout {
		if err := metrics.Render(os.Stdout, samples); err != nil {
			fmt.Fprintln(os.Stderr, "cannot render metrics:", err)
			return 2
		}
		return 0
	}
	if err := metrics.WriteTextfile(*out, samples); err != nil {
		fmt.Fprintln(os.Stderr, "cannot write metrics:", err)
		return 1
	}
	return 0
}

func buildSamples(r capacity.Report, mem memwatchdog.Result) []metrics.Metric {
	accepting := 0.0
	if r.AcceptingJobs {
		accepting = 1
	}
	queueStalled := 0.0
	if r.QueueStalled {
		queueStalled = 1
	}
	return []metrics.Metric{
		{Name: "civm_disk_used_pct", Help: "Disk usage percentage at the monitored path", Type: metrics.TypeGauge, Value: float64(r.DiskUsedPct)},
		{Name: "civm_disk_free_gb", Help: "Free disk space in GB", Type: metrics.TypeGauge, Value: float64(r.DiskFreeGB)},
		{Name: "civm_disk_total_gb", Help: "Total disk space in GB", Type: metrics.TypeGauge, Value: float64(r.DiskTotalGB)},
		{Name: "civm_runner_services_active", Help: "Number of actions.runner.* services", Type: metrics.TypeGauge, Value: float64(r.RunnerServices)},
		{Name: "civm_runner_workers_active", Help: "Number of active Runner.Worker processes", Type: metrics.TypeGauge, Value: float64(r.RunnerWorkers)},
		{Name: "civm_runner_queue_stalled", Help: "1 if the watchdog detects a stalled queue, otherwise 0", Type: metrics.TypeGauge, Value: queueStalled},
		{Name: "civm_accepting_jobs", Help: "1 if the runner accepts jobs based on disk usage, otherwise 0", Type: metrics.TypeGauge, Value: accepting},

		{Name: "civm_mem_total_mb", Help: "Total RAM in MB", Type: metrics.TypeGauge, Value: float64(mem.Mem.MemTotalMB)},
		{Name: "civm_mem_available_mb", Help: "Available RAM in MB including reclaimable memory", Type: metrics.TypeGauge, Value: float64(mem.Mem.MemAvailableMB)},
		{Name: "civm_mem_available_pct", Help: "Percentage of available RAM", Type: metrics.TypeGauge, Value: float64(mem.Mem.AvailPct)},
		{Name: "civm_swap_used_mb", Help: "Swap usage in MB", Type: metrics.TypeGauge, Value: float64(mem.Mem.SwapUsedMB)},
		{Name: "civm_mem_pressure", Help: "Memory pressure (0 healthy, 1 warning, 2 critical)", Type: metrics.TypeGauge, Value: float64(mem.Decision.ExitCode())},
	}
}
