package config

import (
	"bufio"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	// LowMemoryThresholdBytes is 2 GiB; hosts below this automatically enable LowMemoryProfile.
	LowMemoryThresholdBytes uint64 = 2 * 1024 * 1024 * 1024

	DefaultListenAddr              = "0.0.0.0"
	DefaultListenPort              = 8443
	AgentKindCodex                 = "codex"
	AgentKindClaude                = "claude"
	AgentKindOpenCode              = "opencode"
	DefaultCodexListenPort         = 8443
	DefaultClaudeListenPort        = 8445
	DefaultOpenCodeListenPort      = 8447
	DefaultVaultMode               = "machine_sealed"
	DefaultApprovalPolicy          = "ask"
	DefaultUpdateChannel           = "stable"
	DefaultAutoUpdateCheck         = true
	DefaultAutoUpdateApply         = false
	DefaultAutoUpdateIntervalHours = 24
	MinAutoUpdateIntervalHours     = 6
	MaxAutoUpdateIntervalHours     = 720
	DefaultApprovalSec             = 1800
	DefaultIdleSleepSec            = 900
)

// NormalizeAgentKind canonicalizes an agent kind identifier to "codex", "claude", or "opencode".
func NormalizeAgentKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claude-code", "claude_code":
		return AgentKindClaude
	case "opencode", "open-code", "open_code", "opencode-ai":
		return AgentKindOpenCode
	default:
		return AgentKindCodex
	}
}

// DefaultEngineForAgentKind returns the default engine ID for the normalized agent kind.
func DefaultEngineForAgentKind(kind string) string {
	switch NormalizeAgentKind(kind) {
	case AgentKindClaude:
		return "claude-code"
	case AgentKindOpenCode:
		return "opencode"
	default:
		return "codex-appserver"
	}
}

// DefaultPortForAgentKind returns the default public HTTPS/WSS listen port for the agent kind.
func DefaultPortForAgentKind(kind string) int {
	switch NormalizeAgentKind(kind) {
	case AgentKindClaude:
		return DefaultClaudeListenPort
	case AgentKindOpenCode:
		return DefaultOpenCodeListenPort
	default:
		return DefaultCodexListenPort
	}
}

// WatchdogSafePortForListenPort returns the loopback safe-mode status port paired with listenPort.
func WatchdogSafePortForListenPort(listenPort int) int {
	if listenPort <= 0 {
		return 8444
	}
	if listenPort >= 65535 {
		return 65534
	}
	return listenPort + 1
}

// ClampUpdateIntervalHours clamps an update check interval to [6, 720] hours,
// defaulting non-positive values to DefaultAutoUpdateIntervalHours (24).
func ClampUpdateIntervalHours(h int) int {
	if h <= 0 {
		return DefaultAutoUpdateIntervalHours
	}
	if h < MinAutoUpdateIntervalHours {
		return MinAutoUpdateIntervalHours
	}
	if h > MaxAutoUpdateIntervalHours {
		return MaxAutoUpdateIntervalHours
	}
	return h
}

// Paths holds all resolved filesystem locations for a MewHub node.
type Paths struct {
	HomeDir      string
	DataDir      string
	ConfigFile   string
	DBFile       string
	VaultDir     string
	BlobsDir     string
	RuntimesDir  string
	ReleasesDir  string
	StagingDir   string
	StateDir     string
	CertsDir     string
	SkillsDir    string
	CurrentLink  string
	PreviousLink string
}

// ResolvePaths resolves installation and data paths according to MEWHUB_HOME and privileges.
//   - If MEWHUB_HOME is set: both install and data directories live under $MEWHUB_HOME.
//   - Else on Linux as root (euid == 0): HomeDir=/opt/mewhub, DataDir=/var/lib/mewhub.
//   - Else (non-root Linux, macOS, etc.): ~/.local/share/mewhub.
func ResolvePaths() Paths {
	return ResolvePathsWithEnv(os.Getenv("MEWHUB_HOME"), runtime.GOOS, os.Geteuid())
}

// DefaultHomeForAgent returns the default MEWHUB_HOME directory for the given agent kind and platform.
func DefaultHomeForAgent(agentKind, goos string, euid int) string {
	return ResolvePathsForAgent("", agentKind, goos, euid).HomeDir
}

