package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/auth"
	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
	"github.com/mizaawa/mewhub/server/internal/updater"
)

func setupUpdaterTestServer(t *testing.T, upd *updater.Manager) (*httptest.Server, *Server, *protocol.Store, config.Paths, func(method, target string, body []byte) *http.Response) {
	t.Helper()
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "mewhub")
	paths := config.ResolvePathsWithEnv(homeDir, "linux", 1000)
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.NodeName = "upd-test-node"
	if err := config.EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	secret, err := auth.GenerateAccessSecret()
	if err != nil {
		t.Fatalf("GenerateAccessSecret: %v", err)
	}
	cfg.AccessSecretHash, _ = auth.HashAccessSecret(secret)
	if err := config.Save(paths.ConfigFile, cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	store, err := protocol.OpenStore(protocol.StoreOptions{
		DBPath:   paths.DBFile,
		NodeID:   cfg.NodeID,
		BlobsDir: paths.BlobsDir,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	hub := protocol.NewHub(store, protocol.HubOptions{CoalesceWindow: 10 * time.Millisecond})

	var srv *Server
	authMgr, err := auth.NewManager(auth.ManagerOptions{
		Config:       cfg,
		ConfigPath:   paths.ConfigFile,
		DB:           store.DB(),
		CertPin:      "sha256/TEST",
		CertPinShort: "TEST",
		Capabilities: func() map[string]any { return srv.CapabilitiesPayload() },
	})
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}

	reg := engine.NewRegistry()
	reg.Register(&engine.MockAdapter{})
	srv = NewServer(Options{
		Config:       cfg,
		ConfigPath:   paths.ConfigFile,
		Paths:        paths,
		Auth:         authMgr,
		Store:        store,
		Hub:          hub,
		Updater:      upd,
		Engines:      reg,
		SandboxProbe: sandbox.ProbeResult{Tier: sandbox.TierB},
		PackVersion:  "2.2.0",
		CodexVersion: "0.180.0",
	})

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Shutdown(context.Background())
		_ = store.Close()
	})

	devEdPub, devEdPriv, _ := ed25519.GenerateKey(rand.Reader)
	devXPriv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	devID := "dev_upd_test"
	connectBody, _ := json.Marshal(auth.ConnectRequest{
		AccessSecret: secret,
		DeviceID:     devID,
		Name:         "test-phone",
		Platform:     "linux",
		Ed25519Pub:   base64.RawURLEncoding.EncodeToString(devEdPub),
		X25519Pub:    base64.RawURLEncoding.EncodeToString(devXPriv.PublicKey().Bytes()),
	})
	resp, err := http.Post(ts.URL+"/api/v1/auth/connect", "application/json", bytes.NewReader(connectBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connect: resp=%v err=%v", resp, err)
	}
	defer resp.Body.Close()
	var connResp auth.ConnectResponse
	if err := json.NewDecoder(resp.Body).Decode(&connResp); err != nil {
		t.Fatalf("decode connect: %v", err)
	}

	doAuthed := func(method, target string, body []byte) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+target, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		dpop, err := auth.SignDPoPHeader(devID, devEdPriv, method, req.URL.Path, time.Now().Unix(), "")
		if err != nil {
			t.Fatalf("SignDPoPHeader: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+connResp.AccessToken)
		req.Header.Set(auth.DPoPHeaderName, dpop)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, target, err)
		}
		return res
	}

	return ts, srv, store, paths, doAuthed
}

func buildHTTPTestTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar body: %v", err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestConfigClampAndLegacyLoadDefaults(t *testing.T) {
	if got := config.ClampUpdateIntervalHours(0); got != 24 {
		t.Fatalf("Clamp(0)=%d, want 24", got)
	}
	if got := config.ClampUpdateIntervalHours(-5); got != 24 {
		t.Fatalf("Clamp(-5)=%d, want 24", got)
	}
	if got := config.ClampUpdateIntervalHours(2); got != 6 {
		t.Fatalf("Clamp(2)=%d, want 6", got)
	}
	if got := config.ClampUpdateIntervalHours(9999); got != 720 {
		t.Fatalf("Clamp(9999)=%d, want 720", got)
	}

	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(`{"node_name":"legacy","update_channel":"stable"}`), 0o600); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	loaded, err := config.Load(legacyPath)
	if err != nil {
		t.Fatalf("load legacy: %v", err)
	}
	if !loaded.AutoUpdateCheck || loaded.AutoUpdateApply || loaded.AutoUpdateIntervalHours != 24 {
		t.Fatalf("unexpected legacy defaults: check=%v apply=%v interval=%d", loaded.AutoUpdateCheck, loaded.AutoUpdateApply, loaded.AutoUpdateIntervalHours)
	}

	explicitFalsePath := filepath.Join(dir, "false.json")
	if err := os.WriteFile(explicitFalsePath, []byte(`{"node_name":"off","auto_update_check":false,"auto_update_apply":true,"auto_update_interval_hours":3}`), 0o600); err != nil {
		t.Fatalf("write explicit false: %v", err)
	}
	loaded2, err := config.Load(explicitFalsePath)
	if err != nil {
		t.Fatalf("load explicit false: %v", err)
	}
	if loaded2.AutoUpdateCheck || !loaded2.AutoUpdateApply || loaded2.AutoUpdateIntervalHours != 6 {
		t.Fatalf("unexpected explicit values: check=%v apply=%v interval=%d", loaded2.AutoUpdateCheck, loaded2.AutoUpdateApply, loaded2.AutoUpdateIntervalHours)
	}
}

func TestUpdatePolicyGetPutClampingAndPersistence(t *testing.T) {
	upd := updater.NewManager(t.TempDir(), "2.2.0", "0.180.0", "stable", "", nil, nil)
	_, srv, _, paths, doAuthed := setupUpdaterTestServer(t, upd)

	caps := srv.CapabilitiesPayload()
	features, _ := caps["features"].([]string)
	found := false
	for _, f := range features {
		if f == "auto_update_v1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected auto_update_v1 in capabilities features: %v", features)
	}

	// GET default policy.
	res := doAuthed(http.MethodGet, "/api/v1/admin/update-policy", nil)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET update-policy status=%d", res.StatusCode)
	}
	var getPayload struct {
		Policy updater.UpdatePolicy `json:"policy"`
	}
	if err := json.NewDecoder(res.Body).Decode(&getPayload); err != nil {
		t.Fatalf("decode GET policy: %v", err)
	}
	if !getPayload.Policy.AutoCheckEnabled || getPayload.Policy.AutoApplyEnabled || getPayload.Policy.CheckIntervalHours != 24 {
		t.Fatalf("unexpected default policy: %+v", getPayload.Policy)
	}

	// PUT interval < 6 clamps to 6 and persists to config.json.
	putBody, _ := json.Marshal(map[string]any{
		"auto_apply_enabled":   true,
		"check_interval_hours": 1,
		"channel":              "beta",
	})
	res2 := doAuthed(http.MethodPut, "/api/v1/admin/update-policy", putBody)
	defer res2.Body.Close()
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("PUT update-policy status=%d", res2.StatusCode)
	}
	var putPayload struct {
		OK     bool                 `json:"ok"`
		Policy updater.UpdatePolicy `json:"policy"`
	}
	_ = json.NewDecoder(res2.Body).Decode(&putPayload)
	if !putPayload.OK || !putPayload.Policy.AutoApplyEnabled || putPayload.Policy.CheckIntervalHours != 6 || putPayload.Policy.Channel != "beta" {
		t.Fatalf("unexpected PUT clamped policy: %+v", putPayload)
	}

	diskCfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("reload config.json: %v", err)
	}
	if !diskCfg.AutoUpdateApply || diskCfg.AutoUpdateIntervalHours != 6 || diskCfg.UpdateChannel != "beta" {
		t.Fatalf("expected policy persisted to config.json, got %+v", diskCfg)
	}

	// PUT interval > 720 clamps to 720.
	putBody2, _ := json.Marshal(map[string]any{"check_interval_hours": 1200, "auto_check_enabled": false})
	res3 := doAuthed(http.MethodPut, "/api/v1/admin/update-policy", putBody2)
	defer res3.Body.Close()
	var putPayload2 struct {
		Policy     updater.UpdatePolicy `json:"policy"`
		PackStatus updater.PackStatus   `json:"pack_status"`
	}
	_ = json.NewDecoder(res3.Body).Decode(&putPayload2)
	if putPayload2.Policy.CheckIntervalHours != 720 || putPayload2.Policy.AutoCheckEnabled || putPayload2.PackStatus.NextCheckAt != 0 {
		t.Fatalf("expected clamped 720h and next_check_at=0 when disabled, got %+v", putPayload2)
	}

	// Reject invalid channel.
	badRes := doAuthed(http.MethodPut, "/api/v1/admin/update-policy", []byte(`{"channel":"nightly"}`))
	defer badRes.Body.Close()
	if badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid channel, got %d", badRes.StatusCode)
	}
}

