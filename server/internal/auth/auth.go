package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite"

	"github.com/mizaawa/mewhub/server/internal/config"
)

const (
	AccessSecretPrefix = "mew_live_"
	DPoPHeaderName     = "X-MewHub-DPoP"

	argonMemoryKiB uint32 = 64 * 1024 // 64 MiB
	argonTime      uint32 = 3
	argonThreads   uint8  = 2
	argonKeyLen    uint32 = 32
	argonSaltLen          = 16

	maxConsecutiveFailures = 5
	ipBanDuration          = 15 * time.Minute
	dpopMaxSkew            = 120 * time.Second
	defaultTokenTTL        = 1 * time.Hour
)

var (
	ErrRateLimited       = errors.New("too many requests")
	ErrIPBanned          = errors.New("ip temporarily banned due to failed authentication attempts")
	ErrInvalidSecret     = errors.New("invalid access secret")
	ErrInvalidDeviceKeys = errors.New("invalid device public keys")
	ErrUnauthorized      = errors.New("unauthorized")
	ErrDeviceRevoked     = errors.New("device has been revoked")
	ErrDeviceNotFound    = errors.New("device not found")
	ErrInvalidDPoP       = errors.New("invalid DPoP proof")
	ErrDPoPReplay        = errors.New("replayed DPoP nonce")
	ErrDPoPExpired       = errors.New("DPoP timestamp outside allowed window")
)

// GenerateAccessSecret creates a 256-bit high-entropy secret formatted as mew_live_<base64url>.
func GenerateAccessSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random secret: %w", err)
	}
	return AccessSecretPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashAccessSecret hashes a plaintext access secret using Argon2id and returns a PHC-encoded string.
func HashAccessSecret(secret string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("empty access secret")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	hash := argon2.IDKey([]byte(secret), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemoryKiB,
		argonTime,
		argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// VerifyAccessSecret validates secret against a PHC-encoded Argon2id hash in constant time.
func VerifyAccessSecret(secret, encodedHash string) bool {
	if secret == "" || encodedHash == "" {
		return false
	}
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var mem, t uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &t, &threads); err != nil {
		return false
	}
	if mem == 0 || t == 0 || threads == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expected) == 0 {
		return false
	}
	derived := argon2.IDKey([]byte(secret), salt, t, mem, threads, uint32(len(expected)))
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

// Device represents a paired client device.
type Device struct {
	DeviceID   string `json:"device_id"`
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	Ed25519Pub string `json:"ed25519_pub"` // canonical raw base64url
	X25519Pub  string `json:"x25519_pub"`  // canonical raw base64url
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
	Revoked    bool   `json:"revoked"`
	RevokedAt  int64  `json:"revoked_at,omitempty"`
}

// Ed25519PublicKey decodes the device's 32-byte Ed25519 public key.
func (d Device) Ed25519PublicKey() (ed25519.PublicKey, error) {
	b, err := decodeKeyMaterial(d.Ed25519Pub, "ed25519:")
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, ErrInvalidDeviceKeys
	}
	return ed25519.PublicKey(b), nil
}

// ConnectRequest is the body of POST /api/v1/auth/connect.
type ConnectRequest struct {
	AccessSecret string `json:"access_secret"`
	DeviceID     string `json:"device_id"`
	Name         string `json:"name"`
	Platform     string `json:"platform"`
	Ed25519Pub   string `json:"ed25519_pub"`
	X25519Pub    string `json:"x25519_pub"`
}

// ConnectResponse is returned by POST /api/v1/auth/connect.
type ConnectResponse struct {
	AccessToken     string         `json:"access_token"`
	TokenType       string         `json:"token_type"`
	ExpiresIn       int64          `json:"expires_in"`
	ExpiresAt       int64          `json:"expires_at"`
	DeviceID        string         `json:"device_id"`
	NodeID          string         `json:"node_id"`
	NodeName        string         `json:"node_name"`
	E2EEPub         string         `json:"e2ee_pub"`
	CertPin         string         `json:"cert_pin,omitempty"`
	CertPinShort    string         `json:"cert_pin_short,omitempty"`
	ProtocolVersion int            `json:"protocol_version"`
	Capabilities    map[string]any `json:"capabilities,omitempty"`
}

