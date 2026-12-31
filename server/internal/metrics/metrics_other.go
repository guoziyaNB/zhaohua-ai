//go:build !linux && !darwin

package metrics

import (
	"runtime"
	"time"
)

type platformState struct{}

func (c *Collector) collectPlatform(now time.Time) NodeMetricsSnapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	var memUsedPct float64
	if ms.Sys > 0 {
		memUsedPct = clampPercent(float64(ms.Alloc) / float64(ms.Sys) * 100.0)
	}
	avail := uint64(0)
	if ms.Sys >= ms.Alloc {
		avail = ms.Sys - ms.Alloc
	}

	return NodeMetricsSnapshot{
		Kernel:          runtime.GOOS,
		UptimeSec:       int64(now.Sub(c.startedAt).Seconds()),
		ProcessRSSBytes: ms.Sys,
		CPU: CPUMetrics{
			Cores: runtime.NumCPU(),
			Model: runtime.GOARCH,
		},
		Memory: MemoryMetrics{
			TotalBytes:     ms.Sys,
			UsedBytes:      ms.Alloc,
			AvailableBytes: avail,
			FreeBytes:      avail,
			UsedPercent:    memUsedPct,
		},
		Disk: DiskMetrics{
			MountPath: "/",
		},
	}
}
