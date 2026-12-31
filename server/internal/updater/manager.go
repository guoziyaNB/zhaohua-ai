package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mizaawa/mewhub/server/internal/config"
)

const (
	defaultManifestURL      = "https://github.com/mizaawa/mewhub/releases/latest/download/workpack-manifest.json"
	defaultReleaseBaseURL   = "https://github.com/mizaawa/mewhub"
	defaultProtocolVer      = 1
	tentativeCrashLimit     = 2
	maxChunkSizeBytes       = 64 << 20
	maxTarballSizeBytes     = 1536 << 20
	updaterStateFileName    = "updater-state.json"
	badVersionsFileName     = "bad-versions.json"
	checkCooldownDuration   = 5 * time.Minute
	rateLimitMinBackoff     = 15 * time.Minute
	rateLimitJitterMinSec   = 10
	rateLimitJitterMaxSec   = 60
	lowQuotaThreshold       = 5
	autoApplyIdlePollPeriod = 5 * time.Minute
	startupCheckDelay       = 30 * time.Second
	maxScheduleJitter       = 30 * time.Minute
)

var (
	// ErrInvalidTargetVersion is returned when a requested target release tag fails validation.
	ErrInvalidTargetVersion = errors.New("updater: invalid target version")
	// ErrUpgradeInProgress is returned when a second apply/upgrade is attempted concurrently.
	ErrUpgradeInProgress = errors.New("updater: upgrade already in progress")
	// ErrRateLimited is returned when upstream rate limits block an update check with no cached manifest.
	ErrRateLimited = errors.New("updater: rate limited by upstream")
)

// Manager coordinates checking, verifying, downloading, staging, applying,
// confirming, and rolling back MewHub WorkPack releases.
type Manager struct {
	mu                 sync.Mutex
	homeDir            string
	pinnedPubKey       ed25519.PublicKey
	pinnedPubKeyB64    string
	onProgress         func(ProgressEvent)
	onDrain            func(ctx context.Context) error
	onUpdateAvailable  func(PackStatus)
	onStatusChanged    func(PackStatus)
	onRestartRequested func(reason string)
	httpClient         *http.Client
	downloadClient     *http.Client
	baseURL            string
	nowFn              func() time.Time
	cooldownDuration   time.Duration
	idleRetryDuration  time.Duration
	startupDelay       time.Duration

	state           persistedUpdaterState
	agentKind       string
	agentCLIVersion string
	claudeVersion   string
	openCodeVersion string
	lastRawBytes    map[string][]byte // keyed by pack_version:pack_serial for signature verification
	lastSigs     map[string]string // keyed by pack_version:pack_serial for verified manifest signatures
	uploadMu     sync.Mutex
	upgrading    atomic.Bool

	policyCh   chan struct{}
	loopMu     sync.Mutex
	loopCancel context.CancelFunc
	loopWG     sync.WaitGroup
}

func newDownloadHTTPClient() *http.Client {
	var tr http.RoundTripper
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := dt.Clone()
		cloned.ResponseHeaderTimeout = 30 * time.Second
		tr = cloned
	} else {
		tr = http.DefaultTransport
	}
	return &http.Client{
		Transport: tr,
		Timeout:   0,
	}
}

// NewManager creates an updater Manager rooted at homeDir ($MEWHUB_HOME).
func NewManager(
	homeDir, currentVer, codexVer, channel string,
	pinnedPubKeyB64 string,
	onProgress func(ProgressEvent),
	onDrain func(ctx context.Context) error,
) *Manager {
	if channel == "" {
		channel = config.DefaultUpdateChannel
	}
	m := &Manager{
		homeDir:           homeDir,
		pinnedPubKeyB64:   strings.TrimSpace(pinnedPubKeyB64),
		onProgress:        onProgress,
		onDrain:           onDrain,
		httpClient:        &http.Client{Timeout: 30 * time.Second},
		downloadClient:    newDownloadHTTPClient(),
		nowFn:             time.Now,
		cooldownDuration:  checkCooldownDuration,
		idleRetryDuration: autoApplyIdlePollPeriod,
		startupDelay:      startupCheckDelay,
		lastRawBytes:      make(map[string][]byte),
		lastSigs:          make(map[string]string),
		policyCh:          make(chan struct{}, 1),
		state: persistedUpdaterState{
			CurrentVersion:    currentVer,
			CodexVersion:      codexVer,
			Channel:           channel,
			ProtocolVersion:   defaultProtocolVer,
			State:             "confirmed",
			PolicyInitialized: true,
			Policy: UpdatePolicy{
				AutoCheckEnabled:   config.DefaultAutoUpdateCheck,
				AutoApplyEnabled:   config.DefaultAutoUpdateApply,
				CheckIntervalHours: config.DefaultAutoUpdateIntervalHours,
				Channel:            channel,
			},
		},
	}

	if m.pinnedPubKeyB64 != "" {
		if raw, err := decodeBase64Flex(m.pinnedPubKeyB64); err == nil && len(raw) == ed25519.PublicKeySize {
			m.pinnedPubKey = ed25519.PublicKey(raw)
		}
	}

	loadErr := m.loadState()
	loadedFromDisk := homeDir != "" && loadErr == nil
	if loadErr != nil && homeDir != "" {
		if rawMeta, readErr := os.ReadFile(filepath.Join(homeDir, "current", "pack.json")); readErr == nil {
			var meta embeddedPackMeta
			if json.Unmarshal(rawMeta, &meta) == nil {
				if meta.PackVersion != "" {
					m.state.CurrentVersion = meta.PackVersion
				}
				if meta.PackSerial > 0 {
					m.state.PackSerial = meta.PackSerial
				}
				if meta.CodexVersion != "" {
					m.state.CodexVersion = meta.CodexVersion
				}
			}
		}
	}
	if m.state.CurrentVersion == "" && currentVer != "" {
		m.state.CurrentVersion = currentVer
	}
	if currentVer != "" && currentVer != "dev" {
		stateChanged := false
		diskWasOlder := loadedFromDisk && CompareSemver(currentVer, m.state.CurrentVersion) > 0
		prevWasOlder := m.state.PreviousVersion == "" || CompareSemver(currentVer, m.state.PreviousVersion) > 0
		if m.state.CurrentVersion != currentVer && (loadedFromDisk || CompareSemver(m.state.CurrentVersion, currentVer) != 0) {
			m.state.CurrentVersion = currentVer
			stateChanged = true
		}
		if diskWasOlder && prevWasOlder && (m.state.State == "rolled_back" || m.state.LastError != "") {
			m.state.State = "confirmed"
			m.state.Tentative = false
			m.state.TentativeCrashes = 0
			m.state.LastError = ""
			stateChanged = true
		}
		if m.state.AvailableVersion != "" && CompareSemver(m.state.AvailableVersion, currentVer) <= 0 {
			m.state.AvailableVersion = ""
			stateChanged = true
		}
		if stateChanged && homeDir != "" {
			if _, statErr := os.Stat(filepath.Join(homeDir, "state")); statErr == nil {
				_ = m.saveStateLocked()
			}
		}
	}
	if m.state.CodexVersion == "" && codexVer != "" {
		m.state.CodexVersion = codexVer
	}
	if m.state.Channel == "" {
		m.state.Channel = channel
	}
	if m.state.ProtocolVersion == 0 {
		m.state.ProtocolVersion = defaultProtocolVer
	}
	if !m.state.PolicyInitialized {
		m.state.Policy = UpdatePolicy{
			AutoCheckEnabled:   config.DefaultAutoUpdateCheck,
			AutoApplyEnabled:   config.DefaultAutoUpdateApply,
			CheckIntervalHours: config.DefaultAutoUpdateIntervalHours,
			Channel:            m.state.Channel,
		}
		m.state.PolicyInitialized = true
	} else {
		m.state.Policy.CheckIntervalHours = config.ClampUpdateIntervalHours(m.state.Policy.CheckIntervalHours)
		if m.state.Policy.Channel == "" {
			m.state.Policy.Channel = m.state.Channel
		}
	}
	m.hydrateCachedManifestLocked()
	return m
}

// SetOnUpdateAvailable registers a callback invoked outside Manager's mutex
// whenever a fresh check discovers an available update newer than CurrentVersion.
func (m *Manager) SetOnUpdateAvailable(cb func(PackStatus)) {
	m.mu.Lock()
	m.onUpdateAvailable = cb
	m.mu.Unlock()
}