// DPoPProof is the decoded payload of X-MewHub-DPoP.
type DPoPProof struct {
	DeviceID string `json:"device_id"`
	TS       int64  `json:"ts"`
	Nonce    string `json:"nonce"`
	Method   string `json:"method"`
	Path     string `json:"path"`
	Sig      string `json:"sig"`
}

// PairEndpoint describes one reachable endpoint for a node.
type PairEndpoint struct {
	Type string `json:"type"` // public | lan | tailscale | domain
	URL  string `json:"url"`
}

// PairPayload is encoded into mewhub://pair/v1?d=<base64url_json>.
type PairPayload struct {
	V            int            `json:"v"`
	NodeID       string         `json:"node_id"`
	NodeName     string         `json:"node_name"`
	Address      string         `json:"address,omitempty"`
	Port         int            `json:"port,omitempty"`
	UseTLS       bool           `json:"use_tls"`
	Endpoints    []PairEndpoint `json:"endpoints,omitempty"`
	CertPin      string         `json:"cert_pin,omitempty"`
	CertPinShort string         `json:"cert_pin_short,omitempty"`
	E2EEPub      string         `json:"e2ee_pub"`
	AccessSecret string         `json:"access_secret,omitempty"`
	AgentKind    string         `json:"agent_kind,omitempty"`
	EngineID     string         `json:"engine_id,omitempty"`
}

// BuildPairURI encodes a PairPayload into mewhub://pair/v1?d=<base64url>.
func BuildPairURI(p PairPayload) (string, error) {
	if p.V == 0 {
		p.V = 1
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("marshal pair payload: %w", err)
	}
	return "mewhub://pair/v1?d=" + base64.RawURLEncoding.EncodeToString(raw), nil
}

// ParsePairURI parses a mewhub://pair/v1?d=... URI back into PairPayload.
func ParsePairURI(rawURI string) (*PairPayload, error) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return nil, fmt.Errorf("parse pair uri: %w", err)
	}
	if u.Scheme != "mewhub" || u.Host != "pair" {
		return nil, fmt.Errorf("unsupported pair uri scheme/host: %s://%s", u.Scheme, u.Host)
	}
	d := u.Query().Get("d")
	if d == "" {
		return nil, errors.New("missing d parameter in pair uri")
	}
	data, err := decodeFlexibleBase64(d)
	if err != nil {
		return nil, fmt.Errorf("decode pair payload: %w", err)
	}
	var payload PairPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("unmarshal pair payload: %w", err)
	}
	return &payload, nil
}

// RateLimiter enforces per-IP token bucket limits and 5-failure -> 15-minute bans.
type RateLimiter struct {
	mu           sync.Mutex
	buckets      map[string]*ipState
	burst        float64
	refillPerSec float64
	maxFailures  int
	banDuration  time.Duration
	now          func() time.Time
}

type ipState struct {
	tokens    float64
	lastCheck time.Time
	failures  int
	banUntil  time.Time
}

// NewRateLimiter creates an IP rate limiter with default burst=10, 0.5 req/s refill, 5 failures -> 15m ban.
func NewRateLimiter() *RateLimiter {
	return &RateLimiter{
		buckets:      make(map[string]*ipState),
		burst:        10,
		refillPerSec: 0.5,
		maxFailures:  maxConsecutiveFailures,
		banDuration:  ipBanDuration,
		now:          time.Now,
	}
}

