package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildTestTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar body: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gz: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestUpdaterCheckApplyTentativeRollbackAndBlacklist(t *testing.T) {
	homeDir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen ed25519: %v", err)
	}
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)

	// Seed initial v2.0.0.0 release slot and current symlink.
	relV1 := filepath.Join(homeDir, "releases", "2.0.0.0")
	if err := os.MkdirAll(filepath.Join(relV1, "bin"), 0o755); err != nil {
		t.Fatalf("mkdir v1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(relV1, "bin", "mewhubd"), []byte("v1"), 0o755); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if err := os.Symlink(relV1, filepath.Join(homeDir, "current")); err != nil {
		t.Fatalf("symlink v1: %v", err)
	}

	tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.0.0.1","pack_serial":2,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "v2-binary",
	})

	plat := currentPlatformKey()
	var manifestBytes []byte
	var sigB64 string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(manifestBytes)
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json.sig"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(sigB64))
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.0.0.1",
		PackSerial:      2,
		Channel:         "stable",
		ReleasedAt:      time.Now().UTC().Format(time.RFC3339),
		ExpiresAt:       time.Now().UTC().Add(14 * 24 * time.Hour).Format(time.RFC3339),
		KeyID:           "k1",
		CodexVersion:    "0.180.0",
		Compat:          PackCompat{MinAppVersion: "2.0.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]PackArtifact{
			plat: {
				URL:    srv.URL + "/MewHub-WorkPack-2.0.0.1-" + plat + ".tar.gz",
				SHA256: tarSHA,
				Size:   int64(len(tarBytes)),
			},
		},
	}
	manifestBytes, _ = json.Marshal(manifest)
	sigB64 = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, manifestBytes))

	drained := false
	var stages []string
	mgr := NewManager(homeDir, "2.0.0.0", "0.180.0", "stable", pubB64, func(ev ProgressEvent) {
		stages = append(stages, ev.Stage)
	}, func(_ context.Context) error {
		drained = true
		return nil
	})

	// 1. CheckUpdate verifies Ed25519 signature and detects available version.
	gotManifest, err := mgr.CheckUpdate(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("CheckUpdate: %v", err)
	}
	if gotManifest.PackVersion != "2.0.0.1" {
		t.Fatalf("unexpected manifest version: %s", gotManifest.PackVersion)
	}
	if st := mgr.Status(); st.AvailableVersion != "2.0.0.1" {
		t.Fatalf("expected AvailableVersion=2.0.0.1, got %+v", st)
	}

	// 2. ApplyFromManifest downloads, verifies, extracts, drains, and switches into TENTATIVE.
	if err := mgr.ApplyFromManifest(context.Background(), *gotManifest, sigB64, srv.URL); err != nil {
		t.Fatalf("ApplyFromManifest: %v", err)
	}
	if !drained {
		t.Fatal("expected onDrain callback to be invoked")
	}
	st := mgr.Status()
	if st.CurrentVersion != "2.0.0.1" || st.PreviousVersion != "2.0.0.0" || !st.Tentative || st.State != "tentative" {
		t.Fatalf("unexpected status after apply: %+v", st)
	}
	curBin, err := os.ReadFile(filepath.Join(homeDir, "current", "bin", "mewhubd"))
	if err != nil || string(curBin) != "v2-binary" {
		t.Fatalf("expected v2-binary in current slot, got %q err=%v", curBin, err)
	}

	// 3. First crash during TENTATIVE does NOT roll back yet.
	rolled, err := mgr.RecordCrashAndMaybeRollback()
	if err != nil || rolled {
		t.Fatalf("1st crash should not rollback yet: rolled=%v err=%v", rolled, err)
	}

	// 4. Second crash during TENTATIVE rolls back automatically and writes bad-versions.json!
	rolled, err = mgr.RecordCrashAndMaybeRollback()
	if err != nil || !rolled {
		t.Fatalf("2nd crash must trigger rollback: rolled=%v err=%v", rolled, err)
	}
	stAfter := mgr.Status()
	if stAfter.CurrentVersion != "2.0.0.0" || stAfter.Tentative || stAfter.State != "rolled_back" {
		t.Fatalf("unexpected status after rollback: %+v", stAfter)
	}
	curBinAfter, _ := os.ReadFile(filepath.Join(homeDir, "current", "bin", "mewhubd"))
	if string(curBinAfter) != "v1" {
		t.Fatalf("expected current symlink restored to v1, got %q", curBinAfter)
	}

	// 5. Re-checking the now-blacklisted version must be rejected!
	if _, err := mgr.CheckUpdate(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "blacklisted") {
		t.Fatalf("expected blacklisted error, got %v", err)
	}
}