// SetOnStatusChanged registers a callback invoked outside Manager's mutex
// whenever disk reconciliation transitions a tentative release to confirmed or
// rolled_back, or when MarkConfirmed promotes a release.
func (m *Manager) SetOnStatusChanged(cb func(PackStatus)) {
	m.mu.Lock()
	m.onStatusChanged = cb
	m.mu.Unlock()
}

// SetOnRestartRequested registers a callback invoked outside Manager's mutex
// whenever an upgrade or rollback needs the daemon to restart into the new slot.
func (m *Manager) SetOnRestartRequested(cb func(reason string)) {
	m.mu.Lock()
	m.onRestartRequested = cb
	m.mu.Unlock()
}

// RequestRestart emits a restarting progress event and invokes the registered
// restart callback outside Manager's mutex.
func (m *Manager) RequestRestart(reason string) {
	m.mu.Lock()
	curVer := m.state.CurrentVersion
	cb := m.onRestartRequested
	m.mu.Unlock()

	m.emitProgress(ProgressEvent{
		Stage:    "restarting",
		Progress: 0.98,
		Version:  curVer,
		Message:  "Restarting daemon to activate " + curVer,
	})
	if cb != nil {
		cb(reason)
	}
}

// SetBaseURLForTest overrides the release base URL (for example an httptest.Server URL).
func (m *Manager) SetBaseURLForTest(baseURL string) {
	m.mu.Lock()
	m.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	m.mu.Unlock()
}

// SetTimingForTest overrides cooldown, idle auto-apply poll, and startup delay durations.
func (m *Manager) SetTimingForTest(cooldown, idleRetry, startupDelay time.Duration) {
	m.mu.Lock()
	if cooldown >= 0 {
		m.cooldownDuration = cooldown
	}
	if idleRetry > 0 {
		m.idleRetryDuration = idleRetry
	}
	if startupDelay >= 0 {
		m.startupDelay = startupDelay
	}
	m.mu.Unlock()
}

// SetNowForTest overrides the clock function used for cooldown, backoff, and scheduling.
func (m *Manager) SetNowForTest(fn func() time.Time) {
	m.mu.Lock()
	if fn != nil {
		m.nowFn = fn
	} else {
		m.nowFn = time.Now
	}
	m.mu.Unlock()
}

// SetHTTPClientForTest overrides the HTTP client used for manifest and artifact requests.
func (m *Manager) SetHTTPClientForTest(client *http.Client) {
	m.mu.Lock()
	if client != nil {
		m.httpClient = client
		m.downloadClient = client
	}
	m.mu.Unlock()
}

// IsUpgrading reports whether an upgrade apply is currently running.
func (m *Manager) IsUpgrading() bool {
	return m.upgrading.Load()
}

// Policy returns the active normalized UpdatePolicy.
func (m *Manager) Policy() UpdatePolicy {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.Policy
}

// SetPolicy updates and persists the UpdatePolicy, recalculates next_check_at,
// and signals any running auto-updater loop to reset its timer immediately.
func (m *Manager) SetPolicy(p UpdatePolicy) UpdatePolicy {
	p.CheckIntervalHours = config.ClampUpdateIntervalHours(p.CheckIntervalHours)
	p.Channel = strings.ToLower(strings.TrimSpace(p.Channel))
	if p.Channel == "" {
		p.Channel = config.DefaultUpdateChannel
	}
	p.MirrorPrefix = strings.TrimSpace(p.MirrorPrefix)

	m.mu.Lock()
	now := m.now()
	m.state.Policy = p
	m.state.PolicyInitialized = true
	m.state.Channel = p.Channel
	if !p.AutoCheckEnabled {
		m.state.NextCheckAt = 0
	} else {
		delay := m.computeNextCheckDelayLocked(now)
		m.state.NextCheckAt = now.Add(delay).UnixMilli()
	}
	m.state.UpdatedAt = now.UnixMilli()
	_ = m.saveStateLocked()
	m.mu.Unlock()

	select {
	case m.policyCh <- struct{}{}:
	default:
	}
	return p
}

// SetAgentRuntimeInfo records live agent runtime metadata reported in Status()
// without modifying persisted updater-state.json.
func (m *Manager) SetAgentRuntimeInfo(agentKind, agentCLIVersion, claudeVersion string) {
	m.mu.Lock()
	m.agentKind = strings.TrimSpace(agentKind)
	m.agentCLIVersion = strings.TrimSpace(agentCLIVersion)
	m.claudeVersion = strings.TrimSpace(claudeVersion)
	if config.NormalizeAgentKind(m.agentKind) == config.AgentKindOpenCode {
		m.openCodeVersion = m.agentCLIVersion
	} else {
		m.openCodeVersion = ""
	}
	m.mu.Unlock()
}

// SetOpenCodeVersion records the detected OpenCode CLI version reported in Status()
// without modifying persisted updater-state.json.
func (m *Manager) SetOpenCodeVersion(version string) {
	m.mu.Lock()
	m.openCodeVersion = strings.TrimSpace(version)
	m.mu.Unlock()
}

// Status returns a point-in-time snapshot of the WorkPack updater status.
func (m *Manager) Status() PackStatus {
	m.mu.Lock()
	changed := m.reconcileDiskStateLocked()
	st := m.statusLocked()
	cb := m.onStatusChanged
	m.mu.Unlock()
	if changed && cb != nil {
		cb(st)
	}
	return st
}

func (m *Manager) statusLocked() PackStatus {
	codexVer := m.state.CodexVersion
	if m.agentKind != "" && config.NormalizeAgentKind(m.agentKind) != config.AgentKindCodex {
		codexVer = ""
	}
	return PackStatus{
		CurrentVersion:   m.state.CurrentVersion,
		PreviousVersion:  m.state.PreviousVersion,
		CodexVersion:     codexVer,
		AgentKind:        m.agentKind,
		ClaudeVersion:    m.claudeVersion,
		OpenCodeVersion:  m.openCodeVersion,
		AgentCLIVersion:  m.agentCLIVersion,
		Channel:          m.state.Channel,
		PackSerial:       m.state.PackSerial,
		ProtocolVersion:  m.state.ProtocolVersion,
		State:            m.state.State,
		Tentative:        m.state.Tentative,
		AvailableVersion: m.state.AvailableVersion,
		UpdateAvailable:  isUpdateAvailable(m.state.AvailableVersion, m.state.CurrentVersion),
		MinAppVersion:    m.state.MinAppVersion,
		LastCheckAt:      m.state.LastCheckAt,
		NextCheckAt:      m.state.NextCheckAt,
		ETag:             m.state.ETag,
		RateLimitedUntil: m.state.RateLimitedUntil,
		LastCheckStatus:  m.state.LastCheckStatus,
		LastError:        m.state.LastError,
		Policy:           m.state.Policy,
	}
}

// CheckUpdate performs a forced manifest check against the latest release channel
// (preserving legacy behavior for CLI callers).
func (m *Manager) CheckUpdate(ctx context.Context, mirrorPrefix string) (*PackManifest, error) {
	return m.CheckUpdateWithOptions(ctx, mirrorPrefix, true)
}

// CheckUpdateWithOptions fetches workpack-manifest.json using CDN-first URLs,
// conditional ETag headers, 5-minute cooldown protection, and GitHub rate-limit backoff.
func (m *Manager) CheckUpdateWithOptions(ctx context.Context, mirrorPrefix string, force bool) (*PackManifest, error) {
	return m.checkManifest(ctx, "", mirrorPrefix, force)
}

// CheckUpdateForVersion fetches and verifies the manifest for a specific release tag.
func (m *Manager) CheckUpdateForVersion(ctx context.Context, targetVersion, mirrorPrefix string) (*PackManifest, error) {
	if _, err := normalizeTargetVersion(targetVersion); err != nil {
		return nil, err
	}
	return m.checkManifest(ctx, targetVersion, mirrorPrefix, true)
}

