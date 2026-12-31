//go:build darwin

package metrics

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	darwinBootSecRe  = regexp.MustCompile(`sec\s*=\s*(\d+)`)
	darwinPageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)
)

type platformState struct {
	mu         sync.Mutex
	staticInit bool
	cores      int
	memTotal   uint64
	cpuModel   string
	kernel     string
	bootSec    int64
}

func runShortCmd(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (c *Collector) collectPlatform(now time.Time) NodeMetricsSnapshot {
	c.platform.mu.Lock()
	if !c.platform.staticInit {
		c.platform.staticInit = true
		if s := runShortCmd(1500*time.Millisecond, "sysctl", "-n", "hw.ncpu"); s != "" {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				c.platform.cores = n
			}
		}
		if s := runShortCmd(1500*time.Millisecond, "sysctl", "-n", "hw.memsize"); s != "" {
			if n, err := strconv.ParseUint(s, 10, 64); err == nil {
				c.platform.memTotal = n
			}
		}
		c.platform.cpuModel = runShortCmd(1500*time.Millisecond, "sysctl", "-n", "machdep.cpu.brand_string")
		if c.platform.cpuModel == "" {
			c.platform.cpuModel = runShortCmd(1500*time.Millisecond, "sysctl", "-n", "hw.model")
		}
		c.platform.kernel = runShortCmd(1500*time.Millisecond, "sysctl", "-n", "kern.osrelease")
		if bt := runShortCmd(1500*time.Millisecond, "sysctl", "-n", "kern.boottime"); bt != "" {
			if m := darwinBootSecRe.FindStringSubmatch(bt); len(m) == 2 {
				c.platform.bootSec, _ = strconv.ParseInt(m[1], 10, 64)
			}
		}
	}
	cores := c.platform.cores
	memTotal := c.platform.memTotal
	cpuModel := c.platform.cpuModel
	kernel := c.platform.kernel
	bootSec := c.platform.bootSec
	c.platform.mu.Unlock()

	if cores <= 0 {
		cores = runtime.NumCPU()
	}

	var snap NodeMetricsSnapshot
	snap.Kernel = kernel
	snap.CPU.Cores = cores
	snap.CPU.Model = cpuModel
	if bootSec > 0 && now.Unix() >= bootSec {
		snap.UptimeSec = now.Unix() - bootSec
	}

	if la := runShortCmd(1500*time.Millisecond, "sysctl", "-n", "vm.loadavg"); la != "" {
		cleaned := strings.Trim(la, "{} \t\r\n")
		fields := strings.Fields(cleaned)
		if len(fields) >= 1 {
			snap.CPU.Load1, _ = strconv.ParseFloat(fields[0], 64)
		}
		if len(fields) >= 2 {
			snap.CPU.Load5, _ = strconv.ParseFloat(fields[1], 64)
		}
		if len(fields) >= 3 {
			snap.CPU.Load15, _ = strconv.ParseFloat(fields[2], 64)
		}
	}

	if psCPU := runShortCmd(1500*time.Millisecond, "ps", "-A", "-o", "%cpu="); psCPU != "" {
		var sum float64
		var parsed bool
		for _, line := range strings.Split(psCPU, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if v, err := strconv.ParseFloat(line, 64); err == nil {
				sum += v
				parsed = true
			}
		}
		if parsed && cores > 0 {
			snap.CPU.UsagePercent = clampPercent(sum / float64(cores))
		}
	} else if cores > 0 && snap.CPU.Load1 > 0 {
		snap.CPU.UsagePercent = clampPercent(snap.CPU.Load1 / float64(cores) * 100.0)
	}

	snap.Memory = collectDarwinMemory(memTotal)

	if rss := runShortCmd(1500*time.Millisecond, "ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())); rss != "" {
		if kb, err := strconv.ParseUint(strings.TrimSpace(rss), 10, 64); err == nil {
			snap.ProcessRSSBytes = kb * 1024
		}
	}
	if snap.ProcessRSSBytes == 0 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		snap.ProcessRSSBytes = ms.Sys
	}

	statPath := resolveStatPath(c.dataDir)
	snap.Disk = collectDarwinDisk(statPath)
	return snap
}

func collectDarwinMemory(totalBytes uint64) MemoryMetrics {
	m := MemoryMetrics{TotalBytes: totalBytes}
	out := runShortCmd(1500*time.Millisecond, "vm_stat")
	if out != "" {
		pageSize := uint64(4096)
		if match := darwinPageSizeRe.FindStringSubmatch(out); len(match) == 2 {
			if ps, err := strconv.ParseUint(match[1], 10, 64); err == nil && ps > 0 {
				pageSize = ps
			}
		}
		var freePages, activePages, inactivePages, speculativePages, wiredPages, compressedPages uint64
		for _, line := range strings.Split(out, "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			vStr := strings.TrimRight(strings.TrimSpace(v), ".")
			n, err := strconv.ParseUint(vStr, 10, 64)
			if err != nil {
				continue
			}
			switch strings.TrimSpace(k) {
			case "Pages free":
				freePages = n
			case "Pages active":
				activePages = n
			case "Pages inactive":
				inactivePages = n
			case "Pages speculative":
				speculativePages = n
			case "Pages wired down":
				wiredPages = n
			case "Pages occupied by compressor":
				compressedPages = n
			}
		}
		m.FreeBytes = freePages * pageSize
		m.AvailableBytes = (freePages + inactivePages + speculativePages) * pageSize
		m.UsedBytes = (activePages + wiredPages + compressedPages) * pageSize
		if m.TotalBytes == 0 {
			m.TotalBytes = m.UsedBytes + m.AvailableBytes
		}
		if m.AvailableBytes > m.TotalBytes && m.TotalBytes > 0 {
			m.AvailableBytes = m.TotalBytes
		}
	}

	if m.TotalBytes == 0 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		m.TotalBytes = ms.Sys
		m.UsedBytes = ms.Alloc
		if m.TotalBytes >= m.UsedBytes {
			m.AvailableBytes = m.TotalBytes - m.UsedBytes
			m.FreeBytes = m.AvailableBytes
		}
	}
	if m.TotalBytes > 0 {
		m.UsedPercent = clampPercent(float64(m.UsedBytes) / float64(m.TotalBytes) * 100.0)
	}
	return m
}

func collectDarwinDisk(statPath string) DiskMetrics {
	d := DiskMetrics{MountPath: "/"}
	if dfOut := runShortCmd(1500*time.Millisecond, "df", "-P", statPath); dfOut != "" {
		lines := strings.Split(dfOut, "\n")
		if len(lines) >= 2 {
			fields := strings.Fields(lines[1])
			if len(fields) >= 6 {
				d.MountPath = fields[5]
			}
		}
	}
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