func TestAdminUpgradeCheckTargetVersionEventAndConflict(t *testing.T) {
	now := time.Now().UTC()
	tarBytes, tarSHA := buildHTTPTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.2.1.0","pack_serial":2200001,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "http-v221",
	})

	var mode atomic.Int32 // 0=ok, 1=500, 2=429
	var lastManifestPath atomic.Value
	var srv *httptest.Server
	var manifestBytes []byte
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json"):
			lastManifestPath.Store(r.URL.Path)
			switch mode.Load() {
			case 1:
				w.WriteHeader(http.StatusInternalServerError)
				return
			case 2:
				w.Header().Set("Retry-After", "900")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("ETag", `"etag-http"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(manifestBytes)
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifest := updater.PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.2.1.0",
		PackSerial:      2200001,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(7 * 24 * time.Hour).Format(time.RFC3339),
		CodexVersion:    "0.180.0",
		Compat:          updater.PackCompat{MinAppVersion: "2.2.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]updater.PackArtifact{
			"linux-x86_64":  {URL: srv.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"linux-arm64":   {URL: srv.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"darwin-arm64":  {URL: srv.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"darwin-x86_64": {URL: srv.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
		},
	}
	manifestBytes, _ = json.Marshal(manifest)

	drainEntered := make(chan struct{}, 1)
	drainRelease := make(chan struct{})
	released := false
	releaseDrain := func() {
		if !released {
			released = true
			close(drainRelease)
		}
	}
	defer releaseDrain()

	upd := updater.NewManager(t.TempDir(), "2.2.0", "0.180.0", "stable", "", nil, func(ctx context.Context) error {
		select {
		case drainEntered <- struct{}{}:
		default:
		}
		select {
		case <-drainRelease:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	upd.SetBaseURLForTest(srv.URL)

	_, apiSrv, store, _, doAuthed := setupUpdaterTestServer(t, upd)

	// 1. Upstream 500 with no cache returns 502 with error + pack_status.
	mode.Store(1)
	res502 := doAuthed(http.MethodPost, "/api/v1/admin/upgrade/check", []byte(`{"force":true}`))
	defer res502.Body.Close()
	if res502.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream 500 with no cache, got %d", res502.StatusCode)
	}
	var errPayload struct {
		Error      string             `json:"error"`
		PackStatus updater.PackStatus `json:"pack_status"`
	}
	_ = json.NewDecoder(res502.Body).Decode(&errPayload)
	if errPayload.Error == "" || errPayload.PackStatus.LastCheckStatus != "error" {
		t.Fatalf("unexpected 502 payload: %+v", errPayload)
	}

	// 2. Check succeeds and emits pack.update_available on _node.
	mode.Store(0)
	resOK := doAuthed(http.MethodPost, "/api/v1/admin/upgrade/check", []byte(`{"force":true}`))
	defer resOK.Body.Close()
	if resOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on check, got %d", resOK.StatusCode)
	}
	var okStatus updater.PackStatus
	_ = json.NewDecoder(resOK.Body).Decode(&okStatus)
	if !okStatus.UpdateAvailable || okStatus.AvailableVersion != "2.2.1.0" || okStatus.LastCheckStatus != "ok" {
		t.Fatalf("unexpected check status: %+v", okStatus)
	}
	apiSrv.hub.FlushSession(protocol.NodeSessionID)
	evs, _ := store.ListEventsAfter(protocol.NodeSessionID, 0, 50)
	emitted := false
	for _, ev := range evs {
		if ev.Type == "pack.update_available" {
			emitted = true
			break
		}
	}
	if !emitted {
		t.Fatalf("expected pack.update_available event on _node, got %+v", evs)
	}

	// 3. Invalid target_version rejected with 400.
	badTarget := doAuthed(http.MethodPost, "/api/v1/admin/upgrade", []byte(`{"target_version":"../../etc/passwd"}`))
	defer badTarget.Body.Close()
	if badTarget.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for path-injection target_version, got %d", badTarget.StatusCode)
	}

	// 4. Valid target_version hits /releases/download/v2.2.1/workpack-manifest.json and concurrent upgrade returns 409.
	upgradeDone := make(chan int, 1)
	go func() {
		r := doAuthed(http.MethodPost, "/api/v1/admin/upgrade", []byte(`{"target_version":"2.2.1"}`))
		defer r.Body.Close()
		upgradeDone <- r.StatusCode
	}()

	select {
	case <-drainEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upgrade to enter drain")
	}

	if gotPath, _ := lastManifestPath.Load().(string); gotPath != "/releases/download/v2.2.1/workpack-manifest.json" {
		t.Fatalf("expected target manifest path, got %q", gotPath)
	}

	conflictRes := doAuthed(http.MethodPost, "/api/v1/admin/upgrade", []byte(`{"force":true}`))
	defer conflictRes.Body.Close()
	if conflictRes.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict during concurrent upgrade, got %d", conflictRes.StatusCode)
	}

	releaseDrain()
	if code := <-upgradeDone; code != http.StatusOK {
		t.Fatalf("expected first upgrade to return 200, got %d", code)
	}

	// 5. Rate-limited check returns 200 with rate_limited status and cached manifest.
	mode.Store(2)
	resRL := doAuthed(http.MethodPost, "/api/v1/admin/upgrade/check", []byte(`{"force":true}`))
	defer resRL.Body.Close()
	if resRL.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on rate-limited check with cache, got %d", resRL.StatusCode)
	}
	var rlStatus updater.PackStatus
	_ = json.NewDecoder(resRL.Body).Decode(&rlStatus)
	if rlStatus.LastCheckStatus != "rate_limited" || rlStatus.RateLimitedUntil == 0 {
		t.Fatalf("expected rate_limited status, got %+v", rlStatus)
	}
}

func TestAdminUpgradeDuplicateGuardAndForce(t *testing.T) {
	now := time.Now().UTC()
	tarBytes, tarSHA := buildHTTPTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.3.2.0","pack_serial":2320000,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "http-v232-reapplied",
	})

	manifest := updater.PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.3.2.0",
		PackSerial:      2320000,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(7 * 24 * time.Hour).Format(time.RFC3339),
		CodexVersion:    "0.180.0",
		Compat:          updater.PackCompat{MinAppVersion: "2.3.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]updater.PackArtifact{
			"linux-x86_64":  {URL: "PLACEHOLDER", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"linux-arm64":   {URL: "PLACEHOLDER", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"darwin-arm64":  {URL: "PLACEHOLDER", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"darwin-x86_64": {URL: "PLACEHOLDER", SHA256: tarSHA, Size: int64(len(tarBytes))},
		},
	}

	var manifestBytes []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(manifestBytes)
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for k, art := range manifest.Artifacts {
		art.URL = srv.URL + "/pkg.tar.gz"
		manifest.Artifacts[k] = art
	}
	manifestBytes, _ = json.Marshal(manifest)

	updHome := t.TempDir()
	origReleaseDir := filepath.Join(updHome, "releases", "orig")
	if err := os.MkdirAll(origReleaseDir, 0o755); err != nil {
		t.Fatalf("mkdir orig release: %v", err)
	}
	currentLink := filepath.Join(updHome, "current")
	if err := os.Symlink(origReleaseDir, currentLink); err != nil {
		t.Fatalf("symlink current: %v", err)
	}

	var restartCount atomic.Int32
	upd := updater.NewManager(updHome, "2.3.2", "0.180.0", "stable", "", nil, nil)
	upd.SetBaseURLForTest(srv.URL)
	upd.SetOnRestartRequested(func(string) {
		restartCount.Add(1)
	})

	_, _, _, _, doAuthed := setupUpdaterTestServer(t, upd)

	// 1. force=false with manifest == currentVersion returns already_up_to_date without restart or symlink change.
	resSame := doAuthed(http.MethodPost, "/api/v1/admin/upgrade", []byte(`{"force":false}`))
	defer resSame.Body.Close()
	if resSame.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on duplicate upgrade guard, got %d", resSame.StatusCode)
	}
	var samePayload struct {
		OK              bool               `json:"ok"`
		AlreadyUpToDate bool               `json:"already_up_to_date"`
		Restarting      bool               `json:"restarting"`
		PackStatus      updater.PackStatus `json:"pack_status"`
	}
	if err := json.NewDecoder(resSame.Body).Decode(&samePayload); err != nil {
		t.Fatalf("decode samePayload: %v", err)
	}
	if !samePayload.OK || !samePayload.AlreadyUpToDate || samePayload.Restarting {
		t.Fatalf("unexpected duplicate guard payload: %+v", samePayload)
	}
	if restartCount.Load() != 0 {
		t.Fatalf("expected no restart on already_up_to_date, got %d", restartCount.Load())
	}
	if target, err := os.Readlink(currentLink); err != nil || target != origReleaseDir {
		t.Fatalf("expected current symlink untouched (%q), got target=%q err=%v", origReleaseDir, target, err)
	}

	// 2. force=false with manifest < currentVersion also skips cleanly.
	manifest.PackVersion = "2.3.1.0"
	manifest.PackSerial = 2310000
	manifestBytes, _ = json.Marshal(manifest)
	resOlder := doAuthed(http.MethodPost, "/api/v1/admin/upgrade", []byte(`{"force":false}`))
	defer resOlder.Body.Close()
	if resOlder.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on older manifest guard, got %d", resOlder.StatusCode)
	}
	var olderPayload struct {
		AlreadyUpToDate bool `json:"already_up_to_date"`
		Restarting      bool `json:"restarting"`
	}
	_ = json.NewDecoder(resOlder.Body).Decode(&olderPayload)
	if !olderPayload.AlreadyUpToDate || olderPayload.Restarting || restartCount.Load() != 0 {
		t.Fatalf("expected older manifest skipped without restart: %+v restarts=%d", olderPayload, restartCount.Load())
	}

	// 3. force=true with same version still applies and restarts.
	manifest.PackVersion = "2.3.2.0"
	manifest.PackSerial = 2320000
	manifestBytes, _ = json.Marshal(manifest)
	resForce := doAuthed(http.MethodPost, "/api/v1/admin/upgrade", []byte(`{"force":true}`))
	defer resForce.Body.Close()
	if resForce.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on forced upgrade, got %d", resForce.StatusCode)
	}
	var forcePayload struct {
		OK              bool `json:"ok"`
		AlreadyUpToDate bool `json:"already_up_to_date"`
		Restarting      bool `json:"restarting"`
	}
	_ = json.NewDecoder(resForce.Body).Decode(&forcePayload)
	if !forcePayload.OK || forcePayload.AlreadyUpToDate || !forcePayload.Restarting {
		t.Fatalf("unexpected forced upgrade payload: %+v", forcePayload)
	}
	if restartCount.Load() != 1 {
		t.Fatalf("expected 1 restart after forced upgrade, got %d", restartCount.Load())
	}
	if target, err := os.Readlink(currentLink); err != nil || target == origReleaseDir {
		t.Fatalf("expected current symlink switched after forced upgrade, got target=%q err=%v", target, err)
	}
}

func TestCapabilitiesPayloadClaudeCode(t *testing.T) {
	tmp := t.TempDir()
	paths := config.ResolvePathsForAgent(tmp, config.AgentKindClaude, "linux", 1000)
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.NodeName = "claude-test-node"
	cfg.AgentKind = config.AgentKindClaude
	cfg.DefaultEngine = engine.EngineClaudeCode
	if err := config.EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	store, err := protocol.OpenStore(protocol.StoreOptions{
		DBPath:   paths.DBFile,
		NodeID:   cfg.NodeID,
		BlobsDir: paths.BlobsDir,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	hub := protocol.NewHub(store, protocol.HubOptions{CoalesceWindow: 10 * time.Millisecond})

	reg := engine.NewRegistry()
	reg.Register(&engine.ClaudeCodeAdapter{MewHubHome: tmp})
	reg.Register(&engine.ShellAdapter{})

	// Test both fallback mode (Updater == nil) and updater-backed mode.
	srvFallback := NewServer(Options{
		Config:          cfg,
		Paths:           paths,
		Store:           store,
		Hub:             hub,
		Engines:         reg,
		SandboxProbe:    sandbox.ProbeResult{Tier: sandbox.TierB},
		PackVersion:     "2.5.0",
		AgentKind:       config.AgentKindClaude,
		DefaultEngineID: engine.EngineClaudeCode,
		ClaudeVersion:   "2.1.76",
	})
	defer func() {
		srvFallback.Shutdown(context.Background())
		_ = store.Close()
	}()

	caps := srvFallback.CapabilitiesPayload()
	if caps["agent_kind"] != "claude" {
		t.Fatalf("agent_kind=%v, want claude", caps["agent_kind"])
	}
	if caps["default_engine_id"] != "claude-code" {
		t.Fatalf("default_engine_id=%v, want claude-code", caps["default_engine_id"])
	}
	if caps["claude_version"] != "2.1.76" {
		t.Fatalf("claude_version=%v, want 2.1.76", caps["claude_version"])
	}
	if caps["agent_cli_version"] != "2.1.76" {
		t.Fatalf("agent_cli_version=%v, want 2.1.76", caps["agent_cli_version"])
	}
	if caps["codex_version"] != "" {
		t.Fatalf("expected empty codex_version on claude node, got %v", caps["codex_version"])
	}
	features, _ := caps["features"].([]string)
	hasFeature := false
	for _, f := range features {
		if f == "claude_code_v1" {
			hasFeature = true
			break
		}
	}
	if !hasFeature {
		t.Fatalf("expected claude_code_v1 in features: %v", features)
	}
	packSt, ok := caps["pack_status"].(updater.PackStatus)
	if !ok {
		t.Fatalf("expected updater.PackStatus, got %T", caps["pack_status"])
	}
	if packSt.AgentKind != "claude" || packSt.ClaudeVersion != "2.1.76" || packSt.AgentCLIVersion != "2.1.76" || packSt.CodexVersion != "" {
		t.Fatalf("unexpected fallback pack_status: %+v", packSt)
	}
}

func TestOpenCodeCapabilitiesPackStatusAndTerminalsGuard(t *testing.T) {
	tmp := t.TempDir()
	paths := config.ResolvePathsForAgent(tmp, config.AgentKindOpenCode, "linux", 1000)
	_ = paths.EnsureDirs()
	cfg := config.DefaultConfig()
	cfg.AgentKind = config.AgentKindOpenCode
	cfg.DefaultEngine = engine.EngineOpenCode
	cfg.ListenPort = config.DefaultOpenCodeListenPort
	cfg.NodeID = "ed25519:opencode-caps-test"
	_ = config.EnsureNodeKeys(cfg)
	secret, _ := auth.GenerateAccessSecret()
	cfg.AccessSecretHash, _ = auth.HashAccessSecret(secret)

	store, err := protocol.OpenStore(protocol.StoreOptions{
		DBPath:   paths.DBFile,
		NodeID:   cfg.NodeID,
		BlobsDir: paths.BlobsDir,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	hub := protocol.NewHub(store, protocol.HubOptions{CoalesceWindow: 10 * time.Millisecond})

	reg := engine.NewRegistry()
	reg.Register(&engine.OpenCodeAdapter{MewHubHome: tmp})
	reg.Register(&engine.ShellAdapter{})

	// 1. Fallback mode (Updater == nil) with OpenCodeVersion populated.
	srvFallback := NewServer(Options{
		Config:          cfg,
		Paths:           paths,
		Store:           store,
		Hub:             hub,
		Engines:         reg,
		SandboxProbe:    sandbox.ProbeResult{Tier: sandbox.TierB},
		PackVersion:     "2.5.0",
		CodexVersion:    "0.180.0",
		AgentKind:       config.AgentKindOpenCode,
		DefaultEngineID: engine.EngineOpenCode,
		OpenCodeVersion: "2.6.7",
	})
	defer func() {
		srvFallback.Shutdown(context.Background())
		_ = store.Close()
	}()

	caps := srvFallback.CapabilitiesPayload()
	if caps["agent_kind"] != "opencode" || caps["default_engine_id"] != "opencode" {
		t.Fatalf("unexpected opencode identity: agent_kind=%v default_engine_id=%v", caps["agent_kind"], caps["default_engine_id"])
	}
	if caps["opencode_version"] != "2.6.7" || caps["agent_cli_version"] != "2.6.7" {
		t.Fatalf("unexpected opencode versions: opencode_version=%v agent_cli_version=%v", caps["opencode_version"], caps["agent_cli_version"])
	}
	if caps["codex_version"] != "" {
		t.Fatalf("expected empty codex_version on fallback opencode node, got %v", caps["codex_version"])
	}
	features, _ := caps["features"].([]string)
	hasOC := false
	for _, f := range features {
		if f == "opencode_v1" {
			hasOC = true
			break
		}
	}
	if !hasOC {
		t.Fatalf("expected opencode_v1 in features: %v", features)
	}
	packSt, ok := caps["pack_status"].(updater.PackStatus)
	if !ok || packSt.AgentKind != "opencode" || packSt.OpenCodeVersion != "2.6.7" || packSt.AgentCLIVersion != "2.6.7" || packSt.CodexVersion != "" {
		t.Fatalf("unexpected opencode fallback pack_status: %+v", caps["pack_status"])
	}

	// 2. Empty OpenCodeVersion must NOT fall back to codex_version.
	srvEmpty := NewServer(Options{
		Config:          cfg,
		Paths:           paths,
		Store:           store,
		Hub:             hub,
		Engines:         reg,
		SandboxProbe:    sandbox.ProbeResult{Tier: sandbox.TierB},
		PackVersion:     "2.5.0",
		CodexVersion:    "0.180.0",
		AgentKind:       config.AgentKindOpenCode,
		DefaultEngineID: engine.EngineOpenCode,
	})
	emptyCaps := srvEmpty.CapabilitiesPayload()
	if emptyCaps["agent_cli_version"] != "" || emptyCaps["opencode_version"] != "" || emptyCaps["codex_version"] != "" {
		t.Fatalf("expected empty opencode_version/agent_cli_version/codex_version, got %+v", emptyCaps)
	}

	// 3. Updater-backed mode reports OpenCodeVersion and AgentCLIVersion via /api/v1/pack/status and /api/v1/capabilities.
	upd := updater.NewManager(tmp, "2.5.0", "0.180.0", "stable", "", nil, nil)
	upd.SetAgentRuntimeInfo(config.AgentKindOpenCode, "2.6.7", "")
	upd.SetOpenCodeVersion("2.6.7")
	authMgr, err := auth.NewManager(auth.ManagerOptions{
		Config: cfg,
		DB:     store.DB(),
	})
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}
	srvUpd := NewServer(Options{
		Config:          cfg,
		Paths:           paths,
		Auth:            authMgr,
		Store:           store,
		Hub:             hub,
		Updater:         upd,
		Engines:         reg,
		SandboxProbe:    sandbox.ProbeResult{Tier: sandbox.TierB},
		PackVersion:     "2.5.0",
		CodexVersion:    "0.180.0",
		AgentKind:       config.AgentKindOpenCode,
		DefaultEngineID: engine.EngineOpenCode,
		OpenCodeVersion: "2.6.7",
	})
	ts := httptest.NewServer(srvUpd.Handler())
	defer ts.Close()

	// Connect and call authenticated endpoints.
	devEdPub, devEdPriv, _ := ed25519.GenerateKey(rand.Reader)
	devXPriv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	devID := "dev_oc_caps"
	connBody, _ := json.Marshal(auth.ConnectRequest{
		AccessSecret: secret,
		DeviceID:     devID,
		Name:         "OC Caps Tester",
		Platform:     "linux",
		Ed25519Pub:   base64.RawURLEncoding.EncodeToString(devEdPub),
		X25519Pub:    base64.RawURLEncoding.EncodeToString(devXPriv.PublicKey().Bytes()),
	})
	connResp, err := http.Post(ts.URL+"/api/v1/auth/connect", "application/json", bytes.NewReader(connBody))
	if err != nil || connResp.StatusCode != http.StatusOK {
		t.Fatalf("connect failed: resp=%v err=%v", connResp, err)
	}
	var connOut auth.ConnectResponse
	_ = json.NewDecoder(connResp.Body).Decode(&connOut)
	_ = connResp.Body.Close()

	doAuthed := func(method, path string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+connOut.AccessToken)
		dpop, signErr := auth.SignDPoPHeader(devID, devEdPriv, method, path, time.Now().Unix(), "")
		if signErr != nil {
			t.Fatalf("SignDPoPHeader: %v", signErr)
		}
		req.Header.Set("X-MewHub-DPoP", dpop)
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatalf("%s %s: %v", method, path, reqErr)
		}
		return resp
	}

	psResp := doAuthed(http.MethodGet, "/api/v1/pack/status")
	defer psResp.Body.Close()
	if psResp.StatusCode != http.StatusOK {
		t.Fatalf("pack/status HTTP %d", psResp.StatusCode)
	}
	var psOut map[string]any
	_ = json.NewDecoder(psResp.Body).Decode(&psOut)
	if psOut["agent_kind"] != "opencode" || psOut["opencode_version"] != "2.6.7" || psOut["agent_cli_version"] != "2.6.7" || psOut["codex_version"] != "" {
		t.Fatalf("unexpected /api/v1/pack/status: %+v", psOut)
	}

	cResp := doAuthed(http.MethodGet, "/api/v1/capabilities")
	defer cResp.Body.Close()
	var cOut map[string]any
	_ = json.NewDecoder(cResp.Body).Decode(&cOut)
	if cOut["agent_kind"] != "opencode" || cOut["default_engine_id"] != "opencode" || cOut["opencode_version"] != "2.6.7" || cOut["agent_cli_version"] != "2.6.7" || cOut["codex_version"] != "" {
		t.Fatalf("unexpected /api/v1/capabilities: %+v", cOut)
	}

	// 4. Background terminal (/ps) endpoints return 501 Not Implemented on non-Codex sessions.
	ocSess, err := srvUpd.createSession(NoProjectWorkspaceID, "OC Session", engine.EngineOpenCode, "", "ask")
	if err != nil {
		t.Fatalf("createSession opencode: %v", err)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/sessions/" + ocSess.SessionID + "/terminals"},
		{http.MethodDelete, "/api/v1/sessions/" + ocSess.SessionID + "/terminals/proc_1"},
		{http.MethodPost, "/api/v1/sessions/" + ocSess.SessionID + "/terminals/clean"},
	} {
		resp := doAuthed(tc.method, tc.path)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(body), "Codex CLI only") {
			t.Fatalf("%s %s = HTTP %d body=%s, want 501 mentioning Codex CLI only", tc.method, tc.path, resp.StatusCode, string(body))
		}
	}
}
