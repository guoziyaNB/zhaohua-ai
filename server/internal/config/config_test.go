package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePathsWithEnv(t *testing.T) {
	p := ResolvePathsWithEnv("/custom/mewhub", "linux", 1000)
	if p.HomeDir != "/custom/mewhub" {
		t.Fatalf("expected /custom/mewhub, got %s", p.HomeDir)
	}
	if p.DataDir != "/custom/mewhub/data" {
		t.Fatalf("expected /custom/mewhub/data, got %s", p.DataDir)
	}

	rootPaths := ResolvePathsWithEnv("", "linux", 0)
	if rootPaths.HomeDir != "/opt/mewhub" || rootPaths.DataDir != "/var/lib/mewhub" {
		t.Fatalf("unexpected root linux paths: %+v", rootPaths)
	}

	macPaths := ResolvePathsWithEnv("", "darwin", 501)
	if !strings.HasSuffix(macPaths.HomeDir, filepath.Join(".local", "share", "mewhub")) {
		t.Fatalf("unexpected darwin path: %s", macPaths.HomeDir)
	}
}

func TestParseProcMeminfoAndLowMemory(t *testing.T) {
	lowSample := "MemTotal:        1048576 kB\nMemFree:          512000 kB\n"
	total, err := ParseProcMeminfo(strings.NewReader(lowSample))
	if err != nil {
		t.Fatalf("ParseProcMeminfo error: %v", err)
	}
	if total != 1024*1024*1024 {
		t.Fatalf("expected 1 GiB, got %d", total)
	}
	if !IsLowMemoryBytes(total) {
		t.Fatalf("expected 1 GiB to trigger low memory profile")
	}

	highSample := "MemTotal:        4194304 kB\n"
	totalHigh, err := ParseProcMeminfo(strings.NewReader(highSample))
	if err != nil {
		t.Fatalf("ParseProcMeminfo error: %v", err)
	}
	if IsLowMemoryBytes(totalHigh) {
		t.Fatalf("expected 4 GiB not to trigger low memory profile")
	}
}

func TestConfigSaveLoadAndKeys(t *testing.T) {
	tmp := t.TempDir()
	paths := ResolvePathsWithEnv(tmp, "linux", 1000)
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	cfg := DefaultConfig()
	cfg.NodeName = "test-vps"
	cfg.PublicIP = "203.0.113.42"
	ApplyLowMemoryProfile(cfg)

	if err := EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	if !strings.HasPrefix(cfg.NodeID, "ed25519:") {
		t.Fatalf("unexpected NodeID: %s", cfg.NodeID)
	}

	if err := Save(paths.ConfigFile, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	fi, err := os.Stat(paths.ConfigFile)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", fi.Mode().Perm())
	}

	loaded, err := Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.NodeID != cfg.NodeID || !loaded.LowMemoryMode || loaded.MaxConcurrentTurns != 1 {
		t.Fatalf("loaded mismatch: %+v", loaded)
	}
	if _, err := loaded.Ed25519PrivateKey(); err != nil {
		t.Fatalf("Ed25519PrivateKey: %v", err)
	}
	if _, err := loaded.X25519PrivateKey(); err != nil {
		t.Fatalf("X25519PrivateKey: %v", err)
	}
}

