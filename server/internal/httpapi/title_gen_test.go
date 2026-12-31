package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/bridge"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/vault"
)

func TestAutoTitleGreetingAndSanitization(t *testing.T) {
	if got := autoTitleFromPrompt("<context>secret</context>\n# Fix Login Bug\n- [ ] Add unit test"); got != "Fix Login Bug Add unit test" {
		t.Fatalf("autoTitleFromPrompt = %q", got)
	}
	if got := autoTitleFromPrompt("```go\nfunc main() {}\n```"); got != "func main() {}" {
		t.Fatalf("autoTitleFromPrompt fence = %q", got)
	}
	if got := autoTitleFromPrompt("<file>foo.go</file>"); got != "foo.go" {
		t.Fatalf("autoTitleFromPrompt xml-only = %q", got)
	}
	if !isTrivialGreetingText("hi!") || !isTrivialGreetingText("你好？") || !isTrivialGreetingText("  Testing... ") {
		t.Fatalf("expected greetings to match")
	}
	if isTrivialGreetingText("help me fix sqlite wal lock bug") {
		t.Fatalf("expected real prompt not to match greeting")
	}

	if got := sanitizeGeneratedTitle("<think>hmm</think>\nTitle: \"Fix SQLite WAL Lock.\""); got != "Fix SQLite WAL Lock" {
		t.Fatalf("sanitizeGeneratedTitle = %q", got)
	}
	if got := sanitizeGeneratedTitle("「排查数据库连接池超时与重试策略导致的阻塞问题」"); len([]rune(got)) > 22 {
		t.Fatalf("expected CJK capped to <=22 runes, got %q (%d)", got, len([]rune(got)))
	}
	if got := sanitizeGeneratedTitle("New session - 2026-12-30"); got != "" {
		t.Fatalf("expected generic engine title rejected, got %q", got)
	}
}