func (m *Manager) checkManifest(ctx context.Context, targetVersion, mirrorPrefix string, force bool) (*PackManifest, error) {
	isLatest := strings.TrimSpace(targetVersion) == ""
	manifestURL, err := m.manifestURLForTarget(targetVersion, mirrorPrefix)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	now := m.now()
	nowMs := now.UnixMilli()
	ua := m.userAgentLocked()
	client := m.httpClient
	cooldown := m.cooldownDuration

	// 1. Honor active upstream rate-limit backoff before any outbound request.
	if m.state.RateLimitedUntil > nowMs {
		untilStr := time.UnixMilli(m.state.RateLimitedUntil).UTC().Format(time.RFC3339)
		m.state.LastCheckStatus = "rate_limited"
		if isLatest {
			if cached, ok := m.unmarshalCachedManifestLocked(); ok {
				m.hydrateManifestMapLocked(&cached, m.state.CachedManifestJSON, m.state.CachedManifestSig)
				m.syncAvailableFromManifestLocked(&cached)
				_ = m.saveStateLocked()
				m.mu.Unlock()
				return &cached, nil
			}
		} else if cached, ok := m.unmarshalCachedManifestLocked(); ok {
			if CompareSemver(cached.PackVersion, targetVersion) == 0 {
				m.hydrateManifestMapLocked(&cached, m.state.CachedManifestJSON, m.state.CachedManifestSig)
				_ = m.saveStateLocked()
				m.mu.Unlock()
				return &cached, nil
			}
		}
		err = fmt.Errorf("%w: backing off until %s", ErrRateLimited, untilStr)
		m.state.LastError = err.Error()
		_ = m.saveStateLocked()
		m.mu.Unlock()
		return nil, err
	}

	// 2. Enforce check cooldown unless forced or mirror changed.
	sameMirror := mirrorPrefix == m.state.CachedMirrorPrefix
	if isLatest && !force && sameMirror && cooldown > 0 && m.state.LastCheckAt > 0 {
		if now.Sub(time.UnixMilli(m.state.LastCheckAt)) < cooldown {
			if cached, ok := m.unmarshalCachedManifestLocked(); ok {
				m.hydrateManifestMapLocked(&cached, m.state.CachedManifestJSON, m.state.CachedManifestSig)
				m.syncAvailableFromManifestLocked(&cached)
				m.state.LastCheckStatus = "cached"
				m.state.LastError = ""
				_ = m.saveStateLocked()
				m.mu.Unlock()
				if verr := m.validateManifestPolicy(&cached); verr != nil {
					m.setLastError(verr.Error())
					return nil, verr
				}
				return &cached, nil
			}
		}
	}

	cachedETag := ""
	if isLatest && sameMirror && len(m.state.CachedManifestJSON) > 0 {
		cachedETag = strings.TrimSpace(m.state.ETag)
	}
	m.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("updater: build manifest request: %w", err)
	}
	req.Header.Set("User-Agent", ua)
	if cachedETag != "" {
		req.Header.Set("If-None-Match", cachedETag)
	}

	resp, err := client.Do(req)
	if err != nil {
		m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
		return nil, fmt.Errorf("updater: fetch manifest: %w", err)
	}
	defer resp.Body.Close()

	// 3. Handle 304 Not Modified by returning cached manifest and refreshing check metadata.
	if resp.StatusCode == http.StatusNotModified && isLatest {
		lowQuotaUntil := parseLowQuotaReset(resp, now, rateLimitJitter())
		m.mu.Lock()
		cached, ok := m.unmarshalCachedManifestLocked()
		if !ok {
			m.state.LastCheckAt = nowMs
			m.state.LastCheckStatus = "error"
			m.state.LastError = "received HTTP 304 without cached manifest"
			_ = m.saveStateLocked()
			m.mu.Unlock()
			return nil, errors.New("updater: received HTTP 304 without cached manifest")
		}
		m.hydrateManifestMapLocked(&cached, m.state.CachedManifestJSON, m.state.CachedManifestSig)
		m.state.LastCheckAt = nowMs
		m.state.LastCheckStatus = "not_modified"
		m.state.LastError = ""
		if newETag := strings.TrimSpace(resp.Header.Get("ETag")); newETag != "" {
			m.state.ETag = newETag
		}
		if lowQuotaUntil > 0 && lowQuotaUntil > m.state.RateLimitedUntil {
			m.state.RateLimitedUntil = lowQuotaUntil
		} else if m.state.RateLimitedUntil <= nowMs {
			m.state.RateLimitedUntil = 0
		}
		m.syncAvailableFromManifestLocked(&cached)
		_ = m.saveStateLocked()
		m.mu.Unlock()

		if verr := m.validateManifestPolicy(&cached); verr != nil {
			m.setLastError(verr.Error())
			return nil, verr
		}
		return &cached, nil
	}

	// 4. Detect 429 / 403 rate limiting and apply backoff + jitter.
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden {
		snippetBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if until, limited := parseRateLimitBackoff(resp, string(snippetBytes), now); limited {
			untilWithJitter := until.Add(rateLimitJitter())
			msg := fmt.Sprintf("HTTP %d rate limited; backing off until %s", resp.StatusCode, untilWithJitter.UTC().Format(time.RFC3339))
			m.mu.Lock()
			m.state.RateLimitedUntil = untilWithJitter.UnixMilli()
			m.state.LastCheckStatus = "rate_limited"
			m.state.LastError = msg
			if isLatest {
				m.state.LastCheckAt = nowMs
				if cached, ok := m.unmarshalCachedManifestLocked(); ok {
					m.hydrateManifestMapLocked(&cached, m.state.CachedManifestJSON, m.state.CachedManifestSig)
					m.syncAvailableFromManifestLocked(&cached)
					_ = m.saveStateLocked()
					m.mu.Unlock()
					return &cached, nil
				}
			}
			_ = m.saveStateLocked()
			m.mu.Unlock()
			return nil, fmt.Errorf("%w: %s", ErrRateLimited, msg)
		}
	}

	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("updater: manifest HTTP %d", resp.StatusCode)
		m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
		return nil, err
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
		return nil, fmt.Errorf("updater: read manifest: %w", err)
	}

	var manifest PackManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
		return nil, fmt.Errorf("updater: parse manifest: %w", err)
	}

	lowQuotaUntil := parseLowQuotaReset(resp, now, rateLimitJitter())

	var verifiedSig string
	if len(m.pinnedPubKey) == ed25519.PublicKeySize {
		sigURL := manifestURL + ".sig"
		sigReq, err := http.NewRequestWithContext(ctx, http.MethodGet, sigURL, nil)
		if err != nil {
			return nil, err
		}
		sigReq.Header.Set("User-Agent", ua)
		sigResp, err := client.Do(sigReq)
		if err != nil {
			m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
			return nil, fmt.Errorf("updater: fetch manifest signature: %w", err)
		}
		sigRaw, readErr := io.ReadAll(io.LimitReader(sigResp.Body, 4096))
		_ = sigResp.Body.Close()
		if sigResp.StatusCode == http.StatusTooManyRequests || sigResp.StatusCode == http.StatusForbidden {
			if until, limited := parseRateLimitBackoff(sigResp, string(sigRaw), now); limited {
				untilWithJitter := until.Add(rateLimitJitter())
				msg := fmt.Sprintf("HTTP %d rate limited fetching signature; backing off until %s", sigResp.StatusCode, untilWithJitter.UTC().Format(time.RFC3339))
				m.mu.Lock()
				m.state.RateLimitedUntil = untilWithJitter.UnixMilli()
				m.state.LastCheckStatus = "rate_limited"
				m.state.LastError = msg
				if isLatest {
					m.state.LastCheckAt = nowMs
				}
				_ = m.saveStateLocked()
				m.mu.Unlock()
				return nil, fmt.Errorf("%w: %s", ErrRateLimited, msg)
			}
		}
		if readErr != nil || sigResp.StatusCode != http.StatusOK {
			err = fmt.Errorf("updater: missing required manifest signature (HTTP %d)", sigResp.StatusCode)
			m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
			return nil, err
		}
		verifiedSig = strings.TrimSpace(string(sigRaw))
		if err := m.verifySignature(raw, verifiedSig); err != nil {
			m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
			return nil, err
		}
	}

	if err := m.validateManifestPolicy(&manifest); err != nil {
		m.recordCheckFailure(nowMs, isLatest, "error", err.Error())
		return nil, err
	}

	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	m.mu.Lock()
	m.hydrateManifestMapLocked(&manifest, raw, verifiedSig)
	if lowQuotaUntil > 0 && lowQuotaUntil > m.state.RateLimitedUntil {
		m.state.RateLimitedUntil = lowQuotaUntil
	} else if m.state.RateLimitedUntil <= nowMs {
		m.state.RateLimitedUntil = 0
	}
	var statusSnap PackStatus
	var notifyCB func(PackStatus)
	if isLatest {
		m.state.CachedManifestJSON = append([]byte(nil), raw...)
		m.state.CachedManifestSig = verifiedSig
		m.state.CachedMirrorPrefix = mirrorPrefix
		m.state.ETag = etag
		m.state.LastCheckAt = nowMs
		m.state.LastCheckStatus = "ok"
		m.state.LastError = ""
		m.syncAvailableFromManifestLocked(&manifest)
		statusSnap = m.statusLocked()
		notifyCB = m.onUpdateAvailable
	}
	_ = m.saveStateLocked()
	m.mu.Unlock()

	if isLatest && statusSnap.UpdateAvailable && notifyCB != nil {
		notifyCB(statusSnap)
	}
	return &manifest, nil
}

