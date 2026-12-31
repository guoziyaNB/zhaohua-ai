//go:build linux

package metrics

import (
	"math"
	"testing"
)

func TestLinuxProcParsers(t *testing.T) {
	idle, total, ok := parseProcStatCPU("cpu  100 20 30 800 50 0 0 0 0 0\ncpu0 50 10 15 400 25 0 0 0 0 0\n")
	if !ok || idle != 850 || total != 1000 {
		t.Fatalf("unexpected parseProcStatCPU: idle=%d total=%d ok=%v", idle, total, ok)
	}

	model := parseProcCPUModel("processor\t: 0\nmodel name\t: AMD EPYC 7763 64-Core Processor\n")
	if model != "AMD EPYC 7763 64-Core Processor" {
		t.Fatalf("unexpected cpu model: %q", model)
	}
	armModel := parseProcCPUModel("processor\t: 0\nHardware\t: BCM2711\n")
	if armModel != "BCM2711" {
		t.Fatalf("unexpected arm cpu model fallback: %q", armModel)
	}

	l1, l5, l15 := parseProcLoadAvg("0.42 0.75 1.12 2/345 12345\n")
	if math.Abs(l1-0.42) > 1e-6 || math.Abs(l5-0.75) > 1e-6 || math.Abs(l15-1.12) > 1e-6 {
		t.Fatalf("unexpected loadavg: %v %v %v", l1, l5, l15)
	}

	if up := parseProcUptime("3661.78 14000.12\n"); up != 3661 {
		t.Fatalf("unexpected uptime: %d", up)
	}

	mem := parseProcMeminfoFull("MemTotal: 1000 kB\nMemFree: 200 kB\nMemAvailable: 600 kB\nSwapTotal: 500 kB\nSwapFree: 350 kB\n")
	if mem.TotalBytes != 1000*1024 || mem.AvailableBytes != 600*1024 || mem.UsedBytes != 400*1024 {
		t.Fatalf("unexpected meminfo: %+v", mem)
	}
	if math.Abs(mem.UsedPercent-40.0) > 1e-6 {
		t.Fatalf("expected 40%% used, got %v", mem.UsedPercent)
	}
	if mem.SwapTotalBytes != 500*1024 || mem.SwapUsedBytes != 150*1024 {
		t.Fatalf("unexpected swap: %+v", mem)
	}

	if rss := parseProcSelfRSS("Name:\tmewhubd\nVmRSS:\t   4096 kB\n"); rss != 4096*1024 {
		t.Fatalf("unexpected VmRSS: %d", rss)
	}
}
