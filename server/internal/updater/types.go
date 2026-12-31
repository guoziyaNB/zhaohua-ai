package updater

// PackCompat specifies compatibility requirements between a WorkPack and the
// MewHub mobile app / wire protocol.
type PackCompat struct {
	MinAppVersion   string `json:"min_app_version"`
	ProtocolVersion int    `json:"protocol_version"`
	SchemaVersion   int    `json:"schema_version"`
}

// PackArtifact describes a platform-specific WorkPack tarball.
type PackArtifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// PackManifest is the signed workpack-manifest.json published alongside GitHub
// Releases and work-v* hotfix releases.
type PackManifest struct {
	ManifestVersion int                     `json:"manifest_version"`
	PackVersion     string                  `json:"pack_version"`
	PackSerial      int64                   `json:"pack_serial"`
	Channel         string                  `json:"channel"`
	ReleasedAt      string                  `json:"released_at"`
	ExpiresAt       string                  `json:"expires_at"`
	KeyID           string                  `json:"key_id"`
	CodexVersion    string                  `json:"codex_version,omitempty"`
	Compat          PackCompat              `json:"compat"`
	Artifacts       map[string]PackArtifact `json:"artifacts"`
}

// UpdatePolicy configures automatic WorkPack update checking and application.
type UpdatePolicy struct {
	AutoCheckEnabled   bool   `json:"auto_check_enabled"`
	AutoApplyEnabled   bool   `json:"auto_apply_enabled"`
	CheckIntervalHours int    `json:"check_interval_hours"`
	Channel            string `json:"channel"`
	MirrorPrefix       string `json:"mirror_prefix"`
}

// PackStatus describes the installed WorkPack state, trial status, and update
// availability reported to the mobile client and mewhubctl.
type PackStatus struct {
	CurrentVersion   string       `json:"current_version"`
	PreviousVersion  string       `json:"previous_version"`
	CodexVersion     string       `json:"codex_version"`
	AgentKind        string       `json:"agent_kind,omitempty"`
	ClaudeVersion    string       `json:"claude_version,omitempty"`
	OpenCodeVersion  string       `json:"opencode_version,omitempty"`
	AgentCLIVersion  string       `json:"agent_cli_version,omitempty"`
	Channel          string       `json:"channel"`
	PackSerial       int64        `json:"pack_serial"`
	ProtocolVersion  int          `json:"protocol_version"`
	State            string       `json:"state"`
	Tentative        bool         `json:"tentative"`
	AvailableVersion string       `json:"available_version"`
	UpdateAvailable  bool         `json:"update_available"`
	MinAppVersion    string       `json:"min_app_version"`
	LastCheckAt      int64        `json:"last_check_at"`
	NextCheckAt      int64        `json:"next_check_at"`
	ETag             string       `json:"etag"`
	RateLimitedUntil int64        `json:"rate_limited_until"`
	LastCheckStatus  string       `json:"last_check_status"`
	LastError        string       `json:"last_error"`
	Policy           UpdatePolicy `json:"policy"`
}

// ProgressEvent is emitted to onProgress during download, verification,
// extraction, draining, switching, and completion/failure.
type ProgressEvent struct {
	Stage    string  `json:"stage"`
	Progress float64 `json:"progress"`
	Message  string  `json:"message"`
	Version  string  `json:"version"`
	Error    string  `json:"error,omitempty"`
}

// BadVersionEntry records a release version blacklisted after failing the
// TENTATIVE trial period.
type BadVersionEntry struct {
	Version    string `json:"version"`
	Reason     string `json:"reason"`
	RecordedAt int64  `json:"recorded_at"`
}

type embeddedPackMeta struct {
	PackVersion  string `json:"pack_version"`
	PackSerial   int64  `json:"pack_serial"`
	CodexVersion string `json:"codex_version"`
}

type persistedUpdaterState struct {
	CurrentVersion     string       `json:"current_version"`
	PreviousVersion    string       `json:"previous_version"`
	CodexVersion       string       `json:"codex_version"`
	Channel            string       `json:"channel"`
	PackSerial         int64        `json:"pack_serial"`
	ProtocolVersion    int          `json:"protocol_version"`
	State              string       `json:"state"`
	Tentative          bool         `json:"tentative"`
	TentativeCrashes   int          `json:"tentative_crashes"`
	AvailableVersion   string       `json:"available_version"`
	MinAppVersion      string       `json:"min_app_version,omitempty"`
	LastCheckAt        int64        `json:"last_check_at,omitempty"`
	NextCheckAt        int64        `json:"next_check_at,omitempty"`
	ETag               string       `json:"etag,omitempty"`
	RateLimitedUntil   int64        `json:"rate_limited_until,omitempty"`
	LastCheckStatus    string       `json:"last_check_status,omitempty"`
	CachedMirrorPrefix string       `json:"cached_mirror_prefix,omitempty"`
	CachedManifestJSON []byte       `json:"cached_manifest_json,omitempty"`
	CachedManifestSig  string       `json:"cached_manifest_sig,omitempty"`
	PolicyInitialized  bool         `json:"policy_initialized,omitempty"`
	Policy             UpdatePolicy `json:"policy,omitempty"`
	LastError          string       `json:"last_error"`
	UpdatedAt          int64        `json:"updated_at"`
}