// StartAutoUpdater starts the background update check and optional auto-apply loop.
// It stops cleanly when ctx is canceled or Close is called.
func (m *Manager) StartAutoUpdater(ctx context.Context, isBusy func() bool) {
	m.loopMu.Lock()
	if m.loopCancel != nil {
		m.loopMu.Unlock()
		return
	}
	loopCtx, cancel := context.WithCancel(ctx)
	m.loopCancel = cancel
	m.loopWG.Add(1)
	m.loopMu.Unlock()

	go m.autoUpdateLoop(loopCtx, isBusy)
}

// Close stops the background auto-updater goroutine and waits for it to exit.
func (m *Manager) Close() {
	m.loopMu.Lock()
	cancel := m.loopCancel
	m.loopCancel = nil
	m.loopMu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.loopWG.Wait()
}

func (m *Manager) autoUpdateLoop(ctx context.Context, isBusy func() bool) {
	defer m.loopWG.Done()

	var pendingManifest *PackManifest
	deferringApply := false

	for {
		m.mu.Lock()
		policy := m.state.Policy
		now := m.now()
		var delay time.Duration
		shouldWait := policy.AutoCheckEnabled || (deferringApply && policy.AutoApplyEnabled && pendingManifest != nil)
		if !shouldWait {
			m.state.NextCheckAt = 0
			_ = m.saveStateLocked()
		} else if deferringApply && policy.AutoApplyEnabled && pendingManifest != nil {
			delay = m.idleRetryDuration
			if delay <= 0 {
				delay = autoApplyIdlePollPeriod
			}
		} else {
			delay = m.computeNextCheckDelayLocked(now)
			m.state.NextCheckAt = now.Add(delay).UnixMilli()
			_ = m.saveStateLocked()
		}
		m.mu.Unlock()

		if !shouldWait {
			select {
			case <-ctx.Done():
				return
			case <-m.policyCh:
				continue
			}
		}

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			stopAndDrainTimer(timer)
			return
		case <-m.policyCh:
			stopAndDrainTimer(timer)
			continue
		case <-timer.C:
		}

		if ctx.Err() != nil {
			return
		}

		policy = m.Policy()
		if deferringApply {
			if !policy.AutoApplyEnabled || pendingManifest == nil {
				deferringApply = false
				pendingManifest = nil
				continue
			}
			if isBusy != nil && isBusy() {
				continue
			}
			if err := m.ApplyFromManifest(ctx, *pendingManifest, "", policy.MirrorPrefix); err != nil {
				if errors.Is(err, ErrUpgradeInProgress) {
					continue
				}
			} else {
				m.RequestRestart("auto_update")
			}
			deferringApply = false
			pendingManifest = nil
			continue
		}

		if !policy.AutoCheckEnabled {
			continue
		}

		manifest, err := m.CheckUpdateWithOptions(ctx, policy.MirrorPrefix, false)
		if err != nil || manifest == nil {
			continue
		}
		st := m.Status()
		if !st.UpdateAvailable || !policy.AutoApplyEnabled {
			continue
		}
		if isBusy != nil && isBusy() {
			cp := *manifest
			pendingManifest = &cp
			deferringApply = true
			continue
		}
		if err := m.ApplyFromManifest(ctx, *manifest, "", policy.MirrorPrefix); err != nil {
			if errors.Is(err, ErrUpgradeInProgress) {
				cp := *manifest
				pendingManifest = &cp
				deferringApply = true
			}
		} else {
			m.RequestRestart("auto_update")
		}
	}
}

func (m *Manager) computeNextCheckDelayLocked(now time.Time) time.Duration {
	interval := time.Duration(config.ClampUpdateIntervalHours(m.state.Policy.CheckIntervalHours)) * time.Hour
	var delay time.Duration
	if m.state.LastCheckAt <= 0 {
		delay = m.startupDelay
	} else {
		elapsed := now.Sub(time.UnixMilli(m.state.LastCheckAt))
		if elapsed >= interval {
			delay = m.startupDelay
		} else {
			delay = (interval - elapsed) + computeScheduleJitter(interval)
		}
	}
	if m.state.RateLimitedUntil > now.UnixMilli() {
		rlWait := time.UnixMilli(m.state.RateLimitedUntil).Sub(now)
		if rlWait > delay {
			delay = rlWait
		}
	}
	if delay < 0 {
		delay = 0
	}
	return delay
}

// ApplyFromManifest validates manifest & signature, downloads the current
// platform's tarball into staging, and applies it atomically.
func (m *Manager) ApplyFromManifest(ctx context.Context, manifest PackManifest, sigB64 string, mirrorPrefix string) error {
	if !m.upgrading.CompareAndSwap(false, true) {
		return ErrUpgradeInProgress
	}
	defer m.upgrading.Store(false)

	if err := m.validateManifestSignatureIfPinned(&manifest, sigB64); err != nil {
		m.failProgress(manifest.PackVersion, err)
		return err
	}
	if err := m.validateManifestPolicy(&manifest); err != nil {
		m.failProgress(manifest.PackVersion, err)
		return err
	}

	plat := currentPlatformKey()
	art, ok := manifest.Artifacts[plat]
	if !ok {
		err := fmt.Errorf("updater: manifest has no artifact for platform %q", plat)
		m.failProgress(manifest.PackVersion, err)
		return err
	}

	if err := m.ensureDirs(); err != nil {
		m.failProgress(manifest.PackVersion, err)
		return err
	}

	// Pre-flight disk check: ensure free space >= 3*artifact.Size + 64MB (if size > 0).
	if art.Size > 0 {
		if freeBytes, err := freeDiskBytes(m.homeDir); err == nil {
			required := uint64(art.Size)*3 + 64<<20
			if freeBytes < required {
				derr := fmt.Errorf("updater: insufficient disk space: need %d bytes, have %d bytes", required, freeBytes)
				m.failProgress(manifest.PackVersion, derr)
				return derr
			}
		}
	}

	downloadURL := applyMirrorPrefix(art.URL, mirrorPrefix)
	stagingPath := filepath.Join(m.homeDir, "staging", fmt.Sprintf("workpack-%s.tar.gz", sanitizeFileToken(manifest.PackVersion)))

	m.emitProgress(ProgressEvent{
		Stage:    "downloading",
		Progress: 0.05,
		Message:  "Downloading WorkPack " + manifest.PackVersion,
		Version:  manifest.PackVersion,
	})

	dlCtx, dlCancel := context.WithTimeout(ctx, 10*time.Minute)
	defer dlCancel()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, downloadURL, nil)
	if err != nil {
		m.failProgress(manifest.PackVersion, err)
		return err
	}
	m.mu.Lock()
	ua := m.userAgentLocked()
	client := m.downloadClient
	if client == nil {
		client = m.httpClient
	}
	m.mu.Unlock()
	req.Header.Set("User-Agent", ua)

	resp, err := client.Do(req)
	if err != nil {
		m.failProgress(manifest.PackVersion, err)
		return fmt.Errorf("updater: download tarball: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("updater: download tarball HTTP %d", resp.StatusCode)
		m.failProgress(manifest.PackVersion, err)
		return err
	}

	f, err := os.OpenFile(stagingPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		m.failProgress(manifest.PackVersion, err)
		return err
	}

	totalSize := art.Size
	if totalSize <= 0 && resp.ContentLength > 0 {
		totalSize = resp.ContentLength
	}

	buf := make([]byte, 32*1024)
	var written int64
	lastReport := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				_ = os.Remove(stagingPath)
				m.failProgress(manifest.PackVersion, werr)
				return werr
			}
			written += int64(n)
			if totalSize > 0 && time.Since(lastReport) >= 150*time.Millisecond {
				frac := 0.05 + 0.55*(float64(written)/float64(totalSize))
				if frac > 0.60 {
					frac = 0.60
				}
				m.emitProgress(ProgressEvent{
					Stage:    "downloading",
					Progress: frac,
					Message:  fmt.Sprintf("Downloaded %d / %d bytes", written, totalSize),
					Version:  manifest.PackVersion,
				})
				lastReport = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			_ = os.Remove(stagingPath)
			m.failProgress(manifest.PackVersion, rerr)
			return rerr
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	defer os.Remove(stagingPath)

	return m.applyFromTarballUnchecked(ctx, stagingPath, art.SHA256, &manifest, sigB64)
}

