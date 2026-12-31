//go:build linux

package metrics

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type platformState struct {
	mu          sync.Mutex
	hasPrevCPU  bool
	prevCPUIdle uint64
	prevCPUTot  uint64
	cpuModel    string
	kernel      string
	staticInit  bool
}

func (c *Collector) collectPlatform(_ time.Time) NodeMetricsSnapshot {
	c.platform.mu.Lock()
	if !c.platform.staticInit {
		c.platform.staticInit = true
		if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			c.platform.cpuModel = parseProcCPUModel(string(raw))
		}
		if raw, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
			c.platform.kernel = strings.TrimSpace(string(raw))
		}
	}
	cpuModel := c.platform.cpuModel
	kernel := c.platform.kernel
	c.platform.mu.Unlock()

	var snap NodeMetricsSnapshot
	snap.Kernel = kernel
	snap.CPU.Cores = runtime.NumCPU()
	snap.CPU.Model = cpuModel

	if raw, err := os.ReadFile("/proc/stat"); err == nil {
		if idle, total, ok := parseProcStatCPU(string(raw)); ok {
			c.platform.mu.Lock()
			if c.platform.hasPrevCPU && total > c.platform.prevCPUTot {
				dTotal := total - c.platform.prevCPUTot
				dIdle := uint64(0)
				if idle >= c.platform.prevCPUIdle {
					dIdle = idle - c.platform.prevCPUIdle
				}
				if dIdle > dTotal {
					dIdle = dTotal
				}
				snap.CPU.UsagePercent = (1.0 - float64(dIdle)/float64(dTotal)) * 100.0
			}
			c.platform.prevCPUIdle = idle
			c.platform.prevCPUTot = total
			c.platform.hasPrevCPU = true
			c.platform.mu.Unlock()
		}
	}

	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15 = parseProcLoadAvg(string(raw))
	}

	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		snap.UptimeSec = parseProcUptime(string(raw))
	}

	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		snap.Memory = parseProcMeminfoFull(string(raw))
	}

	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		snap.ProcessRSSBytes = parseProcSelfRSS(string(raw))
	}
	if snap.ProcessRSSBytes == 0 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		snap.ProcessRSSBytes = ms.Sys
	}

	statPath := resolveStatPath(c.dataDir)
	snap.Disk = collectDiskStatfs(statPath)
	return snap
}

func parseProcStatCPU(content string) (idle, total uint64, ok bool) {
	for _, line := range strings.Split(content, "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return 0, 0, false
		}
		var vals []uint64
		for _, f := range fields[1:] {
			v, err := strconv.ParseUint(f, 10, 64)
			if err != nil {
				break
			}
			vals = append(vals, v)
			total += v
		}
		if len(vals) < 4 {
			return 0, 0, false
		}
		idle = vals[3]
		if len(vals) >= 5 {
			idle += vals[4] // iowait
		}
		return idle, total, true
	}
	return 0, 0, false
}

func parseProcCPUModel(content string) string {
	var hardware, cpuModel, processor string
	for _, line := range strings.Split(content, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch key {
		case "model name":
			return val
		case "hardware":
			if hardware == "" {
				hardware = val
			}
		case "cpu model":
			if cpuModel == "" {
				cpuModel = val
			}
		case "processor":
			if processor == "" {
				if _, err := strconv.Atoi(val); err != nil {
					processor = val
				}
			}
		}
	}
	if hardware != "" {
		return hardware
	}
	if cpuModel != "" {
		return cpuModel
	}
	return processor
}

func parseProcLoadAvg(content string) (l1, l5, l15 float64) {
	fields := strings.Fields(content)
	if len(fields) >= 1 {
		l1, _ = strconv.ParseFloat(fields[0], 64)
	}
	if len(fields) >= 2 {
		l5, _ = strconv.ParseFloat(fields[1], 64)
	}
	if len(fields) >= 3 {
		l15, _ = strconv.ParseFloat(fields[2], 64)
	}
	return l1, l5, l15
}

func parseProcUptime(content string) int64 {
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return 0
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || sec < 0 {
		return 0
	}
	return int64(sec)
}

func parseProcMeminfoFull(content string) MemoryMetrics {
	vals := make(map[string]uint64, 16)
	for _, line := range strings.Split(content, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		unit := "kb"
		if len(fields) >= 2 {
			unit = strings.ToLower(fields[1])
		}
		switch unit {
		case "b":
		case "mb", "mib":
			v *= 1024 * 1024
		case "gb", "gib":
			v *= 1024 * 1024 * 1024
		default:
			v *= 1024
		}
		vals[strings.TrimSpace(k)] = v
	}

	var m MemoryMetrics
	m.TotalBytes = vals["MemTotal"]
	m.FreeBytes = vals["MemFree"]
	if avail, ok := vals["MemAvailable"]; ok {
		m.AvailableBytes = avail
	} else {
		m.AvailableBytes = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
		if m.AvailableBytes > m.TotalBytes {
			m.AvailableBytes = m.TotalBytes
		}
	}
	if m.TotalBytes >= m.AvailableBytes {
		m.UsedBytes = m.TotalBytes - m.AvailableBytes
	}
	if m.TotalBytes > 0 {
		m.UsedPercent = clampPercent(float64(m.UsedBytes) / float64(m.TotalBytes) * 100.0)
	}
	m.SwapTotalBytes = vals["SwapTotal"]
	swapFree := vals["SwapFree"]
	if m.SwapTotalBytes >= swapFree {
		m.SwapUsedBytes = m.SwapTotalBytes - swapFree
	}
	return m
}

func parseProcSelfRSS(content string) uint64 {
	for _, line := range strings.Split(content, "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		if len(fields) >= 3 && strings.EqualFold(fields[2], "B") {
			return v
		}
		return v * 1024
	}
	return 0
}

func collectDiskStatfs(statPath string) DiskMetrics {
	var d DiskMetrics
	d.MountPath = findMountPoint(statPath)
	var st syscall.Statfs_t
	if err := syscall.Statfs(statPath, &st); err != nil || st.Bsize <= 0 {
		return d
	}
	bsize := uint64(st.Bsize)
	d.TotalBytes = st.Blocks * bsize
	d.FreeBytes = st.Bavail * bsize
	if st.Blocks >= st.Bfree {
		d.UsedBytes = (st.Blocks - st.Bfree) * bsize
	}
	if d.TotalBytes > 0 {
		d.UsedPercent = clampPercent(float64(d.UsedBytes) / float64(d.TotalBytes) * 100.0)
	}
	return d
}

func findMountPoint(target string) string {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return "/"
	}
	best := "/"
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		mp := strings.ReplaceAll(fields[1], `\040`, " ")
		if mp == "/" || target == mp || strings.HasPrefix(target, mp+"/") {
			if len(mp) > len(best) {
				best = mp
			}
		}
	}
	return best
}
