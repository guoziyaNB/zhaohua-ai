package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/auth"
	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/protocol"
)

func TestQRCodeEncodingAndTerminalRender(t *testing.T) {
	payload := "mewhub://pair/v1?d=eyJ2IjoxLCJub2RlX2lkIjoiZWQyNTUxOTphYmMiLCJhZGRyZXNzIjoiMjAzLjAuMTEzLjEwIiwicG9ydCI6ODQ0MywidXNlX3RscyI6dHJ1ZX0"
	mat, err := EncodeQRMatrix([]byte(payload))
	if err != nil {
		t.Fatalf("EncodeQRMatrix: %v", err)
	}
	n := len(mat)
	if n < 21 || (n-17)%4 != 0 {
		t.Fatalf("invalid QR matrix dimension: %d", n)
	}
	// Verify top-left finder pattern outer dark ring (0,0)..(0,6).
	for i := 0; i < 7; i++ {
		if !mat[0][i] || !mat[6][i] || !mat[i][0] || !mat[i][6] {
			t.Fatalf("finder pattern border corrupted at %d", i)
		}
	}

	rendered, err := RenderTerminalQR(payload)
	if err != nil {
		t.Fatalf("RenderTerminalQR: %v", err)
	}
	if !strings.ContainsRune(rendered, '█') || !strings.ContainsRune(rendered, '▀') {
		t.Fatalf("expected UTF-8 half-block characters in rendered QR")
	}
}

func TestInstallApplyAndKeyRotateAndDoctor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := t.TempDir()
	ws := filepath.Join(home, "myrepo")
	_ = os.MkdirAll(ws, 0o755)

	if err := cmdInstall([]string{"--apply", "--home", home, "--port", "9443", "--workspace", ws, "--with-docker"}); err != nil {
		t.Fatalf("cmdInstall: %v", err)
	}
	paths := config.ResolvePathsWithEnv(home, "linux", 1000)
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.ListenPort != 9443 || !strings.HasPrefix(cfg.AccessSecretHash, "$argon2id$") {
		t.Fatalf("unexpected installed config: port=%d hash=%s", cfg.ListenPort, cfg.AccessSecretHash)
	}
	if cfg.AgentKind != config.AgentKindCodex || cfg.DefaultEngine != "codex-appserver" {
		t.Fatalf("unexpected default agent config: kind=%q engine=%q", cfg.AgentKind, cfg.DefaultEngine)
	}
	if _, err := os.Stat(filepath.Join(home, "docker-compose.work.yml")); err != nil {
		t.Fatalf("expected docker-compose.work.yml rendered: %v", err)
	}

	oldHash := cfg.AccessSecretHash
	if err := cmdKey([]string{"rotate", "--home", home}); err != nil {
		t.Fatalf("cmdKey rotate: %v", err)
	}
	cfg2, _ := config.Load(paths.ConfigFile)
	if cfg2.AccessSecretHash == oldHash {
		t.Fatalf("expected Argon2id hash to change after key rotate")
	}

	if err := cmdDoctor([]string{"--home", home}); err != nil {
		t.Fatalf("cmdDoctor: %v", err)
	}
}

