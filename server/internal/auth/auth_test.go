package auth

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/config"
)

func TestAccessSecretArgon2id(t *testing.T) {
	secret, err := GenerateAccessSecret()
	if err != nil {
		t.Fatalf("GenerateAccessSecret: %v", err)
	}
	if !strings.HasPrefix(secret, AccessSecretPrefix) {
		t.Fatalf("unexpected prefix: %s", secret)
	}
	if len(secret) < len(AccessSecretPrefix)+43 {
		t.Fatalf("secret too short (must be 256-bit): %d", len(secret))
	}

	hash, err := HashAccessSecret(secret)
	if err != nil {
		t.Fatalf("HashAccessSecret: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("unexpected hash format: %s", hash)
	}
	if !VerifyAccessSecret(secret, hash) {
		t.Fatalf("expected valid secret to verify")
	}
	if VerifyAccessSecret(secret+"x", hash) {
		t.Fatalf("expected tampered secret to fail")
	}
}

func TestConnectRateLimitBanAndDPoP(t *testing.T) {
	tmp := t.TempDir()
	db, err := OpenDeviceDB(filepath.Join(tmp, "auth.db"))
	if err != nil {
		t.Fatalf("OpenDeviceDB: %v", err)
	}
	defer db.Close()

	cfg := config.DefaultConfig()
	if err := config.EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	secret, err := GenerateAccessSecret()
	if err != nil {
		t.Fatalf("GenerateAccessSecret: %v", err)
	}
	cfg.AccessSecretHash, err = HashAccessSecret(secret)
	if err != nil {
		t.Fatalf("HashAccessSecret: %v", err)
	}

	cfgPath := filepath.Join(tmp, "config.json")
	mgr, err := NewManager(ManagerOptions{
		Config:       cfg,
		ConfigPath:   cfgPath,
		DB:           db,
		CertPin:      "sha256/TESTPIN",
		CertPinShort: "A1B2-C3D4-E5F6-7890",
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
	mgr.SetClock(func() time.Time { return now })

	devPub, devPriv, _ := ed25519.GenerateKey(rand.Reader)
	devX, _ := ecdh.X25519().GenerateKey(rand.Reader)

	badReq := ConnectRequest{
		AccessSecret: "mew_live_wrong",
		DeviceID:     "dev_phone_1",
		Name:         "iPhone",
		Platform:     "ios",
		Ed25519Pub:   base64.RawURLEncoding.EncodeToString(devPub),
		X25519Pub:    base64.RawURLEncoding.EncodeToString(devX.PublicKey().Bytes()),
	}

	// 4 consecutive failures -> ErrInvalidSecret; 5th failure triggers 15-minute IP ban.
	for i := 1; i <= 4; i++ {
		_, _, err := mgr.Connect("198.51.100.10", badReq)
		if !errors.Is(err, ErrInvalidSecret) {
			t.Fatalf("attempt %d: expected ErrInvalidSecret, got %v", i, err)
		}
	}
	_, retryAfter, err := mgr.Connect("198.51.100.10", badReq)
	if !errors.Is(err, ErrIPBanned) {
		t.Fatalf("attempt 5: expected ErrIPBanned, got %v", err)
	}
	if retryAfter < 14*time.Minute {
		t.Fatalf("expected ~15m ban, got %v", retryAfter)
	}

	// Even with the right secret, banned IP is still rejected.
	goodReq := badReq
	goodReq.AccessSecret = secret
	if _, _, err := mgr.Connect("198.51.100.10", goodReq); !errors.Is(err, ErrIPBanned) {
		t.Fatalf("expected banned IP rejection, got %v", err)
	}

	// Advance 16 minutes -> ban expires and connect succeeds.
	now = now.Add(16 * time.Minute)
	resp, _, err := mgr.Connect("198.51.100.10", goodReq)
	if err != nil {
		t.Fatalf("Connect after ban expiry: %v", err)
	}
	if resp.AccessToken == "" || resp.NodeID != cfg.NodeID || resp.E2EEPub != cfg.NodeX25519Pub {
		t.Fatalf("unexpected connect response: %+v", resp)
	}

	// Valid DPoP + Bearer request succeeds.
	dpop, err := SignDPoPHeader("dev_phone_1", devPriv, http.MethodPost, "/api/v1/sync/snapshot", now.Unix(), "nonce-1")
	if err != nil {
		t.Fatalf("SignDPoPHeader: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	req.Header.Set(DPoPHeaderName, dpop)

	dev, err := mgr.VerifyRequest(req)
	if err != nil || dev.DeviceID != "dev_phone_1" {
		t.Fatalf("VerifyRequest failed: dev=%+v err=%v", dev, err)
	}

	// Replay with same nonce must fail with ErrDPoPReplay.
	if _, err := mgr.VerifyRequest(req); !errors.Is(err, ErrDPoPReplay) {
		t.Fatalf("expected ErrDPoPReplay, got %v", err)
	}

	// Expired timestamp (>120s) must fail with ErrDPoPExpired.
	staleDpop, _ := SignDPoPHeader("dev_phone_1", devPriv, http.MethodPost, "/api/v1/sync/snapshot", now.Add(-125*time.Second).Unix(), "nonce-2")
	staleReq := httptest.NewRequest(http.MethodPost, "/api/v1/sync/snapshot", nil)
	staleReq.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	staleReq.Header.Set(DPoPHeaderName, staleDpop)
	if _, err := mgr.VerifyRequest(staleReq); !errors.Is(err, ErrDPoPExpired) {
		t.Fatalf("expected ErrDPoPExpired, got %v", err)
	}

	// RevokeDevice invalidates both Bearer token and DPoP immediately.
	if err := mgr.RevokeDevice("dev_phone_1"); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	freshDpop, _ := SignDPoPHeader("dev_phone_1", devPriv, http.MethodGet, "/api/v1/sessions", now.Unix(), "nonce-3")
	revokedReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	revokedReq.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	revokedReq.Header.Set(DPoPHeaderName, freshDpop)
	if _, err := mgr.VerifyRequest(revokedReq); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after revoke, got %v", err)
	}
	if _, err := mgr.VerifyDPoPOnly(revokedReq); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("expected ErrDeviceRevoked on DPoP-only check, got %v", err)
	}

	// RotateAccessSecret updates hash and persists config.
	newSecret, err := mgr.RotateAccessSecret()
	if err != nil {
		t.Fatalf("RotateAccessSecret: %v", err)
	}
	if newSecret == secret {
		t.Fatalf("expected new rotated secret")
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !VerifyAccessSecret(newSecret, reloaded.AccessSecretHash) {
		t.Fatalf("reloaded hash did not verify new secret")
	}
}

func TestPairURIRoundTrip(t *testing.T) {
	uri, err := BuildPairURI(PairPayload{
		NodeID:       "ed25519:abc",
		NodeName:     "tokyo-vps",
		Address:      "203.0.113.9",
		Port:         8443,
		UseTLS:       true,
		CertPin:      "sha256/pin123",
		CertPinShort: "A1B2-C3D4-E5F6-7890",
		E2EEPub:      "x25519pub",
		AccessSecret: "mew_live_secret",
	})
	if err != nil {
		t.Fatalf("BuildPairURI: %v", err)
	}
	if !strings.HasPrefix(uri, "mewhub://pair/v1?d=") {
		t.Fatalf("unexpected URI: %s", uri)
	}
	parsed, err := ParsePairURI(uri)
	if err != nil {
		t.Fatalf("ParsePairURI: %v", err)
	}
	if parsed.NodeName != "tokyo-vps" || parsed.AccessSecret != "mew_live_secret" || parsed.Port != 8443 {
		t.Fatalf("parsed mismatch: %+v", parsed)
	}
	if parsed.AgentKind != "" || parsed.EngineID != "" {
		t.Fatalf("expected empty optional agent fields for legacy payload, got %+v", parsed)
	}

	claudeURI, err := BuildPairURI(PairPayload{
		NodeID:       "ed25519:claude",
		NodeName:     "tokyo-claude",
		Address:      "203.0.113.10",
		Port:         8445,
		UseTLS:       true,
		E2EEPub:      "x25519pub",
		AccessSecret: "mew_live_claude",
		AgentKind:    "claude",
		EngineID:     "claude-code",
	})
	if err != nil {
		t.Fatalf("BuildPairURI(claude): %v", err)
	}
	parsedClaude, err := ParsePairURI(claudeURI)
	if err != nil {
		t.Fatalf("ParsePairURI(claude): %v", err)
	}
	if parsedClaude.AgentKind != "claude" || parsedClaude.EngineID != "claude-code" || parsedClaude.Port != 8445 {
		t.Fatalf("claude pair payload mismatch: %+v", parsedClaude)
	}

	ocURI, err := BuildPairURI(PairPayload{
		NodeID:       "ed25519:opencode",
		NodeName:     "tokyo-opencode",
		Address:      "203.0.113.11",
		Port:         8447,
		UseTLS:       true,
		E2EEPub:      "x25519pub",
		AccessSecret: "mew_live_opencode",
		AgentKind:    "opencode",
		EngineID:     "opencode",
	})
	if err != nil {
		t.Fatalf("BuildPairURI(opencode): %v", err)
	}
	parsedOC, err := ParsePairURI(ocURI)
	if err != nil {
		t.Fatalf("ParsePairURI(opencode): %v", err)
	}
	if parsedOC.AgentKind != "opencode" || parsedOC.EngineID != "opencode" || parsedOC.Port != 8447 {
		t.Fatalf("opencode pair payload mismatch: %+v", parsedOC)
	}
}

func TestDPoPPercentEncodedPath(t *testing.T) {
	cfg := config.DefaultConfig()
	if err := config.EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	secret, err := GenerateAccessSecret()
	if err != nil {
		t.Fatalf("GenerateAccessSecret: %v", err)
	}
	cfg.AccessSecretHash, err = HashAccessSecret(secret)
	if err != nil {
		t.Fatalf("HashAccessSecret: %v", err)
	}

	mgr, err := NewManager(ManagerOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	mgr.SetClock(func() time.Time { return now })

	devPub, devPriv, _ := ed25519.GenerateKey(rand.Reader)
	devX, _ := ecdh.X25519().GenerateKey(rand.Reader)
	resp, _, err := mgr.Connect("127.0.0.1", ConnectRequest{
		AccessSecret: secret,
		DeviceID:     "dev_enc_1",
		Name:         "FlutterClient",
		Platform:     "ios",
		Ed25519Pub:   base64.RawURLEncoding.EncodeToString(devPub),
		X25519Pub:    base64.RawURLEncoding.EncodeToString(devX.PublicKey().Bytes()),
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	encodedTarget := "/api/v1/workspaces/my%20repo%2Fsub/tree"
	decodedPath := "/api/v1/workspaces/my repo/sub/tree"

	// 1. Client signs percent-encoded EscapedPath() -> MUST succeed.
	dpopEncoded, err := SignDPoPHeader("dev_enc_1", devPriv, http.MethodGet, encodedTarget, now.Unix(), "enc-nonce-1")
	if err != nil {
		t.Fatalf("SignDPoPHeader encoded: %v", err)
	}
	req1 := httptest.NewRequest(http.MethodGet, encodedTarget, nil)
	req1.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	req1.Header.Set(DPoPHeaderName, dpopEncoded)
	if req1.URL.Path != decodedPath || req1.URL.EscapedPath() != encodedTarget {
		t.Fatalf("unexpected URL parsing: path=%q escaped=%q", req1.URL.Path, req1.URL.EscapedPath())
	}
	if _, err := mgr.VerifyRequest(req1); err != nil {
		t.Fatalf("expected EscapedPath DPoP to verify, got %v", err)
	}

	// Replaying the exact same encoded DPoP nonce MUST still fail with ErrDPoPReplay.
	if _, err := mgr.VerifyRequest(req1); !errors.Is(err, ErrDPoPReplay) {
		t.Fatalf("expected ErrDPoPReplay on replayed encoded DPoP, got %v", err)
	}

	// 2. Client signs decoded Path -> MUST ALSO succeed.
	dpopDecoded, err := SignDPoPHeader("dev_enc_1", devPriv, http.MethodGet, decodedPath, now.Unix(), "enc-nonce-2")
	if err != nil {
		t.Fatalf("SignDPoPHeader decoded: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodGet, encodedTarget, nil)
	req2.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	req2.Header.Set(DPoPHeaderName, dpopDecoded)
	if _, err := mgr.VerifyRequest(req2); err != nil {
		t.Fatalf("expected decoded Path DPoP to verify, got %v", err)
	}

	// 3. Mismatched path MUST fail with ErrInvalidDPoP.
	dpopWrong, _ := SignDPoPHeader("dev_enc_1", devPriv, http.MethodGet, "/api/v1/workspaces/other/tree", now.Unix(), "enc-nonce-3")
	req3 := httptest.NewRequest(http.MethodGet, encodedTarget, nil)
	req3.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	req3.Header.Set(DPoPHeaderName, dpopWrong)
	if _, err := mgr.VerifyRequest(req3); !errors.Is(err, ErrInvalidDPoP) {
		t.Fatalf("expected ErrInvalidDPoP for mismatched path, got %v", err)
	}
}

