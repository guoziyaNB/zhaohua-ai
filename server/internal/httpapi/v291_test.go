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

func TestV291UniversalAITitleAcrossEnginesAndGuards(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var replyMode string
	var replyTitle string

	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/p/p1/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		mu.Lock()
		mode := replyMode
		title := replyTitle
		mu.Unlock()
		if mode == "json" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "<think>draft</think>\"" + title + ".\""}},
				},
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"`+title+`"}}]}`)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer mockProxy.Close()

	env := newQueueTestEnv(
		t,
		&wave2Adapter{id: engine.EngineCodexAppServer},
		&wave2Adapter{id: engine.EngineClaudeCode},
		&wave2Adapter{id: engine.EngineOpenCode},
	)
	defer env.cleanup()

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
				Name:    "Fixture",
				BaseURL: mockProxy.URL + "/v1",
				Keys:    []string{"sk-fixture-v291-only"},
				Models:  []vault.ModelEntry{{ID: "m1", DisplayName: "Model 1"}},
			}),
		},
	}); err != nil {
		t.Fatalf("seed vault: %v", err)
	}
	env.srv.vault = v
	env.srv.tokens = vault.NewTokenManager()
	env.srv.proxyAddr = strings.TrimPrefix(mockProxy.URL, "http://")

	cases := []struct {
		engineID string
		mode     string
		prompt   string
		expected string
	}{
		{
			engineID: engine.EngineCodexAppServer,
			mode:     "sse",
			prompt:   "Write a Python quicksort helper",
			expected: "Python Quicksort Helper",
		},
		{
			engineID: engine.EngineClaudeCode,
			mode:     "json",
			prompt:   "Add TypeScript debounce utility",
			expected: "TypeScript Debounce Utility",
		},
		{
			engineID: engine.EngineOpenCode,
			mode:     "sse",
			prompt:   "Build Go token bucket limiter",
			expected: "Go Token Bucket Limiter",
		},
	}

	for i, tc := range cases {
		mu.Lock()
		replyMode = tc.mode
		replyTitle = tc.expected
		mu.Unlock()

		sess, err := env.srv.createSessionWithOpts("ws_q", "", tc.engineID, "p1/m1", "ask", "high", "standard", false)
		if err != nil {
			t.Fatalf("%s createSessionWithOpts: %v", tc.engineID, err)
		}
		if sess.HasHistory {
			t.Fatalf("%s expected new blank session HasHistory=false", tc.engineID)
		}

		turnID := fmt.Sprintf("trn_eng_%d", i)
		if _, err := env.srv.startTurnReserved(context.Background(), turnID, sess.SessionID, tc.prompt, nil, "", "", "", "", ""); err != nil {
			t.Fatalf("%s startTurnReserved: %v", tc.engineID, err)
		}
		env.srv.handleEngineEvent(sess.SessionID, engine.Event{TurnID: turnID, Type: protocol.EventTurnCompleted})
		waitForTitle(t, env.store, sess.SessionID, func(s *protocol.Session) bool {
			return s.Title == tc.expected && s.TitleSource == "ai" && s.HasHistory
		})
	}

	// Empty session ID and _title_* usage events must not pollute sessions or usage.metrics.
	env.srv.PublishUsageEvent(bridge.UsageEvent{SessionID: "", InputTokens: 50, OutputTokens: 10})
	env.srv.PublishUsageEvent(bridge.UsageEvent{SessionID: "_title_codex_check", InputTokens: 120, OutputTokens: 30})
	var usageCount int
	if err := env.store.DB().QueryRow(
		`SELECT COUNT(*) FROM events WHERE type = ? AND (session_id = '' OR session_id LIKE '_title_%')`,
		protocol.EventUsageMetrics,
	).Scan(&usageCount); err != nil {
		t.Fatalf("query usage events: %v", err)
	}
	if usageCount != 0 {
		t.Fatalf("expected 0 spurious usage.metrics rows, got %d", usageCount)
	}

	// Manual user rename sets title_source="user" and prevents AI title generation on turn.completed.
	manualSess, err := env.srv.createSessionWithOpts("ws_q", "", engine.EngineCodexAppServer, "p1/m1", "ask", "high", "standard", false)
	if err != nil {
		t.Fatal(err)
	}
	manualTitle := "Pinned Manual Title"
	renamed, err := env.srv.updateSessionFields(manualSess.SessionID, protocol.SessionUpdate{Title: &manualTitle})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.TitleSource != "user" {
		t.Fatalf("expected title_source=user after manual rename, got %q", renamed.TitleSource)
	}

	callsBefore := calls.Load()
	if _, err := env.srv.startTurnReserved(context.Background(), "trn_manual", manualSess.SessionID, "Reply OK", nil, "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	env.srv.handleEngineEvent(manualSess.SessionID, engine.Event{TurnID: "trn_manual", Type: protocol.EventTurnCompleted})
	time.Sleep(100 * time.Millisecond)

	if calls.Load() != callsBefore {
		t.Fatalf("expected 0 AI title calls for user-renamed session, before=%d after=%d", callsBefore, calls.Load())
	}
	afterManual := mustGetSession(t, env.store, manualSess.SessionID)
	if afterManual.Title != manualTitle || afterManual.TitleSource != "user" {
		t.Fatalf("manual title was modified: %+v", afterManual)
	}
}

func TestV291PruneStaleEmptySessionsAndLegacyRebindEndToEnd(t *testing.T) {
	env := newQueueTestEnv(t, &wave2Adapter{id: engine.EngineCodexAppServer})
	defer env.cleanup()

	// Legacy seq=1 session.state_changed-only empty session stays HasHistory=false and rebinds.
	legacyEmpty, err := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AppendEvent(legacyEmpty.SessionID, "", "", protocol.EventSessionStateChanged, map[string]any{"state": protocol.SessionStateIdle}); err != nil {
		t.Fatal(err)
	}
	gotLegacy := mustGetSession(t, env.store, legacyEmpty.SessionID)
	if gotLegacy.LastSeq != 1 || gotLegacy.HasHistory {
		t.Fatalf("expected last_seq=1 HasHistory=false, got last_seq=%d has_history=%v", gotLegacy.LastSeq, gotLegacy.HasHistory)
	}
	wsID := "ws_q"
	rebound, err := env.srv.updateSessionFields(legacyEmpty.SessionID, protocol.SessionUpdate{WorkspaceID: &wsID})
	if err != nil || rebound.WorkspaceID != "ws_q" {
		t.Fatalf("expected legacy empty rebind to succeed, got %+v err=%v", rebound, err)
	}

	// Protected sessions: fresh empty, pinned empty, user-titled empty, and HasHistory=true session.
	freshEmpty, _ := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	pinnedEmpty, _ := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "high", "standard", true)
	userTitledEmpty, _ := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "Keep Draft", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	realSess, _ := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if _, err := env.store.AppendEvent(realSess.SessionID, "trn_real", "", protocol.EventTurnStarted, map[string]any{"prompt": "hi"}); err != nil {
		t.Fatal(err)
	}

	oldTS := time.Now().Add(-10 * time.Minute).UnixMilli()
	_, _ = env.store.DB().Exec(
		`UPDATE sessions SET updated_at = ? WHERE session_id IN (?, ?, ?, ?)`,
		oldTS, legacyEmpty.SessionID, pinnedEmpty.SessionID, userTitledEmpty.SessionID, realSess.SessionID,
	)

	env.srv.pruneStaleEmptySessions(2 * time.Minute)

	if _, err := env.store.GetSession(legacyEmpty.SessionID); err != protocol.ErrSessionNotFound {
		t.Fatalf("expected stale legacy seq=1 empty session pruned, err=%v", err)
	}
	for _, keepID := range []string{freshEmpty.SessionID, pinnedEmpty.SessionID, userTitledEmpty.SessionID, realSess.SessionID} {
		if _, err := env.store.GetSession(keepID); err != nil {
			t.Fatalf("expected session %s preserved, err=%v", keepID, err)
		}
	}
}