func TestRenderSystemdUnitRootVsUser(t *testing.T) {
	home := t.TempDir()
	paths := config.ResolvePathsWithEnv(home, "linux", 1000)
	data := map[string]any{
		"HomeDir":       paths.HomeDir,
		"DataDir":       paths.DataDir,
		"Port":          8445,
		"SafePort":      8446,
		"ServiceUser":   "alice",
		"WorkspaceDir":  filepath.Join(home, "ws"),
		"AgentLabel":    "Claude Code",
		"LaunchdLabel":  "com.mizaawa.mewhubd.claude",
		"ContainerName": "mewhub-work-claude",
	}

	// Non-root user unit MUST omit User= and negative OOMScoreAdjust=, and target default.target.
	userUnit, err := renderSystemdUnit(paths, data, false)
	if err != nil {
		t.Fatalf("renderSystemdUnit(user): %v", err)
	}
	if strings.Contains(userUnit, "User=") {
		t.Fatalf("non-root systemd user unit must not contain User=:\n%s", userUnit)
	}
	if strings.Contains(userUnit, "OOMScoreAdjust=-") {
		t.Fatalf("non-root systemd user unit must not contain negative OOMScoreAdjust=:\n%s", userUnit)
	}
	if !strings.Contains(userUnit, "WantedBy=default.target") {
		t.Fatalf("non-root systemd user unit must use WantedBy=default.target:\n%s", userUnit)
	}
	if !strings.Contains(userUnit, "%h/.local/opt/go/bin") || !strings.Contains(userUnit, "%h/.local/opt/node/bin") {
		t.Fatalf("non-root systemd user unit missing Go/Node PATH entries:\n%s", userUnit)
	}
	if !strings.Contains(userUnit, "127.0.0.1:8446") || !strings.Contains(userUnit, "Claude Code") {
		t.Fatalf("non-root systemd user unit missing safe port or agent label:\n%s", userUnit)
	}

	// Root system unit includes User= and WantedBy=multi-user.target.
	rootUnit, err := renderSystemdUnit(paths, data, true)
	if err != nil {
		t.Fatalf("renderSystemdUnit(root): %v", err)
	}
	if !strings.Contains(rootUnit, "User=alice") || !strings.Contains(rootUnit, "WantedBy=multi-user.target") {
		t.Fatalf("root systemd unit missing User= or WantedBy=multi-user.target:\n%s", rootUnit)
	}
	if !strings.Contains(rootUnit, "/usr/local/go/bin") || !strings.Contains(rootUnit, "/usr/local/node/bin") {
		t.Fatalf("root systemd unit missing Go/Node PATH entries:\n%s", rootUnit)
	}
	if !strings.Contains(rootUnit, "127.0.0.1:8446") || !strings.Contains(rootUnit, "Claude Code") {
		t.Fatalf("root systemd unit missing safe port or agent label:\n%s", rootUnit)
	}
}

func TestParseLeadingGlobalFlags(t *testing.T) {
	home, agent, rest, err := parseLeadingGlobalFlags([]string{"--agent", "claude", "pair", "--rotate"})
	if err != nil || home != "" || agent != "claude" || len(rest) != 2 || rest[0] != "pair" {
		t.Fatalf("unexpected parse result: home=%q agent=%q rest=%v err=%v", home, agent, rest, err)
	}

	home, agent, rest, err = parseLeadingGlobalFlags([]string{"--home", "/opt/mewhub-claude", "--agent", "claude", "pair"})
	if err != nil || home != "/opt/mewhub-claude" || agent != "claude" || len(rest) != 1 || rest[0] != "pair" {
		t.Fatalf("unexpected --home --agent result: home=%q agent=%q rest=%v err=%v", home, agent, rest, err)
	}

	home, agent, rest, err = parseLeadingGlobalFlags([]string{"--agent=claude", "--home=/tmp/mh-claude", "status"})
	if err != nil || home != "/tmp/mh-claude" || agent != "claude" || len(rest) != 1 || rest[0] != "status" {
		t.Fatalf("unexpected --agent= --home= result: home=%q agent=%q rest=%v err=%v", home, agent, rest, err)
	}

	home, agent, rest, err = parseLeadingGlobalFlags([]string{"-home", "/tmp/a", "-agent", "codex", "doctor"})
	if err != nil || home != "/tmp/a" || agent != "codex" || len(rest) != 1 || rest[0] != "doctor" {
		t.Fatalf("unexpected -home -agent result: home=%q agent=%q rest=%v err=%v", home, agent, rest, err)
	}

	home, agent, rest, err = parseLeadingGlobalFlags([]string{"pair", "--home", "/tmp/x", "--agent", "claude"})
	if err != nil || home != "" || agent != "" || len(rest) != 5 {
		t.Fatalf("expected non-leading flags untouched: home=%q agent=%q rest=%v err=%v", home, agent, rest, err)
	}

	if _, _, _, err := parseLeadingGlobalFlags([]string{"--agent"}); err == nil {
		t.Fatalf("expected error for missing --agent value")
	}
	if _, _, _, err := parseLeadingGlobalFlags([]string{"--agent", "bogus", "status"}); err == nil {
		t.Fatalf("expected error for invalid --agent value")
	}
	if _, _, _, err := parseLeadingGlobalFlags([]string{"--home"}); err == nil {
		t.Fatalf("expected error for missing --home value")
	}
	if _, _, _, err := parseLeadingGlobalFlags([]string{"--home=", "status"}); err == nil {
		t.Fatalf("expected error for empty --home= value")
	}

	// AgentKind takes precedence over DefaultEngine when explicitly set; empty AgentKind falls back to DefaultEngine.
	cfgExplicitCodex := &config.ServerConfig{AgentKind: config.AgentKindCodex, DefaultEngine: "claude-code"}
	if got := effectiveAgentKind(cfgExplicitCodex, ""); got != config.AgentKindCodex {
		t.Fatalf("effectiveAgentKind explicit codex = %q, want codex", got)
	}
	cfgInferredClaude := &config.ServerConfig{DefaultEngine: "claude-code"}
	if got := effectiveAgentKind(cfgInferredClaude, ""); got != config.AgentKindClaude {
		t.Fatalf("effectiveAgentKind inferred claude = %q, want claude", got)
	}
	if got := config.WatchdogSafePortForListenPort(config.DefaultPortForAgentKind(effectiveAgentKind(nil, "claude"))); got != 8446 {
		t.Fatalf("claude fallback watchdog safe port = %d, want 8446", got)
	}
}