// ResolvePathsForAgent resolves paths for Codex (backward-compatible), Claude Code, or OpenCode instances.
// When envHome is empty and agentKind normalizes to "claude" or "opencode", it uses
// /opt/mewhub-<kind> (with data under it) on Linux root, or ~/.local/share/mewhub-<kind> otherwise.
func ResolvePathsForAgent(envHome, agentKind, goos string, euid int) Paths {
	if strings.TrimSpace(envHome) == "" {
		normalized := NormalizeAgentKind(agentKind)
		if normalized == AgentKindClaude || normalized == AgentKindOpenCode {
			dirName := "mewhub-" + normalized
			var homeDir string
			if goos == "linux" && euid == 0 {
				homeDir = "/opt/" + dirName
			} else {
				userHome, err := os.UserHomeDir()
				if err != nil || userHome == "" {
					userHome = "."
				}
				homeDir = filepath.Join(userHome, ".local", "share", dirName)
			}
			return buildPaths(homeDir, filepath.Join(homeDir, "data"))
		}
	}
	return ResolvePathsWithEnv(envHome, goos, euid)
}

// ResolvePathsWithEnv resolves paths deterministically given explicit environment inputs.
func ResolvePathsWithEnv(envHome, goos string, euid int) Paths {
	var homeDir, dataDir string
	if strings.TrimSpace(envHome) != "" {
		homeDir = filepath.Clean(envHome)
		dataDir = filepath.Join(homeDir, "data")
	} else if goos == "linux" && euid == 0 {
		homeDir = "/opt/mewhub"
		dataDir = "/var/lib/mewhub"
	} else {
		userHome, err := os.UserHomeDir()
		if err != nil || userHome == "" {
			userHome = "."
		}
		homeDir = filepath.Join(userHome, ".local", "share", "mewhub")
		dataDir = filepath.Join(homeDir, "data")
	}

	return buildPaths(homeDir, dataDir)
}

func buildPaths(homeDir, dataDir string) Paths {
	return Paths{
		HomeDir:      homeDir,
		DataDir:      dataDir,
		ConfigFile:   filepath.Join(dataDir, "config.json"),
		DBFile:       filepath.Join(dataDir, "mewhub.db"),
		VaultDir:     filepath.Join(dataDir, "vault"),
		BlobsDir:     filepath.Join(dataDir, "blobs"),
		RuntimesDir:  filepath.Join(dataDir, "runtimes"),
		ReleasesDir:  filepath.Join(homeDir, "releases"),
		StagingDir:   filepath.Join(homeDir, "staging"),
		StateDir:     filepath.Join(homeDir, "state"),
		CertsDir:     filepath.Join(dataDir, "certs"),
		SkillsDir:    filepath.Join(dataDir, "skills"),
		CurrentLink:  filepath.Join(homeDir, "current"),
		PreviousLink: filepath.Join(homeDir, "previous"),
	}
}

// ServiceSlugForInstance returns the systemd/launchd service name suffix for an instance.
// It returns "" for the default Codex home, "claude" for the default Claude home or Claude agent,
// "opencode" for the default OpenCode home or OpenCode agent, or a sanitized basename slug for custom homes.
func ServiceSlugForInstance(homeDir, agentKind string) string {
	switch NormalizeAgentKind(agentKind) {
	case AgentKindClaude:
		return AgentKindClaude
	case AgentKindOpenCode:
		return AgentKindOpenCode
	}
	cleaned := strings.TrimSpace(homeDir)
	if cleaned == "" {
		return ""
	}
	cleaned = filepath.Clean(cleaned)
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	userHome, _ := os.UserHomeDir()
	var defaultUserCodex, defaultUserClaude, defaultUserOpenCode string
	if userHome != "" {
		defaultUserCodex = filepath.Join(userHome, ".local", "share", "mewhub")
		defaultUserClaude = filepath.Join(userHome, ".local", "share", "mewhub-claude")
		defaultUserOpenCode = filepath.Join(userHome, ".local", "share", "mewhub-opencode")
	}
	if cleaned == "/opt/mewhub" || (defaultUserCodex != "" && cleaned == defaultUserCodex) {
		return ""
	}
	if cleaned == "/opt/mewhub-claude" || (defaultUserClaude != "" && cleaned == defaultUserClaude) {
		return AgentKindClaude
	}
	if cleaned == "/opt/mewhub-opencode" || (defaultUserOpenCode != "" && cleaned == defaultUserOpenCode) {
		return AgentKindOpenCode
	}
	return sanitizeServiceSlug(filepath.Base(cleaned))
}

func sanitizeServiceSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

// EnsureDirs creates all required directories with least-privilege permissions.
func (p Paths) EnsureDirs() error {
	publicDirs := []string{
		p.HomeDir,
		p.DataDir,
		p.ReleasesDir,
		p.StagingDir,
		p.SkillsDir,
		p.RuntimesDir,
		p.BlobsDir,
	}
	for _, dir := range publicDirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
	}
	privateDirs := []string{
		p.VaultDir,
		p.CertsDir,
		p.StateDir,
	}
	for _, dir := range privateDirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create private dir %s: %w", dir, err)
		}
	}
	return nil
}

// WebhookConfig configures an asynchronous notification webhook.
type WebhookConfig struct {
	ID       string   `json:"id"`
	Name     string   `json:"name,omitempty"`
	Provider string   `json:"provider"` // bark | ntfy | gotify | telegram | pushdeer | custom
	URL      string   `json:"url"`
	Token    string   `json:"token,omitempty"`
	ChatID   string   `json:"chat_id,omitempty"`
	Enabled  bool     `json:"enabled"`
	Events   []string `json:"events,omitempty"`
}

// WorkspaceConfig defines a registered local project workspace on the node.
type WorkspaceConfig struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Path           string `json:"path"`
	DefaultEngine  string `json:"default_engine,omitempty"`
	DefaultModel   string `json:"default_model,omitempty"`
	ApprovalPolicy string `json:"approval_policy,omitempty"`
	SandboxNetwork bool   `json:"sandbox_network,omitempty"`
	Pinned         bool   `json:"pinned,omitempty"`
}

// MemoryProfile defines resource limits derived from system memory.
type MemoryProfile struct {
	LowMemory          bool
	MaxConcurrentTurns int
	MaxBlobCacheBytes  int64
	MaxReplayEvents    int
	MaxDeltaBuffer     int
}

// ServerConfig is the persistent configuration for mewhubd.
type ServerConfig struct {
	NodeID                  string            `json:"node_id"`
	NodeName                string            `json:"node_name"`
	AgentKind               string            `json:"agent_kind,omitempty"`
	DefaultEngine           string            `json:"default_engine,omitempty"`
	ListenAddr              string            `json:"listen_addr"`
	ListenPort              int               `json:"listen_port"`
	Domain                  string            `json:"domain,omitempty"`
	PublicIP                string            `json:"public_ip,omitempty"`
	BehindProxy             bool              `json:"behind_proxy,omitempty"`
	CustomCertFile          string            `json:"custom_cert_file,omitempty"`
	CustomKeyFile           string            `json:"custom_key_file,omitempty"`
	ACMEEnabled             bool              `json:"acme_enabled,omitempty"`
	ACMEEmail               string            `json:"acme_email,omitempty"`
	AccessSecretHash        string            `json:"access_secret_hash"`
	NodeEd25519Priv         string            `json:"node_ed25519_priv"`
	NodeEd25519Pub          string            `json:"node_ed25519_pub"`
	NodeX25519Priv          string            `json:"node_x25519_priv"`
	NodeX25519Pub           string            `json:"node_x25519_pub"`
	VaultMode               string            `json:"vault_mode"`
	DefaultApprovalPolicy   string            `json:"default_approval_policy"`
	SandboxNetwork          *bool             `json:"sandbox_network,omitempty"`
	LowMemoryMode           bool              `json:"low_memory_mode"`
	MaxConcurrentTurns      int               `json:"max_concurrent_turns"`
	ApprovalTimeoutSec      int               `json:"approval_timeout_sec"`
	IdleSleepSec            int               `json:"idle_sleep_sec"`
	UpdateChannel           string            `json:"update_channel"`
	AutoUpdateCheck         bool              `json:"auto_update_check"`
	AutoUpdateApply         bool              `json:"auto_update_apply"`
	AutoUpdateIntervalHours int               `json:"auto_update_interval_hours"`
	MirrorPrefix            string            `json:"mirror_prefix,omitempty"`
	UpstreamProxy           string            `json:"upstream_proxy,omitempty"`
	PinnedUpdatePubKey      string            `json:"pinned_update_pub_key,omitempty"`
	Webhooks                []WebhookConfig   `json:"webhooks,omitempty"`
	Workspaces              []WorkspaceConfig `json:"workspaces,omitempty"`
}

