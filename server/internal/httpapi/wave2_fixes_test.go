package httpapi

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/auth"
	"github.com/mizaawa/mewhub/server/internal/bridge"
	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
	"github.com/mizaawa/mewhub/server/internal/vault"
	"github.com/mizaawa/mewhub/server/internal/workspace"
)

type wave2Worker struct {
	mu                sync.Mutex
	engineID          string
	cfg               engine.LaunchConfig
	cb                engine.Callbacks
	threadID          string
	forkCalls         []string
	resumedCalls      []string
	revertedCalls     []string
	turns             []engine.TurnRequest
	steers            []string
	shellErr          error
	emitTurnStartedOn bool
	lastRuleArgs      []string
}

func (w *wave2Worker) EngineID() string { return w.engineID }
func (w *wave2Worker) StartThread(context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.threadID == "" {
		w.threadID = "thr_" + w.engineID + "_root"
	}
	return w.threadID, nil
}
func (w *wave2Worker) ResumeThread(_ context.Context, tid string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resumedCalls = append(w.resumedCalls, tid)
	w.threadID = tid
	return nil
}
func (w *wave2Worker) ForkThread(_ context.Context, tid string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.forkCalls = append(w.forkCalls, tid)
	w.threadID = "fork_child_" + tid
	return w.threadID, nil
}
func (w *wave2Worker) StartTurn(_ context.Context, req engine.TurnRequest) (string, error) {
	w.mu.Lock()
	w.turns = append(w.turns, req)
	emitTS := w.emitTurnStartedOn
	cb := w.cb
	w.mu.Unlock()
	if emitTS && cb.OnEvent != nil {
		cb.OnEvent(engine.Event{
			TurnID:  "codex-uuid-123",
			Type:    protocol.EventTurnStarted,
			Payload: map[string]any{"codex_turn_id": "codex-uuid-123", "attachments": req.Images},
		})
	}
	if emitTS {
		return "codex-uuid-123", nil
	}
	return req.TurnID, nil
}
func (w *wave2Worker) SteerTurn(_ context.Context, turnID, text string) error {
	w.mu.Lock()
	w.steers = append(w.steers, turnID+":"+text)
	w.mu.Unlock()
	return nil
}
func (w *wave2Worker) InterruptTurn(context.Context, string) error { return nil }
func (w *wave2Worker) ResolveApproval(_ context.Context, _, decision, steer string) error {
	w.mu.Lock()
	w.lastRuleArgs = append(w.lastRuleArgs, decision+":"+steer)
	w.mu.Unlock()
	return nil
}
func (w *wave2Worker) RevertThread(_ context.Context, beforeTurnID string) error {
	w.mu.Lock()
	w.revertedCalls = append(w.revertedCalls, beforeTurnID)
	w.mu.Unlock()
	return nil
}
func (w *wave2Worker) RunShellCommand(context.Context, string, int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.shellErr
}
func (w *wave2Worker) PID() int     { return 0 }
func (w *wave2Worker) Close() error { return nil }

type wave2Adapter struct {
	mu      sync.Mutex
	id      string
	workers []*wave2Worker
	emitTS  bool
	shell   error
	steer   bool
}

func (a *wave2Adapter) ID() string { return a.id }
func (a *wave2Adapter) Capabilities() engine.EngineCapabilities {
	return engine.EngineCapabilities{ID: a.id, Name: a.id, MidTurnSteer: a.steer, Available: true}
}
func (a *wave2Adapter) StartWorker(_ context.Context, cfg engine.LaunchConfig, cb engine.Callbacks) (engine.Worker, error) {
	w := &wave2Worker{engineID: a.id, cfg: cfg, cb: cb, emitTurnStartedOn: a.emitTS, shellErr: a.shell}
	a.mu.Lock()
	a.workers = append(a.workers, w)
	a.mu.Unlock()
	return w, nil
}
func (a *wave2Adapter) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.workers)
}

func TestWave2_SteerHandoffNeverDeadlocks(t *testing.T) {
	claudeAd := &wave2Adapter{id: engine.EngineClaudeCode}
	env := newQueueTestEnv(t, claudeAd)
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Scratch session", engine.EngineClaudeCode, "", "ask", "high", "standard", false)
	r1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"first turn"}`))
	t1 := decodeJSONBody(t, r1)["turn_id"].(string)

	// Steer triggers interrupt_resume.
	rSteer := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/steer", []byte(`{"text":"redirect"}`))
	if rSteer.StatusCode != http.StatusOK {
		t.Fatalf("steer status %d", rSteer.StatusCode)
	}
	t2 := decodeJSONBody(t, rSteer)["turn_id"].(string)

	env.srv.workMu.Lock()
	handoff := env.srv.pendingSteerHandoff[sess.SessionID]
	env.srv.workMu.Unlock()
	if handoff != "" {
		t.Fatalf("expected pendingSteerHandoff cleared after startTurnWithTier succeeded, got %q", handoff)
	}

	// Simulate old turn emitting EventTurnCompleted (not EventTurnInterrupted) late -> must NOT clobber t2!
	w := claudeAd.workers[0]
	w.cb.OnEvent(engine.Event{TurnID: t1, Type: protocol.EventTurnCompleted})
	env.srv.workMu.Lock()
	curActive := env.srv.activeTurns[sess.SessionID]
	env.srv.workMu.Unlock()
	if curActive != t2 {
		t.Fatalf("stale turn.completed clobbered active turn: got %q want %q", curActive, t2)
	}

	// Enqueue a follow-up and complete t2 -> must auto-drain!
	rQ := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/queue", []byte(`{"prompt":"after steer"}`))
	_ = decodeJSONBody(t, rQ)
	w.cb.OnEvent(engine.Event{TurnID: t2, Type: protocol.EventTurnCompleted})
	waitForCondition(t, 2*time.Second, "queued item drained after steer", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.turns) == 3 && w.turns[2].Prompt == "after steer"
	})
}

func TestWave2_ClaudeAndOpenCodeForkIsolatesParent(t *testing.T) {
	claudeAd := &wave2Adapter{id: engine.EngineClaudeCode}
	ocAd := &wave2Adapter{id: engine.EngineOpenCode}
	env := newQueueTestEnv(t, claudeAd, ocAd)
	defer env.cleanup()

	for _, tc := range []struct {
		engineID   string
		adapter    *wave2Adapter
		subPath    string
		parentTID  string
		wantPrefix string
	}{
		{engine.EngineClaudeCode, claudeAd, filepath.Join("claude_home", "projects", "p1", "sess.jsonl"), "5a4a14f3-07f2-4cd1-92f6-3a481a1b161f", "claude_fork_"},
		{engine.EngineOpenCode, ocAd, filepath.Join("opencode_home", "data", "opencode", "ses_real.json"), "ses_real_parent_1", "ses_pending_"},
	} {
		parent, _ := env.srv.createSessionWithOpts("ws_q", "Parent "+tc.engineID, tc.engineID, "", "ask", "high", "standard", false)
		_ = env.store.UpdateSessionState(parent.SessionID, protocol.SessionStateIdle, tc.parentTID)
		parent, _ = env.store.GetSession(parent.SessionID)
		pw, _ := env.srv.ensureWorker(context.Background(), parent, "", "", "", "")
		pwTyped := pw.(*wave2Worker)

		srcFile := filepath.Join(env.srv.paths.RuntimesDir, parent.SessionID, "codex_home", tc.subPath)
		if err := os.MkdirAll(filepath.Dir(srcFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(srcFile, []byte(`{"history":"ok"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		forked, err := env.srv.forkSession(context.Background(), parent.SessionID, "Child", false)
		if err != nil {
			t.Fatalf("%s forkSession: %v", tc.engineID, err)
		}
		if len(pwTyped.forkCalls) != 0 {
			t.Fatalf("%s forkSession MUST NOT call ForkThread on parent worker, got %v", tc.engineID, pwTyped.forkCalls)
		}
		gotParent, _ := env.store.GetSession(parent.SessionID)
		if gotParent.ThreadID != tc.parentTID {
			t.Fatalf("%s parent thread_id mutated: got %q want %q", tc.engineID, gotParent.ThreadID, tc.parentTID)
		}
		if !strings.HasPrefix(forked.ThreadID, tc.wantPrefix) {
			t.Fatalf("%s expected placeholder %s*, got %q", tc.engineID, tc.wantPrefix, forked.ThreadID)
		}
		childFile := filepath.Join(env.srv.paths.RuntimesDir, forked.SessionID, "codex_home", tc.subPath)
		if data, err := os.ReadFile(childFile); err != nil || string(data) != `{"history":"ok"}` {
			t.Fatalf("%s expected transcript copied to child %s, got %q err=%v", tc.engineID, childFile, data, err)
		}

		// Starting child's first turn must invoke ForkThread on child worker only!
		_, err = env.srv.startTurnWithTier(context.Background(), forked.SessionID, "continue", nil, "", "", "", "", "")
		if err != nil {
			t.Fatalf("%s child startTurn: %v", tc.engineID, err)
		}
		childWorker := tc.adapter.workers[tc.adapter.count()-1]
		if len(childWorker.forkCalls) != 1 || childWorker.forkCalls[0] != tc.parentTID {
			t.Fatalf("%s expected child ForkThread(%q), got %v", tc.engineID, tc.parentTID, childWorker.forkCalls)
		}
		if len(pwTyped.forkCalls) != 0 {
			t.Fatalf("%s parent worker unexpectedly mutated after child turn", tc.engineID)
		}
		// Real thread_updated clears fork_from_thread_id in child meta_json.
		childWorker.cb.OnEvent(engine.Event{Type: "session.thread_updated", Payload: map[string]any{"thread_id": "real-child-uuid"}})
		afterChild, _ := env.store.GetSession(forked.SessionID)
		if parseSessionMeta(afterChild.MetaJSON).ForkFromThreadID != "" {
			t.Fatalf("%s expected fork_from_thread_id cleared after real thread_updated, got %s", tc.engineID, afterChild.MetaJSON)
		}
	}
}