func TestInstallClaudeDefaultsAndIsolationAndAttach(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MEWHUB_HOME", "")
	oldGlobal := globalAgentFlag
	globalAgentFlag = ""
	t.Cleanup(func() { globalAgentFlag = oldGlobal })

	// Default path resolution without MEWHUB_HOME differs between codex and claude.
	codexPaths := resolveWithHomeAndAgent("", "codex")
	claudePaths := resolveWithHomeAndAgent("", "claude")
	if codexPaths.HomeDir == claudePaths.HomeDir {
		t.Fatalf("expected isolated default home dirs, both got %q", codexPaths.HomeDir)
	}
	if !strings.Contains(claudePaths.HomeDir, "mewhub-claude") {
		t.Fatalf("expected mewhub-claude in default claude home, got %q", claudePaths.HomeDir)
	}

	home := t.TempDir()
	ws := filepath.Join(home, "repo")
	_ = os.MkdirAll(ws, 0o755)

	// Install Claude Code without explicit --port; must default to 8445 and safe port 8446.
	if err := cmdInstall([]string{"--apply", "--agent", "claude", "--home", home, "--workspace", ws, "--with-docker"}); err != nil {
		t.Fatalf("cmdInstall claude: %v", err)
	}
	paths := config.ResolvePathsForAgent(home, "claude", "linux", 1000)
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.ListenPort != config.DefaultClaudeListenPort {
		t.Fatalf("ListenPort=%d, want %d", cfg.ListenPort, config.DefaultClaudeListenPort)
	}
	if cfg.AgentKind != config.AgentKindClaude || cfg.DefaultEngine != "claude-code" {
		t.Fatalf("unexpected claude config: kind=%q engine=%q", cfg.AgentKind, cfg.DefaultEngine)
	}
	if !strings.HasSuffix(cfg.NodeName, " (Claude Code)") {
		t.Fatalf("expected NodeName suffix ' (Claude Code)', got %q", cfg.NodeName)
	}
	composeRaw, err := os.ReadFile(filepath.Join(home, "docker-compose.work.yml"))
	if err != nil {
		t.Fatalf("read docker-compose.work.yml: %v", err)
	}
	compose := string(composeRaw)
	if !strings.Contains(compose, "mewhub-work-claude") || !strings.Contains(compose, "127.0.0.1:8446") {
		t.Fatalf("unexpected claude docker-compose content:\n%s", compose)
	}

	// Pair URI encodes agent_kind and engine_id.
	pairURI, err := auth.BuildPairURI(auth.PairPayload{
		V:            1,
		NodeID:       cfg.NodeID,
		NodeName:     cfg.NodeName,
		Address:      "127.0.0.1",
		Port:         cfg.ListenPort,
		UseTLS:       true,
		AgentKind:    cfg.AgentKind,
		EngineID:     cfg.DefaultEngine,
		AccessSecret: "dummy",
	})
	if err != nil {
		t.Fatalf("BuildPairURI: %v", err)
	}
	parsed, err := auth.ParsePairURI(pairURI)
	if err != nil {
		t.Fatalf("ParsePairURI: %v", err)
	}
	if parsed.AgentKind != "claude" || parsed.EngineID != "claude-code" {
		t.Fatalf("unexpected parsed pair payload: %+v", parsed)
	}

	// Explicit --port overrides default 8445.
	homeCustom := t.TempDir()
	if err := cmdInstall([]string{"--apply", "--agent", "claude", "--home", homeCustom, "--port", "9445", "--with-docker"}); err != nil {
		t.Fatalf("cmdInstall claude custom port: %v", err)
	}
	customCfg, err := config.Load(config.ResolvePathsForAgent(homeCustom, "claude", "linux", 1000).ConfigFile)
	if err != nil {
		t.Fatalf("load customCfg: %v", err)
	}
	if customCfg.ListenPort != 9445 {
		t.Fatalf("expected custom port 9445, got %d", customCfg.ListenPort)
	}

	// cmdDoctor and cmdStatus auto-detect claude config via --home without --agent.
	if err := cmdDoctor([]string{"--home", home}); err != nil {
		t.Fatalf("cmdDoctor claude: %v", err)
	}
	if err := cmdStatus([]string{"--home", home}); err != nil {
		t.Fatalf("cmdStatus claude: %v", err)
	}

	// cmdAttach handles claude-code sessions cleanly without --exec.
	st, err := protocol.OpenStore(protocol.StoreOptions{DBPath: paths.DBFile, NodeID: cfg.NodeID})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	sess, err := st.CreateSession(protocol.Session{
		WorkspaceID: "ws_default",
		Title:       "Claude attach test",
		EngineID:    "claude-code",
		ThreadID:    "sess_claude_123",
	})
	_ = st.Close()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := cmdAttach([]string{"--home", home, sess.SessionID}); err != nil {
		t.Fatalf("cmdAttach claude: %v", err)
	}
}

