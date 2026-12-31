package protocol

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSessionHasHistoryTitleSourceAndPlaceholders(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{
		DBPath: filepath.Join(tmp, "mewhub.db"),
		NodeID: "ed25519:node1",
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Placeholder title matrix.
	for _, p := range []string{"", "   ", "Scratch session", "Work session in Demo", "Work session in No Project", "新对话", "New conversation", "新工作任务", "New work task"} {
		if !IsPlaceholderSessionTitle(p) {
			t.Fatalf("expected %q to be placeholder", p)
		}
	}
	for _, real := range []string{"Fix login bug", "日常问候", "hi"} {
		if IsPlaceholderSessionTitle(real) {
			t.Fatalf("expected %q not to be placeholder", real)
		}
	}

	// Fresh session: HasHistory == false, TitleSource extracted.
	fresh, err := st.CreateSession(Session{
		WorkspaceID: "_none",
		Title:       "Scratch session",
		MetaJSON:    `{"title_source":"user"}`,
	})
	if err != nil {
		t.Fatalf("CreateSession fresh: %v", err)
	}
	if fresh.HasHistory || fresh.TitleSource != "user" {
		t.Fatalf("unexpected fresh session fields: has_history=%v title_source=%q", fresh.HasHistory, fresh.TitleSource)
	}

	// Legacy seq=1 session.state_changed with empty turn_id remains HasHistory == false.
	legacy, err := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})
	if err != nil {
		t.Fatalf("CreateSession legacy: %v", err)
	}
	if _, err := st.AppendEvent(legacy.SessionID, "", "", EventSessionStateChanged, map[string]any{"state": SessionStateIdle}); err != nil {
		t.Fatalf("AppendEvent state_changed: %v", err)
	}
	gotLegacy, err := st.GetSession(legacy.SessionID)
	if err != nil {
		t.Fatalf("GetSession legacy: %v", err)
	}
	if gotLegacy.LastSeq != 1 || gotLegacy.HasHistory {
		t.Fatalf("expected legacy seq=1 state_changed-only session HasHistory=false, got last_seq=%d has_history=%v", gotLegacy.LastSeq, gotLegacy.HasHistory)
	}

	// Session with turn.started event becomes HasHistory == true.
	withTurn, err := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})
	if err != nil {
		t.Fatalf("CreateSession withTurn: %v", err)
	}
	if _, err := st.AppendEvent(withTurn.SessionID, "trn_1", "", EventTurnStarted, map[string]any{"prompt": "hello"}); err != nil {
		t.Fatalf("AppendEvent turn.started: %v", err)
	}
	gotTurn, err := st.GetSession(withTurn.SessionID)
	if err != nil || !gotTurn.HasHistory {
		t.Fatalf("expected HasHistory=true after turn.started, got %+v err=%v", gotTurn, err)
	}

	// Session with queued message becomes HasHistory == true.
	queued, err := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})
	if err != nil {
		t.Fatalf("CreateSession queued: %v", err)
	}
	if _, err := st.EnqueueMessage(QueuedMessage{SessionID: queued.SessionID, Prompt: "later"}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	gotQueued, err := st.GetSession(queued.SessionID)
	if err != nil || !gotQueued.HasHistory {
		t.Fatalf("expected HasHistory=true with queued item, got %+v err=%v", gotQueued, err)
	}

	// Session with running state becomes HasHistory == true.
	running, err := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session", State: SessionStateRunning})
	if err != nil {
		t.Fatalf("CreateSession running: %v", err)
	}
	if !running.HasHistory {
		t.Fatalf("expected CreateSession running HasHistory=true")
	}
}

func TestPruneStaleEmptySessions(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{
		DBPath: filepath.Join(tmp, "mewhub.db"),
		NodeID: "ed25519:node1",
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	backdate := func(sid string, age time.Duration) {
		t.Helper()
		ts := time.Now().Add(-age).UnixMilli()
		if _, err := st.DB().Exec(`UPDATE sessions SET updated_at = ? WHERE session_id = ?`, ts, sid); err != nil {
			t.Fatalf("backdate %s: %v", sid, err)
		}
	}

	// Should be pruned: old untouched empty & old legacy seq=1 state_changed-only.
	staleFresh, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})
	backdate(staleFresh.SessionID, 10*time.Minute)

	staleLegacy, _ := st.CreateSession(Session{WorkspaceID: "ws_1", Title: "Work session in Demo"})
	_, _ = st.AppendEvent(staleLegacy.SessionID, "", "", EventSessionStateChanged, map[string]any{"state": SessionStateIdle})
	backdate(staleLegacy.SessionID, 10*time.Minute)

	// Should be preserved:
	recentEmpty, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})

	pinnedEmpty, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session", Pinned: true})
	backdate(pinnedEmpty.SessionID, 10*time.Minute)

	userTitled, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session", MetaJSON: `{"title_source":"user"}`})
	backdate(userTitled.SessionID, 10*time.Minute)

	customTitle, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Keep me"})
	backdate(customTitle.SessionID, 10*time.Minute)

	forkedEmpty, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session", MetaJSON: `{"fork_from_thread_id":"thr_src"}`})
	backdate(forkedEmpty.SessionID, 10*time.Minute)

	excludedEmpty, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})
	backdate(excludedEmpty.SessionID, 10*time.Minute)

	withHistory, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session"})
	_, _ = st.AppendEvent(withHistory.SessionID, "trn_1", "", EventTurnStarted, map[string]any{"prompt": "hi"})
	backdate(withHistory.SessionID, 10*time.Minute)

	runningEmpty, _ := st.CreateSession(Session{WorkspaceID: "_none", Title: "Scratch session", State: SessionStateRunning})
	backdate(runningEmpty.SessionID, 10*time.Minute)

	deleted, err := st.PruneStaleEmptySessions(2*time.Minute, map[string]bool{excludedEmpty.SessionID: true})
	if err != nil {
		t.Fatalf("PruneStaleEmptySessions: %v", err)
	}
	if len(deleted) != 2 || !slices.Contains(deleted, staleFresh.SessionID) || !slices.Contains(deleted, staleLegacy.SessionID) {
		t.Fatalf("unexpected deleted IDs: %v", deleted)
	}

	// Orphan events for staleLegacy must be gone too.
	var evCount int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?`, staleLegacy.SessionID).Scan(&evCount); err != nil || evCount != 0 {
		t.Fatalf("expected 0 orphan events for staleLegacy, got %d err=%v", evCount, err)
	}

	// All protected sessions remain.
	for _, keep := range []string{recentEmpty.SessionID, pinnedEmpty.SessionID, userTitled.SessionID, customTitle.SessionID, forkedEmpty.SessionID, excludedEmpty.SessionID, withHistory.SessionID, runningEmpty.SessionID} {
		if _, err := st.GetSession(keep); err != nil {
			t.Fatalf("expected session %s to be kept, got err=%v", keep, err)
		}
	}
}