func TestLegacyRebindUserTitleSourceAndUsageSuppression(t *testing.T) {
	env := newQueueTestEnv(t, &wave2Adapter{id: engine.EngineMock})
	defer env.cleanup()

	// Legacy seq=1 state_changed-only empty session rebinds cleanly without 409.
	sess, err := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineMock, "", "ask", "high", "standard", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AppendEvent(sess.SessionID, "", "", protocol.EventSessionStateChanged, map[string]any{"state": protocol.SessionStateIdle}); err != nil {
		t.Fatal(err)
	}
	wsID := "ws_q"
	rebound, err := env.srv.updateSessionFields(sess.SessionID, protocol.SessionUpdate{WorkspaceID: &wsID})
	if err != nil {
		t.Fatalf("expected legacy seq=1 empty session to rebind, got err=%v", err)
	}
	if rebound.WorkspaceID != "ws_q" || rebound.TitleSource != "" {
		t.Fatalf("unexpected rebound session: %+v", rebound)
	}

	// Recording an approval rule then renaming preserves approval_rules and sets title_source="user".
	env.srv.recordSessionApprovalRule(sess.SessionID, "Bash(go:*)")
	custom := "My Custom Title"
	renamed, err := env.srv.updateSessionFields(sess.SessionID, protocol.SessionUpdate{Title: &custom})
	if err != nil {
		t.Fatal(err)
	}
	meta := parseSessionMeta(renamed.MetaJSON)
	if renamed.TitleSource != "user" || meta.TitleSource != "user" || len(meta.ApprovalRules) != 1 {
		t.Fatalf("expected title_source=user and preserved approval_rules, got %+v meta=%+v", renamed, meta)
	}

	// Engine title update must NOT overwrite user-renamed title.
	env.srv.applyEngineTitleUpdate(sess.SessionID, "Engine Suggested Title")
	afterEngine, _ := env.store.GetSession(sess.SessionID)
	if afterEngine.Title != "My Custom Title" || afterEngine.TitleSource != "user" {
		t.Fatalf("engine title overwrote user title: %+v", afterEngine)
	}

	// createSessionWithOpts with explicit non-placeholder title sets title_source="user".
	userCreated, err := env.srv.createSessionWithOpts("ws_q", "Release Planning", engine.EngineMock, "", "ask", "high", "standard", false)
	if err != nil {
		t.Fatal(err)
	}
	if userCreated.TitleSource != "user" {
		t.Fatalf("expected user-created title_source=user, got %q", userCreated.TitleSource)
	}

	// Non-empty session still rejects workspace rebind.
	if _, err := env.store.AppendEvent(sess.SessionID, "trn_1", "", protocol.EventTurnStarted, map[string]any{"prompt": "hi"}); err != nil {
		t.Fatal(err)
	}
	noneWS := NoProjectWorkspaceID
	if _, err := env.srv.updateSessionFields(sess.SessionID, protocol.SessionUpdate{WorkspaceID: &noneWS}); err != ErrSessionNotRebindable {
		t.Fatalf("expected ErrSessionNotRebindable for session with history, got %v", err)
	}

	// PublishUsageEvent skips _title_ sessions completely.
	env.srv.PublishUsageEvent(bridge.UsageEvent{
		SessionID:    "_title_ses_abc",
		InputTokens:  100,
		OutputTokens: 20,
	})
	if _, err := env.store.GetSession("_title_ses_abc"); err != protocol.ErrSessionNotFound {
		t.Fatalf("expected _title_ usage ignored, got err=%v", err)
	}
	var evCount int
	_ = env.store.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE session_id LIKE '_title_%'`).Scan(&evCount)
	if evCount != 0 {
		t.Fatalf("expected 0 events for _title_ usage, got %d", evCount)
	}
}

func TestAITitleGenerationLifecycleAndBackfill(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var replyMode string
	var authHeaders []string

	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/p/p1/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mode := replyMode
		mu.Unlock()
		n := calls.Add(1)
		title := fmt.Sprintf("Generated Title %d", n)
		switch mode {
		case "greeting":
			title = "Quick Greeting"
		case "upgrade":
			title = "Debug SQLite WAL Lock"
		case "backfill":
			title = "Fix Login Timeout"
		case "json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "<think>plan</think>\"" + title + ".\""}},
				},
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"`+title+`"}}]}`)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer mockProxy.Close()

	env := newQueueTestEnv(t, &wave2Adapter{id: engine.EngineMock})
	defer env.cleanup()

	// Seed a vault provider with a key and model, and point server proxyAddr at mockProxy.
	v, err := vault.NewStore(t.TempDir(), vault.ModeRAMOnly)
	if err != nil {
		t.Fatalf("vault.NewStore: %v", err)
	}
	if _, err := v.ApplySnapshotReplace([]vault.SyncEntity{
		{
			EntityID: "provider:p1",
			Kind:     "provider",
			HLC:      "100:1:dev1",
			Payload: mustRawJSON(vault.ProviderEntry{
				ID:      "p1",
				Name:    "Test",
				BaseURL: mockProxy.URL + "/v1",
				Keys:    []string{"sk-fake-test-key-123456"},
				Models:  []vault.ModelEntry{{ID: "m1", DisplayName: "Model 1"}},
			}),
		},
	}); err != nil {
		t.Fatalf("seed vault: %v", err)
	}
	env.srv.vault = v
	env.srv.tokens = vault.NewTokenManager()
	env.srv.proxyAddr = strings.TrimPrefix(mockProxy.URL, "http://")

	sess, err := env.srv.createSessionWithOpts("ws_q", "", engine.EngineMock, "p1/m1", "ask", "high", "standard", false)
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1: greeting "hi" -> generates "Quick Greeting", TitleSource="ai", TitleTurnCount=1.
	mu.Lock()
	replyMode = "greeting"
	mu.Unlock()
	if _, err := env.srv.startTurnReserved(context.Background(), "trn_1", sess.SessionID, "hi", nil, "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	env.srv.handleEngineEvent(sess.SessionID, engine.Event{TurnID: "trn_1", Type: protocol.EventTurnCompleted})
	waitForTitle(t, env.store, sess.SessionID, func(s *protocol.Session) bool {
		return s.Title == "Quick Greeting" && s.TitleSource == "ai"
	})
	if parseSessionMeta(mustGetSession(t, env.store, sess.SessionID).MetaJSON).TitleTurnCount != 1 {
		t.Fatalf("expected TitleTurnCount=1 after greeting turn")
	}

	// Turn 2: substantive prompt -> upgrades greeting title, TitleTurnCount=2.
	mu.Lock()
	replyMode = "upgrade"
	mu.Unlock()
	if _, err := env.srv.startTurnReserved(context.Background(), "trn_2", sess.SessionID, "Debug SQLite WAL lock error", nil, "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	env.srv.handleEngineEvent(sess.SessionID, engine.Event{TurnID: "trn_2", Type: protocol.EventTurnCompleted})
	waitForTitle(t, env.store, sess.SessionID, func(s *protocol.Session) bool {
		return s.Title == "Debug SQLite WAL Lock" && parseSessionMeta(s.MetaJSON).TitleTurnCount == 2
	})

	// Turn 3: does NOT re-call AI title generation once TitleTurnCount >= 2.
	callsBefore := calls.Load()
	env.srv.handleEngineEvent(sess.SessionID, engine.Event{TurnID: "trn_3", Type: protocol.EventTurnCompleted})
	time.Sleep(80 * time.Millisecond)
	if calls.Load() != callsBefore {
		t.Fatalf("expected Turn 3 not to trigger title generation, before=%d after=%d", callsBefore, calls.Load())
	}

	// Ephemeral _title_ token must be revoked after completion.
	mu.Lock()
	hdr := authHeaders[0]
	mu.Unlock()
	tok := strings.TrimPrefix(hdr, "Bearer ")
	if _, ok := env.srv.tokens.Validate(tok); ok {
		t.Fatalf("expected ephemeral _title_ token to be revoked after request")
	}

	// Backfill picks up legacy HasHistory==true session with TitleSource=="" and greeting title.
	legacy, _ := env.store.CreateSession(protocol.Session{WorkspaceID: "ws_q", Title: "hi", EngineID: engine.EngineMock})
	_, _ = env.store.AppendEvent(legacy.SessionID, "trn_leg", "", protocol.EventTurnStarted, map[string]any{"prompt": "hi"})
	_, _ = env.store.AppendEvent(legacy.SessionID, "trn_leg", "", protocol.EventMessageCompleted, map[string]any{"text": "Fixed the login timeout by raising read deadline."})
	mu.Lock()
	replyMode = "backfill"
	mu.Unlock()
	env.srv.maybeBackfillMissingTitles()
	waitForTitle(t, env.store, legacy.SessionID, func(s *protocol.Session) bool {
		return s.Title == "Fix Login Timeout" && s.TitleSource == "ai"
	})

	// JSON response with <think> wrapper parses cleanly.
	jsonLegacy, _ := env.store.CreateSession(protocol.Session{WorkspaceID: "ws_q", Title: "Scratch session", EngineID: engine.EngineMock})
	_, _ = env.store.AppendEvent(jsonLegacy.SessionID, "trn_j", "", protocol.EventTurnStarted, map[string]any{"prompt": "Summarize architecture"})
	mu.Lock()
	replyMode = "json"
	mu.Unlock()
	env.srv.maybeBackfillMissingTitles()
	waitForTitle(t, env.store, jsonLegacy.SessionID, func(s *protocol.Session) bool {
		return strings.HasPrefix(s.Title, "Generated Title ") && s.TitleSource == "ai"
	})

	// createSessionWithOpts opportunistically prunes stale empty sessions (excluding active workers).
	stalePrune, _ := env.store.CreateSession(protocol.Session{WorkspaceID: NoProjectWorkspaceID, Title: "Scratch session", EngineID: engine.EngineMock})
	staleActive, _ := env.store.CreateSession(protocol.Session{WorkspaceID: NoProjectWorkspaceID, Title: "Scratch session", EngineID: engine.EngineMock})
	oldTS := time.Now().Add(-5 * time.Minute).UnixMilli()
	_, _ = env.store.DB().Exec(`UPDATE sessions SET updated_at = ? WHERE session_id IN (?, ?)`, oldTS, stalePrune.SessionID, staleActive.SessionID)
	env.srv.workMu.Lock()
	env.srv.workers[staleActive.SessionID] = nil
	env.srv.workMu.Unlock()
	_, _ = env.srv.createSessionWithOpts("ws_q", "", engine.EngineMock, "", "ask", "high", "standard", false)
	if _, err := env.store.GetSession(stalePrune.SessionID); err != protocol.ErrSessionNotFound {
		t.Fatalf("expected stale empty session pruned on create, err=%v", err)
	}
	if _, err := env.store.GetSession(staleActive.SessionID); err != nil {
		t.Fatalf("expected active worker empty session preserved, err=%v", err)
	}
	env.srv.workMu.Lock()
	delete(env.srv.workers, staleActive.SessionID)
	env.srv.workMu.Unlock()
}

func mustRawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func mustGetSession(t *testing.T, st *protocol.Store, sid string) *protocol.Session {
	t.Helper()
	s, err := st.GetSession(sid)
	if err != nil {
		t.Fatalf("GetSession %s: %v", sid, err)
	}
	return s
}

func waitForTitle(t *testing.T, st *protocol.Store, sid string, match func(*protocol.Session) bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s, err := st.GetSession(sid); err == nil && match(s) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s, _ := st.GetSession(sid)
	t.Fatalf("timed out waiting for title condition on %s, last=%+v", sid, s)
}