// ApplyFromTarball verifies SHA-256 and optional manifest policy/signature,
// extracts the release into $MEWHUB_HOME/releases/<ver>, drains active work,
// and atomically flips the current/previous symlinks into TENTATIVE trial mode.
func (m *Manager) ApplyFromTarball(
	ctx context.Context,
	tarballPath string,
	expectedSHA256 string,
	manifest *PackManifest,
	sigB64 string,
) error {
	if !m.upgrading.CompareAndSwap(false, true) {
		return ErrUpgradeInProgress
	}
	defer m.upgrading.Store(false)
	return m.applyFromTarballUnchecked(ctx, tarballPath, expectedSHA256, manifest, sigB64)
}

func (m *Manager) applyFromTarballUnchecked(
	ctx context.Context,
	tarballPath string,
	expectedSHA256 string,
	manifest *PackManifest,
	sigB64 string,
) error {
	targetVer := ""
	if manifest != nil {
		targetVer = manifest.PackVersion
		if err := m.validateManifestSignatureIfPinned(manifest, sigB64); err != nil {
			m.failProgress(targetVer, err)
			return err
		}
		if err := m.validateManifestPolicy(manifest); err != nil {
			m.failProgress(targetVer, err)
			return err
		}
	}

	if err := m.ensureDirs(); err != nil {
		m.failProgress(targetVer, err)
		return err
	}

	m.emitProgress(ProgressEvent{
		Stage:    "verifying",
		Progress: 0.65,
		Message:  "Verifying WorkPack SHA-256 checksum",
		Version:  targetVer,
	})

	actualSHA, err := fileSHA256Hex(tarballPath)
	if err != nil {
		m.failProgress(targetVer, err)
		return fmt.Errorf("updater: hash tarball: %w", err)
	}
	if expected := strings.ToLower(strings.TrimSpace(expectedSHA256)); expected != "" && actualSHA != expected {
		err = fmt.Errorf("updater: sha256 mismatch: expected %s, got %s", expected, actualSHA)
		m.failProgress(targetVer, err)
		return err
	}

	m.emitProgress(ProgressEvent{
		Stage:    "extracting",
		Progress: 0.75,
		Message:  "Extracting WorkPack release",
		Version:  targetVer,
	})

	tmpExtractDir, err := os.MkdirTemp(filepath.Join(m.homeDir, "staging"), "extract-*")
	if err != nil {
		m.failProgress(targetVer, err)
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpExtractDir)
		}
	}()

	if err := extractTarGzSafe(tarballPath, tmpExtractDir); err != nil {
		m.failProgress(targetVer, err)
		return err
	}

	// Read embedded pack.json if present for version/codex metadata.
	var meta embeddedPackMeta
	if rawMeta, err := os.ReadFile(filepath.Join(tmpExtractDir, "pack.json")); err == nil {
		_ = json.Unmarshal(rawMeta, &meta)
	}
	if targetVer == "" {
		targetVer = meta.PackVersion
	}
	if targetVer == "" {
		targetVer = "local-" + actualSHA[:12]
	}
	if m.isBlacklisted(targetVer) {
		err := fmt.Errorf("updater: version %q is blacklisted in bad-versions.json", targetVer)
		m.failProgress(targetVer, err)
		return err
	}

	releaseDir := filepath.Join(m.homeDir, "releases", sanitizeFileToken(targetVer))
	_ = os.RemoveAll(releaseDir)
	if err := os.Rename(tmpExtractDir, releaseDir); err != nil {
		m.failProgress(targetVer, err)
		return fmt.Errorf("updater: move release into place: %w", err)
	}
	cleanupTmp = false

	m.emitProgress(ProgressEvent{
		Stage:    "draining",
		Progress: 0.85,
		Message:  "Draining active work sessions before switch",
		Version:  targetVer,
	})
	if m.onDrain != nil {
		if err := m.onDrain(ctx); err != nil {
			m.failProgress(targetVer, err)
			return fmt.Errorf("updater: drain failed: %w", err)
		}
	}

	m.emitProgress(ProgressEvent{
		Stage:    "switching",
		Progress: 0.92,
		Message:  "Atomically switching current symlink to " + targetVer,
		Version:  targetVer,
	})

	m.mu.Lock()
	currentLink := filepath.Join(m.homeDir, "current")
	prevLink := filepath.Join(m.homeDir, "previous")

	oldTarget, readLinkErr := os.Readlink(currentLink)
	oldVer := m.state.CurrentVersion
	if readLinkErr == nil && oldTarget != "" && oldTarget != releaseDir {
		if err := atomicSymlink(oldTarget, prevLink); err != nil {
			m.mu.Unlock()
			m.failProgress(targetVer, err)
			return fmt.Errorf("updater: update previous symlink: %w", err)
		}
	}
	if err := atomicSymlink(releaseDir, currentLink); err != nil {
		m.mu.Unlock()
		m.failProgress(targetVer, err)
		return fmt.Errorf("updater: update current symlink: %w", err)
	}

	m.state.PreviousVersion = oldVer
	m.state.CurrentVersion = targetVer
	if manifest != nil {
		if manifest.PackSerial > 0 {
			m.state.PackSerial = manifest.PackSerial
		}
		if manifest.CodexVersion != "" {
			m.state.CodexVersion = manifest.CodexVersion
		}
		if manifest.Compat.ProtocolVersion > 0 {
			m.state.ProtocolVersion = manifest.Compat.ProtocolVersion
		}
	} else if meta.PackSerial > 0 {
		m.state.PackSerial = meta.PackSerial
	}
	if meta.CodexVersion != "" {
		m.state.CodexVersion = meta.CodexVersion
	}
	m.state.Tentative = true
	m.state.TentativeCrashes = 0
	m.state.State = "tentative"
	m.state.AvailableVersion = ""
	if manifest != nil {
		m.state.MinAppVersion = manifest.Compat.MinAppVersion
	} else {
		m.state.MinAppVersion = ""
	}
	m.state.LastError = ""
	m.state.UpdatedAt = time.Now().UnixMilli()
	_ = m.saveStateRawLocked()

	m.pruneOldReleasesLocked(currentLink, prevLink)
	m.mu.Unlock()

	m.emitProgress(ProgressEvent{
		Stage:    "staged",
		Progress: 0.95,
		Message:  "WorkPack " + targetVer + " staged; restarting daemon",
		Version:  targetVer,
	})
	return nil
}

