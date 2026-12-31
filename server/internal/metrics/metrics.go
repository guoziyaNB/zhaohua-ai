package metrics

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const (
	DefaultSampleInterval  = 5 * time.Second
	DefaultHistoryCap      = 60
	DefaultDirSizeCacheTTL = 30 * time.Second
	maxDirSizeEntries      = 50000
	maxDirSizeDuration     = 500 * time.Millisecond
)

// MetricsSample is one point in the rolling telemetry ring buffer.
type MetricsSample struct {
	TsMs          int64   `json:"ts_ms"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryPercent float64 `json:"memory_percent"`
	DiskPercent   float64 `json:"disk_percent"`
}

// CPUMetrics holds host CPU utilization and load average telemetry.
type CPUMetrics struct {
	UsagePercent float64 `json:"usage_percent"`
	Cores        int     `json:"cores"`
	Model        string  `json:"model"`
	Load1        float64 `json:"load_1"`
	Load5        float64 `json:"load_5"`
	Load15       float64 `json:"load_15"`
}

// MemoryMetrics holds host RAM and swap statistics.
type MemoryMetrics struct {
	TotalBytes     uint64  `json:"total_bytes"`
	UsedBytes      uint64  `json:"used_bytes"`
	AvailableBytes uint64  `json:"available_bytes"`
	FreeBytes      uint64  `json:"free_bytes"`
	UsedPercent    float64 `json:"used_percent"`
	SwapTotalBytes uint64  `json:"swap_total_bytes"`
	SwapUsedBytes  uint64  `json:"swap_used_bytes"`
}

// DiskMetrics holds filesystem capacity for the daemon data directory.
type DiskMetrics struct {
	MountPath    string  `json:"mount_path"`
	DataDir      string  `json:"data_dir"`
	TotalBytes   uint64  `json:"total_bytes"`
	UsedBytes    uint64  `json:"used_bytes"`
	FreeBytes    uint64  `json:"free_bytes"`
	UsedPercent  float64 `json:"used_percent"`
	DataDirBytes uint64  `json:"data_dir_bytes"`
}

// NodeMetricsSnapshot is the full telemetry payload returned by GET /api/v1/node/metrics and RPC node.metrics.
type NodeMetricsSnapshot struct {
	TsMs            int64           `json:"ts_ms"`
	Hostname        string          `json:"hostname"`
	OS              string          `json:"os"`
	Arch            string          `json:"arch"`
	Kernel          string          `json:"kernel"`
	UptimeSec       int64           `json:"uptime_sec"`
	GoVersion       string          `json:"go_version"`
	PackVersion     string          `json:"pack_version"`
	CodexVersion    string          `json:"codex_version"`
	ActiveSessions  int             `json:"active_sessions"`
	RunningTurns    int             `json:"running_turns"`
	ProcessRSSBytes uint64          `json:"process_rss_bytes"`
	Goroutines      int             `json:"goroutines"`
	CPU             CPUMetrics      `json:"cpu"`
	Memory          MemoryMetrics   `json:"memory"`
	Disk            DiskMetrics     `json:"disk"`
	History         []MetricsSample `json:"history"`
}

// Options configures a background metrics Collector.
type Options struct {
	DataDir         string
	PackVersion     string
	CodexVersion    string
	SampleInterval  time.Duration
	DirSizeCacheTTL time.Duration
	HistoryCap      int
}

// Collector samples host CPU, memory, disk, and process metrics periodically into a bounded ring buffer.
type Collector struct {
	dataDir         string
	packVersion     string
	codexVersion    string
	sampleInterval  time.Duration
	dirSizeCacheTTL time.Duration
	historyCap      int
	startedAt       time.Time
	hostname        string

	platform platformState

	sampleMu     sync.Mutex
	mu           sync.Mutex
	latest       NodeMetricsSnapshot
	history      []MetricsSample
	histHead     int
	histCount    int
	dirCacheSize uint64
	dirCacheAt   time.Time
	dirCacheSet  bool

	stopCh    chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// NewCollector starts a background Collector and takes an initial synchronous sample.
func NewCollector(opts Options) *Collector {
	interval := opts.SampleInterval
	if interval <= 0 {
		interval = DefaultSampleInterval
	}
	dirTTL := opts.DirSizeCacheTTL
	if dirTTL <= 0 {
		dirTTL = DefaultDirSizeCacheTTL
	}
	capN := opts.HistoryCap
	if capN <= 0 {
		capN = DefaultHistoryCap
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "mewhub-node"
	}

	c := &Collector{
		dataDir:         opts.DataDir,
		packVersion:     opts.PackVersion,
		codexVersion:    opts.CodexVersion,
		sampleInterval:  interval,
		dirSizeCacheTTL: dirTTL,
		historyCap:      capN,
		startedAt:       time.Now(),
		hostname:        host,
		history:         make([]MetricsSample, capN),
		stopCh:          make(chan struct{}),
	}
	c.sampleOnce()

	c.wg.Add(1)
	go c.runLoop()
	return c
}

func (c *Collector) runLoop() {
	defer c.wg.Done()
	ticker := time.NewTicker(c.sampleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.sampleOnce()
		}
	}
}

// Close stops the background sampling goroutine and waits for it to exit cleanly.
func (c *Collector) Close() {
	c.closeOnce.Do(func() {
		close(c.stopCh)
	})
	c.wg.Wait()
}

// SampleNow forces an immediate telemetry sample and appends it to the history ring buffer.
func (c *Collector) SampleNow() {
	c.sampleOnce()
}

// InvalidateDirSizeCache forces the next sample to re-measure data_dir_bytes.
func (c *Collector) InvalidateDirSizeCache() {
	c.mu.Lock()
	c.dirCacheSet = false
	c.mu.Unlock()
}

// Snapshot returns the latest collected metrics snapshot enriched with live session/turn/goroutine counts.
func (c *Collector) Snapshot(activeSessions, runningTurns int) NodeMetricsSnapshot {
	c.mu.Lock()
	snap := c.latest
	hist := make([]MetricsSample, c.histCount)
	if c.histCount > 0 {
		start := (c.histHead - c.histCount + c.historyCap) % c.historyCap
		for i := 0; i < c.histCount; i++ {
			hist[i] = c.history[(start+i)%c.historyCap]
		}
	}
	c.mu.Unlock()

	snap.ActiveSessions = activeSessions
	snap.RunningTurns = runningTurns
	snap.Goroutines = runtime.NumGoroutine()
	snap.History = hist
	return snap
}

func (c *Collector) sampleOnce() {
	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()

	now := time.Now()
	snap := c.collectPlatform(now)
	snap.TsMs = now.UnixMilli()
	snap.Hostname = c.hostname
	snap.OS = runtime.GOOS
	snap.Arch = runtime.GOARCH
	snap.GoVersion = runtime.Version()
	snap.PackVersion = c.packVersion
	snap.CodexVersion = c.codexVersion
	snap.Goroutines = runtime.NumGoroutine()
	snap.Disk.DataDir = c.dataDir
	snap.Disk.DataDirBytes = c.cachedDirSize(now)

	snap.CPU.UsagePercent = clampPercent(snap.CPU.UsagePercent)
	snap.Memory.UsedPercent = clampPercent(snap.Memory.UsedPercent)
	snap.Disk.UsedPercent = clampPercent(snap.Disk.UsedPercent)
	if snap.CPU.Cores <= 0 {
		snap.CPU.Cores = runtime.NumCPU()
	}

	sample := MetricsSample{
		TsMs:          snap.TsMs,
		CPUPercent:    snap.CPU.UsagePercent,
		MemoryPercent: snap.Memory.UsedPercent,
		DiskPercent:   snap.Disk.UsedPercent,
	}

	c.mu.Lock()
	c.latest = snap
	c.history[c.histHead] = sample
	c.histHead = (c.histHead + 1) % c.historyCap
	if c.histCount < c.historyCap {
		c.histCount++
	}
	c.mu.Unlock()
}

func (c *Collector) cachedDirSize(now time.Time) uint64 {
	if c.dataDir == "" {
		return 0
	}
	c.mu.Lock()
	if c.dirCacheSet && now.Sub(c.dirCacheAt) < c.dirSizeCacheTTL {
		val := c.dirCacheSize
		c.mu.Unlock()
		return val
	}
	c.mu.Unlock()

	size := boundedDirSize(c.dataDir, maxDirSizeEntries, maxDirSizeDuration)

	c.mu.Lock()
	c.dirCacheSize = size
	c.dirCacheAt = now
	c.dirCacheSet = true
	c.mu.Unlock()
	return size
}

func boundedDirSize(root string, maxEntries int, maxDuration time.Duration) uint64 {
	if root == "" {
		return 0
	}
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return 0
	}
	deadline := time.Now().Add(maxDuration)
	entries := 0
	var total uint64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		entries++
		if entries > maxEntries || (entries&127 == 0 && time.Now().After(deadline)) {
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.Size() > 0 {
			total += uint64(info.Size())
		}
		return nil
	})
	return total
}

func resolveStatPath(dir string) string {
	cur := filepath.Clean(dir)
	if cur == "" || cur == "." {
		if wd, err := os.Getwd(); err == nil {
			cur = wd
		} else {
			return "/"
		}
	}
	for {
		if _, err := os.Stat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "/"
		}
		cur = parent
	}
}

func clampPercent(v float64) float64 {
	if v < 0 || v != v { // also guards NaN
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
