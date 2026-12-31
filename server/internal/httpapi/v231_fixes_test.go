package httpapi

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/vault"
)

type spyAdapter struct {
	mu       sync.Mutex
	starts   int
	configs  []engine.LaunchConfig
	workers  []*spyWorker
	onCreate func(cfg engine.LaunchConfig) *spyWorker
}

func (a *spyAdapter) ID() string { return "spy-engine" }
func (a *spyAdapter) Capabilities() engine.EngineCapabilities {
	return engine.EngineCapabilities{ID: "spy-engine", Name: "Spy", Available: true}
}
func (a *spyAdapter) StartWorker(_ context.Context, cfg engine.LaunchConfig, cb engine.Callbacks) (engine.Worker, error) {
	a.mu.Lock()
	a.starts++
	a.configs = append(a.configs, cfg)
	var w *spyWorker
	if a.onCreate != nil {
		w = a.onCreate(cfg)
	} else {
		w = &spyWorker{}
	}
	w.cb = cb
	a.workers = append(a.workers, w)
	a.mu.Unlock()
	return w, nil
}

type spyWorker struct {
	mu           sync.Mutex
	cb           engine.Callbacks
	closed       bool
	resumedWith  []string
	startedCount int
}

func (w *spyWorker) EngineID() string { return "spy-engine" }
func (w *spyWorker) PID() int         { return 0 }
func (w *spyWorker) StartThread(context.Context) (string, error) {
	w.mu.Lock()
	w.startedCount++
	w.mu.Unlock()
	return "thr_spy_1", nil
}
func (w *spyWorker) ResumeThread(_ context.Context, threadID string) error {
	w.mu.Lock()
	w.resumedWith = append(w.resumedWith, threadID)
	w.mu.Unlock()
	return nil
}
func (w *spyWorker) ForkThread(context.Context, string) (string, error) { return "thr_fork", nil }
func (w *spyWorker) StartTurn(context.Context, engine.TurnRequest) (string, error) {
	return "trn_spy", nil
}
func (w *spyWorker) SteerTurn(context.Context, string, string) error               { return nil }
func (w *spyWorker) InterruptTurn(context.Context, string) error                   { return nil }
func (w *spyWorker) ResolveApproval(context.Context, string, string, string) error { return nil }
func (w *spyWorker) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	return nil
}