// HandleChunkUpload receives mobile-relayed WorkPack tarball chunks, verifies
// the final SHA-256 digest, and triggers ApplyFromTarball automatically upon
// receiving the final chunk.
func (m *Manager) HandleChunkUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeUpdaterJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if err := m.ensureDirs(); err != nil {
		writeUpdaterJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	uploadID := strings.TrimSpace(r.Header.Get("X-Upload-Id"))
	if uploadID == "" {
		uploadID = strings.TrimSpace(r.URL.Query().Get("upload_id"))
	}
	if uploadID == "" {
		uploadID = fmt.Sprintf("up-%d", time.Now().UnixNano())
	}
	if !isSafeToken(uploadID) {
		writeUpdaterJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid upload_id"})
		return
	}

	offset, _ := strconv.ParseInt(firstNonEmpty(r.Header.Get("X-Chunk-Offset"), r.URL.Query().Get("offset")), 10, 64)
	totalSize, _ := strconv.ParseInt(firstNonEmpty(r.Header.Get("X-Total-Size"), r.URL.Query().Get("total_size")), 10, 64)
	expectedSHA := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Expected-SHA256"), r.URL.Query().Get("sha256")))
	finalizeParam := strings.ToLower(strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Finalize"), r.URL.Query().Get("finalize"))))
	sigB64 := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Manifest-Sig"), r.URL.Query().Get("sig")))
	manifestB64 := strings.TrimSpace(r.Header.Get("X-Manifest-Base64"))

	if offset < 0 || totalSize > maxTarballSizeBytes {
		writeUpdaterJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid offset or total_size"})
		return
	}

	chunkData, err := io.ReadAll(io.LimitReader(r.Body, maxChunkSizeBytes+1))
	if err != nil {
		writeUpdaterJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if len(chunkData) > maxChunkSizeBytes {
		writeUpdaterJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "chunk exceeds maximum size"})
		return
	}

	partPath := filepath.Join(m.homeDir, "staging", "upload-"+uploadID+".part")

	m.uploadMu.Lock()
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		m.uploadMu.Unlock()
		writeUpdaterJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if _, err := f.WriteAt(chunkData, offset); err != nil {
		_ = f.Close()
		m.uploadMu.Unlock()
		writeUpdaterJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	info, statErr := f.Stat()
	_ = f.Sync()
	_ = f.Close()
	m.uploadMu.Unlock()

	if statErr != nil {
		writeUpdaterJSON(w, http.StatusInternalServerError, map[string]any{"error": statErr.Error()})
		return
	}
	received := info.Size()

	shouldFinalize := finalizeParam == "1" || finalizeParam == "true" ||
		(totalSize > 0 && received >= totalSize) ||
		(totalSize == 0 && offset == 0 && finalizeParam == "" && expectedSHA != "")

	if !shouldFinalize {
		m.emitProgress(ProgressEvent{
			Stage:    "uploading",
			Progress: safeProgress(received, totalSize, 0.5),
			Message:  fmt.Sprintf("Received chunk (%d / %d bytes)", received, totalSize),
		})
		writeUpdaterJSON(w, http.StatusOK, map[string]any{
			"status":         "chunk_received",
			"upload_id":      uploadID,
			"received_bytes": received,
			"applied":        false,
		})
		return
	}

	defer os.Remove(partPath)

	var manifest *PackManifest
	if manifestB64 != "" {
		rawManifest, decErr := decodeBase64Flex(manifestB64)
		if decErr != nil {
			writeUpdaterJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid X-Manifest-Base64"})
			return
		}
		var pm PackManifest
		if err := json.Unmarshal(rawManifest, &pm); err != nil {
			writeUpdaterJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid manifest json"})
			return
		}
		manifest = &pm
		m.mu.Lock()
		m.lastRawBytes[manifestCacheKey(pm.PackVersion, pm.PackSerial)] = rawManifest
		m.mu.Unlock()
	}

	if err := m.ApplyFromTarball(r.Context(), partPath, expectedSHA, manifest, sigB64); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrUpgradeInProgress) {
			status = http.StatusConflict
		}
		writeUpdaterJSON(w, status, map[string]any{
			"error":          err.Error(),
			"upload_id":      uploadID,
			"received_bytes": received,
			"applied":        false,
		})
		return
	}

	writeUpdaterJSON(w, http.StatusOK, map[string]any{
		"status":         "applied",
		"upload_id":      uploadID,
		"received_bytes": received,
		"applied":        true,
		"restarting":     true,
		"pack_status":    m.Status(),
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	m.RequestRestart("chunk_upload_upgrade")
}

// Rollback atomically switches the current symlink back to the previous release
// slot and returns the restored version name.
func (m *Manager) Rollback() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rollbackLocked("manual_rollback")
}

// MarkConfirmed promotes a TENTATIVE release to CONFIRMED after passing health
// checks / completing a real work turn.
func (m *Manager) MarkConfirmed() error {
	m.mu.Lock()
	changed := m.state.Tentative || m.state.State != "confirmed"
	m.state.Tentative = false
	m.state.TentativeCrashes = 0
	m.state.State = "confirmed"
	m.state.LastError = ""
	m.state.UpdatedAt = time.Now().UnixMilli()
	err := m.saveStateLocked()
	st := m.statusLocked()
	cb := m.onStatusChanged
	m.mu.Unlock()
	if err == nil && changed && cb != nil {
		cb(st)
	}
	return err
}

// RecordCrashAndMaybeRollback increments the crash counter during a TENTATIVE
// trial period. On reaching 2 crashes, it blacklists the broken version in
// bad-versions.json and automatically rolls back to the previous slot.
func (m *Manager) RecordCrashAndMaybeRollback() (bool, error) {
	var notifyCB func(PackStatus)
	var notifySt PackStatus
	defer func() {
		if notifyCB != nil {
			notifyCB(notifySt)
		}
	}()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.reconcileDiskStateLocked() {
		notifyCB = m.onStatusChanged
		notifySt = m.statusLocked()
	}
	if !m.state.Tentative {
		return false, nil
	}

	m.state.TentativeCrashes++
	m.state.UpdatedAt = time.Now().UnixMilli()
	if m.state.TentativeCrashes < tentativeCrashLimit {
		if err := m.saveStateLocked(); err != nil {
			return false, err
		}
		return false, nil
	}

	badVer := m.state.CurrentVersion
	if err := m.appendBadVersionLocked(badVer, "tentative_crash_limit"); err != nil {
		return false, err
	}
	if _, err := m.rollbackLocked("tentative_crash_rollback"); err != nil {
		return false, err
	}
	notifyCB = m.onStatusChanged
	notifySt = m.statusLocked()
	return true, nil
}

func (m *Manager) rollbackLocked(reason string) (string, error) {
	prevLink := filepath.Join(m.homeDir, "previous")
	currentLink := filepath.Join(m.homeDir, "current")

	prevTarget, err := os.Readlink(prevLink)
	if err != nil {
		return "", fmt.Errorf("updater: no previous release symlink available: %w", err)
	}
	if _, statErr := os.Stat(prevTarget); statErr != nil {
		return "", fmt.Errorf("updater: previous release target %q missing: %w", prevTarget, statErr)
	}

	if err := atomicSymlink(prevTarget, currentLink); err != nil {
		return "", fmt.Errorf("updater: flip current symlink on rollback: %w", err)
	}

	restoredVer := m.state.PreviousVersion
	if restoredVer == "" {
		restoredVer = filepath.Base(prevTarget)
	}

	m.state.CurrentVersion = restoredVer
	m.state.Tentative = false
	m.state.TentativeCrashes = 0
	m.state.State = "rolled_back"
	m.state.LastError = reason
	m.state.UpdatedAt = time.Now().UnixMilli()
	if err := m.saveStateLocked(); err != nil {
		return restoredVer, err
	}
	return restoredVer, nil
}

func (m *Manager) validateManifestPolicy(manifest *PackManifest) error {
	if manifest == nil {
		return errors.New("updater: manifest is nil")
	}
	if strings.TrimSpace(manifest.PackVersion) == "" {
		return errors.New("updater: manifest missing pack_version")
	}
	if manifest.ExpiresAt != "" {
		exp, err := time.Parse(time.RFC3339, manifest.ExpiresAt)
		if err != nil {
			return fmt.Errorf("updater: invalid manifest expires_at %q: %w", manifest.ExpiresAt, err)
		}
		if time.Now().UTC().After(exp) {
			return fmt.Errorf("updater: manifest expired at %s", manifest.ExpiresAt)
		}
	}
	m.mu.Lock()
	curSerial := m.state.PackSerial
	m.mu.Unlock()
	if curSerial > 0 && manifest.PackSerial > 0 && manifest.PackSerial < curSerial {
		return fmt.Errorf("updater: downgrade rejected (manifest serial %d < current %d)", manifest.PackSerial, curSerial)
	}
	if m.isBlacklisted(manifest.PackVersion) {
		return fmt.Errorf("updater: version %q is blacklisted in bad-versions.json", manifest.PackVersion)
	}
	return nil
}

