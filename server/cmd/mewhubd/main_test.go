package main

import (
	"context"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/updater"
)

func TestMewhubdSelfTest(t *testing.T) {
	paths := config.ResolvePathsWithEnv(t.TempDir(), "linux", 1000)
	if err := runSelfTest(paths); err != nil {
		t.Fatalf("runSelfTest failed: %v", err)
	}
}

func TestResolveDaemonAgentKindAndRegistration(t *testing.T) {
	home := t.TempDir()
	paths := config.ResolvePathsWithEnv(home, "linux", 1000)

	// Default Codex instance registers Codex adapters and NOT claude-code.
	codexCfg := config.DefaultConfig()
	updCodex := updater.NewManager(home, "2.3.2", "0.180.0", "stable", "", nil, nil)
	regCodex, kindCodex, defCodex, _, _ := registerEnginesForAgent(context.Background(), paths, codexCfg, updCodex)
	if kindCodex != config.AgentKindCodex || defCodex != engine.EngineCodexAppServer {
		t.Fatalf("unexpected codex resolution: kind=%q def=%q", kindCodex, defCodex)
	}
	if _, ok := regCodex.Get(engine.EngineCodexAppServer); !ok {
		t.Fatalf("expected codex-appserver registered on codex instance")
	}
	if _, ok := regCodex.Get(engine.EngineCodexExec); !ok {
		t.Fatalf("expected codex-exec registered on codex instance")
	}
	if _, ok := regCodex.Get(engine.EngineClaudeCode); ok {
		t.Fatalf("did not expect claude-code registered on codex instance")
	}
	if st := updCodex.Status(); st.AgentKind != config.AgentKindCodex || st.AgentCLIVersion != codexVersion {
		t.Fatalf("unexpected codex updater status: %+v", st)
	}

	// Dedicated Claude instance registers ClaudeCodeAdapter and NOT codex-appserver/codex-exec.
	claudeCfg := config.DefaultConfig()
	claudeCfg.DefaultEngine = engine.EngineClaudeCode
	updClaude := updater.NewManager(home, "2.3.2", "0.180.0", "stable", "", nil, nil)
	regClaude, kindClaude, defClaude, _, _ := registerEnginesForAgent(context.Background(), paths, claudeCfg, updClaude)
	if kindClaude != config.AgentKindClaude || defClaude != engine.EngineClaudeCode {
		t.Fatalf("unexpected claude resolution: kind=%q def=%q", kindClaude, defClaude)
	}
	if _, ok := regClaude.Get(engine.EngineClaudeCode); !ok {
		t.Fatalf("expected claude-code registered on claude instance")
	}
	if _, ok := regClaude.Get(engine.EngineCodexAppServer); ok {
		t.Fatalf("did not expect codex-appserver registered on claude instance")
	}
	if _, ok := regClaude.Get(engine.EngineCodexExec); ok {
		t.Fatalf("did not expect codex-exec registered on claude instance")
	}
	if _, ok := regClaude.Get(engine.EngineShell); !ok {
		t.Fatalf("expected shell adapter registered on claude instance")
	}
	if _, ok := regClaude.Get(engine.EngineMock); !ok {
		t.Fatalf("expected mock adapter registered on claude instance")
	}
	if st := updClaude.Status(); st.AgentKind != config.AgentKindClaude || st.CodexVersion != "" {
		t.Fatalf("unexpected claude updater status: %+v", st)
	}
	if _, ok := regCodex.Get(engine.EngineOpenCode); ok {
		t.Fatalf("did not expect opencode registered on codex instance")
	}
	if _, ok := regClaude.Get(engine.EngineOpenCode); ok {
		t.Fatalf("did not expect opencode registered on claude instance")
	}

	// Dedicated OpenCode instance registers OpenCodeAdapter and NOT codex/claude-code.
	ocCfg := config.DefaultConfig()
	ocCfg.DefaultEngine = engine.EngineOpenCode
	updOC := updater.NewManager(home, "2.5.0", "0.180.0", "stable", "", nil, nil)
	regOC, kindOC, defOC, _, ocVer := registerEnginesForAgent(context.Background(), paths, ocCfg, updOC)
	if kindOC != config.AgentKindOpenCode || defOC != engine.EngineOpenCode {
		t.Fatalf("unexpected opencode resolution: kind=%q def=%q", kindOC, defOC)
	}
	if _, ok := regOC.Get(engine.EngineOpenCode); !ok {
		t.Fatalf("expected opencode registered on opencode instance")
	}
	if _, ok := regOC.Get(engine.EngineCodexAppServer); ok {
		t.Fatalf("did not expect codex-appserver registered on opencode instance")
	}
	if _, ok := regOC.Get(engine.EngineCodexExec); ok {
		t.Fatalf("did not expect codex-exec registered on opencode instance")
	}
	if _, ok := regOC.Get(engine.EngineClaudeCode); ok {
		t.Fatalf("did not expect claude-code registered on opencode instance")
	}
	if _, ok := regOC.Get(engine.EngineShell); !ok {
		t.Fatalf("expected shell adapter registered on opencode instance")
	}
	if _, ok := regOC.Get(engine.EngineMock); !ok {
		t.Fatalf("expected mock adapter registered on opencode instance")
	}
	if st := updOC.Status(); st.AgentKind != config.AgentKindOpenCode || st.OpenCodeVersion != ocVer || st.CodexVersion != "" {
		t.Fatalf("unexpected opencode updater status: %+v (ocVer=%q)", st, ocVer)
	}
	if got, err := parseAgentFlag("open-code"); err != nil || got != config.AgentKindOpenCode {
		t.Fatalf("parseAgentFlag(open-code) = (%q, %v), want opencode", got, err)
	}
	if _, err := parseAgentFlag("unknown"); err == nil {
		t.Fatalf("expected error for unknown --agent flag")
	}
}