func TestV231TokenRotation401EvictionFinishTurnIDAndWebMCPWiring(t *testing.T) {
	_, srv, store, _, _, _ := setupV22TestServer(t)
	srv.proxyAddr = "127.0.0.1:41999"
	vstore, err := vault.NewStore("", vault.ModeRAMOnly)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	srv.vault = vstore
	if srv.tokens == nil {
		srv.tokens = vault.NewTokenManager()
	}

	spy := &spyAdapter{}
	srv.engines.Register(spy)

	// Configure a synced search entry so mewhub_web is wired even without sandbox_network.
	searchRaw, _ := json.Marshal(vault.SearchEntry{ID: "ddg-cfg", Type: "tavily", APIKey: "tvly-test", MaxResults: 5})
	if _, err := vstore.ApplySnapshot([]vault.SyncEntity{{EntityID: "search:ddg-cfg", Kind: "search", Payload: searchRaw}}); err != nil {
		t.Fatalf("ApplySnapshot search: %v", err)
	}
	// Seed a duplicate mewhub_web MCP entry to ensure no duplicate ID is appended.
	mcpRaw, _ := json.Marshal(vault.MCPEntry{ID: "mewhub_web", Name: "Custom Web", URL: "https://example.com/mcp", Enabled: true})
	if _, err := vstore.ApplySnapshot([]vault.SyncEntity{{EntityID: "mcp:mewhub_web", Kind: "mcp", Payload: mcpRaw}}); err != nil {
		t.Fatalf("ApplySnapshot mcp: %v", err)
	}

	sess := &protocol.Session{
		SessionID:       "ses_v231_rot",
		WorkspaceID:     NoProjectWorkspaceID,
		EngineID:        "spy-engine",
		ModelRef:        "prov/model",
		ApprovalPolicy:  "ask",
		ReasoningEffort: "high",
		ExecutionTier:   "ultra",
		ThreadID:        "thr_existing_42",
		State:           protocol.SessionStateIdle,
	}
	if _, err := store.CreateSession(*sess); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. First ensureWorker launches spy worker with token and exactly 1 mewhub_web MCP.
	w1, err := srv.ensureWorker(context.Background(), sess, "", "", "", "")
	if err != nil {
		t.Fatalf("ensureWorker #1: %v", err)
	}
	spy.mu.Lock()
	if spy.starts != 1 {
		spy.mu.Unlock()
		t.Fatalf("expected 1 start, got %d", spy.starts)
	}
	webCount := 0
	for _, m := range spy.configs[0].MCPServers {
		if m.ID == "mewhub_web" {
			webCount++
		}
	}
	tok1 := spy.configs[0].SessionToken
	spy.mu.Unlock()
	if webCount != 1 {
		t.Fatalf("expected exactly 1 mewhub_web MCP entry (no dup), got %d", webCount)
	}
	if tok1 == "" {
		t.Fatal("expected minted session token")
	}

	// 2. Reusing while token is valid keeps w1.
	w1Again, err := srv.ensureWorker(context.Background(), sess, "", "", "", "")
	if err != nil || w1Again != w1 {
		t.Fatalf("expected cached worker reused, err=%v same=%v", err, w1Again == w1)
	}

	// 3. RevokeAll invalidates tok1; next ensureWorker closes w1, starts w2 with fresh token, and calls ResumeThread.
	srv.tokens.RevokeAll()
	w2, err := srv.ensureWorker(context.Background(), sess, "", "", "", "")
	if err != nil {
		t.Fatalf("ensureWorker #2 after RevokeAll: %v", err)
	}
	if w2 == w1 {
		t.Fatal("expected fresh worker after RevokeAll")
	}
	sw1 := w1.(*spyWorker)
	sw2 := w2.(*spyWorker)
	sw1.mu.Lock()
	w1Closed := sw1.closed
	sw1.mu.Unlock()
	sw2.mu.Lock()
	resumed := append([]string(nil), sw2.resumedWith...)
	sw2.mu.Unlock()
	if !w1Closed {
		t.Fatal("expected stale worker w1 to be closed")
	}
	if len(resumed) != 1 || resumed[0] != "thr_existing_42" {
		t.Fatalf("expected ResumeThread(thr_existing_42), got %v", resumed)
	}

	// 4. EventTurnFailed containing 401 session token message proactively evicts w2.
	srv.handleEngineEvent(sess.SessionID, engine.Event{
		SessionID: sess.SessionID,
		TurnID:    "trn_401",
		Type:      protocol.EventTurnFailed,
		Payload:   map[string]any{"error": "401 Unauthorized: invalid or expired MewHub session token"},
	})
	srv.workMu.Lock()
	_, stillCached := srv.workers[sess.SessionID]
	_, sigCached := srv.workerSigs[sess.SessionID]
	srv.workMu.Unlock()
	if stillCached || sigCached {
		t.Fatalf("expected worker & sig evicted after 401 EventTurnFailed, cached=%v sig=%v", stillCached, sigCached)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sw2.mu.Lock()
		c := sw2.closed
		sw2.mu.Unlock()
		if c {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sw2.mu.Lock()
	w2Closed := sw2.closed
	sw2.mu.Unlock()
	if !w2Closed {
		t.Fatal("expected evicted worker w2 to be closed asynchronously")
	}

	// 5. finishTurnAgents preserves existing verifier TurnID instead of overwriting it.
	srv.upsertAgent(protocol.AgentRecord{
		AgentID:   "verifier",
		SessionID: sess.SessionID,
		TurnID:    "trn_original_turn",
		Name:      "Verifier",
		Role:      "verifier",
		Status:    "queued",
	}, protocol.EventAgentSpawned)
	srv.finishTurnAgents(sess.SessionID, "trn_other_turn", true, "")
	ver, ok := srv.getAgent(sess.SessionID, "verifier")
	if !ok || ver.TurnID != "trn_original_turn" {
		t.Fatalf("expected verifier TurnID preserved as trn_original_turn, got ok=%v turnID=%q", ok, ver.TurnID)
	}

	// Also verify auto-wiring mewhub_web without custom MCP entry when full_bypass is active.
	vstore2, err := vault.NewStore("", vault.ModeRAMOnly)
	if err != nil {
		t.Fatalf("NewStore vstore2: %v", err)
	}
	srv.vault = vstore2
	sess2 := &protocol.Session{
		SessionID:      "ses_v231_net",
		WorkspaceID:    NoProjectWorkspaceID,
		EngineID:       "spy-engine",
		ModelRef:       "prov/model",
		ApprovalPolicy: "full_bypass",
		State:          protocol.SessionStateIdle,
	}
	if _, err := store.CreateSession(*sess2); err != nil {
		t.Fatalf("CreateSession sess2: %v", err)
	}
	if _, err := srv.ensureWorker(context.Background(), sess2, "", "", "", ""); err != nil {
		t.Fatalf("ensureWorker sess2: %v", err)
	}
	spy.mu.Lock()
	lastCfg := spy.configs[len(spy.configs)-1]
	spy.mu.Unlock()
	foundWeb := false
	for _, m := range lastCfg.MCPServers {
		if m.ID == "mewhub_web" && m.URL == "http://127.0.0.1:41999/mcp/mewhub_web" {
			foundWeb = true
		}
	}
	if !foundWeb {
		t.Fatalf("expected auto-wired mewhub_web MCP target for full_bypass, got %+v", lastCfg.MCPServers)
	}
}
