package updater

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestV232ClientsStagedProgressAndStatusChangedCallback(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()

	tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.3.2","pack_serial":2300002,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "v232-bin",
	})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(tarBytes)
	}))
	defer ts.Close()

	var mu sync.Mutex
	var events []ProgressEvent
	var statusChanges []PackStatus

	mgr := NewManager(home, "2.3.1", "0.180.0", "stable", "", func(ev ProgressEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}, nil)
	mgr.SetOnStatusChanged(func(st PackStatus) {
		mu.Lock()
		statusChanges = append(statusChanges, st)
		mu.Unlock()
	})

	if mgr.httpClient.Timeout != 30*time.Second {
		t.Fatalf("expected manifest httpClient timeout 30s, got %v", mgr.httpClient.Timeout)
	}
	if mgr.downloadClient == nil || mgr.downloadClient.Timeout != 0 {
		t.Fatalf("expected downloadClient Timeout=0, got %+v", mgr.downloadClient)
	}
	if tr, ok := mgr.downloadClient.Transport.(*http.Transport); !ok || tr.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("expected downloadClient ResponseHeaderTimeout=30s, got %T %+v", mgr.downloadClient.Transport, mgr.downloadClient.Transport)
	}

	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.3.2",
		PackSerial:      2300002,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(24 * time.Hour).Format(time.RFC3339),
		CodexVersion:    "0.180.0",
		Compat:          PackCompat{MinAppVersion: "2.3.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]PackArtifact{
			currentPlatformKey(): {URL: ts.URL + "/workpack.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
		},
	}

	if err := mgr.ApplyFromManifest(context.Background(), manifest, "", ""); err != nil {
		t.Fatalf("ApplyFromManifest: %v", err)
	}

	mu.Lock()
	var sawStaged, sawCompleted bool
	for _, ev := range events {
		if ev.Stage == "staged" && ev.Progress == 0.95 && ev.Version == "2.3.2" {
			sawStaged = true
		}
		if ev.Stage == "completed" {
			sawCompleted = true
		}
	}
	mu.Unlock()
	if !sawStaged || sawCompleted {
		t.Fatalf("expected staged/0.95 and no premature completed event, got %+v", events)
	}

	// Simulate watchdog confirming the tentative release on disk.
	statePath := filepath.Join(home, "state", updaterStateFileName)
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read updater-state.json: %v", err)
	}
	var disk persistedUpdaterState
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal updater-state.json: %v", err)
	}
	disk.Tentative = false
	disk.State = "confirmed"
	disk.LastError = ""
	updated, _ := json.MarshalIndent(disk, "", "  ")
	if err := os.WriteFile(statePath, updated, 0o600); err != nil {
		t.Fatalf("write updater-state.json: %v", err)
	}

	st := mgr.Status()
	if st.Tentative || st.State != "confirmed" {
		t.Fatalf("expected reconciled confirmed status, got %+v", st)
	}
	// Second Status() call must NOT emit a duplicate callback.
	_ = mgr.Status()

	mu.Lock()
	count := len(statusChanges)
	var first PackStatus
	if count > 0 {
		first = statusChanges[0]
	}
	mu.Unlock()
	if count != 1 || first.Tentative || first.State != "confirmed" {
		t.Fatalf("expected exactly 1 confirmed status change callback, got %d (%+v)", count, statusChanges)
	}
}
