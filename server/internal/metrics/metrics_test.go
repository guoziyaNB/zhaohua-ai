package metrics

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestCollectorSnapshotRingBufferAndClose(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "a.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	sub := filepath.Join(dataDir, "sub")
	_ = os.MkdirAll(sub, 0o755)
	_ = os.WriteFile(filepath.Join(sub, "b.bin"), make([]byte, 1024), 0o644)

	// Symlink pointing to an external file must not inflate data_dir_bytes.
	extDir := t.TempDir()
	extFile := filepath.Join(extDir, "huge.bin")
	_ = os.WriteFile(extFile, make([]byte, 64*1024), 0o644)
	_ = os.Symlink(extFile, filepath.Join(dataDir, "link.bin"))

	baseGoroutines := runtime.NumGoroutine()
	c := NewCollector(Options{
		DataDir:         dataDir,
		PackVersion:     "2.2.0",
		CodexVersion:    "0.180.0",
		SampleInterval:  20 * time.Millisecond,
		DirSizeCacheTTL: 5 * time.Second,
		HistoryCap:      3,
	})
	snap := c.Snapshot(4, 2)
	if snap.TsMs <= 0 {
		t.Fatalf("expected positive ts_ms, got %d", snap.TsMs)
	}
	if snap.PackVersion != "2.2.0" || snap.CodexVersion != "0.180.0" {
		t.Fatalf("unexpected versions: pack=%q codex=%q", snap.PackVersion, snap.CodexVersion)
	}
	if snap.ActiveSessions != 4 || snap.RunningTurns != 2 {
		t.Fatalf("unexpected live counts: sessions=%d turns=%d", snap.ActiveSessions, snap.RunningTurns)
	}
	if snap.CPU.Cores <= 0 {
		t.Fatalf("expected positive CPU cores, got %d", snap.CPU.Cores)
	}
	if snap.Goroutines <= 0 {
		t.Fatalf("expected positive goroutines, got %d", snap.Goroutines)
	}
	if snap.Disk.DataDir != dataDir || snap.Disk.DataDirBytes != 3072 {
		t.Fatalf("expected data_dir_bytes=3072 (excluding symlink), got %d (dir=%q)", snap.Disk.DataDirBytes, snap.Disk.DataDir)
	}
	if snap.OS != runtime.GOOS || snap.Arch != runtime.GOARCH {
		t.Fatalf("unexpected os/arch: %s/%s", snap.OS, snap.Arch)
	}
	if snap.Memory.TotalBytes == 0 && runtime.GOOS == "linux" {
		t.Fatalf("expected non-zero memory total on linux")
	}
	if snap.Disk.TotalBytes == 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		t.Fatalf("expected non-zero disk total on unix")
	}
	if len(snap.History) < 1 {
		t.Fatalf("expected initial sample in history")
	}

	// Verify ring buffer wraps cleanly at HistoryCap=3 and stays chronological.
	for i := 0; i < 5; i++ {
		time.Sleep(2 * time.Millisecond)
		c.SampleNow()
	}
	snap2 := c.Snapshot(1, 0)
	if len(snap2.History) != 3 {
		t.Fatalf("expected history capped at 3, got %d", len(snap2.History))
	}
	if snap2.History[0].TsMs > snap2.History[1].TsMs || snap2.History[1].TsMs > snap2.History[2].TsMs {
		t.Fatalf("history not in chronological order: %+v", snap2.History)
	}

	// Verify dir size cache prevents immediate re-walk until invalidated.
	_ = os.WriteFile(filepath.Join(dataDir, "c.bin"), make([]byte, 4096), 0o644)
	c.SampleNow()
	if got := c.Snapshot(0, 0).Disk.DataDirBytes; got != 3072 {
		t.Fatalf("expected cached data_dir_bytes=3072, got %d", got)
	}
	c.InvalidateDirSizeCache()
	c.SampleNow()
	if got := c.Snapshot(0, 0).Disk.DataDirBytes; got != 7168 {
		t.Fatalf("expected refreshed data_dir_bytes=7168, got %d", got)
	}

	// Close is idempotent and stops background goroutine cleanly.
	c.Close()
	c.Close()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseGoroutines+1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutine leak suspected after Close(): before=%d after=%d", baseGoroutines, runtime.NumGoroutine())
}

func TestClampPercent(t *testing.T) {
	if clampPercent(-5) != 0 {
		t.Fatalf("expected -5 clamped to 0")
	}
	if clampPercent(120.5) != 100 {
		t.Fatalf("expected 120.5 clamped to 100")
	}
	var nan float64
	nan = nan / nan
	if clampPercent(nan) != 0 {
		t.Fatalf("expected NaN clamped to 0")
	}
}