func TestInstallOpenCodeDefaultsAndIsolationAndAttach(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MEWHUB_HOME", "")
	oldGlobal := globalAgentFlag
	globalAgentFlag = ""
	t.Cleanup(func() { globalAgentFlag = oldGlobal })

	_, ocAgent, ocRest, err := parseLeadingGlobalFlags([]string{"--agent", "open-code", "status"})
	if err != nil || ocAgent != config.AgentKindOpenCode || len(ocRest) != 1 || ocRest[0] != "status" {
		t.Fatalf("unexpected open-code parse: agent=%q rest=%v err=%v", ocAgent, ocRest, err)
	}
	cfgInferredOC := &config.ServerConfig{DefaultEngine: "opencode"}
	if got := effectiveAgentKind(cfgInferredOC, ""); got != config.AgentKindOpenCode {
		t.Fatalf("effectiveAgentKind inferred opencode = %q, want opencode", got)
	}

	ocPaths := resolveWithHomeAndAgent("", "opencode")
	if !strings.Contains(ocPaths.HomeDir, "mewhub-opencode") {
		t.Fatalf("expected mewhub-opencode in default opencode home, got %q", ocPaths.HomeDir)
	}

	home := t.TempDir()
	ws := filepath.Join(home, "repo")
	_ = os.MkdirAll(ws, 0o755)
	if err := cmdInstall([]string{"--apply", "--agent", "opencode", "--home", home, "--workspace", ws, "--with-docker"}); err != nil {
		t.Fatalf("cmdInstall opencode: %v", err)
	}
	paths := config.ResolvePathsForAgent(home, "opencode", "linux", 1000)
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.ListenPort != config.DefaultOpenCodeListenPort {
		t.Fatalf("ListenPort=%d, want %d", cfg.ListenPort, config.DefaultOpenCodeListenPort)
	}
	if cfg.AgentKind != config.AgentKindOpenCode || cfg.DefaultEngine != "opencode" {
		t.Fatalf("unexpected opencode config: kind=%q engine=%q", cfg.AgentKind, cfg.DefaultEngine)
	}
	if !strings.HasSuffix(cfg.NodeName, " (OpenCode)") {
		t.Fatalf("expected NodeName suffix ' (OpenCode)', got %q", cfg.NodeName)
	}
	composeRaw, err := os.ReadFile(filepath.Join(home, "docker-compose.work.yml"))
	if err != nil {
		t.Fatalf("read docker-compose.work.yml: %v", err)
	}
	compose := string(composeRaw)
	if !strings.Contains(compose, "mewhub-work-opencode") || !strings.Contains(compose, "127.0.0.1:8448") {
		t.Fatalf("unexpected opencode docker-compose content:\n%s", compose)
	}

	pairURI, err := auth.BuildPairURI(auth.PairPayload{
		V:            1,
		NodeID:       cfg.NodeID,
		NodeName:     cfg.NodeName,
		Address:      "127.0.0.1",
		Port:         cfg.ListenPort,
		UseTLS:       true,
		AgentKind:    cfg.AgentKind,
		EngineID:     cfg.DefaultEngine,
		AccessSecret: "dummy",
	})
	if err != nil {
		t.Fatalf("BuildPairURI: %v", err)
	}
	parsed, err := auth.ParsePairURI(pairURI)
	if err != nil {
		t.Fatalf("ParsePairURI: %v", err)
	}
	if parsed.AgentKind != "opencode" || parsed.EngineID != "opencode" || parsed.Port != 8447 {
		t.Fatalf("unexpected parsed opencode pair payload: %+v", parsed)
	}

	if err := cmdDoctor([]string{"--home", home}); err != nil {
		t.Fatalf("cmdDoctor opencode: %v", err)
	}
	if err := cmdStatus([]string{"--home", home}); err != nil {
		t.Fatalf("cmdStatus opencode: %v", err)
	}

	st, err := protocol.OpenStore(protocol.StoreOptions{DBPath: paths.DBFile, NodeID: cfg.NodeID})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	sess, err := st.CreateSession(protocol.Session{
		WorkspaceID: "ws_default",
		Title:       "OpenCode attach test",
		EngineID:    "opencode",
		ThreadID:    "ses_opencode_123",
	})
	_ = st.Close()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := cmdAttach([]string{"--home", home, sess.SessionID}); err != nil {
		t.Fatalf("cmdAttach opencode: %v", err)
	}
}