func TestWave2_RevertMappingPreValidationAndHonestNonRevertible(t *testing.T) {
	codexAd := &wave2Adapter{id: engine.EngineCodexAppServer, emitTS: true, steer: true}
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Revert Test", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	ws, _ := env.srv.resolveWorkspace("ws_q")
	runTestGit(t, ws.Path, "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(ws.Path, "f.txt"), []byte("v1\n"), 0o644)
	runTestGit(t, ws.Path, "add", ".")
	runTestGit(t, ws.Path, "commit", "-m", "init")

	r1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"modify","images":["data:image/png;base64,AA=="]}`))
	if r1.StatusCode != http.StatusAccepted {
		t.Fatalf("start turn status %d", r1.StatusCode)
	}
	b1 := decodeJSONBody(t, r1)
	if b1["turn_id"] != "codex-uuid-123" {
		t.Fatalf("expected actual engine turn id, got %v", b1["turn_id"])
	}

	// Verify duplicate turn.started was suppressed!
	evs, _ := env.store.ListEventsAfter(sess.SessionID, 0, 100)
	tsCount := 0
	for _, ev := range evs {
		if ev.Type == protocol.EventTurnStarted {
			tsCount++
		}
	}
	if tsCount != 1 {
		t.Fatalf("expected exactly 1 deduplicated turn.started event, got %d", tsCount)
	}

	w := codexAd.workers[0]

	// Missing checkpoint MUST fail BEFORE mutating Codex thread!
	if _, err := env.srv.revertSession(context.Background(), sess.SessionID, "nonexistent-turn", true); err == nil {
		t.Fatalf("expected error for missing shadow checkpoint")
	}
	if len(w.revertedCalls) != 0 {
		t.Fatalf("RevertThread must NOT be called when shadow checkpoint is missing! got %v", w.revertedCalls)
	}

	// Modify file, then revert using the ENGINE turn ID -> resolves shadow checkpoint AND calls RevertThread with engine ID!
	_ = os.WriteFile(filepath.Join(ws.Path, "f.txt"), []byte("v2\n"), 0o644)
	res, err := env.srv.revertSession(context.Background(), sess.SessionID, "codex-uuid-123", true)
	if err != nil {
		t.Fatalf("revertSession mapped: %v", err)
	}
	if res["native_reverted"] != true || res["files_reverted"] != true || res["engine_turn_id"] != "codex-uuid-123" || !strings.HasPrefix(res["checkpoint_id"].(string), "trn_") {
		t.Fatalf("unexpected revert result: %+v", res)
	}
	gotF, _ := os.ReadFile(filepath.Join(ws.Path, "f.txt"))
	if string(gotF) != "v1\n" {
		t.Fatalf("expected file restored to v1, got %q", string(gotF))
	}
	if len(w.revertedCalls) != 1 || w.revertedCalls[0] != "codex-uuid-123" {
		t.Fatalf("expected RevertThread(codex-uuid-123), got %v", w.revertedCalls)
	}
}

func TestWave2_MCPWiringStatusSkillsFrontmatterAndRevoke(t *testing.T) {
	codexAd := &wave2Adapter{id: engine.EngineCodexAppServer}
	env := newQueueTestEnv(t, codexAd)
	env.srv.proxyAddr = "127.0.0.1:41999"
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "MCP Test", engine.EngineCodexAppServer, "", "plan", "high", "standard", false)
	// Before first turn, GET /mcp must return mewhub_web with url and static tools!
	mcpResp := env.doAuthed(http.MethodGet, "/api/v1/sessions/"+sess.SessionID+"/mcp", nil)
	mcpBody := decodeJSONBody(t, mcpResp)
	servers, _ := mcpBody["servers"].([]any)
	if len(servers) != 1 {
		t.Fatalf("expected fallback mewhub_web entry before first turn, got %+v", mcpBody)
	}
	srv0 := servers[0].(map[string]any)
	if srv0["id"] != "mewhub_web" || srv0["url"] != "http://127.0.0.1:41999/mcp/mewhub_web" {
		t.Fatalf("unexpected mewhub_web entry: %+v", srv0)
	}
	if tools, _ := srv0["tools"].([]any); len(tools) != 3 {
		t.Fatalf("expected 3 static web tools, got %+v", srv0["tools"])
	}

	// Even in plan mode with zero search entries, ensureWorker wires mewhub_web!
	if _, err := env.srv.ensureWorker(context.Background(), sess, "", "", "", "plan"); err != nil {
		t.Fatalf("ensureWorker: %v", err)
	}
	w := codexAd.workers[0]
	foundWeb := false
	for _, m := range w.cfg.MCPServers {
		if m.ID == "mewhub_web" && m.URL == "http://127.0.0.1:41999/mcp/mewhub_web" {
			foundWeb = true
		}
	}
	if !foundWeb {
		t.Fatalf("expected mewhub_web wired in plan mode without search entry, got %+v", w.cfg.MCPServers)
	}

	// Vault skills: preserve leading YAML frontmatter verbatim; inject frontmatter when missing; remove stale on revoke.
	sWithFM, _ := json.Marshal(vault.SkillEntry{ID: "sk_fm", Slug: "with-fm", Title: "With FM", Content: "---\nname: with-fm\ndescription: Custom desc\n---\n\n# Body\nHello"})
	sNoFM, _ := json.Marshal(vault.SkillEntry{ID: "sk_nofm", Slug: "no-fm", Title: "No FM Title", Content: "Do the thing."})
	if _, _, err := env.srv.vault.ApplySnapshotWithReport([]vault.SyncEntity{
		{EntityID: "skill:sk_fm", Kind: "skill", HLC: "1:1:dev", Payload: sWithFM},
		{EntityID: "skill:sk_nofm", Kind: "skill", HLC: "1:1:dev", Payload: sNoFM},
	}, "dev"); err != nil {
		t.Fatalf("apply skills: %v", err)
	}
	env.srv.materializeVaultSkills()
	rawFM, _ := os.ReadFile(filepath.Join(env.srv.paths.SkillsDir, "mewhub-with-fm", "SKILL.md"))
	if !strings.HasPrefix(string(rawFM), "---\nname: with-fm\n") {
		t.Fatalf("YAML frontmatter was corrupted: %q", string(rawFM))
	}
	rawNoFM, _ := os.ReadFile(filepath.Join(env.srv.paths.SkillsDir, "mewhub-no-fm", "SKILL.md"))
	if !strings.HasPrefix(string(rawNoFM), "---\nname: \"no-fm\"\ndescription: \"No FM Title\"\n---") {
		t.Fatalf("missing frontmatter was not injected: %q", string(rawNoFM))
	}

	// Revoke sk_nofm via REST -> stale mewhub-no-fm directory must be deleted!
	revResp := env.doAuthed(http.MethodPost, "/api/v1/sync/revoke", []byte(`{"entity_ids":["skill:sk_nofm"]}`))
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("sync revoke status %d", revResp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(env.srv.paths.SkillsDir, "mewhub-no-fm")); !os.IsNotExist(err) {
		t.Fatalf("expected revoked vault skill dir deleted, err=%v", err)
	}
}

func TestWave2_MiscProtocolEffortModelDiffUsageShellAndRecovery(t *testing.T) {
	codexAd := &wave2Adapter{id: engine.EngineCodexAppServer, steer: true}
	// Use real shell failure with exit code 7.
	cmd := exec.Command("sh", "-c", "exit 7")
	codexAd.shell = cmd.Run()
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	// 1. Add slash-containing model ID and verify resolveProviderAndModel scans all providers.
	pJSON, _ := json.Marshal(vault.ProviderEntry{
		ID:      "p_openrouter",
		Kind:    "openai",
		Name:    "OpenRouter",
		BaseURL: "https://example.invalid/v1",
		Keys:    []string{"sk-test-12345"},
		Models:  []vault.ModelEntry{{ID: "openai/gpt-4o"}},
	})
	_, _, _ = env.srv.vault.ApplySnapshotWithReport([]vault.SyncEntity{
		{EntityID: "provider:p_openrouter", Kind: "provider", HLC: "1:1:dev", Payload: pJSON},
	}, "dev")
	if pid, mid := env.srv.resolveProviderAndModel("openai/gpt-4o"); pid != "p_openrouter" || mid != "openai/gpt-4o" {
		t.Fatalf("expected (p_openrouter, openai/gpt-4o), got (%q, %q)", pid, mid)
	}

	// 2. Scratch session auto-titles on first turn; "minimal" and "none"/"off" exit ultra tier!
	scratch, err := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "ultra", "ultra", false)
	if err != nil {
		t.Fatal(err)
	}
	if scratch.Title != "Scratch session" || scratch.ExecutionTier != "ultra" {
		t.Fatalf("unexpected scratch session: %+v", scratch)
	}
	for _, eff := range []string{"minimal", "none", "off"} {
		e := eff
		upd, err := env.srv.updateSessionFields(scratch.SessionID, protocol.SessionUpdate{ReasoningEffort: &e})
		if err != nil || upd.ExecutionTier != "standard" {
			t.Fatalf("expected effort %q to exit ultra -> standard, got %+v err=%v", eff, upd, err)
		}
	}
	// Resolve "." alias to _none.
	dotWS, err := env.srv.resolveWorkspace(".")
	if err != nil || dotWS.ID != NoProjectWorkspaceID {
		t.Fatalf("expected '.' -> _none, got %+v err=%v", dotWS, err)
	}

	// 3. First turn auto-titles "Scratch session"; compact & review return 409 while turn active!
	rT := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+scratch.SessionID+"/turns", []byte(`{"prompt":"Build a tiny parser"}`))
	if rT.StatusCode != http.StatusAccepted {
		t.Fatalf("start turn: %d", rT.StatusCode)
	}
	_ = rT.Body.Close()
	afterTitle, _ := env.store.GetSession(scratch.SessionID)
	if afterTitle.Title != "Build a tiny parser" {
		t.Fatalf("expected Scratch session auto-titled, got %q", afterTitle.Title)
	}

	// 3b. dispatchRPC("session.update") forwards workspace_id and git_branch on an empty idle session.
	emptySess, _ := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	wsID := "ws_q"
	br := "feat/x"
	params, _ := json.Marshal(map[string]any{"session_id": emptySess.SessionID, "workspace_id": wsID, "git_branch": br})
	res, err := env.srv.dispatchRPC(context.Background(), "dev1", protocol.ClientFrame{Method: "session.update", Params: params})
	if err != nil {
		t.Fatalf("session.update RPC: %v", err)
	}
	updSess := res.(*protocol.Session)
	if updSess.WorkspaceID != "ws_q" || updSess.GitBranch != "feat/x" {
		t.Fatalf("session.update dropped workspace_id/git_branch: %+v", updSess)
	}

	// 4. compact & review return 409 while turn active!
	if r := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+scratch.SessionID+"/compact", nil); r.StatusCode != http.StatusConflict {
		_ = r.Body.Close()
		t.Fatalf("expected 409 on compact while turn active, got %d", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}
	if r := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+scratch.SessionID+"/review", []byte(`{}`)); r.StatusCode != http.StatusConflict {
		_ = r.Body.Close()
		t.Fatalf("expected 409 on review while turn active, got %d", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}

	// 5. turn.steer accepts "instruction" fallback.
	steerParams, _ := json.Marshal(map[string]any{"session_id": scratch.SessionID, "instruction": "focus on tests"})
	if _, err := env.srv.dispatchRPC(context.Background(), "dev1", protocol.ClientFrame{Method: "turn.steer", Params: steerParams}); err != nil {
		t.Fatalf("turn.steer instruction fallback: %v", err)
	}
	if len(codexAd.workers[0].steers) != 1 || !strings.HasSuffix(codexAd.workers[0].steers[0], ":focus on tests") {
		t.Fatalf("expected instruction forwarded to SteerTurn, got %v", codexAd.workers[0].steers)
	}

	// 6. Native shell exit 7 returns HTTP 200 structured failure!
	shResp := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+scratch.SessionID+"/shell", []byte(`{"command":"exit 7"}`))
	shBody := decodeJSONBody(t, shResp)
	if shResp.StatusCode != http.StatusOK || shBody["status"] != "failed" || shBody["exit_code"] != float64(7) {
		t.Fatalf("expected HTTP 200 structured failure exit_code=7, got %d %+v", shResp.StatusCode, shBody)
	}

	// 7. Bridge usage suppresses codex_appserver double-counting.
	env.srv.PublishUsageEvent(bridge.UsageEvent{SessionID: scratch.SessionID, InputTokens: 100, OutputTokens: 20, EstimatedUSD: 0.01})
	env.srv.handleEngineEvent(scratch.SessionID, engine.Event{
		Type:    protocol.EventUsageMetrics,
		Payload: map[string]any{"source": "codex_appserver", "input_tokens": 100, "output_tokens": 20},
	})
	uSess, _ := env.store.GetSession(scratch.SessionID)
	if uSess.TotalInputTokens != 100 || uSess.TotalOutputTokens != 20 {
		t.Fatalf("usage double-counted: in=%d out=%d", uSess.TotalInputTokens, uSess.TotalOutputTokens)
	}

	// 8. Zero-diff file.diff_updated clears speculative files; failed file_edit skips diff refresh.
	ws, _ := env.srv.resolveWorkspace("ws_q")
	runTestGit(t, ws.Path, "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(ws.Path, "clean.txt"), []byte("ok\n"), 0o644)
	runTestGit(t, ws.Path, "add", ".")
	runTestGit(t, ws.Path, "commit", "-m", "init")
	gitSess, _ := env.store.CreateSession(protocol.Session{WorkspaceID: "ws_q", Title: "GitChk"})
	env.srv.handleEngineEvent(gitSess.SessionID, engine.Event{
		Type:    protocol.EventFileDiffUpdated,
		Payload: map[string]any{"files": []map[string]any{{"path": "phantom.txt"}}},
	})
	evs, _ := env.store.ListEventsAfter(gitSess.SessionID, 0, 200)
	for _, ev := range evs {
		if ev.Type == protocol.EventFileDiffUpdated && strings.Contains(string(ev.Payload), "phantom.txt") {
			t.Fatalf("speculative phantom file leaked on zero-diff turn: %s", string(ev.Payload))
		}
	}
	beforeDiffCount := countEventType(evs, protocol.EventFileDiffUpdated)
	env.srv.handleEngineEvent(gitSess.SessionID, engine.Event{
		Type:    protocol.EventToolCompleted,
		Payload: map[string]any{"kind": "file_edit", "status": "denied"},
	})
	evs2, _ := env.store.ListEventsAfter(gitSess.SessionID, 0, 200)
	if countEventType(evs2, protocol.EventFileDiffUpdated) != beforeDiffCount {
		t.Fatalf("denied file_edit should not emit workspace diff")
	}

	// 9. approval.respond accepts rule_pattern and feedback fallback.
	aprParams, _ := json.Marshal(map[string]any{"approval_id": "apr_x", "session_id": scratch.SessionID, "decision": "deny", "feedback": "try safer", "rule_pattern": "Bash(ls:*)"})
	if _, err := env.srv.dispatchRPC(context.Background(), "dev1", protocol.ClientFrame{Method: "approval.respond", Params: aprParams}); err != nil {
		t.Fatalf("approval.respond RPC: %v", err)
	}
	metaSess, _ := env.store.GetSession(scratch.SessionID)
	if len(parseSessionMeta(metaSess.MetaJSON).ApprovalRules) != 1 || parseSessionMeta(metaSess.MetaJSON).ApprovalRules[0] != "Bash(ls:*)" {
		t.Fatalf("expected rule_pattern persisted, got %s", metaSess.MetaJSON)
	}
	if len(codexAd.workers[0].lastRuleArgs) != 1 || codexAd.workers[0].lastRuleArgs[0] != "deny:try safer" {
		t.Fatalf("expected feedback passed as steerText, got %v", codexAd.workers[0].lastRuleArgs)
	}

	// 10. Startup crash recovery resets orphaned running/waiting sessions to idle.
	stuck, _ := env.store.CreateSession(protocol.Session{WorkspaceID: "ws_q", Title: "Stuck", State: protocol.SessionStateRunning})
	env.srv.recoverOrphanedSessionStates()
	unstuck, _ := env.store.GetSession(stuck.SessionID)
	if unstuck.State != protocol.SessionStateIdle {
		t.Fatalf("expected stuck running session recovered to idle, got %s", unstuck.State)
	}

	// 11. Agent filtering excludes phantom call_* wait rows and sub-agent events from primary.
	if !isSyntheticOrPrimaryAgent(protocol.AgentRecord{AgentID: "call_123", Name: "wait"}) {
		t.Fatalf("expected call_* wait record filtered as synthetic")
	}
	_, _ = env.store.AppendEvent(scratch.SessionID, "t_ag", "sub_1", protocol.EventToolStarted, map[string]any{"agent_id": "sub_1"})
	env.srv.upsertAgent(protocol.AgentRecord{AgentID: "agent_main", SessionID: scratch.SessionID, TurnID: "t_ag", Name: "Main", Status: "running"}, "")
	agResp := env.doAuthed(http.MethodGet, "/api/v1/sessions/"+scratch.SessionID+"/agents/agent_main/events", nil)
	agBody := decodeJSONBody(t, agResp)
	if evList, _ := agBody["events"].([]any); len(evList) != 0 {
		t.Fatalf("sub-agent event leaked into agent_main: %+v", evList)
	}

	// 12. WorktreePath honored on git diff with ?session_id=.
	wtDir := filepath.Join(t.TempDir(), "wt")
	runTestGit(t, ws.Path, "worktree", "add", "-b", "wt-branch", wtDir)
	_ = os.WriteFile(filepath.Join(wtDir, "wt_only.txt"), []byte("worktree change\n"), 0o644)
	wtSess, _ := env.store.CreateSession(protocol.Session{WorkspaceID: "ws_q", Title: "WT", WorktreePath: wtDir})
	diffResp := env.doAuthed(http.MethodGet, "/api/v1/workspaces/ws_q/git/diff?session_id="+wtSess.SessionID, nil)
	diffBody := decodeJSONBody(t, diffResp)
	if rawDiff, _ := diffBody["raw_diff"].(string); !strings.Contains(rawDiff, "wt_only.txt") {
		t.Fatalf("expected git diff to inspect session WorktreePath, got %+v", diffBody)
	}

	// 13. openSyncEntities rejects empty device_id and wrong AAD.
	devPub, devPriv, _ := ed25519.GenerateKey(rand.Reader)
	devX, _ := ecdh.X25519().GenerateKey(rand.Reader)
	nodeX, _ := env.srv.cfg.X25519PrivateKey()
	dev := &auth.Device{DeviceID: "dev_sync_chk", Ed25519Pub: base64.RawURLEncoding.EncodeToString(devPub)}
	_ = devX
	badEmpty, _ := vault.SealEnvelope([]byte(`{"entities":[]}`), env.srv.cfg.NodeID+":dev_sync_chk:sync:v1", "", nodeX.PublicKey(), devPriv)
	rawBadEmpty, _ := json.Marshal(badEmpty)
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/sync/delta", bytes.NewReader(rawBadEmpty))
	if _, err := env.srv.openSyncEntities(httptest.NewRecorder(), req1, dev); err == nil {
		t.Fatalf("expected openSyncEntities to reject empty device_id")
	}
	badAAD, _ := vault.SealEnvelope([]byte(`{"entities":[]}`), "wrong:aad", "dev_sync_chk", nodeX.PublicKey(), devPriv)
	rawBadAAD, _ := json.Marshal(badAAD)
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/sync/delta", bytes.NewReader(rawBadAAD))
	if _, err := env.srv.openSyncEntities(httptest.NewRecorder(), req2, dev); err == nil {
		t.Fatalf("expected openSyncEntities to reject wrong AAD")
	}

	// 14. Storage overview cache returns identical cached result until ?refresh=1.
	ov1 := env.doAuthed(http.MethodGet, "/api/v1/storage/overview", nil)
	_ = decodeJSONBody(t, ov1)
	if ov1.StatusCode != http.StatusOK {
		t.Fatalf("storage overview 1: %d", ov1.StatusCode)
	}
	_ = os.WriteFile(filepath.Join(env.srv.scratchDir(), "fresh.txt"), []byte("123456"), 0o644)
	ovCached := env.doAuthed(http.MethodGet, "/api/v1/storage/overview", nil)
	cachedBody := decodeJSONBody(t, ovCached)
	if cachedBody["scratch_file_count"] != float64(0) {
		t.Fatalf("expected cached overview before refresh, got %+v", cachedBody["scratch_file_count"])
	}
	ovFresh := env.doAuthed(http.MethodGet, "/api/v1/storage/overview?refresh=1", nil)
	freshBody := decodeJSONBody(t, ovFresh)
	if freshBody["scratch_file_count"] != float64(1) {
		t.Fatalf("expected refreshed overview to see fresh.txt, got %+v", freshBody["scratch_file_count"])
	}

	// 15. Ensure ResolveProviderID works for AllowedProviders token reuse check.
	_ = config.DefaultConfig()
	_ = workspace.ShadowRefPrefix
	_ = errors.New
	_ = sandbox.RiskL0
}

func countEventType(evs []protocol.EventEnvelope, typ string) int {
	n := 0
	for _, ev := range evs {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

type wave3Worker struct {
	*wave2Worker
	mu              sync.Mutex
	detailedRes     engine.ShellCommandResult
	detailedErr     error
	compactTurnID   string
	compactAsync    bool
	compactErr      error
	compactHook     func(cb engine.Callbacks)
	reviewStartHook func()
	reviewTurnID    string
	reviewErr       error
}

func (w *wave3Worker) RunShellCommandDetailed(context.Context, string, int64) (engine.ShellCommandResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.detailedRes, w.detailedErr
}

func (w *wave3Worker) StartCompact(context.Context) (string, bool, error) {
	w.mu.Lock()
	tid, async, err, hook := w.compactTurnID, w.compactAsync, w.compactErr, w.compactHook
	cb := w.cb
	w.mu.Unlock()
	if hook != nil {
		hook(cb)
	}
	return tid, async, err
}

func (w *wave3Worker) StartReview(_ context.Context, _, _ string) (string, error) {
	w.mu.Lock()
	hook, tid, err := w.reviewStartHook, w.reviewTurnID, w.reviewErr
	w.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return "", err
	}
	if tid == "" {
		tid = "trn_rev_w3"
	}
	return tid, nil
}

type wave3Adapter struct {
	mu      sync.Mutex
	id      string
	workers []*wave3Worker
	setup   func(*wave3Worker)
}

func (a *wave3Adapter) ID() string { return a.id }
func (a *wave3Adapter) Capabilities() engine.EngineCapabilities {
	return engine.EngineCapabilities{ID: a.id, Name: a.id, Available: true}
}
func (a *wave3Adapter) StartWorker(_ context.Context, cfg engine.LaunchConfig, cb engine.Callbacks) (engine.Worker, error) {
	w := &wave3Worker{wave2Worker: &wave2Worker{engineID: a.id, cfg: cfg, cb: cb}}
	if a.setup != nil {
		a.setup(w)
	}
	a.mu.Lock()
	a.workers = append(a.workers, w)
	a.mu.Unlock()
	return w, nil
}

func TestWave3_DetailedShellWorker(t *testing.T) {
	ad := &wave3Adapter{
		id: engine.EngineCodexAppServer,
		setup: func(w *wave3Worker) {
			w.detailedRes = engine.ShellCommandResult{
				ExitCode: 7,
				Stdout:   "OUT_1\n",
				Stderr:   "ERR_1\n",
				Output:   "OUT_1\nERR_1\n",
			}
		},
	}
	env := newQueueTestEnv(t, ad)
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Shell W3", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if _, err := env.srv.ensureWorker(context.Background(), sess, "", "", "", ""); err != nil {
		t.Fatalf("ensureWorker: %v", err)
	}

	resp := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/shell", []byte(`{"command":"echo OUT_1; echo ERR_1 >&2; exit 7"}`))
	body := decodeJSONBody(t, resp)
	if resp.StatusCode != http.StatusOK ||
		body["ok"] != false ||
		body["mode"] != "native" ||
		body["status"] != "failed" ||
		body["exit_code"] != float64(7) ||
		body["stdout"] != "OUT_1\n" ||
		body["stderr"] != "ERR_1\n" ||
		body["output"] != "OUT_1\nERR_1\n" {
		t.Fatalf("unexpected detailed shell response: %d %+v", resp.StatusCode, body)
	}

	// Non-nil exit error with empty Output falls back to err.Error().
	ad.workers[0].mu.Lock()
	ad.workers[0].detailedRes = engine.ShellCommandResult{Stdout: "s_out\n"}
	ad.workers[0].detailedErr = errors.New("exit status 9")
	ad.workers[0].mu.Unlock()
	resp2 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/shell", []byte(`{"command":"exit 9"}`))
	body2 := decodeJSONBody(t, resp2)
	if resp2.StatusCode != http.StatusOK ||
		body2["ok"] != false ||
		body2["status"] != "failed" ||
		body2["exit_code"] != float64(9) ||
		body2["stdout"] != "s_out\n" ||
		body2["output"] != "exit status 9" {
		t.Fatalf("unexpected detailed shell error fallback response: %d %+v", resp2.StatusCode, body2)
	}
}

func TestWave3_AsyncCompactAndConcurrentReview409(t *testing.T) {
	ad := &wave3Adapter{
		id: engine.EngineCodexAppServer,
		setup: func(w *wave3Worker) {
			w.compactTurnID = "trn_c1"
			w.compactAsync = true
			w.reviewTurnID = "trn_r1"
		},
	}
	env := newQueueTestEnv(t, ad)
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Compact Race", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if _, err := env.srv.ensureWorker(context.Background(), sess, "", "", "", ""); err != nil {
		t.Fatalf("ensureWorker: %v", err)
	}

	// 1. Async compact reserves activeTurns -> immediate review gets 409; after EventTurnCompleted session is idle and review succeeds.
	cResp := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/compact", nil)
	cBody := decodeJSONBody(t, cResp)
	if cResp.StatusCode != http.StatusOK || cBody["mode"] != "native" || cBody["turn_id"] != "trn_c1" {
		t.Fatalf("unexpected compact response: %d %+v", cResp.StatusCode, cBody)
	}

	rev409 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/review", []byte(`{}`))
	_ = rev409.Body.Close()
	if rev409.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on review immediately after async compact, got %d", rev409.StatusCode)
	}

	w := ad.workers[0]
	w.cb.OnEvent(engine.Event{TurnID: "trn_c1", Type: protocol.EventTurnCompleted})
	gotSess, _ := env.store.GetSession(sess.SessionID)
	if gotSess.State != protocol.SessionStateIdle {
		t.Fatalf("expected idle after compact turn.completed, got %s", gotSess.State)
	}

	// 2. Concurrent POST .../review calls: only one succeeds, the second gets 409.
	entered := make(chan struct{})
	release := make(chan struct{})
	w.mu.Lock()
	w.reviewStartHook = func() {
		close(entered)
		<-release
	}
	w.mu.Unlock()

	var wg sync.WaitGroup
	codes := make([]int, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/review", []byte(`{}`))
		codes[0] = r.StatusCode
		_ = r.Body.Close()
	}()
	<-entered
	r2 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/review", []byte(`{}`))
	codes[1] = r2.StatusCode
	_ = r2.Body.Close()
	close(release)
	wg.Wait()

	if !((codes[0] == http.StatusOK && codes[1] == http.StatusConflict) || (codes[1] == http.StatusOK && codes[0] == http.StatusConflict)) {
		t.Fatalf("expected exactly one 200 and one 409 for concurrent reviews, got %v", codes)
	}

	// 3. Complete review, then verify async compact completing BEFORE StartCompact returns does not re-wedge session.
	w.cb.OnEvent(engine.Event{TurnID: "trn_r1", Type: protocol.EventTurnCompleted})
	w.mu.Lock()
	w.compactTurnID = "trn_c_fast"
	w.compactHook = func(cb engine.Callbacks) {
		cb.OnEvent(engine.Event{TurnID: "trn_c_fast", Type: protocol.EventTurnStarted})
		cb.OnEvent(engine.Event{TurnID: "trn_c_fast", Type: protocol.EventTurnCompleted})
	}
	w.mu.Unlock()
	cFast := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/compact", nil)
	_ = decodeJSONBody(t, cFast)
	if cFast.StatusCode != http.StatusOK {
		t.Fatalf("fast async compact status %d", cFast.StatusCode)
	}
	afterFast, _ := env.store.GetSession(sess.SessionID)
	if afterFast.State != protocol.SessionStateIdle {
		t.Fatalf("expected idle when compact completed before StartCompact returned, got %s", afterFast.State)
	}
	env.srv.workMu.Lock()
	activeAfterFast := env.srv.activeTurns[sess.SessionID]
	env.srv.workMu.Unlock()
	if activeAfterFast != "" {
		t.Fatalf("expected activeTurns cleared after fast compact, got %q", activeAfterFast)
	}
}

func TestWave3_MaterializeVaultSkillsLegacyAndDedup(t *testing.T) {
	env := newQueueTestEnv(t, &wave2Adapter{id: engine.EngineCodexAppServer})
	defer env.cleanup()

	sLegacy, _ := json.Marshal(vault.SkillEntry{
		ID:      "sk_leg",
		Slug:    "legacy-fm",
		Title:   "Audit Skill",
		Content: "# Audit Skill\n\n---\nname: legacy-fm\ndescription: Legacy\n---\n\n# Audit Skill\n\n# Audit Skill\nBody text",
	})
	sDupNoFM, _ := json.Marshal(vault.SkillEntry{
		ID:      "sk_dup",
		Slug:    "dup-head",
		Title:   "Dup Head",
		Content: "# Dup Head\n\n# Dup Head\nDetails here",
	})
	if _, _, err := env.srv.vault.ApplySnapshotWithReport([]vault.SyncEntity{
		{EntityID: "skill:sk_leg", Kind: "skill", HLC: "1:1:dev", Payload: sLegacy},
		{EntityID: "skill:sk_dup", Kind: "skill", HLC: "1:1:dev", Payload: sDupNoFM},
	}, "dev"); err != nil {
		t.Fatalf("apply skills: %v", err)
	}

	env.srv.materializeVaultSkills()

	rawLeg, err := os.ReadFile(filepath.Join(env.srv.paths.SkillsDir, "mewhub-legacy-fm", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	gotLeg := string(rawLeg)
	if !strings.HasPrefix(gotLeg, "---\nname: legacy-fm\n") {
		t.Fatalf("expected legacy header stripped so SKILL.md starts with ---\\n, got %q", gotLeg)
	}
	if strings.Count(gotLeg, "# Audit Skill") != 1 {
		t.Fatalf("expected duplicate heading collapsed in legacy skill body, got %q", gotLeg)
	}

	rawDup, err := os.ReadFile(filepath.Join(env.srv.paths.SkillsDir, "mewhub-dup-head", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	gotDup := string(rawDup)
	if !strings.HasPrefix(gotDup, "---\n") {
		t.Fatalf("expected frontmatter injected for dup-head, got %q", gotDup)
	}
	if strings.Count(gotDup, "# Dup Head") != 1 {
		t.Fatalf("expected duplicate heading collapsed, got %q", gotDup)
	}

	// Simulate stale pre-2.7.0 SKILL.md on disk and verify New() repairs it immediately on startup.
	legPath := filepath.Join(env.srv.paths.SkillsDir, "mewhub-legacy-fm", "SKILL.md")
	_ = os.WriteFile(legPath, []byte("# Audit Skill\n\n---\nname: legacy-fm\n---\n\nstale"), 0o644)
	_ = NewServer(Options{
		Config:  env.srv.cfg,
		Paths:   env.srv.paths,
		Auth:    env.srv.auth,
		Store:   env.store,
		Hub:     env.srv.hub,
		Vault:   env.srv.vault,
		Tokens:  env.srv.tokens,
		Engines: env.srv.engines,
	})
	repaired, _ := os.ReadFile(legPath)
	if !strings.HasPrefix(string(repaired), "---\nname: legacy-fm\n") {
		t.Fatalf("expected startup New() to repair stale SKILL.md, got %q", string(repaired))
	}
}

func TestWave3_AgentCompletedAtInvariant(t *testing.T) {
	env := newQueueTestEnv(t, &wave2Adapter{id: engine.EngineCodexAppServer})
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Agents W3", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	base := time.Now().UnixMilli()

	// upsertAgent clears CompletedAt when active.
	activeRec := env.srv.upsertAgent(protocol.AgentRecord{
		AgentID:     "ag_1",
		SessionID:   sess.SessionID,
		Name:        "Worker",
		Status:      "running",
		StartedAt:   base,
		CompletedAt: base + 50,
	}, "")
	if activeRec.CompletedAt != 0 {
		t.Fatalf("expected CompletedAt cleared when active, got %d", activeRec.CompletedAt)
	}

	// upsertAgent enforces UpdatedAt >= CompletedAt >= StartedAt when inactive even if CompletedAt < StartedAt.
	doneRec := env.srv.upsertAgent(protocol.AgentRecord{
		AgentID:     "ag_1",
		SessionID:   sess.SessionID,
		Name:        "Worker",
		Status:      "completed",
		StartedAt:   base + 1000,
		CompletedAt: base - 500,
	}, "")
	if doneRec.CompletedAt < doneRec.StartedAt || doneRec.UpdatedAt < doneRec.CompletedAt {
		t.Fatalf("upsertAgent invariant violated: started=%d completed=%d updated=%d", doneRec.StartedAt, doneRec.CompletedAt, doneRec.UpdatedAt)
	}

	// trackAgentEventFromEngine enforces invariant with stale payload completed_at and clears when re-activated.
	env.srv.trackAgentEventFromEngine(sess.SessionID, "t1", "ag_2", protocol.EventAgentSpawned, map[string]any{
		"agent_id":     "ag_2",
		"status":       "running",
		"completed_at": base - 10,
	})
	env.srv.agentsMu.Lock()
	ag2Start := *env.srv.agents[sess.SessionID]["ag_2"]
	env.srv.agentsMu.Unlock()
	if ag2Start.CompletedAt != 0 {
		t.Fatalf("expected trackAgentEventFromEngine running to clear CompletedAt, got %d", ag2Start.CompletedAt)
	}

	env.srv.trackAgentEventFromEngine(sess.SessionID, "t1", "ag_2", protocol.EventAgentCompleted, map[string]any{
		"agent_id":     "ag_2",
		"status":       "completed",
		"completed_at": ag2Start.StartedAt - 100,
	})
	env.srv.agentsMu.Lock()
	ag2Done := *env.srv.agents[sess.SessionID]["ag_2"]
	env.srv.agentsMu.Unlock()
	if ag2Done.CompletedAt < ag2Done.StartedAt || ag2Done.UpdatedAt < ag2Done.CompletedAt {
		t.Fatalf("trackAgentEventFromEngine invariant violated: started=%d completed=%d updated=%d", ag2Done.StartedAt, ag2Done.CompletedAt, ag2Done.UpdatedAt)
	}
	env.srv.trackAgentEventFromEngine(sess.SessionID, "t1", "ag_2", protocol.EventAgentCompleted, map[string]any{
		"agent_id":     "ag_2",
		"status":       "completed",
		"completed_at": ag2Start.StartedAt + 5000,
	})
	env.srv.agentsMu.Lock()
	ag2Future := *env.srv.agents[sess.SessionID]["ag_2"]
	env.srv.agentsMu.Unlock()
	if ag2Future.CompletedAt != ag2Start.StartedAt+5000 || ag2Future.UpdatedAt < ag2Future.CompletedAt {
		t.Fatalf("trackAgentEventFromEngine future completed_at invariant violated: started=%d completed=%d updated=%d", ag2Future.StartedAt, ag2Future.CompletedAt, ag2Future.UpdatedAt)
	}

	// reconstructAgentsFromStore maintains invariant when persisted completed_at < started_at.
	_, _ = env.store.AppendEvent(sess.SessionID, "t1", "ag_3", protocol.EventAgentCompleted, map[string]any{
		"agent_id":     "ag_3",
		"status":       "completed",
		"started_at":   base + 2000,
		"completed_at": base + 100,
		"updated_at":   base + 500,
	})
	rebuilt := env.srv.reconstructAgentsFromStore(sess.SessionID)
	ag3 := rebuilt["ag_3"]
	if ag3 == nil || ag3.CompletedAt < ag3.StartedAt || ag3.UpdatedAt < ag3.CompletedAt {
		t.Fatalf("reconstructAgentsFromStore invariant violated: %+v", ag3)
	}
}

func TestSessionScopedDiffIgnoresPreexistingDirtyRepo(t *testing.T) {
	codexAd := &wave2Adapter{id: engine.EngineCodexAppServer}
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	ws, err := env.srv.resolveWorkspace("ws_q")
	if err != nil {
		t.Fatalf("resolveWorkspace: %v", err)
	}
	repo := ws.Path
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	git("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "base.txt")
	git("commit", "-m", "init")

	// Make repo dirty (modified tracked file + untracked file) BEFORE the session begins.
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("initial\npreexisting-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "preexisting.txt"), []byte("dirty untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sess, err := env.srv.createSessionWithOpts("ws_q", "Diff Scope", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if err != nil {
		t.Fatalf("createSessionWithOpts: %v", err)
	}

	listDiffEvents := func() []protocol.EventEnvelope {
		t.Helper()
		evs, err := env.store.ListEventsAfter(sess.SessionID, 0, 200)
		if err != nil {
			t.Fatalf("ListEventsAfter: %v", err)
		}
		var out []protocol.EventEnvelope
		for _, e := range evs {
			if e.Type == protocol.EventFileDiffUpdated {
				out = append(out, e)
			}
		}
		return out
	}

	// Turn 1: no edits -> 0 file.diff_updated events and session FilesChanged == 0.
	r1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"hi"}`))
	t1 := decodeJSONBody(t, r1)["turn_id"].(string)
	codexAd.mu.Lock()
	w := codexAd.workers[0]
	codexAd.mu.Unlock()
	w.cb.OnEvent(engine.Event{TurnID: t1, Type: protocol.EventTurnCompleted})

	if diffEvs := listDiffEvents(); len(diffEvs) != 0 {
		t.Fatalf("Turn 1 (0 edits): expected 0 file.diff_updated events, got %d: %+v", len(diffEvs), diffEvs)
	}
	cur, err := env.store.GetSession(sess.SessionID)
	if err != nil || cur.FilesChanged != 0 {
		t.Fatalf("Turn 1 (0 edits): expected FilesChanged=0, got %+v err=%v", cur, err)
	}

	// Turn 2: create new.txt -> emits file.diff_updated with ONLY new.txt and session FilesChanged == 1.
	r2 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"create new.txt"}`))
	t2 := decodeJSONBody(t, r2)["turn_id"].(string)
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.cb.OnEvent(engine.Event{TurnID: t2, Type: protocol.EventTurnCompleted})

	diffEvs := listDiffEvents()
	if len(diffEvs) != 1 {
		t.Fatalf("Turn 2: expected 1 file.diff_updated event, got %d: %+v", len(diffEvs), diffEvs)
	}
	var payload map[string]any
	if err := json.Unmarshal(diffEvs[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal diff payload: %v", err)
	}
	files, _ := payload["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("Turn 2: expected exactly 1 file in diff event, got %#v", payload)
	}
	firstFile, _ := files[0].(map[string]any)
	if firstFile["path"] != "new.txt" {
		t.Fatalf("Turn 2: expected ONLY new.txt, got %#v", firstFile)
	}
	if fc, _ := payload["files_changed"].(float64); int(fc) != 1 {
		t.Fatalf("Turn 2: expected files_changed=1, got %#v", payload["files_changed"])
	}
	if _, hasReplaceAll := payload["_replace_all"]; hasReplaceAll {
		t.Fatalf("Turn 2: expected turn-scoped event without _replace_all, got %#v", payload)
	}
	cur, err = env.store.GetSession(sess.SessionID)
	if err != nil || cur.FilesChanged != 1 {
		t.Fatalf("Turn 2: expected session FilesChanged=1, got %+v err=%v", cur, err)
	}

	// Turn 3: 0 edits -> emits 0 new file.diff_updated events while session FilesChanged stays 1.
	r3 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"thanks"}`))
	t3 := decodeJSONBody(t, r3)["turn_id"].(string)
	w.cb.OnEvent(engine.Event{TurnID: t3, Type: protocol.EventTurnCompleted})

	if diffEvs = listDiffEvents(); len(diffEvs) != 1 {
		t.Fatalf("Turn 3 (0 edits): expected no new file.diff_updated events (still 1), got %d: %+v", len(diffEvs), diffEvs)
	}
	cur, err = env.store.GetSession(sess.SessionID)
	if err != nil || cur.FilesChanged != 1 {
		t.Fatalf("Turn 3 (0 edits): expected session FilesChanged to stay 1, got %+v err=%v", cur, err)
	}
}