func TestAgentHelpersAndMultiInstancePaths(t *testing.T) {
	if got := NormalizeAgentKind(""); got != AgentKindCodex {
		t.Fatalf("expected codex default, got %q", got)
	}
	if got := NormalizeAgentKind("codex-cli"); got != AgentKindCodex {
		t.Fatalf("expected codex, got %q", got)
	}
	for _, raw := range []string{"claude", "Claude", "claude-code", "claude_code"} {
		if got := NormalizeAgentKind(raw); got != AgentKindClaude {
			t.Fatalf("NormalizeAgentKind(%q) = %q, want claude", raw, got)
		}
	}
	for _, raw := range []string{"opencode", "OpenCode", "open-code", "open_code", "opencode-ai"} {
		if got := NormalizeAgentKind(raw); got != AgentKindOpenCode {
			t.Fatalf("NormalizeAgentKind(%q) = %q, want opencode", raw, got)
		}
	}

	if got := DefaultEngineForAgentKind("codex"); got != "codex-appserver" {
		t.Fatalf("unexpected codex engine: %q", got)
	}
	if got := DefaultEngineForAgentKind("claude-code"); got != "claude-code" {
		t.Fatalf("unexpected claude engine: %q", got)
	}
	if got := DefaultEngineForAgentKind("opencode-ai"); got != "opencode" {
		t.Fatalf("unexpected opencode engine: %q", got)
	}

	if DefaultCodexListenPort != 8443 || DefaultClaudeListenPort != 8445 || DefaultOpenCodeListenPort != 8447 {
		t.Fatalf("unexpected default port constants: codex=%d claude=%d opencode=%d", DefaultCodexListenPort, DefaultClaudeListenPort, DefaultOpenCodeListenPort)
	}
	if got := DefaultPortForAgentKind("codex"); got != DefaultCodexListenPort {
		t.Fatalf("unexpected codex port: %d", got)
	}
	if got := DefaultPortForAgentKind("claude"); got != DefaultClaudeListenPort {
		t.Fatalf("unexpected claude port: %d", got)
	}
	if got := DefaultPortForAgentKind("open-code"); got != DefaultOpenCodeListenPort {
		t.Fatalf("unexpected opencode port: %d", got)
	}

	safeCases := [][2]int{
		{0, 8444},
		{-5, 8444},
		{8443, 8444},
		{8445, 8446},
		{8447, 8448},
		{65535, 65534},
		{70000, 65534},
	}
	for _, tc := range safeCases {
		if got := WatchdogSafePortForListenPort(tc[0]); got != tc[1] {
			t.Fatalf("WatchdogSafePortForListenPort(%d) = %d, want %d", tc[0], got, tc[1])
		}
	}

	claudeRoot := ResolvePathsForAgent("", "claude", "linux", 0)
	if claudeRoot.HomeDir != "/opt/mewhub-claude" || claudeRoot.DataDir != "/opt/mewhub-claude/data" {
		t.Fatalf("unexpected linux root claude paths: %+v", claudeRoot)
	}
	openCodeRoot := ResolvePathsForAgent("", "opencode", "linux", 0)
	if openCodeRoot.HomeDir != "/opt/mewhub-opencode" || openCodeRoot.DataDir != "/opt/mewhub-opencode/data" {
		t.Fatalf("unexpected linux root opencode paths: %+v", openCodeRoot)
	}
	if got := DefaultHomeForAgent("claude", "linux", 0); got != "/opt/mewhub-claude" {
		t.Fatalf("unexpected DefaultHomeForAgent claude root: %q", got)
	}
	if got := DefaultHomeForAgent("opencode", "linux", 0); got != "/opt/mewhub-opencode" {
		t.Fatalf("unexpected DefaultHomeForAgent opencode root: %q", got)
	}
	if got := DefaultHomeForAgent("codex", "linux", 0); got != "/opt/mewhub" {
		t.Fatalf("unexpected DefaultHomeForAgent codex root: %q", got)
	}

	claudeUser := ResolvePathsForAgent("", "claude-code", "darwin", 501)
	if !strings.HasSuffix(claudeUser.HomeDir, filepath.Join(".local", "share", "mewhub-claude")) {
		t.Fatalf("unexpected darwin claude home: %q", claudeUser.HomeDir)
	}
	if claudeUser.DataDir != filepath.Join(claudeUser.HomeDir, "data") {
		t.Fatalf("unexpected darwin claude data dir: %q", claudeUser.DataDir)
	}

	openCodeUser := ResolvePathsForAgent("", "open_code", "darwin", 501)
	if !strings.HasSuffix(openCodeUser.HomeDir, filepath.Join(".local", "share", "mewhub-opencode")) {
		t.Fatalf("unexpected darwin opencode home: %q", openCodeUser.HomeDir)
	}
	if openCodeUser.DataDir != filepath.Join(openCodeUser.HomeDir, "data") {
		t.Fatalf("unexpected darwin opencode data dir: %q", openCodeUser.DataDir)
	}

	codexRoot := ResolvePathsForAgent("", "codex", "linux", 0)
	wantCodexRoot := ResolvePathsWithEnv("", "linux", 0)
	if codexRoot != wantCodexRoot {
		t.Fatalf("codex ResolvePathsForAgent mismatch: got %+v want %+v", codexRoot, wantCodexRoot)
	}

	customClaude := ResolvePathsForAgent("/srv/custom-claude", "claude", "linux", 0)
	if customClaude.HomeDir != "/srv/custom-claude" || customClaude.DataDir != "/srv/custom-claude/data" {
		t.Fatalf("unexpected custom claude paths: %+v", customClaude)
	}
	customOpenCode := ResolvePathsForAgent("/srv/custom-opencode", "opencode", "linux", 0)
	if customOpenCode.HomeDir != "/srv/custom-opencode" || customOpenCode.DataDir != "/srv/custom-opencode/data" {
		t.Fatalf("unexpected custom opencode paths: %+v", customOpenCode)
	}

	if got := ServiceSlugForInstance("/opt/mewhub", "codex"); got != "" {
		t.Fatalf("expected empty slug for default codex home, got %q", got)
	}
	if got := ServiceSlugForInstance("/opt/mewhub-claude", "codex"); got != "claude" {
		t.Fatalf("expected claude slug for default claude home, got %q", got)
	}
	if got := ServiceSlugForInstance("/opt/mewhub-opencode", "codex"); got != "opencode" {
		t.Fatalf("expected opencode slug for default opencode home, got %q", got)
	}
	if got := ServiceSlugForInstance("/srv/anything", "claude"); got != "claude" {
		t.Fatalf("expected claude slug for claude agent, got %q", got)
	}
	if got := ServiceSlugForInstance("/srv/anything", "opencode"); got != "opencode" {
		t.Fatalf("expected opencode slug for opencode agent, got %q", got)
	}
	if got := ServiceSlugForInstance("/srv/My Work.Node!", "codex"); got != "my-work-node" {
		t.Fatalf("expected sanitized custom slug, got %q", got)
	}
}