// Allow checks whether an IP is currently permitted to attempt authentication.
// Returns (allowed, retryAfter, err).
func (rl *RateLimiter) Allow(ip string) (bool, time.Duration, error) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	st, ok := rl.buckets[ip]
	if !ok {
		st = &ipState{tokens: rl.burst, lastCheck: now}
		rl.buckets[ip] = st
	}

	if !st.banUntil.IsZero() && now.Before(st.banUntil) {
		return false, st.banUntil.Sub(now), ErrIPBanned
	}
	if !st.banUntil.IsZero() && !now.Before(st.banUntil) {
		st.banUntil = time.Time{}
		st.failures = 0
	}

	elapsed := now.Sub(st.lastCheck).Seconds()
	if elapsed > 0 {
		st.tokens += elapsed * rl.refillPerSec
		if st.tokens > rl.burst {
			st.tokens = rl.burst
		}
		st.lastCheck = now
	}

	if st.tokens < 1.0 {
		wait := time.Duration(((1.0 - st.tokens) / rl.refillPerSec) * float64(time.Second))
		if wait < time.Second {
			wait = time.Second
		}
		return false, wait, ErrRateLimited
	}
	st.tokens -= 1.0
	return true, 0, nil
}

// RecordFailure increments consecutive auth failures for ip and triggers a 15m ban at threshold.
func (rl *RateLimiter) RecordFailure(ip string) (banned bool, until time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	st, ok := rl.buckets[ip]
	if !ok {
		st = &ipState{tokens: rl.burst, lastCheck: now}
		rl.buckets[ip] = st
	}
	st.failures++
	if st.failures >= rl.maxFailures {
		st.banUntil = now.Add(rl.banDuration)
		return true, st.banUntil
	}
	return false, time.Time{}
}

// RecordSuccess clears consecutive failure streaks for ip.
func (rl *RateLimiter) RecordSuccess(ip string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if st, ok := rl.buckets[ip]; ok {
		st.failures = 0
		st.banUntil = time.Time{}
	}
}

type issuedToken struct {
	DeviceID  string
	ExpiresAt time.Time
}

// Manager coordinates access-secret auth, device persistence, short-lived Bearer tokens, and DPoP verification.
type Manager struct {
	mu           sync.RWMutex
	cfg          *config.ServerConfig
	configPath   string
	db           *sql.DB
	certPin      string
	certPinShort string
	capabilities func() map[string]any

	limiter  *RateLimiter
	tokens   map[string]issuedToken
	tokenTTL time.Duration
	nonces   map[string]time.Time
	now      func() time.Time
	memDevs  map[string]Device // fallback if db == nil
}

// ManagerOptions configures an auth Manager.
type ManagerOptions struct {
	Config       *config.ServerConfig
	ConfigPath   string
	DB           *sql.DB
	CertPin      string
	CertPinShort string
	TokenTTL     time.Duration
	Capabilities func() map[string]any
}

// NewManager initializes the auth manager and ensures the SQLite devices table exists.
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.Config == nil {
		return nil, errors.New("config is required")
	}
	ttl := opts.TokenTTL
	if ttl <= 0 {
		ttl = defaultTokenTTL
	}
	m := &Manager{
		cfg:          opts.Config,
		configPath:   opts.ConfigPath,
		db:           opts.DB,
		certPin:      opts.CertPin,
		certPinShort: opts.CertPinShort,
		capabilities: opts.Capabilities,
		limiter:      NewRateLimiter(),
		tokens:       make(map[string]issuedToken),
		tokenTTL:     ttl,
		nonces:       make(map[string]time.Time),
		now:          time.Now,
		memDevs:      make(map[string]Device),
	}
	if m.db != nil {
		if err := initDeviceSchema(m.db); err != nil {
			return nil, fmt.Errorf("init devices schema: %w", err)
		}
	}
	return m, nil
}