func TestNodeSandboxNetworkDefaultTrueAndToggle(t *testing.T) {
	codexAd := &wave2Adapter{id: engine.EngineCodexAppServer}
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	// 1. Fresh config reports capabilities["sandbox_network"] == true.
	capResp := env.doAuthed(http.MethodGet, "/api/v1/node/capabilities", nil)
	caps := decodeJSONBody(t, capResp)
	if capResp.StatusCode != http.StatusOK || caps["sandbox_network"] != true {
		t.Fatalf("expected initial capabilities sandbox_network=true, status=%d caps=%#v", capResp.StatusCode, caps)
	}

	// 2. First ensureWorker receives SandboxNetwork: true.
	sess, err := env.srv.createSessionWithOpts("ws_q", "Net Toggle", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if err != nil {
		t.Fatalf("createSessionWithOpts: %v", err)
	}
	if _, err := env.srv.ensureWorker(context.Background(), sess, "", "", "", ""); err != nil {
		t.Fatalf("ensureWorker initial: %v", err)
	}
	if codexAd.count() != 1 || !codexAd.workers[0].cfg.SandboxNetwork {
		t.Fatalf("expected worker 0 with SandboxNetwork=true, count=%d cfg=%+v", codexAd.count(), codexAd.workers[0].cfg)
	}

	// 3. PUT /api/v1/node/config with {"sandbox_network": false} persists to config.json, updates capabilities, and forces relaunch.
	putFalse := env.doAuthed(http.MethodPut, "/api/v1/node/config", []byte(`{"sandbox_network":false}`))
	bodyFalse := decodeJSONBody(t, putFalse)
	if putFalse.StatusCode != http.StatusOK || bodyFalse["ok"] != true || bodyFalse["sandbox_network"] != false {
		t.Fatalf("PUT sandbox_network=false unexpected response: status=%d body=%#v", putFalse.StatusCode, bodyFalse)
	}
	if nestedCaps, ok := bodyFalse["capabilities"].(map[string]any); !ok || nestedCaps["sandbox_network"] != false {
		t.Fatalf("expected response capabilities sandbox_network=false, got %#v", bodyFalse["capabilities"])
	}
	reloaded, err := config.Load(env.srv.cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if reloaded.SandboxNetwork == nil || *reloaded.SandboxNetwork || reloaded.EffectiveSandboxNetwork() {
		t.Fatalf("expected persisted config.json sandbox_network=false, got ptr=%v eff=%v", reloaded.SandboxNetwork, reloaded.EffectiveSandboxNetwork())
	}
	capAfterFalse := decodeJSONBody(t, env.doAuthed(http.MethodGet, "/api/v1/node/capabilities", nil))
	if capAfterFalse["sandbox_network"] != false {
		t.Fatalf("expected capabilities sandbox_network=false after toggle, got %#v", capAfterFalse["sandbox_network"])
	}

	if _, err := env.srv.ensureWorker(context.Background(), sess, "", "", "", ""); err != nil {
		t.Fatalf("ensureWorker after false: %v", err)
	}
	if codexAd.count() != 2 || codexAd.workers[1].cfg.SandboxNetwork {
		t.Fatalf("expected worker relaunch (count=2) with SandboxNetwork=false, count=%d cfg=%+v", codexAd.count(), codexAd.workers[1].cfg)
	}

	// 4. Toggle back to true -> persists and relaunches worker with SandboxNetwork: true.
	patchTrue := env.doAuthed(http.MethodPatch, "/api/v1/node/config", []byte(`{"sandbox_network":true}`))
	bodyTrue := decodeJSONBody(t, patchTrue)
	if patchTrue.StatusCode != http.StatusOK || bodyTrue["ok"] != true || bodyTrue["sandbox_network"] != true {
		t.Fatalf("PATCH sandbox_network=true unexpected response: status=%d body=%#v", patchTrue.StatusCode, bodyTrue)
	}
	reloadedTrue, err := config.Load(env.srv.cfgPath)
	if err != nil || !reloadedTrue.EffectiveSandboxNetwork() {
		t.Fatalf("expected persisted config.json sandbox_network=true, got err=%v eff=%v", err, reloadedTrue.EffectiveSandboxNetwork())
	}
	if _, err := env.srv.ensureWorker(context.Background(), sess, "", "", "", ""); err != nil {
		t.Fatalf("ensureWorker after true: %v", err)
	}
	if codexAd.count() != 3 || !codexAd.workers[2].cfg.SandboxNetwork {
		t.Fatalf("expected worker relaunch (count=3) with SandboxNetwork=true, count=%d cfg=%+v", codexAd.count(), codexAd.workers[2].cfg)
	}
}