func TestNotifyWatchdogRestartUsesSafePort(t *testing.T) {
	var hit atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/restart" {
			hit.Store(true)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	_, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	safePort, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("Atoi: %v", err)
	}
	if err := notifyWatchdogRestart(safePort - 1); err != nil {
		t.Fatalf("notifyWatchdogRestart(%d): %v", safePort-1, err)
	}
	if !hit.Load() {
		t.Fatalf("expected POST /restart on safe port %d", safePort)
	}
}

func TestResolveDefaultCodexFallbackPaths(t *testing.T) {
	tmp := t.TempDir()
	varLibCfg := filepath.Join(tmp, "varlib", "config.json")
	optRoot := filepath.Join(tmp, "opt-mewhub")
	optDataDir := filepath.Join(optRoot, "data")
	optDataCfg := filepath.Join(optDataDir, "config.json")

	basePaths := config.Paths{
		HomeDir:    optRoot,
		DataDir:    filepath.Dir(varLibCfg),
		ConfigFile: varLibCfg,
	}

	// Neither config exists -> keeps default /var/lib/mewhub path.
	got := resolveDefaultCodexFallbackPaths(basePaths, "codex", "linux", 0, optRoot)
	if got.DataDir != basePaths.DataDir || got.ConfigFile != varLibCfg {
		t.Fatalf("expected unchanged paths when no config exists, got %+v", got)
	}

	// Create /opt/mewhub/data/config.json -> auto-resolves to optRoot/data.
	if err := os.MkdirAll(optDataDir, 0o755); err != nil {
		t.Fatalf("mkdir optDataDir: %v", err)
	}
	if err := os.WriteFile(optDataCfg, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write optDataCfg: %v", err)
	}
	got = resolveDefaultCodexFallbackPaths(basePaths, "codex", "linux", 0, optRoot)
	if got.HomeDir != optRoot || got.DataDir != optDataDir || got.ConfigFile != optDataCfg {
		t.Fatalf("expected fallback to %s, got %+v", optDataDir, got)
	}

	// Claude agentKind and non-root do not use the Codex root fallback.
	if gotClaude := resolveDefaultCodexFallbackPaths(basePaths, "claude", "linux", 0, optRoot); gotClaude.ConfigFile != varLibCfg {
		t.Fatalf("expected claude untouched, got %+v", gotClaude)
	}
	if gotNonRoot := resolveDefaultCodexFallbackPaths(basePaths, "codex", "linux", 1000, optRoot); gotNonRoot.ConfigFile != varLibCfg {
		t.Fatalf("expected non-root untouched, got %+v", gotNonRoot)
	}

	// If /var/lib/mewhub/config.json exists, prefer it over /opt/mewhub/data/config.json.
	if err := os.MkdirAll(filepath.Dir(varLibCfg), 0o755); err != nil {
		t.Fatalf("mkdir varlib: %v", err)
	}
	if err := os.WriteFile(varLibCfg, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write varLibCfg: %v", err)
	}
	got = resolveDefaultCodexFallbackPaths(basePaths, "codex", "linux", 0, optRoot)
	if got.ConfigFile != varLibCfg {
		t.Fatalf("expected existing /var/lib/mewhub/config.json to take precedence, got %+v", got)
	}
}