func TestUpdaterChunkUploadAndMarkConfirmed(t *testing.T) {
	homeDir := t.TempDir()
	tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.0.0.2","pack_serial":3,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "chunked-v3",
	})

	mgr := NewManager(homeDir, "2.0.0.0", "0.180.0", "stable", "", nil, nil)

	// Upload in 2 chunks simulating mobile offline relay.
	mid := len(tarBytes) / 2
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/pack/upload", bytes.NewReader(tarBytes[:mid]))
	req1.Header.Set("X-Upload-Id", "mobile-relay-1")
	req1.Header.Set("X-Chunk-Offset", "0")
	req1.Header.Set("X-Total-Size", strconv.Itoa(len(tarBytes)))
	req1.Header.Set("X-Expected-SHA256", tarSHA)
	rec1 := httptest.NewRecorder()
	mgr.HandleChunkUpload(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), `"chunk_received"`) {
		t.Fatalf("chunk 1 failed: %d %s", rec1.Code, rec1.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/pack/upload", bytes.NewReader(tarBytes[mid:]))
	req2.Header.Set("X-Upload-Id", "mobile-relay-1")
	req2.Header.Set("X-Chunk-Offset", strconv.Itoa(mid))
	req2.Header.Set("X-Total-Size", strconv.Itoa(len(tarBytes)))
	req2.Header.Set("X-Expected-SHA256", tarSHA)
	rec2 := httptest.NewRecorder()
	mgr.HandleChunkUpload(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"applied":true`) {
		t.Fatalf("chunk 2 failed: %d %s", rec2.Code, rec2.Body.String())
	}

	if st := mgr.Status(); st.CurrentVersion != "2.0.0.2" || !st.Tentative {
		t.Fatalf("unexpected status after chunk upload: %+v", st)
	}

	// MarkConfirmed promotes to confirmed; crashes afterward do not roll back.
	if err := mgr.MarkConfirmed(); err != nil {
		t.Fatalf("MarkConfirmed: %v", err)
	}
	if st := mgr.Status(); st.Tentative || st.State != "confirmed" {
		t.Fatalf("expected confirmed state, got %+v", st)
	}
	if rolled, err := mgr.RecordCrashAndMaybeRollback(); err != nil || rolled {
		t.Fatalf("confirmed release should not auto-rollback: rolled=%v err=%v", rolled, err)
	}
}

func TestUpdaterRejectsZipSlipAndExpiredManifest(t *testing.T) {
	homeDir := t.TempDir()
	mgr := NewManager(homeDir, "2.0.0.0", "0.180.0", "stable", "", nil, nil)

	// Zip-slip tarball must be rejected.
	badTar, badSHA := buildTestTarGz(t, map[string]string{
		"../../escape.txt": "pwned",
	})
	badPath := filepath.Join(homeDir, "bad.tar.gz")
	_ = os.WriteFile(badPath, badTar, 0o600)
	if err := mgr.ApplyFromTarball(context.Background(), badPath, badSHA, nil, ""); err == nil || !strings.Contains(err.Error(), "unsafe tar entry") {
		t.Fatalf("expected zip-slip rejection, got %v", err)
	}

	// Expired manifest must be rejected (anti-freeze protection).
	expired := PackManifest{
		PackVersion: "2.0.0.9",
		PackSerial:  9,
		ExpiresAt:   time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339),
	}
	if err := mgr.validateManifestPolicy(&expired); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expired manifest rejection, got %v", err)
	}
}

func TestUpdaterLoadsCurrentPackJSONWhenNoStateFile(t *testing.T) {
	homeDir := t.TempDir()
	relDir := filepath.Join(homeDir, "releases", "2.0.0.0")
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		t.Fatalf("mkdir relDir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(relDir, "pack.json"),
		[]byte(`{"pack_version":"2.0.0.0","pack_serial":2000000,"codex_version":"0.180.0"}`),
		0o644,
	); err != nil {
		t.Fatalf("write pack.json: %v", err)
	}
	if err := os.Symlink(relDir, filepath.Join(homeDir, "current")); err != nil {
		t.Fatalf("symlink current: %v", err)
	}

	// Simulate fresh install without state/updater-state.json where binary passed "2.0.0".
	mgr := NewManager(homeDir, "2.0.0", "0.180.0", "stable", "", nil, nil)
	st := mgr.Status()
	if st.CurrentVersion != "2.0.0.0" || st.PackSerial != 2000000 || st.CodexVersion != "0.180.0" {
		t.Fatalf("expected status initialized from current/pack.json, got %+v", st)
	}

	// CheckUpdate returning the same 2.0.0.0 version must NOT falsely advertise an update.
	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.0.0.0",
		PackSerial:      2000000,
		Channel:         "stable",
		ReleasedAt:      time.Now().UTC().Format(time.RFC3339),
		ExpiresAt:       time.Now().UTC().Add(365 * 24 * time.Hour).Format(time.RFC3339),
	}
	manifestBytes, _ := json.Marshal(manifest)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(manifestBytes)
	}))
	defer srv.Close()

	if _, err := mgr.CheckUpdate(context.Background(), srv.URL); err != nil {
		t.Fatalf("CheckUpdate: %v", err)
	}
	if st2 := mgr.Status(); st2.AvailableVersion != "" {
		t.Fatalf("expected no false update available on 2.0.0.0, got %+v", st2)
	}
}

func TestUpdaterApplyFromManifestUsesCachedSigWhenPinned(t *testing.T) {
	homeDir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen ed25519: %v", err)
	}
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)

	tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.0.0.1","pack_serial":2000001,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "pinned-cached-sig-binary",
	})
	plat := currentPlatformKey()

	var manifestBytes []byte
	var sigB64 string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(manifestBytes)
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json.sig"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(sigB64))
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.0.0.1",
		PackSerial:      2000001,
		Channel:         "stable",
		ReleasedAt:      time.Now().UTC().Format(time.RFC3339),
		ExpiresAt:       time.Now().UTC().Add(365 * 24 * time.Hour).Format(time.RFC3339),
		KeyID:           "k1",
		CodexVersion:    "0.180.0",
		Compat:          PackCompat{MinAppVersion: "2.0.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]PackArtifact{
			plat: {
				URL:    srv.URL + "/MewHub-WorkPack-2.0.0.1-" + plat + ".tar.gz",
				SHA256: tarSHA,
				Size:   int64(len(tarBytes)),
			},
		},
	}
	manifestBytes, _ = json.Marshal(manifest)
	sigB64 = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, manifestBytes))

	mgr := NewManager(homeDir, "2.0.0.0", "0.180.0", "stable", pubB64, nil, nil)
	gotManifest, err := mgr.CheckUpdate(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("CheckUpdate: %v", err)
	}

	// Pass empty sigB64 (same as /api/v1/admin/upgrade & mewhubctl upgrade); cached verified sig must be used.
	if err := mgr.ApplyFromManifest(context.Background(), *gotManifest, "", srv.URL); err != nil {
		t.Fatalf("ApplyFromManifest with cached sig failed: %v", err)
	}
	if st := mgr.Status(); st.CurrentVersion != "2.0.0.1" {
		t.Fatalf("expected CurrentVersion=2.0.0.1, got %+v", st)
	}

	// An uncached manifest with empty sigB64 MUST still be rejected when pinnedPubKey is set.
	uncached := manifest
	uncached.PackVersion = "2.0.0.99"
	uncached.PackSerial = 2000099
	if err := mgr.ApplyFromManifest(context.Background(), uncached, "", srv.URL); err == nil || !strings.Contains(err.Error(), "requires manifest signature") {
		t.Fatalf("expected uncached manifest without signature to fail, got %v", err)
	}
}

func TestCompareSemverNormalizationAndPrerelease(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.2.0", "2.2.0.0", 0},
		{"v2.2.0", "2.2.0.0", 0},
		{"V2.2.0+build.123", "2.2.0.0", 0},
		{"2.2.1.0", "2.2.0", 1},
		{"2.2.0.1", "2.2.0", 1},
		{"2.1.0", "2.2.0", -1},
		{"2.2.0-beta.1", "2.2.0", -1},
		{"2.2.0", "2.2.0-beta.1", 1},
		{"2.2.0-beta.2", "2.2.0-beta.10", -1},
		{"2.2.0-alpha", "2.2.0-alpha.1", -1},
		{"2.2.0-1", "2.2.0-alpha", -1},
		{"2.2.0-beta.1+exp.1", "2.2.0-beta.1+exp.2", 0},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestUpdaterETagNotModifiedCooldownAndPersistenceAcrossRestart(t *testing.T) {
	homeDir := t.TempDir()
	now := time.Date(2026, 12, 27, 5, 0, 0, 0, time.UTC)

	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.2.0.0",
		PackSerial:      2200000,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(30 * 24 * time.Hour).Format(time.RFC3339),
		CodexVersion:    "0.180.0",
		Compat:          PackCompat{MinAppVersion: "2.2.0", ProtocolVersion: 1, SchemaVersion: 3},
	}
	manifestBytes, _ := json.Marshal(manifest)

	var hits int
	var lastIfNoneMatch string
	var lastUA string
	return304 := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		lastIfNoneMatch = r.Header.Get("If-None-Match")
		lastUA = r.Header.Get("User-Agent")
		if return304 && lastIfNoneMatch == `"etag-v220"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag-v220"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(manifestBytes)
	}))
	defer srv.Close()

	mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
	mgr.SetBaseURLForTest(srv.URL)
	mgr.SetNowForTest(func() time.Time { return now })

	// 1. Initial check: 2.2.0.0 == 2.2.0 => no false positive update_available.
	got, err := mgr.CheckUpdateWithOptions(context.Background(), "", false)
	if err != nil {
		t.Fatalf("first check failed: %v", err)
	}
	if got.PackVersion != "2.2.0.0" {
		t.Fatalf("unexpected version: %s", got.PackVersion)
	}
	if lastUA != "mewhubd/2.2.0" {
		t.Fatalf("expected User-Agent mewhubd/2.2.0, got %q", lastUA)
	}
	st := mgr.Status()
	if st.UpdateAvailable || st.AvailableVersion != "" || st.LastCheckStatus != "ok" || st.ETag != `"etag-v220"` || st.MinAppVersion != "2.2.0" {
		t.Fatalf("unexpected status after first check: %+v", st)
	}

	// 2. Within 5-minute cooldown, non-force check returns cached manifest with no outbound HTTP call.
	now = now.Add(2 * time.Minute)
	if _, err := mgr.CheckUpdateWithOptions(context.Background(), "", false); err != nil {
		t.Fatalf("cooldown check failed: %v", err)
	}
	if hits != 1 {
		t.Fatalf("expected cooldown to suppress HTTP request, hits=%d", hits)
	}
	if st := mgr.Status(); st.LastCheckStatus != "cached" {
		t.Fatalf("expected last_check_status=cached, got %+v", st)
	}

	// 3. Restart manager from persisted state; force check sends persisted If-None-Match and handles 304.
	return304 = true
	now = now.Add(10 * time.Minute)
	mgr2 := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
	mgr2.SetBaseURLForTest(srv.URL)
	mgr2.SetNowForTest(func() time.Time { return now })

	got2, err := mgr2.CheckUpdateWithOptions(context.Background(), "", true)
	if err != nil {
		t.Fatalf("304 check after restart failed: %v", err)
	}
	if hits != 2 || lastIfNoneMatch != `"etag-v220"` {
		t.Fatalf("expected conditional request with persisted ETag, hits=%d inm=%q", hits, lastIfNoneMatch)
	}
	if got2.PackVersion != "2.2.0.0" {
		t.Fatalf("expected cached manifest on 304, got %+v", got2)
	}
	if st2 := mgr2.Status(); st2.LastCheckStatus != "not_modified" || st2.LastError != "" || st2.UpdateAvailable {
		t.Fatalf("unexpected status after 304: %+v", st2)
	}
}