func TestConfigAgentKindDefaultsOnNormalize(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.json")
	cfg := DefaultConfig()
	cfg.AgentKind = "claude"
	cfg.DefaultEngine = "claude-code"
	cfg.ListenPort = 0
	cfg.Normalize()
	if cfg.ListenPort != DefaultClaudeListenPort {
		t.Fatalf("expected claude default port %d, got %d", DefaultClaudeListenPort, cfg.ListenPort)
	}
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.AgentKind != "claude" || loaded.DefaultEngine != "claude-code" || loaded.ListenPort != 8445 {
		t.Fatalf("unexpected loaded claude config: %+v", loaded)
	}

	ocPath := filepath.Join(tmp, "opencode-config.json")
	ocCfg := DefaultConfig()
	ocCfg.AgentKind = "opencode"
	ocCfg.DefaultEngine = "opencode"
	ocCfg.ListenPort = 0
	ocCfg.Normalize()
	if ocCfg.ListenPort != DefaultOpenCodeListenPort {
		t.Fatalf("expected opencode default port %d, got %d", DefaultOpenCodeListenPort, ocCfg.ListenPort)
	}
	if err := Save(ocPath, ocCfg); err != nil {
		t.Fatalf("Save opencode: %v", err)
	}
	ocLoaded, err := Load(ocPath)
	if err != nil {
		t.Fatalf("Load opencode: %v", err)
	}
	if ocLoaded.AgentKind != "opencode" || ocLoaded.DefaultEngine != "opencode" || ocLoaded.ListenPort != 8447 {
		t.Fatalf("unexpected loaded opencode config: %+v", ocLoaded)
	}
}