// OpenDeviceDB opens a standalone SQLite database file (for mewhubctl CLI commands).
func OpenDeviceDB(dbPath string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", pragma, err)
		}
	}
	if err := initDeviceSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func initDeviceSchema(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS devices (
			device_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			platform TEXT NOT NULL,
			ed25519_pub TEXT NOT NULL,
			x25519_pub TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			revoked INTEGER NOT NULL DEFAULT 0,
			revoked_at INTEGER NOT NULL DEFAULT 0
		);
	`)
	return err
}

// SetClock overrides the clock used by Manager and its RateLimiter (intended for tests).
func (m *Manager) SetClock(fn func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = fn
	m.limiter.mu.Lock()
	m.limiter.now = fn
	m.limiter.mu.Unlock()
}

// Connect authenticates a client via access_secret, registers or updates the device, and issues a short-lived Bearer token.
func (m *Manager) Connect(clientIP string, req ConnectRequest) (*ConnectResponse, time.Duration, error) {
	allowed, retryAfter, err := m.limiter.Allow(clientIP)
	if !allowed {
		return nil, retryAfter, err
	}

	m.mu.RLock()
	secretHash := m.cfg.AccessSecretHash
	m.mu.RUnlock()

	if !VerifyAccessSecret(req.AccessSecret, secretHash) {
		banned, until := m.limiter.RecordFailure(clientIP)
		if banned {
			return nil, until.Sub(m.now()), ErrIPBanned
		}
		return nil, 0, ErrInvalidSecret
	}

	edPub, err := decodeKeyMaterial(req.Ed25519Pub, "ed25519:")
	if err != nil || len(edPub) != ed25519.PublicKeySize {
		return nil, 0, ErrInvalidDeviceKeys
	}
	xPub, err := decodeKeyMaterial(req.X25519Pub, "x25519:")
	if err != nil || len(xPub) != 32 {
		return nil, 0, ErrInvalidDeviceKeys
	}
	if strings.TrimSpace(req.DeviceID) == "" {
		return nil, 0, errors.New("device_id is required")
	}

	m.limiter.RecordSuccess(clientIP)

	nowUnix := m.now().Unix()
	dev := Device{
		DeviceID:   strings.TrimSpace(req.DeviceID),
		Name:       strings.TrimSpace(req.Name),
		Platform:   strings.TrimSpace(req.Platform),
		Ed25519Pub: base64.RawURLEncoding.EncodeToString(edPub),
		X25519Pub:  base64.RawURLEncoding.EncodeToString(xPub),
		CreatedAt:  nowUnix,
		LastSeenAt: nowUnix,
		Revoked:    false,
	}
	if dev.Name == "" {
		dev.Name = dev.DeviceID
	}
	if dev.Platform == "" {
		dev.Platform = "unknown"
	}

	if err := m.upsertDevice(dev); err != nil {
		return nil, 0, fmt.Errorf("persist device: %w", err)
	}

	token, exp, err := m.mintToken(dev.DeviceID)
	if err != nil {
		return nil, 0, err
	}

	m.mu.RLock()
	nodeID := m.cfg.NodeID
	nodeName := m.cfg.NodeName
	e2eePub := m.cfg.NodeX25519Pub
	certPin := m.certPin
	certPinShort := m.certPinShort
	capFn := m.capabilities
	m.mu.RUnlock()

	var caps map[string]any
	if capFn != nil {
		caps = capFn()
	}

	return &ConnectResponse{
		AccessToken:     token,
		TokenType:       "Bearer",
		ExpiresIn:       int64(exp.Sub(m.now()).Seconds()),
		ExpiresAt:       exp.Unix(),
		DeviceID:        dev.DeviceID,
		NodeID:          nodeID,
		NodeName:        nodeName,
		E2EEPub:         e2eePub,
		CertPin:         certPin,
		CertPinShort:    certPinShort,
		ProtocolVersion: 1,
		Capabilities:    caps,
	}, 0, nil
}

// RefreshToken issues a fresh short-lived Bearer token after validating a device's DPoP signature.
func (m *Manager) RefreshToken(r *http.Request) (*ConnectResponse, error) {
	dev, err := m.VerifyDPoPOnly(r)
	if err != nil {
		return nil, err
	}
	token, exp, err := m.mintToken(dev.DeviceID)
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	nodeID := m.cfg.NodeID
	nodeName := m.cfg.NodeName
	e2eePub := m.cfg.NodeX25519Pub
	certPin := m.certPin
	certPinShort := m.certPinShort
	capFn := m.capabilities
	m.mu.RUnlock()

	var caps map[string]any
	if capFn != nil {
		caps = capFn()
	}
	return &ConnectResponse{
		AccessToken:     token,
		TokenType:       "Bearer",
		ExpiresIn:       int64(exp.Sub(m.now()).Seconds()),
		ExpiresAt:       exp.Unix(),
		DeviceID:        dev.DeviceID,
		NodeID:          nodeID,
		NodeName:        nodeName,
		E2EEPub:         e2eePub,
		CertPin:         certPin,
		CertPinShort:    certPinShort,
		ProtocolVersion: 1,
		Capabilities:    caps,
	}, nil
}

// VerifyRequest authenticates an HTTP/WS/SSE request using BOTH Bearer token and X-MewHub-DPoP proof.
func (m *Manager) VerifyRequest(r *http.Request) (*Device, error) {
	token := extractBearerToken(r)
	if token == "" {
		return nil, ErrUnauthorized
	}

	m.mu.RLock()
	tok, ok := m.tokens[token]
	now := m.now()
	m.mu.RUnlock()
	if !ok || now.After(tok.ExpiresAt) {
		return nil, ErrUnauthorized
	}

	dev, err := m.VerifyDPoPOnly(r)
	if err != nil {
		return nil, err
	}
	if dev.DeviceID != tok.DeviceID {
		return nil, ErrInvalidDPoP
	}
	return dev, nil
}

// VerifyDPoPOnly validates the X-MewHub-DPoP header (or "dpop" query param) against the stored device Ed25519 pubkey.
func (m *Manager) VerifyDPoPOnly(r *http.Request) (*Device, error) {
	rawHeader := strings.TrimSpace(r.Header.Get(DPoPHeaderName))
	if rawHeader == "" {
		rawHeader = strings.TrimSpace(r.URL.Query().Get("dpop"))
	}
	if rawHeader == "" {
		return nil, ErrInvalidDPoP
	}
	candidates := []string{r.URL.Path}
	if escaped := r.URL.EscapedPath(); escaped != "" && escaped != r.URL.Path {
		candidates = append(candidates, escaped)
	}
	return m.verifyDPoPHeaderPaths(rawHeader, r.Method, candidates...)
}

// VerifyDPoPHeader validates a raw base64url JSON DPoP header for the given method and path.
func (m *Manager) VerifyDPoPHeader(rawHeader, method, path string) (*Device, error) {
	return m.verifyDPoPHeaderPaths(rawHeader, method, path)
}

func (m *Manager) verifyDPoPHeaderPaths(rawHeader, method string, allowedPaths ...string) (*Device, error) {
	decoded, err := decodeFlexibleBase64(rawHeader)
	if err != nil {
		return nil, ErrInvalidDPoP
	}
	var proof DPoPProof
	if err := json.Unmarshal(decoded, &proof); err != nil {
		return nil, ErrInvalidDPoP
	}
	if proof.DeviceID == "" || proof.Nonce == "" || proof.Sig == "" {
		return nil, ErrInvalidDPoP
	}
	wantMethod := strings.ToUpper(strings.TrimSpace(method))
	if strings.ToUpper(strings.TrimSpace(proof.Method)) != wantMethod {
		return nil, ErrInvalidDPoP
	}
	matchedPath := ""
	for _, p := range allowedPaths {
		if proof.Path == p {
			matchedPath = p
			break
		}
	}
	if matchedPath == "" {
		return nil, ErrInvalidDPoP
	}

	now := m.now()
	proofTime := time.Unix(proof.TS, 0)
	skew := now.Sub(proofTime)
	if skew < 0 {
		skew = -skew
	}
	if skew > dpopMaxSkew {
		return nil, ErrDPoPExpired
	}

	dev, err := m.GetDevice(proof.DeviceID)
	if err != nil {
		return nil, err
	}
	if dev.Revoked {
		return nil, ErrDeviceRevoked
	}

	pub, err := dev.Ed25519PublicKey()
	if err != nil {
		return nil, ErrInvalidDPoP
	}
	sigBytes, err := decodeFlexibleBase64(proof.Sig)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, ErrInvalidDPoP
	}

	signingInput := BuildDPoPSigningInput(wantMethod, matchedPath, proof.TS, proof.Nonce)
	if !ed25519.Verify(pub, []byte(signingInput), sigBytes) {
		return nil, ErrInvalidDPoP
	}

	// Nonce deduplication within 2*dpopMaxSkew window.
	nonceKey := proof.DeviceID + ":" + proof.Nonce
	m.mu.Lock()
	cutoff := now.Add(-2 * dpopMaxSkew)
	if len(m.nonces) > 4096 {
		for k, ts := range m.nonces {
			if ts.Before(cutoff) {
				delete(m.nonces, k)
			}
		}
	}
	if seenAt, exists := m.nonces[nonceKey]; exists && !seenAt.Before(cutoff) {
		m.mu.Unlock()
		return nil, ErrDPoPReplay
	}
	m.nonces[nonceKey] = now
	m.mu.Unlock()

	_ = m.touchDeviceLastSeen(dev.DeviceID, now.Unix())
	return dev, nil
}

// BuildDPoPSigningInput formats the canonical message signed by Ed25519: "METHOD\npath\nts\nnonce".
func BuildDPoPSigningInput(method, path string, ts int64, nonce string) string {
	return strings.ToUpper(method) + "\n" + path + "\n" + strconv.FormatInt(ts, 10) + "\n" + nonce
}

// SignDPoPHeader constructs a valid X-MewHub-DPoP header value (used by mewhubctl and tests).
func SignDPoPHeader(deviceID string, priv ed25519.PrivateKey, method, path string, ts int64, nonce string) (string, error) {
	if nonce == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		nonce = base64.RawURLEncoding.EncodeToString(buf)
	}
	msg := BuildDPoPSigningInput(method, path, ts, nonce)
	sig := ed25519.Sign(priv, []byte(msg))
	proof := DPoPProof{
		DeviceID: deviceID,
		TS:       ts,
		Nonce:    nonce,
		Method:   strings.ToUpper(method),
		Path:     path,
		Sig:      base64.RawURLEncoding.EncodeToString(sig),
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// RotateAccessSecret generates a new 256-bit access secret, stores its Argon2id hash, and persists config.
func (m *Manager) RotateAccessSecret() (string, error) {
	secret, err := GenerateAccessSecret()
	if err != nil {
		return "", err
	}
	hash, err := HashAccessSecret(secret)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.cfg.AccessSecretHash = hash
	cfgCopy := *m.cfg
	cfgPath := m.configPath
	m.mu.Unlock()

	if cfgPath != "" {
		if err := config.Save(cfgPath, &cfgCopy); err != nil {
			return "", fmt.Errorf("persist rotated secret: %w", err)
		}
	}
	return secret, nil
}

// RevokeDevice permanently revokes a device and invalidates all its active Bearer tokens.
func (m *Manager) RevokeDevice(deviceID string) error {
	nowUnix := m.now().Unix()
	if m.db != nil {
		res, err := m.db.Exec(`UPDATE devices SET revoked = 1, revoked_at = ? WHERE device_id = ?`, nowUnix, deviceID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrDeviceNotFound
		}
	} else {
		m.mu.Lock()
		d, ok := m.memDevs[deviceID]
		if !ok {
			m.mu.Unlock()
			return ErrDeviceNotFound
		}
		d.Revoked = true
		d.RevokedAt = nowUnix
		m.memDevs[deviceID] = d
		m.mu.Unlock()
	}

	m.mu.Lock()
	for tok, info := range m.tokens {
		if info.DeviceID == deviceID {
			delete(m.tokens, tok)
		}
	}
	m.mu.Unlock()
	return nil
}

// GetDevice looks up a registered device by ID.
func (m *Manager) GetDevice(deviceID string) (*Device, error) {
	if m.db != nil {
		var d Device
		var revoked int
		err := m.db.QueryRow(`
			SELECT device_id, name, platform, ed25519_pub, x25519_pub, created_at, last_seen_at, revoked, revoked_at
			FROM devices WHERE device_id = ?`, deviceID,
		).Scan(&d.DeviceID, &d.Name, &d.Platform, &d.Ed25519Pub, &d.X25519Pub, &d.CreatedAt, &d.LastSeenAt, &revoked, &d.RevokedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDeviceNotFound
		}
		if err != nil {
			return nil, err
		}
		d.Revoked = revoked != 0
		return &d, nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.memDevs[deviceID]
	if !ok {
		return nil, ErrDeviceNotFound
	}
	return &d, nil
}

// ListDevices returns all registered devices ordered by last_seen_at descending.
func (m *Manager) ListDevices() ([]Device, error) {
	if m.db != nil {
		rows, err := m.db.Query(`
			SELECT device_id, name, platform, ed25519_pub, x25519_pub, created_at, last_seen_at, revoked, revoked_at
			FROM devices ORDER BY last_seen_at DESC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []Device
		for rows.Next() {
			var d Device
			var revoked int
			if err := rows.Scan(&d.DeviceID, &d.Name, &d.Platform, &d.Ed25519Pub, &d.X25519Pub, &d.CreatedAt, &d.LastSeenAt, &revoked, &d.RevokedAt); err != nil {
				return nil, err
			}
			d.Revoked = revoked != 0
			out = append(out, d)
		}
		return out, rows.Err()
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Device, 0, len(m.memDevs))
	for _, d := range m.memDevs {
		out = append(out, d)
	}
	return out, nil
}