// EffectiveSandboxNetwork returns the node-level sandbox network setting, defaulting to true when unset.
func (c *ServerConfig) EffectiveSandboxNetwork() bool {
	if c == nil || c.SandboxNetwork == nil {
		return true
	}
	return *c.SandboxNetwork
}

// DefaultConfig creates a sensible default ServerConfig and applies automatic memory profiling.
func DefaultConfig() *ServerConfig {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "mewhub-node"
	}
	defaultSandboxNet := true
	cfg := &ServerConfig{
		NodeName:                hostname,
		ListenAddr:              DefaultListenAddr,
		ListenPort:              DefaultListenPort,
		VaultMode:               DefaultVaultMode,
		DefaultApprovalPolicy:   DefaultApprovalPolicy,
		SandboxNetwork:          &defaultSandboxNet,
		MaxConcurrentTurns:      3,
		ApprovalTimeoutSec:      DefaultApprovalSec,
		IdleSleepSec:            DefaultIdleSleepSec,
		UpdateChannel:           DefaultUpdateChannel,
		AutoUpdateCheck:         DefaultAutoUpdateCheck,
		AutoUpdateApply:         DefaultAutoUpdateApply,
		AutoUpdateIntervalHours: DefaultAutoUpdateIntervalHours,
		Workspaces:              []WorkspaceConfig{},
		Webhooks:                []WebhookConfig{},
	}
	if DetectLowMemoryProfile() {
		ApplyLowMemoryProfile(cfg)
	}
	return cfg
}

// ApplyLowMemoryProfile tunes ServerConfig for <2GB RAM hosts (e.g., 1GB VPS / Raspberry Pi).
func ApplyLowMemoryProfile(cfg *ServerConfig) {
	if cfg == nil {
		return
	}
	cfg.LowMemoryMode = true
	if cfg.MaxConcurrentTurns <= 0 || cfg.MaxConcurrentTurns > 1 {
		cfg.MaxConcurrentTurns = 1
	}
	if cfg.IdleSleepSec <= 0 || cfg.IdleSleepSec > 300 {
		cfg.IdleSleepSec = 300
	}
}

// MemoryProfile returns runtime tuning parameters derived from cfg.LowMemoryMode.
func (c *ServerConfig) MemoryProfile() MemoryProfile {
	if c.LowMemoryMode {
		return MemoryProfile{
			LowMemory:          true,
			MaxConcurrentTurns: 1,
			MaxBlobCacheBytes:  64 * 1024 * 1024,
			MaxReplayEvents:    500,
			MaxDeltaBuffer:     4096,
		}
	}
	turns := c.MaxConcurrentTurns
	if turns <= 0 {
		turns = 3
	}
	return MemoryProfile{
		LowMemory:          false,
		MaxConcurrentTurns: turns,
		MaxBlobCacheBytes:  256 * 1024 * 1024,
		MaxReplayEvents:    2000,
		MaxDeltaBuffer:     4096,
	}
}

// ListenAddress returns the formatted host:port bind string.
func (c *ServerConfig) ListenAddress() string {
	addr := c.ListenAddr
	if addr == "" {
		addr = DefaultListenAddr
	}
	port := c.ListenPort
	if port <= 0 {
		port = DefaultPortForAgentKind(c.AgentKind)
	}
	if strings.Contains(addr, ":") && !strings.HasPrefix(addr, "[") {
		return fmt.Sprintf("[%s]:%d", addr, port)
	}
	return fmt.Sprintf("%s:%d", addr, port)
}

// EnsureNodeKeys generates Ed25519 identity and X25519 E2EE keypairs if missing.
func EnsureNodeKeys(cfg *ServerConfig) error {
	if cfg.NodeEd25519Priv == "" || cfg.NodeEd25519Pub == "" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return fmt.Errorf("generate ed25519 key: %w", err)
		}
		cfg.NodeEd25519Priv = base64.RawURLEncoding.EncodeToString(priv)
		cfg.NodeEd25519Pub = base64.RawURLEncoding.EncodeToString(pub)
	}
	if cfg.NodeID == "" {
		cfg.NodeID = "ed25519:" + cfg.NodeEd25519Pub
	}
	if cfg.NodeX25519Priv == "" || cfg.NodeX25519Pub == "" {
		priv, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return fmt.Errorf("generate x25519 key: %w", err)
		}
		cfg.NodeX25519Priv = base64.RawURLEncoding.EncodeToString(priv.Bytes())
		cfg.NodeX25519Pub = base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	}
	return nil
}