func (m *Manager) validateManifestSignatureIfPinned(manifest *PackManifest, sigB64 string) error {
	if len(m.pinnedPubKey) != ed25519.PublicKeySize {
		return nil
	}
	cacheKey := manifestCacheKey(manifest.PackVersion, manifest.PackSerial)
	m.mu.Lock()
	raw := m.lastRawBytes[cacheKey]
	cachedSig := m.lastSigs[cacheKey]
	m.mu.Unlock()

	sigB64 = strings.TrimSpace(sigB64)
	if sigB64 == "" {
		sigB64 = cachedSig
	}
	if sigB64 == "" {
		return errors.New("updater: pinned public key requires manifest signature")
	}
	if len(raw) > 0 {
		if err := m.verifySignature(raw, sigB64); err == nil {
			return nil
		}
	}
	canonical, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return m.verifySignature(canonical, sigB64)
}

func (m *Manager) verifySignature(payload []byte, sigB64 string) error {
	sigBytes, err := decodeBase64Flex(sigB64)
	if err != nil {
		return fmt.Errorf("updater: decode signature: %w", err)
	}
	if len(sigBytes) != ed25519.SignatureSize {
		return errors.New("updater: invalid Ed25519 signature length")
	}
	if !ed25519.Verify(m.pinnedPubKey, payload, sigBytes) {
		return errors.New("updater: Ed25519 manifest signature verification failed")
	}
	return nil
}

func (m *Manager) isBlacklisted(version string) bool {
	if version == "" || m.homeDir == "" {
		return false
	}
	entries := m.loadBadVersions()
	for _, e := range entries {
		if e.Version == version {
			return true
		}
	}
	return false
}

func (m *Manager) loadBadVersions() []BadVersionEntry {
	path := filepath.Join(m.homeDir, "state", badVersionsFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var list []BadVersionEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	return list
}

func (m *Manager) appendBadVersionLocked(version, reason string) error {
	if err := m.ensureDirs(); err != nil {
		return err
	}
	list := m.loadBadVersions()
	for _, e := range list {
		if e.Version == version {
			return nil
		}
	}
	list = append(list, BadVersionEntry{
		Version:    version,
		Reason:     reason,
		RecordedAt: time.Now().UnixMilli(),
	})
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(m.homeDir, "state", badVersionsFileName), raw, 0o600)
}

func (m *Manager) pruneOldReleasesLocked(currentLink, prevLink string) {
	relRoot := filepath.Join(m.homeDir, "releases")
	entries, err := os.ReadDir(relRoot)
	if err != nil {
		return
	}
	keep := map[string]bool{}
	if t, err := os.Readlink(currentLink); err == nil {
		keep[filepath.Clean(t)] = true
	}
	if t, err := os.Readlink(prevLink); err == nil {
		keep[filepath.Clean(t)] = true
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		full := filepath.Clean(filepath.Join(relRoot, name))
		if keep[full] {
			continue
		}
		_ = os.RemoveAll(full)
	}
}

func (m *Manager) ensureDirs() error {
	if m.homeDir == "" {
		return errors.New("updater: homeDir is empty")
	}
	for _, sub := range []string{"releases", "staging", "state"} {
		if err := os.MkdirAll(filepath.Join(m.homeDir, sub), 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) stateFilePath() string {
	return filepath.Join(m.homeDir, "state", updaterStateFileName)
}

func (m *Manager) loadState() error {
	if m.homeDir == "" {
		return nil
	}
	raw, err := os.ReadFile(m.stateFilePath())
	if err != nil {
		return err
	}
	var st persistedUpdaterState
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	m.state = st
	return nil
}

// reconcileDiskStateLocked merges out-of-process state transitions made by
// mewhub-watchdog (confirmation, rollback, or crash-count bumps) for the same
// CurrentVersion so mewhubd never clobbers them with stale in-memory state.
func (m *Manager) reconcileDiskStateLocked() bool {
	if m.homeDir == "" {
		return false
	}
	raw, err := os.ReadFile(m.stateFilePath())
	if err != nil {
		return false
	}
	var disk persistedUpdaterState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return false
	}
	if disk.CurrentVersion != m.state.CurrentVersion {
		return false
	}
	if !disk.Tentative && (disk.State == "confirmed" || disk.State == "rolled_back") && m.state.Tentative {
		m.state.Tentative = false
		m.state.TentativeCrashes = disk.TentativeCrashes
		m.state.State = disk.State
		if m.state.LastError == "" {
			m.state.LastError = disk.LastError
		} else if disk.State == "confirmed" && disk.LastError == "" {
			m.state.LastError = ""
		}
		return true
	}
	if m.state.Tentative && disk.Tentative && disk.TentativeCrashes > m.state.TentativeCrashes {
		m.state.TentativeCrashes = disk.TentativeCrashes
	}
	return false
}

func (m *Manager) saveStateLocked() error {
	m.reconcileDiskStateLocked()
	return m.saveStateRawLocked()
}

func (m *Manager) saveStateRawLocked() error {
	if m.homeDir == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(m.homeDir, "state"), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(m.stateFilePath(), raw, 0o600)
}

func (m *Manager) setLastError(msg string) {
	m.mu.Lock()
	m.reconcileDiskStateLocked()
	m.state.LastError = msg
	m.state.UpdatedAt = time.Now().UnixMilli()
	_ = m.saveStateRawLocked()
	m.mu.Unlock()
}

func (m *Manager) emitProgress(ev ProgressEvent) {
	if m.onProgress != nil {
		m.onProgress(ev)
	}
}

func (m *Manager) failProgress(version string, err error) {
	if err == nil {
		return
	}
	m.setLastError(err.Error())
	m.emitProgress(ProgressEvent{
		Stage:   "failed",
		Message: "WorkPack update failed",
		Version: version,
		Error:   err.Error(),
	})
}

func currentPlatformKey() string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "arm64"
	}
	return runtime.GOOS + "-" + arch
}

func applyMirrorPrefix(rawURL, mirrorPrefix string) string {
	mp := strings.TrimSpace(mirrorPrefix)
	if mp == "" {
		return rawURL
	}
	if strings.Contains(mp, "{url}") {
		return strings.ReplaceAll(mp, "{url}", rawURL)
	}
	// Loopback or direct test server mirrors serve files directly at /<filename>.
	if strings.HasPrefix(mp, "http://127.0.0.1") || strings.HasPrefix(mp, "http://localhost") {
		if idx := strings.LastIndex(rawURL, "/"); idx >= 0 {
			return strings.TrimRight(mp, "/") + rawURL[idx:]
		}
		return mp
	}
	return strings.TrimRight(mp, "/") + "/" + rawURL
}

func extractTarGzSafe(tarballPath, destDir string) error {
	f, err := os.Open(tarballPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("updater: open gzip: %w", err)
	}
	defer gz.Close()

	cleanDest := filepath.Clean(destDir)
	tr := tar.NewReader(gz)
	var totalExtracted int64

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("updater: read tar header: %w", err)
		}

		name := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if name == "." || name == "" {
			continue
		}
		if filepath.IsAbs(name) || strings.HasPrefix(name, "..") || strings.Contains(name, string(filepath.Separator)+"..") {
			return fmt.Errorf("updater: unsafe tar entry path %q", hdr.Name)
		}
		target := filepath.Join(cleanDest, name)
		if !strings.HasPrefix(target, cleanDest+string(filepath.Separator)) && target != cleanDest {
			return fmt.Errorf("updater: tar path escapes destination %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, maxTarballSizeBytes))
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalExtracted += n
			if totalExtracted > maxTarballSizeBytes {
				return errors.New("updater: extracted archive exceeds maximum size limit")
			}
		case tar.TypeSymlink:
			linkTarget := filepath.Clean(hdr.Linkname)
			if filepath.IsAbs(hdr.Linkname) || filepath.IsAbs(linkTarget) {
				return fmt.Errorf("updater: unsafe symlink target %q", hdr.Linkname)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(target), hdr.Linkname))
			if !strings.HasPrefix(resolved, cleanDest+string(filepath.Separator)) && resolved != cleanDest {
				return fmt.Errorf("updater: unsafe symlink target %q", hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(linkTarget, target); err != nil {
				return err
			}
		}
	}
	return nil
}