func (m *Manager) upsertDevice(d Device) error {
	if m.db != nil {
		_, err := m.db.Exec(`
			INSERT INTO devices (device_id, name, platform, ed25519_pub, x25519_pub, created_at, last_seen_at, revoked, revoked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0)
			ON CONFLICT(device_id) DO UPDATE SET
				name = excluded.name,
				platform = excluded.platform,
				ed25519_pub = excluded.ed25519_pub,
				x25519_pub = excluded.x25519_pub,
				last_seen_at = excluded.last_seen_at,
				revoked = 0,
				revoked_at = 0`,
			d.DeviceID, d.Name, d.Platform, d.Ed25519Pub, d.X25519Pub, d.CreatedAt, d.LastSeenAt,
		)
		return err
	}
	m.mu.Lock()
	m.memDevs[d.DeviceID] = d
	m.mu.Unlock()
	return nil
}

func (m *Manager) touchDeviceLastSeen(deviceID string, ts int64) error {
	if m.db != nil {
		_, err := m.db.Exec(`UPDATE devices SET last_seen_at = ? WHERE device_id = ?`, ts, deviceID)
		return err
	}
	m.mu.Lock()
	if d, ok := m.memDevs[deviceID]; ok {
		d.LastSeenAt = ts
		m.memDevs[deviceID] = d
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) mintToken(deviceID string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, fmt.Errorf("generate bearer token: %w", err)
	}
	token := "mhb_" + base64.RawURLEncoding.EncodeToString(raw)
	exp := m.now().Add(m.tokenTTL)

	m.mu.Lock()
	m.tokens[token] = issuedToken{DeviceID: deviceID, ExpiresAt: exp}
	m.mu.Unlock()
	return token, exp, nil
}

// ClientIP extracts the remote IP address from an HTTP request, optionally trusting X-Forwarded-For behind a proxy.
func ClientIP(r *http.Request, behindProxy bool) string {
	if behindProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[0]); ip != "" {
				return ip
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func extractBearerToken(r *http.Request) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return q
	}
	return ""
}

func decodeKeyMaterial(raw, optionalPrefix string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, optionalPrefix)
	return decodeFlexibleBase64(s)
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}