// Ed25519PrivateKey decodes the node's Ed25519 private key.
func (c *ServerConfig) Ed25519PrivateKey() (ed25519.PrivateKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(c.NodeEd25519Priv)
	if err != nil {
		return nil, fmt.Errorf("decode node ed25519 priv: %w", err)
	}
	if len(b) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid ed25519 priv length %d", len(b))
	}
	return ed25519.PrivateKey(b), nil
}

// X25519PrivateKey decodes the node's X25519 private key.
func (c *ServerConfig) X25519PrivateKey() (*ecdh.PrivateKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(c.NodeX25519Priv)
	if err != nil {
		return nil, fmt.Errorf("decode node x25519 priv: %w", err)
	}
	return ecdh.X25519().NewPrivateKey(b)
}

// Normalize fills in missing defaults on a loaded config.
func (c *ServerConfig) Normalize() {
	if c.ListenAddr == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.ListenPort <= 0 {
		c.ListenPort = DefaultPortForAgentKind(c.AgentKind)
	}
	if c.VaultMode == "" {
		c.VaultMode = DefaultVaultMode
	}
	if c.DefaultApprovalPolicy == "" {
		c.DefaultApprovalPolicy = DefaultApprovalPolicy
	}
	if c.ApprovalTimeoutSec <= 0 {
		c.ApprovalTimeoutSec = DefaultApprovalSec
	}
	if c.IdleSleepSec <= 0 {
		c.IdleSleepSec = DefaultIdleSleepSec
	}
	if c.UpdateChannel == "" {
		c.UpdateChannel = DefaultUpdateChannel
	}
	c.AutoUpdateIntervalHours = ClampUpdateIntervalHours(c.AutoUpdateIntervalHours)
	if c.MaxConcurrentTurns <= 0 {
		if c.LowMemoryMode {
			c.MaxConcurrentTurns = 1
		} else {
			c.MaxConcurrentTurns = 3
		}
	}
	if c.NodeName == "" {
		if h, err := os.Hostname(); err == nil && h != "" {
			c.NodeName = h
		} else {
			c.NodeName = "mewhub-node"
		}
	}
}

// Load reads and parses ServerConfig from disk.
func Load(path string) (*ServerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Pre-populate AutoUpdateCheck so legacy configs missing the key default to
	// enabled while explicit false values in JSON are preserved.
	cfg := ServerConfig{
		AutoUpdateCheck: DefaultAutoUpdateCheck,
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.Normalize()
	return &cfg, nil
}

// Save atomically writes ServerConfig to disk with 0600 permissions.
func Save(path string, cfg *ServerConfig) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	raw = append(raw, '\n')

	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open temp config: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename config: %w", err)
	}
	return nil
}

// DetectTotalMemoryBytes returns the host total RAM in bytes on Linux by reading /proc/meminfo.
// On platforms without /proc/meminfo, returns (0, ErrMemoryUnavailable).
var ErrMemoryUnavailable = errors.New("system memory info unavailable")

func DetectTotalMemoryBytes() (uint64, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, ErrMemoryUnavailable
	}
	defer f.Close()
	return ParseProcMeminfo(f)
}

// ParseProcMeminfo parses MemTotal from a Linux /proc/meminfo stream and returns bytes.
func ParseProcMeminfo(r io.Reader) (uint64, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, fmt.Errorf("malformed MemTotal line: %q", line)
		}
		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse MemTotal: %w", err)
		}
		unit := "kB"
		if len(fields) >= 3 {
			unit = strings.ToLower(fields[2])
		}
		switch unit {
		case "kb", "kib":
			return val * 1024, nil
		case "mb", "mib":
			return val * 1024 * 1024, nil
		case "gb", "gib":
			return val * 1024 * 1024 * 1024, nil
		case "b":
			return val, nil
		default:
			return val * 1024, nil
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, ErrMemoryUnavailable
}

// IsLowMemoryBytes returns true when totalBytes > 0 and below LowMemoryThresholdBytes (2 GiB).
func IsLowMemoryBytes(totalBytes uint64) bool {
	return totalBytes > 0 && totalBytes < LowMemoryThresholdBytes
}

// DetectLowMemoryProfile inspects system memory and returns true when RAM < 2 GiB.
func DetectLowMemoryProfile() bool {
	total, err := DetectTotalMemoryBytes()
	if err != nil {
		return false
	}
	return IsLowMemoryBytes(total)
}