func TestUpdaterRateLimit429And403AndLowQuota(t *testing.T) {
	// Case A: 429 with Retry-After suppresses subsequent outbound requests.
	t.Run("429_retry_after", func(t *testing.T) {
		homeDir := t.TempDir()
		now := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Retry-After", "1800")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
		mgr.SetBaseURLForTest(srv.URL)
		mgr.SetNowForTest(func() time.Time { return now })

		_, err := mgr.CheckUpdateWithOptions(context.Background(), "", true)
		if err == nil || !strings.Contains(err.Error(), "rate limited") {
			t.Fatalf("expected rate limited error, got %v", err)
		}
		st := mgr.Status()
		minUntil := now.Add(1800 * time.Second).UnixMilli()
		if st.LastCheckStatus != "rate_limited" || st.RateLimitedUntil < minUntil {
			t.Fatalf("expected rate_limited_until >= %d, got %+v", minUntil, st)
		}

		// Subsequent forced call before backoff expiry must NOT hit upstream server.
		now = now.Add(5 * time.Minute)
		_, err = mgr.CheckUpdateWithOptions(context.Background(), "", true)
		if err == nil || hits != 1 {
			t.Fatalf("expected suppressed outbound call during backoff, hits=%d err=%v", hits, err)
		}
	})

	// Case B: 403 with X-RateLimit-Remaining: 0 and X-RateLimit-Reset sets backoff.
	t.Run("403_x_ratelimit", func(t *testing.T) {
		homeDir := t.TempDir()
		now := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
		resetAt := now.Add(45 * time.Minute)
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		}))
		defer srv.Close()

		mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
		mgr.SetBaseURLForTest(srv.URL)
		mgr.SetNowForTest(func() time.Time { return now })

		_, err := mgr.CheckUpdateWithOptions(context.Background(), "", true)
		if err == nil {
			t.Fatal("expected error on 403 rate limit")
		}
		st := mgr.Status()
		if st.LastCheckStatus != "rate_limited" || st.RateLimitedUntil < resetAt.UnixMilli() {
			t.Fatalf("expected backoff past X-RateLimit-Reset %d, got %+v", resetAt.UnixMilli(), st)
		}
		if _, err := mgr.CheckUpdateWithOptions(context.Background(), "", true); err == nil || hits != 1 {
			t.Fatalf("expected 403 backoff suppression, hits=%d err=%v", hits, err)
		}
	})

	// Case C: 200 OK with X-RateLimit-Remaining <= 5 preemptively backs off after succeeding.
	t.Run("200_low_quota", func(t *testing.T) {
		homeDir := t.TempDir()
		now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
		resetAt := now.Add(30 * time.Minute)
		manifest := PackManifest{
			ManifestVersion: 1,
			PackVersion:     "2.2.1.0",
			PackSerial:      2200001,
			Channel:         "stable",
			ReleasedAt:      now.Format(time.RFC3339),
			ExpiresAt:       now.Add(7 * 24 * time.Hour).Format(time.RFC3339),
		}
		raw, _ := json.Marshal(manifest)
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("X-RateLimit-Remaining", "3")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		}))
		defer srv.Close()

		mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
		mgr.SetBaseURLForTest(srv.URL)
		mgr.SetNowForTest(func() time.Time { return now })

		if _, err := mgr.CheckUpdateWithOptions(context.Background(), "", true); err != nil {
			t.Fatalf("200 low quota check failed: %v", err)
		}
		st := mgr.Status()
		if st.LastCheckStatus != "ok" || !st.UpdateAvailable || st.RateLimitedUntil < resetAt.UnixMilli() {
			t.Fatalf("expected ok + preemptive backoff, got %+v", st)
		}
		// Next call returns cached manifest with rate_limited status and no extra HTTP call.
		got, err := mgr.CheckUpdateWithOptions(context.Background(), "", true)
		if err != nil || got.PackVersion != "2.2.1.0" || hits != 1 {
			t.Fatalf("expected cached manifest during preemptive backoff, hits=%d err=%v", hits, err)
		}
		if mgr.Status().LastCheckStatus != "rate_limited" {
			t.Fatalf("expected rate_limited status, got %+v", mgr.Status())
		}
	})
}