func atomicSymlink(target, linkPath string) error {
	dir := filepath.Dir(linkPath)
	tmpLink := filepath.Join(dir, fmt.Sprintf(".%s.tmp.%d", filepath.Base(linkPath), time.Now().UnixNano()))
	_ = os.Remove(tmpLink)
	if err := os.Symlink(target, tmpLink); err != nil {
		return err
	}
	if err := os.Rename(tmpLink, linkPath); err != nil {
		_ = os.Remove(tmpLink)
		return err
	}
	return nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mewhub-upd-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func decodeBase64Flex(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty base64")
	}
	norm := strings.NewReplacer("-", "+", "_", "/").Replace(s)
	norm = strings.TrimRight(norm, "=")
	return base64.RawStdEncoding.DecodeString(norm)
}

func manifestCacheKey(ver string, serial int64) string {
	return fmt.Sprintf("%s:%d", ver, serial)
}

func sanitizeFileToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "release"
	}
	return b.String()
}

func isSafeToken(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func safeProgress(received, total int64, capFrac float64) float64 {
	if total <= 0 {
		return 0.1
	}
	p := (float64(received) / float64(total)) * capFrac
	if p > capFrac {
		return capFrac
	}
	return p
}

func writeUpdaterJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (m *Manager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Manager) userAgentLocked() string {
	ver := strings.TrimSpace(m.state.CurrentVersion)
	if ver == "" {
		ver = "dev"
	}
	return "mewhubd/" + ver
}

func isUpdateAvailable(available, current string) bool {
	if strings.TrimSpace(available) == "" {
		return false
	}
	return CompareSemver(available, current) > 0
}

func (m *Manager) hydrateCachedManifestLocked() {
	if len(m.state.CachedManifestJSON) == 0 {
		return
	}
	var manifest PackManifest
	if err := json.Unmarshal(m.state.CachedManifestJSON, &manifest); err != nil {
		return
	}
	m.hydrateManifestMapLocked(&manifest, m.state.CachedManifestJSON, m.state.CachedManifestSig)
	m.syncAvailableFromManifestLocked(&manifest)
}

func (m *Manager) unmarshalCachedManifestLocked() (PackManifest, bool) {
	if len(m.state.CachedManifestJSON) == 0 {
		return PackManifest{}, false
	}
	var manifest PackManifest
	if err := json.Unmarshal(m.state.CachedManifestJSON, &manifest); err != nil {
		return PackManifest{}, false
	}
	return manifest, true
}

func (m *Manager) hydrateManifestMapLocked(manifest *PackManifest, raw []byte, sig string) {
	if manifest == nil {
		return
	}
	cacheKey := manifestCacheKey(manifest.PackVersion, manifest.PackSerial)
	if len(raw) > 0 {
		m.lastRawBytes[cacheKey] = append([]byte(nil), raw...)
	}
	if strings.TrimSpace(sig) != "" {
		m.lastSigs[cacheKey] = strings.TrimSpace(sig)
	}
}

func (m *Manager) syncAvailableFromManifestLocked(manifest *PackManifest) {
	if manifest == nil {
		return
	}
	m.state.MinAppVersion = manifest.Compat.MinAppVersion
	if isUpdateAvailable(manifest.PackVersion, m.state.CurrentVersion) {
		m.state.AvailableVersion = manifest.PackVersion
	} else {
		m.state.AvailableVersion = ""
	}
}

func (m *Manager) recordCheckFailure(nowMs int64, isLatest bool, status, msg string) {
	m.mu.Lock()
	m.reconcileDiskStateLocked()
	if isLatest {
		m.state.LastCheckAt = nowMs
		m.state.LastCheckStatus = status
	}
	m.state.LastError = msg
	m.state.UpdatedAt = nowMs
	_ = m.saveStateRawLocked()
	m.mu.Unlock()
}

func (m *Manager) manifestURLForTarget(targetVersion, mirrorPrefix string) (string, error) {
	m.mu.Lock()
	base := m.baseURL
	m.mu.Unlock()

	var rawURL string
	if strings.TrimSpace(targetVersion) == "" {
		if base != "" {
			rawURL = strings.TrimRight(base, "/") + "/releases/latest/download/workpack-manifest.json"
		} else {
			rawURL = defaultManifestURL
		}
		return applyMirrorPrefix(rawURL, mirrorPrefix), nil
	}

	norm, err := normalizeTargetVersion(targetVersion)
	if err != nil {
		return "", err
	}
	if base != "" {
		rawURL = strings.TrimRight(base, "/") + "/releases/download/v" + norm + "/workpack-manifest.json"
	} else {
		rawURL = defaultReleaseBaseURL + "/releases/download/v" + norm + "/workpack-manifest.json"
	}
	return applyMirrorPrefix(rawURL, mirrorPrefix), nil
}

func normalizeTargetVersion(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: empty version", ErrInvalidTargetVersion)
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
	}
	if s == "" || len(s) > 64 {
		return "", fmt.Errorf("%w: %q", ErrInvalidTargetVersion, raw)
	}
	if s[0] == '.' || s[0] == '-' || strings.Contains(s, "..") {
		return "", fmt.Errorf("%w: %q", ErrInvalidTargetVersion, raw)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= '0' && c <= '9') ||
			(c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			c == '.' || c == '_' || c == '-'
		if !ok {
			return "", fmt.Errorf("%w: %q", ErrInvalidTargetVersion, raw)
		}
	}
	return s, nil
}

func parseRateLimitBackoff(resp *http.Response, bodySnippet string, now time.Time) (time.Time, bool) {
	limited := resp.StatusCode == http.StatusTooManyRequests
	if !limited && resp.StatusCode == http.StatusForbidden {
		rem := strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining"))
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		lowerBody := strings.ToLower(bodySnippet)
		if rem == "0" || ra != "" ||
			strings.Contains(lowerBody, "rate limit") ||
			strings.Contains(lowerBody, "abuse detection") {
			limited = true
		}
	}
	if !limited {
		return time.Time{}, false
	}

	var headerReset time.Time
	if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
		if secs, err := strconv.ParseInt(ra, 10, 64); err == nil && secs > 0 {
			headerReset = now.Add(time.Duration(secs) * time.Second)
		} else if t, err := http.ParseTime(ra); err == nil && t.After(headerReset) {
			headerReset = t
		}
	}
	if rlr := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); rlr != "" {
		if unixSec, err := strconv.ParseInt(rlr, 10, 64); err == nil {
			t := time.Unix(unixSec, 0)
			if t.After(headerReset) {
				headerReset = t
			}
		}
	}

	minUntil := now.Add(rateLimitMinBackoff)
	if headerReset.Before(minUntil) {
		return minUntil, true
	}
	return headerReset, true
}

func parseLowQuotaReset(resp *http.Response, now time.Time, jitter time.Duration) int64 {
	remStr := strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining"))
	if remStr == "" {
		return 0
	}
	rem, err := strconv.ParseInt(remStr, 10, 64)
	if err != nil || rem > lowQuotaThreshold {
		return 0
	}
	resetStr := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset"))
	if resetStr == "" {
		return 0
	}
	unixSec, err := strconv.ParseInt(resetStr, 10, 64)
	if err != nil {
		return 0
	}
	resetTime := time.Unix(unixSec, 0)
	if !resetTime.After(now) {
		return 0
	}
	return resetTime.Add(jitter).UnixMilli()
}

func rateLimitJitter() time.Duration {
	span := rateLimitJitterMaxSec - rateLimitJitterMinSec + 1
	return time.Duration(rateLimitJitterMinSec+int(cryptoRandInt64(int64(span)))) * time.Second
}

func computeScheduleJitter(interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	// 5%-15% of interval, with max capped at 30m and min scaled proportionally
	// (10m when capped) so large fleets do not synchronize at the cap.
	maxJ := (interval * 15) / 100
	if maxJ > maxScheduleJitter {
		maxJ = maxScheduleJitter
	}
	minJ := maxJ / 3
	if maxJ <= minJ {
		return minJ
	}
	diff := int64(maxJ - minJ)
	return minJ + time.Duration(cryptoRandInt64(diff+1))
}

func cryptoRandInt64(n int64) int64 {
	if n <= 1 {
		return 0
	}
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return 0
	}
	return int64(binary.LittleEndian.Uint64(b[:]) % uint64(n))
}

func stopAndDrainTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}