func TestUpdaterTargetVersionValidationAndURL(t *testing.T) {
	homeDir := t.TempDir()
	now := time.Now().UTC()
	var requestedPath string
	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.2.1.0",
		PackSerial:      2200001,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(7 * 24 * time.Hour).Format(time.RFC3339),
	}
	raw, _ := json.Marshal(manifest)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
	mgr.SetBaseURLForTest(srv.URL)

	for _, bad := range []string{"../etc/passwd", "2.2.0/foo", "2.2.0?x=1", "2.2.0#frag", "..", ".hidden", "-flag", "v"} {
		if _, err := mgr.CheckUpdateForVersion(context.Background(), bad, ""); err == nil {
			t.Fatalf("expected rejection for target version %q", bad)
		}
	}

	got, err := mgr.CheckUpdateForVersion(context.Background(), "2.2.1", "")
	if err != nil {
		t.Fatalf("CheckUpdateForVersion(2.2.1) failed: %v", err)
	}
	if requestedPath != "/releases/download/v2.2.1/workpack-manifest.json" {
		t.Fatalf("unexpected target URL path: %s", requestedPath)
	}
	if got.PackVersion != "2.2.1.0" {
		t.Fatalf("unexpected manifest version: %s", got.PackVersion)
	}
}

func TestUpdaterAutoApplyDefersWhenBusyAndAppliesWhenIdleAndClosesCleanly(t *testing.T) {
	homeDir := t.TempDir()
	tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.2.1.0","pack_serial":2200001,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "auto-applied-v221",
	})
	plat := currentPlatformKey()
	var srv *httptest.Server
	var manifestHits atomic.Int32
	var manifestBytes []byte
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json"):
			manifestHits.Add(1)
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

	now := time.Now().UTC()
	manifest := PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.2.1.0",
		PackSerial:      2200001,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(7 * 24 * time.Hour).Format(time.RFC3339),
		CodexVersion:    "0.180.0",
		Compat:          PackCompat{MinAppVersion: "2.2.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]PackArtifact{
			plat: {
				URL:    srv.URL + "/MewHub-WorkPack-2.2.1.0-" + plat + ".tar.gz",
				SHA256: tarSHA,
				Size:   int64(len(tarBytes)),
			},
		},
	}
	manifestBytes, _ = json.Marshal(manifest)

	mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
	mgr.SetBaseURLForTest(srv.URL)
	mgr.SetTimingForTest(5*time.Minute, 25*time.Millisecond, 15*time.Millisecond)
	mgr.SetPolicy(UpdatePolicy{
		AutoCheckEnabled:   true,
		AutoApplyEnabled:   true,
		CheckIntervalHours: 24,
		Channel:            "stable",
	})

	notifiedCh := make(chan PackStatus, 1)
	mgr.SetOnUpdateAvailable(func(st PackStatus) {
		select {
		case notifiedCh <- st:
		default:
		}
	})

	var busy atomic.Bool
	busy.Store(true)
	isBusy := func() bool {
		return busy.Load()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.StartAutoUpdater(ctx, isBusy)
	defer mgr.Close()

	// Wait for initial check to discover update while busy.
	select {
	case st := <-notifiedCh:
		if !st.UpdateAvailable || st.AvailableVersion != "2.2.1.0" {
			t.Fatalf("unexpected update notification: %+v", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for auto-updater update notification")
	}

	// Let several idle-poll ticks elapse while busy: must NOT apply and must NOT re-call manifest endpoint!
	time.Sleep(80 * time.Millisecond)
	if st := mgr.Status(); st.CurrentVersion != "2.2.0" {
		t.Fatalf("expected auto-apply to defer while busy, got current=%s", st.CurrentVersion)
	}
	if hits := manifestHits.Load(); hits != 1 {
		t.Fatalf("expected no extra manifest hits during deferred idle polling, got %d", hits)
	}

	// Become idle; auto-updater should apply without re-fetching manifest.
	busy.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().CurrentVersion == "2.2.1.0" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := mgr.Status(); st.CurrentVersion != "2.2.1.0" || !st.Tentative {
		t.Fatalf("expected auto-apply to complete once idle, got %+v", st)
	}
	if hits := manifestHits.Load(); hits != 1 {
		t.Fatalf("expected deferred apply to reuse manifest without re-fetching, hits=%d", hits)
	}

	// Close() must stop cleanly and quickly.
	mgr.Close()
}

func TestUpdaterAuthoritativeCurrentVersionOverridesStaleState(t *testing.T) {
	homeDir := t.TempDir()
	stateDir := filepath.Join(homeDir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	staleJSON := `{"current_version":"2.2.0.0","available_version":"2.2.1","state":"confirmed","tentative":false}`
	statePath := filepath.Join(stateDir, updaterStateFileName)
	if err := os.WriteFile(statePath, []byte(staleJSON), 0o600); err != nil {
		t.Fatalf("write stale state: %v", err)
	}

	// Case 1: upgraded binary (2.2.1) overrides stale 2.2.0.0 and clears <= available_version.
	mgr := NewManager(homeDir, "2.2.1", "0.180.0", "stable", "", nil, nil)
	st := mgr.Status()
	if st.CurrentVersion != "2.2.1" || st.AvailableVersion != "" || st.UpdateAvailable {
		t.Fatalf("expected authoritative 2.2.1 with cleared available_version, got %+v", st)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read persisted state: %v", err)
	}
	var persisted persistedUpdaterState
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("unmarshal persisted state: %v", err)
	}
	if persisted.CurrentVersion != "2.2.1" || persisted.AvailableVersion != "" {
		t.Fatalf("expected persisted state updated to 2.2.1 / empty available, got %+v", persisted)
	}

	// Case 2: un-restarted older binary (2.0.1) overrides newer on-disk state (2.2.0.0).
	staleNewerJSON := `{"current_version":"2.2.0.0","available_version":"","state":"tentative","tentative":true}`
	if err := os.WriteFile(statePath, []byte(staleNewerJSON), 0o600); err != nil {
		t.Fatalf("write stale newer state: %v", err)
	}
	mgrOld := NewManager(homeDir, "2.0.1", "0.180.0", "stable", "", nil, nil)
	if got := mgrOld.Status().CurrentVersion; got != "2.0.1" {
		t.Fatalf("expected running binary version 2.0.1 to override stale state, got %q", got)
	}
	rawOld, _ := os.ReadFile(statePath)
	var persistedOld persistedUpdaterState
	_ = json.Unmarshal(rawOld, &persistedOld)
	if persistedOld.CurrentVersion != "2.0.1" {
		t.Fatalf("expected persisted current_version=2.0.1, got %q", persistedOld.CurrentVersion)
	}
}

func TestUpdaterRequestRestartOnChunkUploadAndAutoUpdate(t *testing.T) {
	t.Run("chunk_upload_upgrade", func(t *testing.T) {
		homeDir := t.TempDir()
		tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
			"pack.json":   `{"pack_version":"2.2.1","pack_serial":2200100,"codex_version":"0.180.0"}`,
			"bin/mewhubd": "chunked-v221",
		})
		var sawRestartingStage atomic.Bool
		var gotReason atomic.Value
		mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", func(ev ProgressEvent) {
			if ev.Stage == "restarting" && ev.Progress == 0.98 && ev.Version == "2.2.1" {
				sawRestartingStage.Store(true)
			}
		}, nil)
		mgr.SetOnRestartRequested(func(reason string) {
			gotReason.Store(reason)
		})

		req := httptest.NewRequest(http.MethodPost, "/api/v1/pack/upload", bytes.NewReader(tarBytes))
		req.Header.Set("X-Upload-Id", "restart-test")
		req.Header.Set("X-Chunk-Offset", "0")
		req.Header.Set("X-Total-Size", strconv.Itoa(len(tarBytes)))
		req.Header.Set("X-Expected-SHA256", tarSHA)
		rec := httptest.NewRecorder()
		mgr.HandleChunkUpload(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"applied":true`) || !strings.Contains(rec.Body.String(), `"restarting":true`) {
			t.Fatalf("chunk upload failed: %d %s", rec.Code, rec.Body.String())
		}
		if !sawRestartingStage.Load() {
			t.Fatal("expected restarting progress event at 0.98")
		}
		if reason, _ := gotReason.Load().(string); reason != "chunk_upload_upgrade" {
			t.Fatalf("expected restart reason chunk_upload_upgrade, got %q", reason)
		}
	})

	t.Run("auto_update", func(t *testing.T) {
		homeDir := t.TempDir()
		tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
			"pack.json":   `{"pack_version":"2.2.1","pack_serial":2200100,"codex_version":"0.180.0"}`,
			"bin/mewhubd": "auto-v221",
		})
		plat := currentPlatformKey()
		var srv *httptest.Server
		var manifestBytes []byte
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

		now := time.Now().UTC()
		manifest := PackManifest{
			ManifestVersion: 1,
			PackVersion:     "2.2.1",
			PackSerial:      2200100,
			Channel:         "stable",
			ReleasedAt:      now.Format(time.RFC3339),
			ExpiresAt:       now.Add(7 * 24 * time.Hour).Format(time.RFC3339),
			CodexVersion:    "0.180.0",
			Compat:          PackCompat{MinAppVersion: "2.2.0", ProtocolVersion: 1, SchemaVersion: 3},
			Artifacts: map[string]PackArtifact{
				plat: {URL: srv.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			},
		}
		manifestBytes, _ = json.Marshal(manifest)

		restartCh := make(chan string, 1)
		mgr := NewManager(homeDir, "2.2.0", "0.180.0", "stable", "", nil, nil)
		mgr.SetBaseURLForTest(srv.URL)
		mgr.SetTimingForTest(5*time.Minute, 20*time.Millisecond, 10*time.Millisecond)
		mgr.SetOnRestartRequested(func(reason string) {
			select {
			case restartCh <- reason:
			default:
			}
		})
		mgr.SetPolicy(UpdatePolicy{
			AutoCheckEnabled:   true,
			AutoApplyEnabled:   true,
			CheckIntervalHours: 24,
			Channel:            "stable",
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mgr.StartAutoUpdater(ctx, nil)
		defer mgr.Close()

		select {
		case reason := <-restartCh:
			if reason != "auto_update" {
				t.Fatalf("expected restart reason auto_update, got %q", reason)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for auto_update restart callback")
		}
	})
}

func TestUpdaterReconcilesWatchdogConfirmationWithoutClobber(t *testing.T) {
	writeStateFile := func(t *testing.T, homeDir string, st persistedUpdaterState) string {
		t.Helper()
		stateDir := filepath.Join(homeDir, "state")
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatalf("mkdir state: %v", err)
		}
		path := filepath.Join(stateDir, updaterStateFileName)
		raw, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			t.Fatalf("marshal state: %v", err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatalf("write state: %v", err)
		}
		return path
	}

	readStateFile := func(t *testing.T, path string) persistedUpdaterState {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read state: %v", err)
		}
		var st persistedUpdaterState
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("unmarshal state: %v", err)
		}
		return st
	}

	t.Run("status_and_set_policy_preserve_confirmed", func(t *testing.T) {
		homeDir := t.TempDir()
		statePath := writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:  "2.2.1",
			PreviousVersion: "2.2.0",
			State:           "tentative",
			Tentative:       true,
			LastError:       "stale trial warning",
		})
		mgr := NewManager(homeDir, "2.2.1", "0.180.0", "stable", "", nil, nil)

		// Simulate mewhub-watchdog confirming the release out-of-process.
		writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			PreviousVersion:  "2.2.0",
			State:            "confirmed",
			Tentative:        false,
			TentativeCrashes: 0,
			LastError:        "",
		})

		st := mgr.Status()
		if st.State != "confirmed" || st.Tentative || st.LastError != "" {
			t.Fatalf("expected Status() reconciled to confirmed with cleared error, got %+v", st)
		}

		// Calling SetPolicy invokes saveStateLocked(); disk must stay confirmed.
		mgr.SetPolicy(UpdatePolicy{
			AutoCheckEnabled:   true,
			AutoApplyEnabled:   false,
			CheckIntervalHours: 12,
			Channel:            "stable",
		})
		disk := readStateFile(t, statePath)
		if disk.State != "confirmed" || disk.Tentative || disk.TentativeCrashes != 0 || disk.LastError != "" {
			t.Fatalf("expected disk to stay confirmed after SetPolicy, got %+v", disk)
		}
	})

	t.Run("save_state_without_prior_status_preserves_confirmed_and_rolled_back", func(t *testing.T) {
		// Confirmed without calling Status() first (mirrors autoUpdateLoop startup check).
		homeDir := t.TempDir()
		statePath := writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion: "2.2.1",
			State:          "tentative",
			Tentative:      true,
		})
		mgr := NewManager(homeDir, "2.2.1", "0.180.0", "stable", "", nil, nil)

		writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			State:            "confirmed",
			Tentative:        false,
			TentativeCrashes: 0,
			LastError:        "",
		})
		mgr.SetPolicy(UpdatePolicy{
			AutoCheckEnabled:   false,
			CheckIntervalHours: 24,
			Channel:            "stable",
		})
		disk := readStateFile(t, statePath)
		if disk.State != "confirmed" || disk.Tentative {
			t.Fatalf("expected saveStateLocked to preserve watchdog confirmation, got %+v", disk)
		}
		if st := mgr.Status(); st.State != "confirmed" || st.Tentative {
			t.Fatalf("expected in-memory status updated to confirmed, got %+v", st)
		}

		// Watchdog rolled_back on same CurrentVersion preserves state and LastError.
		rbHome := t.TempDir()
		rbStatePath := writeStateFile(t, rbHome, persistedUpdaterState{
			CurrentVersion: "2.2.1",
			State:          "tentative",
			Tentative:      true,
		})
		rbMgr := NewManager(rbHome, "2.2.1", "0.180.0", "stable", "", nil, nil)
		writeStateFile(t, rbHome, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			State:            "rolled_back",
			Tentative:        false,
			TentativeCrashes: 0,
			LastError:        "auto-rolled back by watchdog",
		})
		rbMgr.SetPolicy(UpdatePolicy{
			AutoCheckEnabled:   false,
			CheckIntervalHours: 24,
			Channel:            "stable",
		})
		rbDisk := readStateFile(t, rbStatePath)
		if rbDisk.State != "rolled_back" || rbDisk.Tentative || rbDisk.LastError != "auto-rolled back by watchdog" {
			t.Fatalf("expected rolled_back state and error preserved, got %+v", rbDisk)
		}
	})

	t.Run("preserves_external_crash_counter_and_rolls_back_on_second_crash", func(t *testing.T) {
		homeDir := t.TempDir()
		prevDir := filepath.Join(homeDir, "releases", "2.2.0")
		curDir := filepath.Join(homeDir, "releases", "2.2.1")
		if err := os.MkdirAll(prevDir, 0o755); err != nil {
			t.Fatalf("mkdir prevDir: %v", err)
		}
		if err := os.MkdirAll(curDir, 0o755); err != nil {
			t.Fatalf("mkdir curDir: %v", err)
		}
		if err := os.Symlink(prevDir, filepath.Join(homeDir, "previous")); err != nil {
			t.Fatalf("symlink previous: %v", err)
		}
		if err := os.Symlink(curDir, filepath.Join(homeDir, "current")); err != nil {
			t.Fatalf("symlink current: %v", err)
		}

		statePath := writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			PreviousVersion:  "2.2.0",
			State:            "tentative",
			Tentative:        true,
			TentativeCrashes: 0,
		})
		mgr := NewManager(homeDir, "2.2.1", "0.180.0", "stable", "", nil, nil)

		// Watchdog records 1st crash externally.
		writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			PreviousVersion:  "2.2.0",
			State:            "tentative",
			Tentative:        true,
			TentativeCrashes: 1,
		})

		mgr.SetPolicy(UpdatePolicy{
			AutoCheckEnabled:   true,
			CheckIntervalHours: 24,
			Channel:            "stable",
		})
		disk := readStateFile(t, statePath)
		if !disk.Tentative || disk.State != "tentative" || disk.TentativeCrashes != 1 {
			t.Fatalf("expected external tentative_crashes=1 preserved, got %+v", disk)
		}

		// Next crash hits tentativeCrashLimit (2) and triggers rollback.
		rolled, err := mgr.RecordCrashAndMaybeRollback()
		if err != nil || !rolled {
			t.Fatalf("expected 2nd combined crash to roll back: rolled=%v err=%v", rolled, err)
		}
		if st := mgr.Status(); st.CurrentVersion != "2.2.0" || st.Tentative || st.State != "rolled_back" {
			t.Fatalf("unexpected status after rollback: %+v", st)
		}
	})

	t.Run("same_version_reapply_enters_tentative_without_reverting", func(t *testing.T) {
		homeDir := t.TempDir()
		statePath := writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			PreviousVersion:  "2.2.0",
			PackSerial:       2200100,
			State:            "confirmed",
			Tentative:        false,
			TentativeCrashes: 0,
		})
		mgr := NewManager(homeDir, "2.2.1", "0.180.0", "stable", "", nil, nil)

		tarBytes, tarSHA := buildTestTarGz(t, map[string]string{
			"pack.json":   `{"pack_version":"2.2.1","pack_serial":2200100,"codex_version":"0.180.0"}`,
			"bin/mewhubd": "v221-reapplied",
		})
		tarPath := filepath.Join(homeDir, "reapply.tar.gz")
		if err := os.WriteFile(tarPath, tarBytes, 0o600); err != nil {
			t.Fatalf("write tarball: %v", err)
		}

		if err := mgr.ApplyFromTarball(context.Background(), tarPath, tarSHA, nil, ""); err != nil {
			t.Fatalf("ApplyFromTarball same version failed: %v", err)
		}
		disk := readStateFile(t, statePath)
		if disk.CurrentVersion != "2.2.1" || !disk.Tentative || disk.State != "tentative" || disk.TentativeCrashes != 0 {
			t.Fatalf("expected same-version re-apply to persist tentative=true, got %+v", disk)
		}
		if st := mgr.Status(); st.CurrentVersion != "2.2.1" || !st.Tentative || st.State != "tentative" {
			t.Fatalf("expected Status() to remain tentative after same-version re-apply, got %+v", st)
		}
	})

	t.Run("mark_confirmed_does_not_adopt_stale_crash_count", func(t *testing.T) {
		homeDir := t.TempDir()
		statePath := writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			State:            "tentative",
			Tentative:        true,
			TentativeCrashes: 1,
		})
		mgr := NewManager(homeDir, "2.2.1", "0.180.0", "stable", "", nil, nil)
		if err := mgr.MarkConfirmed(); err != nil {
			t.Fatalf("MarkConfirmed: %v", err)
		}
		disk := readStateFile(t, statePath)
		if disk.Tentative || disk.State != "confirmed" || disk.TentativeCrashes != 0 {
			t.Fatalf("expected confirmed state with 0 crashes, got %+v", disk)
		}
	})

	t.Run("upgrade_clears_stale_rolled_back_and_last_error", func(t *testing.T) {
		homeDir := t.TempDir()
		statePath := writeStateFile(t, homeDir, persistedUpdaterState{
			CurrentVersion:   "2.2.1",
			PreviousVersion:  "2.2.0",
			State:            "rolled_back",
			Tentative:        false,
			TentativeCrashes: 2,
			LastError:        "tentative_crash_rollback",
		})
		mgr := NewManager(homeDir, "2.3.0", "0.180.0", "stable", "", nil, nil)
		st := mgr.Status()
		if st.CurrentVersion != "2.3.0" || st.State != "confirmed" || st.Tentative || st.LastError != "" {
			t.Fatalf("expected stale rolled_back cleared on upgrade to 2.3.0, got %+v", st)
		}
		disk := readStateFile(t, statePath)
		if disk.CurrentVersion != "2.3.0" || disk.State != "confirmed" || disk.TentativeCrashes != 0 || disk.LastError != "" {
			t.Fatalf("expected clean confirmed state persisted to disk, got %+v", disk)
		}
	})
}

func TestExtractTarGzSafeSymlinks(t *testing.T) {
	writeSymlinkTar := func(t *testing.T, linkName, target string, extraFiles map[string]string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "test.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create tar.gz: %v", err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for name, body := range extraFiles {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
				t.Fatalf("write file header: %v", err)
			}
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatalf("write file body: %v", err)
			}
		}
		if err := tw.WriteHeader(&tar.Header{Name: linkName, Typeflag: tar.TypeSymlink, Linkname: target}); err != nil {
			t.Fatalf("write symlink header: %v", err)
		}
		if err := tw.Close(); err != nil {
			t.Fatalf("close tar: %v", err)
		}
		if err := gz.Close(); err != nil {
			t.Fatalf("close gzip: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close file: %v", err)
		}
		return p
	}

	// Internal relative symlink (a/b -> ../c) is allowed.
	okTar := writeSymlinkTar(t, "a/b", "../c", map[string]string{"c": "hello"})
	okDest := t.TempDir()
	if err := extractTarGzSafe(okTar, okDest); err != nil {
		t.Fatalf("expected internal relative symlink allowed, got %v", err)
	}
	gotLink, err := os.Readlink(filepath.Join(okDest, "a", "b"))
	if err != nil || gotLink != "../c" {
		t.Fatalf("unexpected symlink target: %q err=%v", gotLink, err)
	}
	if data, err := os.ReadFile(filepath.Join(okDest, "a", "b")); err != nil || string(data) != "hello" {
		t.Fatalf("reading through symlink failed: %q err=%v", data, err)
	}

	// Escaping relative symlink (a/b -> ../../etc/passwd) is rejected.
	escTar := writeSymlinkTar(t, "a/b", "../../etc/passwd", nil)
	if err := extractTarGzSafe(escTar, t.TempDir()); err == nil || !strings.Contains(err.Error(), "unsafe symlink target") {
		t.Fatalf("expected escaping symlink rejection, got %v", err)
	}

	// Absolute symlink (a/b -> /etc/passwd) is rejected.
	absTar := writeSymlinkTar(t, "a/b", "/etc/passwd", nil)
	if err := extractTarGzSafe(absTar, t.TempDir()); err == nil || !strings.Contains(err.Error(), "unsafe symlink target") {
		t.Fatalf("expected absolute symlink rejection, got %v", err)
	}
}

func TestSetAgentRuntimeInfoInStatus(t *testing.T) {
	homeDir := t.TempDir()
	mgr := NewManager(homeDir, "2.5.0", "0.180.0", "stable", "", nil, nil)
	mgr.SetAgentRuntimeInfo(" claude ", " 2.1.76 ", " 2.1.76 ")

	st := mgr.Status()
	if st.AgentKind != "claude" || st.AgentCLIVersion != "2.1.76" || st.ClaudeVersion != "2.1.76" || st.CodexVersion != "" {
		t.Fatalf("unexpected runtime info in Status(): %+v", st)
	}

	// Ensure persistence remains unaffected by runtime-only fields.
	mgr.SetPolicy(UpdatePolicy{
		AutoCheckEnabled:   true,
		AutoApplyEnabled:   false,
		CheckIntervalHours: 24,
		Channel:            "stable",
	})
	raw, err := os.ReadFile(filepath.Join(homeDir, "state", updaterStateFileName))
	if err != nil {
		t.Fatalf("read updater-state.json: %v", err)
	}
	body := string(raw)
	for _, forbidden := range []string{`"agent_kind"`, `"claude_version"`, `"opencode_version"`, `"agent_cli_version"`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("updater-state.json must not persist runtime-only field %s:\n%s", forbidden, body)
		}
	}

	mgr.SetAgentRuntimeInfo("opencode", "2.6.7", "")
	stOC := mgr.Status()
	if stOC.AgentKind != "opencode" || stOC.AgentCLIVersion != "2.6.7" || stOC.OpenCodeVersion != "2.6.7" || stOC.ClaudeVersion != "" || stOC.CodexVersion != "" {
		t.Fatalf("unexpected opencode runtime info in Status(): %+v", stOC)
	}
	mgr.SetOpenCodeVersion("2.6.8")
	if got := mgr.Status().OpenCodeVersion; got != "2.6.8" {
		t.Fatalf("SetOpenCodeVersion did not update Status(): got %q", got)
	}
}

