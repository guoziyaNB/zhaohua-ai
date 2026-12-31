package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestStoreWALBlobOffloadAndDedup(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{
		DBPath:       filepath.Join(tmp, "mewhub.db"),
		NodeID:       "ed25519:node1",
		BlobsDir:     filepath.Join(tmp, "blobs"),
		MaxBlobBytes: 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	sess, err := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Fix bug"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Small event stays inline.
	ev1, err := st.AppendEvent(sess.SessionID, "trn1", "itm1", EventTurnStarted, map[string]any{"prompt": "hi"})
	if err != nil || ev1.Seq != 1 {
		t.Fatalf("AppendEvent 1: ev=%+v err=%v", ev1, err)
	}

	// >256KB payload is automatically offloaded to blobs/.
	bigText := strings.Repeat("A", 300*1024)
	ev2, err := st.AppendEvent(sess.SessionID, "trn1", "itm2", EventToolCompleted, map[string]any{"output": bigText})
	if err != nil || ev2.Seq != 2 {
		t.Fatalf("AppendEvent 2: ev=%+v err=%v", ev2, err)
	}
	var stub map[string]any
	if err := json.Unmarshal(ev2.Payload, &stub); err != nil {
		t.Fatalf("unmarshal stub: %v", err)
	}
	ref, _ := stub["_blob_ref"].(string)
	if len(ref) != 64 {
		t.Fatalf("expected 64-hex _blob_ref, got %+v", stub)
	}
	blobData, err := st.ReadBlob(ref)
	if err != nil || !strings.Contains(string(blobData), bigText[:100]) {
		t.Fatalf("ReadBlob failed: len=%d err=%v", len(blobData), err)
	}

	// Client dedup stores and retrieves idempotent result.
	if err := st.RecordDedup("msg-uuidv7-1", map[string]any{"turn_id": "trn1"}); err != nil {
		t.Fatalf("RecordDedup: %v", err)
	}
	found, cached, err := st.CheckDedup("msg-uuidv7-1")
	if err != nil || !found || !strings.Contains(string(cached), "trn1") {
		t.Fatalf("CheckDedup: found=%v cached=%s err=%v", found, string(cached), err)
	}
}

func TestHubDeltaCoalescingReplayAndSnapshotReset(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{
		DBPath:   filepath.Join(tmp, "hub.db"),
		NodeID:   "ed25519:node1",
		BlobsDir: filepath.Join(tmp, "blobs"),
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	hub := NewHub(st, HubOptions{
		CoalesceWindow: 40 * time.Millisecond,
		CoalesceBytes:  4096,
		ReplayWindow:   5, // small window to test snapshot_reset
	})
	defer hub.Close()

	sess, _ := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Delta test"})

	// Publish 3 rapid small deltas -> should coalesce into 1 persisted event when non-delta arrives!
	_, _ = hub.Publish(sess.SessionID, "t1", "m1", EventMessageDelta, map[string]any{"delta": "Hel"})
	_, _ = hub.Publish(sess.SessionID, "t1", "m1", EventMessageDelta, map[string]any{"delta": "lo "})
	_, _ = hub.Publish(sess.SessionID, "t1", "m1", EventMessageDelta, map[string]any{"delta": "World"})
	// Non-delta forces immediate flush BEFORE persisting message.completed.
	_, err = hub.Publish(sess.SessionID, "t1", "m1", EventMessageCompleted, map[string]any{"text": "Hello World"})
	if err != nil {
		t.Fatalf("Publish completed: %v", err)
	}

	evs, err := st.ListEventsAfter(sess.SessionID, 0, 100)
	if err != nil {
		t.Fatalf("ListEventsAfter: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 events (1 coalesced delta + 1 completed), got %d", len(evs))
	}
	if evs[0].Type != EventMessageDelta || !strings.Contains(string(evs[0].Payload), "Hello World") {
		t.Fatalf("unexpected coalesced delta: %+v %s", evs[0], string(evs[0].Payload))
	}
	if evs[1].Type != EventMessageCompleted {
		t.Fatalf("expected EventMessageCompleted second, got %s", evs[1].Type)
	}

	// Exact catch-up replay from seq=1 returns only seq=2.
	sub1, err := hub.Subscribe(sess.SessionID, 1)
	if err != nil {
		t.Fatalf("Subscribe seq=1: %v", err)
	}
	defer sub1.Cancel()
	if sub1.SnapshotReset != nil || len(sub1.Replay) != 1 || sub1.Replay[0].Seq != 2 {
		t.Fatalf("expected exact replay of seq 2, got snap=%v replay=%d", sub1.SnapshotReset != nil, len(sub1.Replay))
	}

	// Exceed ReplayWindow=5 -> triggers session.snapshot_reset!
	for i := 0; i < 8; i++ {
		_, _ = hub.Publish(sess.SessionID, "t2", "", EventSystemNotice, map[string]any{"msg": "n"})
	}
	sub2, err := hub.Subscribe(sess.SessionID, 0)
	if err != nil {
		t.Fatalf("Subscribe overflow: %v", err)
	}
	defer sub2.Cancel()
	if sub2.SnapshotReset == nil || sub2.SnapshotReset.Type != EventSessionSnapshotReset {
		t.Fatalf("expected session.snapshot_reset on overflow, got %+v", sub2.SnapshotReset)
	}
}

func TestWSS_SSE_And_RPCFallback(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{DBPath: filepath.Join(tmp, "t.db"), NodeID: "ed25519:n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	hub := NewHub(st, HubOptions{})
	defer hub.Close()

	sess, _ := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Transport test"})
	_, _ = hub.Publish(sess.SessionID, "t1", "", EventTurnStarted, map[string]any{"prompt": "hello"})

	var calls atomic.Int32
	tr := NewTransport(hub, func(ctx context.Context, deviceID string, frame ClientFrame) (any, error) {
		n := calls.Add(1)
		return map[string]any{"echo_method": frame.Method, "call_num": n}, nil
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ws", func(w http.ResponseWriter, r *http.Request) { tr.ServeWS(w, r, "dev1") })
	mux.HandleFunc("/api/v1/events/sse", tr.ServeSSE)
	mux.HandleFunc("/api/v1/rpc", func(w http.ResponseWriter, r *http.Request) { tr.ServeRPC(w, r, "dev1") })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Test RPC idempotency with same client_msg_id.
	rpcBody := `{"id":"r1","client_msg_id":"dedup-1","method":"turn.start","params":{"text":"go"}}`
	for i := 0; i < 2; i++ {
		resp, err := http.Post(srv.URL+"/api/v1/rpc", "application/json", bytes.NewBufferString(rpcBody))
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("RPC %d failed: %v", i, err)
		}
		_ = resp.Body.Close()
	}
	if calls.Load() != 1 {
		t.Fatalf("expected idempotent RPC to invoke handler once, got %d", calls.Load())
	}

	// 2. Test WSS subscribe replay + live event + stream.ack.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer conn.CloseNow()

	_ = wsjson.Write(ctx, conn, map[string]any{
		"id":     "sub1",
		"method": "session.subscribe",
		"params": map[string]any{"session_id": sess.SessionID, "last_seq": 0},
	})

	var msg1 map[string]any
	if err := wsjson.Read(ctx, conn, &msg1); err != nil || msg1["type"] != "rpc.result" {
		t.Fatalf("expected subscribe rpc.result, got %+v err=%v", msg1, err)
	}
	var evReplay EventEnvelope
	if err := wsjson.Read(ctx, conn, &evReplay); err != nil || evReplay.Seq != 1 || evReplay.Type != EventTurnStarted {
		t.Fatalf("expected replayed seq 1, got %+v err=%v", evReplay, err)
	}

	// Publish live event seq=2 and read it over WSS.
	_, _ = hub.Publish(sess.SessionID, "t1", "", EventTurnCompleted, map[string]any{"ok": true})
	var evLive EventEnvelope
	if err := wsjson.Read(ctx, conn, &evLive); err != nil || evLive.Seq != 2 || evLive.Type != EventTurnCompleted {
		t.Fatalf("expected live seq 2, got %+v err=%v", evLive, err)
	}

	// Send stream.ack and verify Hub records it.
	_ = wsjson.Write(ctx, conn, map[string]any{
		"id":     "ack1",
		"method": "stream.ack",
		"params": map[string]any{"session_id": sess.SessionID, "seq": 2},
	})
	var ackResp map[string]any
	_ = wsjson.Read(ctx, conn, &ackResp)
	if !hub.IsAcked(sess.SessionID, 2) {
		t.Fatalf("expected Hub.IsAcked(seq=2) == true")
	}

	// 3. Test SSE fallback with Last-Event-ID: <sid>:1 -> must replay only seq=2.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/api/v1/events/sse?session_id="+sess.SessionID, nil)
	sseReq.Header.Set("Last-Event-ID", sess.SessionID+":1")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer sseResp.Body.Close()

	sc := bufio.NewScanner(sseResp.Body)
	var sawID, sawEvent string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "id: ") {
			sawID = strings.TrimPrefix(line, "id: ")
		}
		if strings.HasPrefix(line, "event: ") {
			sawEvent = strings.TrimPrefix(line, "event: ")
		}
		if strings.HasPrefix(line, "data: ") {
			break
		}
	}
	if sawID != sess.SessionID+":2" || sawEvent != EventTurnCompleted {
		t.Fatalf("SSE Last-Event-ID replay mismatch: id=%q event=%q", sawID, sawEvent)
	}
}

func TestLegacySchemaMigrationAndEnrichedSessionSync(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Simulate an older v2.0.0 sessions table missing all v2.1.0 columns.
	rawStore, err := OpenStore(StoreOptions{DBPath: dbPath, NodeID: "n1"})
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	_ = rawStore.Close()

	// Create a true minimal legacy DB file from scratch.
	legacyPath := filepath.Join(t.TempDir(), "v200.db")
	stTmp, err := OpenStore(StoreOptions{DBPath: legacyPath, NodeID: "n1"})
	if err != nil {
		t.Fatalf("open legacy tmp: %v", err)
	}
	_, _ = stTmp.DB().Exec(`DROP TABLE sessions;`)
	_, err = stTmp.DB().Exec(`CREATE TABLE sessions (
		session_id TEXT PRIMARY KEY,
		workspace_id TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		engine_id TEXT NOT NULL DEFAULT 'codex-appserver',
		thread_id TEXT NOT NULL DEFAULT '',
		state TEXT NOT NULL DEFAULT 'idle',
		model_ref TEXT NOT NULL DEFAULT '',
		approval_policy TEXT NOT NULL DEFAULT 'ask',
		worktree_path TEXT NOT NULL DEFAULT '',
		last_seq INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		archived INTEGER NOT NULL DEFAULT 0,
		meta_json TEXT NOT NULL DEFAULT '{}'
	);`)
	if err != nil {
		t.Fatalf("recreate legacy table: %v", err)
	}
	_, err = stTmp.DB().Exec(`INSERT INTO sessions (session_id, workspace_id, title, created_at, updated_at) VALUES ('ses_old', 'ws1', 'Old Session', 100, 100);`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	_ = stTmp.Close()

	// Re-open with v2.1.0 OpenStore twice to verify idempotent ALTER TABLE migration.
	for i := 0; i < 2; i++ {
		st, err := OpenStore(StoreOptions{DBPath: legacyPath, NodeID: "n1"})
		if err != nil {
			t.Fatalf("reopen %d failed: %v", i, err)
		}
		got, err := st.GetSession("ses_old")
		if err != nil {
			t.Fatalf("GetSession (pass %d): %v", i, err)
		}
		if i == 0 {
			if got.ReasoningEffort != "medium" || got.ExecutionTier != "standard" || got.Pinned {
				t.Fatalf("unexpected migrated defaults (pass 0): %+v", got)
			}
			pinned := true
			tier := "ultra"
			effort := "xhigh"
			_, err = st.UpdateSessionFields("ses_old", SessionUpdate{Pinned: &pinned, ExecutionTier: &tier, ReasoningEffort: &effort})
			if err != nil {
				t.Fatalf("UpdateSessionFields: %v", err)
			}
			_ = st.AddSessionUsage("ses_old", 100, 50, 0.25)
			_ = st.UpdateSessionDiffStats("ses_old", 3, 12, 4, "feat/v21")
			_ = st.UpdateSessionActiveAgents("ses_old", 2)
			_ = st.UpdateSessionLastPreview("ses_old", "Done scanning workspace")
		}
		if i == 1 {
			if !got.Pinned || got.ExecutionTier != "ultra" || got.ReasoningEffort != "xhigh" ||
				got.TotalInputTokens != 100 || got.TotalOutputTokens != 50 || got.EstimatedUSD != 0.25 ||
				got.FilesChanged != 3 || got.Additions != 12 || got.Deletions != 4 || got.GitBranch != "feat/v21" ||
				got.ActiveAgentCount != 2 || got.LastPreview != "Done scanning workspace" {
				t.Fatalf("enriched session fields did not persist: %+v", got)
			}
		}
		_ = st.Close()
	}
}

func TestCloudReadTrackingAndWorkspaceSessionQueries(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v23.db")
	st, err := OpenStore(StoreOptions{DBPath: dbPath, NodeID: "n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	sess, err := st.CreateSession(Session{
		WorkspaceID:   "ws_a",
		WorkspacePath: "/tmp/proj-a",
		Title:         "Unread Test",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.HasUnreadCompletion || sess.LastCompletedSeq != 0 || sess.LastReadSeq != 0 {
		t.Fatalf("expected clean initial read state, got %+v", sess)
	}

	ev1, _ := st.AppendEvent(sess.SessionID, "t1", "m1", EventTurnStarted, map[string]any{"prompt": "hi"})
	ev2, _ := st.AppendEvent(sess.SessionID, "t1", "m1", EventTurnCompleted, map[string]any{"ok": true})

	// While running, HasUnreadCompletion must remain false even if last_completed_seq > last_read_seq.
	_ = st.UpdateSessionState(sess.SessionID, SessionStateRunning, "")
	running, err := st.MarkSessionCompleted(sess.SessionID, ev2.Seq)
	if err != nil {
		t.Fatalf("MarkSessionCompleted: %v", err)
	}
	if running.HasUnreadCompletion {
		t.Fatalf("expected HasUnreadCompletion=false while running, got %+v", running)
	}
	// Transitioning to waiting_approval or draining also suppresses unread badge.
	_ = st.UpdateSessionState(sess.SessionID, SessionStateWaitingApproval, "")
	if wait, _ := st.GetSession(sess.SessionID); wait.HasUnreadCompletion {
		t.Fatalf("expected HasUnreadCompletion=false while waiting_approval")
	}
	_ = st.UpdateSessionState(sess.SessionID, SessionStateDraining, "")
	if drain, _ := st.GetSession(sess.SessionID); drain.HasUnreadCompletion {
		t.Fatalf("expected HasUnreadCompletion=false while draining")
	}
	// Once idle, HasUnreadCompletion becomes true.
	_ = st.UpdateSessionState(sess.SessionID, SessionStateIdle, "")
	idle, _ := st.GetSession(sess.SessionID)
	if !idle.HasUnreadCompletion || idle.LastCompletedSeq != ev2.Seq || idle.LastCompletedAt == 0 {
		t.Fatalf("expected HasUnreadCompletion=true at seq %d, got %+v", ev2.Seq, idle)
	}

	// MarkSessionRead monotonicity: Device A reads ev2.Seq; Device B sends stale ev1.Seq -> stays ev2.Seq.
	readA, err := st.MarkSessionRead(sess.SessionID, ev2.Seq)
	if err != nil {
		t.Fatalf("MarkSessionRead A: %v", err)
	}
	if readA.HasUnreadCompletion || readA.LastReadSeq != ev2.Seq || readA.LastReadAt == 0 {
		t.Fatalf("expected read cursor at %d with unread=false, got %+v", ev2.Seq, readA)
	}
	readB, err := st.MarkSessionRead(sess.SessionID, ev1.Seq)
	if err != nil {
		t.Fatalf("MarkSessionRead B: %v", err)
	}
	if readB.LastReadSeq != ev2.Seq || readB.LastReadAt < readA.LastReadAt {
		t.Fatalf("stale MarkSessionRead regressed cursor: before=%+v after=%+v", readA, readB)
	}

	// New completion without seq uses last_seq.
	ev3, _ := st.AppendEvent(sess.SessionID, "t2", "m2", EventTurnFailed, map[string]any{"error": "boom"})
	compFallback, _ := st.MarkSessionCompleted(sess.SessionID, 0)
	if compFallback.LastCompletedSeq != ev3.Seq || !compFallback.HasUnreadCompletion {
		t.Fatalf("expected fallback completed seq=%d unread=true, got %+v", ev3.Seq, compFallback)
	}

	// MarkSessionRead with seq<=0 advances to MAX(last_seq, last_completed_seq).
	readZero, _ := st.MarkSessionRead(sess.SessionID, 0)
	if readZero.LastReadSeq != ev3.Seq || readZero.HasUnreadCompletion {
		t.Fatalf("expected MarkSessionRead(0) to advance to %d, got %+v", ev3.Seq, readZero)
	}

	// UpdateSessionFields Archived=true/false toggles archived & state cleanly.
	archTrue := true
	archived, err := st.UpdateSessionFields(sess.SessionID, SessionUpdate{Archived: &archTrue})
	if err != nil || !archived.Archived || archived.State != SessionStateArchived {
		t.Fatalf("expected archived=true state=archived, got %+v err=%v", archived, err)
	}
	archFalse := false
	unarchived, err := st.UpdateSessionFields(sess.SessionID, SessionUpdate{Archived: &archFalse})
	if err != nil || unarchived.Archived || unarchived.State != SessionStateIdle {
		t.Fatalf("expected archived=false state=idle, got %+v err=%v", unarchived, err)
	}

	// ListSessionIDsByWorkspace matches by ID or non-empty path (and ignores empty path).
	other, _ := st.CreateSession(Session{WorkspaceID: "ws_other", WorkspacePath: "", Title: "NoPath"})
	byID, err := st.ListSessionIDsByWorkspace("ws_a", "")
	if err != nil || len(byID) != 1 || byID[0] != sess.SessionID {
		t.Fatalf("ListSessionIDsByWorkspace by id got %v err=%v", byID, err)
	}
	byPath, err := st.ListSessionIDsByWorkspace("ws_different", "/tmp/proj-a")
	if err != nil || len(byPath) != 1 || byPath[0] != sess.SessionID {
		t.Fatalf("ListSessionIDsByWorkspace by path got %v err=%v", byPath, err)
	}
	_ = other
}

func TestWorkspaceSessionMatchingAdoptAndScratchNormalization(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "projfix.db")
	st, err := OpenStore(StoreOptions{DBPath: dbPath, NodeID: "n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Seed diverse legacy sessions.
	sByID, _ := st.CreateSession(Session{WorkspaceID: "ws_1", WorkspaceName: "Old One", WorkspacePath: "/old/one", Title: "ByID"})
	sByOldPath, _ := st.CreateSession(Session{WorkspaceID: "ws_stale", WorkspaceName: "Stale", WorkspacePath: "/old/one", Title: "ByOldPath"})
	sOrphan, _ := st.CreateSession(Session{WorkspaceID: "ws_orphan", WorkspaceName: "Orphan", WorkspacePath: "/orphan/dir", Title: "Orphan"})
	sScratchDirty, _ := st.CreateSession(Session{WorkspaceID: "_none", WorkspaceName: "No Project", WorkspacePath: "/data/scratch", Title: "ScratchDirty"})
	sScratchByPath, _ := st.CreateSession(Session{WorkspaceID: "ws_legacy_scratch", WorkspaceName: "Scratch", WorkspacePath: "/data/scratch", Title: "ScratchByPath"})
	sOther, _ := st.CreateSession(Session{WorkspaceID: "ws_keep", WorkspaceName: "Keep", WorkspacePath: "/keep/dir", Title: "Keep"})

	// UpdateWorkspaceSessionsMatching updates both matching workspace_id and matching oldPath.
	if err := st.UpdateWorkspaceSessionsMatching("ws_1", "/old/one", "New One", "/new/one"); err != nil {
		t.Fatalf("UpdateWorkspaceSessionsMatching: %v", err)
	}
	for _, sid := range []string{sByID.SessionID, sByOldPath.SessionID} {
		got, _ := st.GetSession(sid)
		if got.WorkspaceID != "ws_1" || got.WorkspaceName != "New One" || got.WorkspacePath != "/new/one" {
			t.Fatalf("session %s not updated: %+v", sid, got)
		}
	}
	if keep, _ := st.GetSession(sOther.SessionID); keep.WorkspaceID != "ws_keep" || keep.WorkspacePath != "/keep/dir" {
		t.Fatalf("unrelated session modified: %+v", keep)
	}

	// Empty guards are safe no-ops.
	if err := st.UpdateWorkspaceSessionsMatching("", "", "Bad", "/bad"); err != nil {
		t.Fatalf("empty UpdateWorkspaceSessionsMatching err=%v", err)
	}
	if n, err := st.AdoptWorkspaceSessions("", "ws_1", "New One", "/new/one"); err != nil || n != 0 {
		t.Fatalf("empty AdoptWorkspaceSessions = (%d, %v)", n, err)
	}

	// AdoptWorkspaceSessions matches by workspace_id OR workspace_path and returns rows affected.
	nAdopted, err := st.AdoptWorkspaceSessions("/orphan/dir", "ws_adopted", "Adopted", "/adopted/dir")
	if err != nil || nAdopted != 1 {
		t.Fatalf("AdoptWorkspaceSessions = (%d, %v), want (1, nil)", nAdopted, err)
	}
	if got, _ := st.GetSession(sOrphan.SessionID); got.WorkspaceID != "ws_adopted" || got.WorkspaceName != "Adopted" || got.WorkspacePath != "/adopted/dir" {
		t.Fatalf("adopted session mismatch: %+v", got)
	}

	// NormalizeScratchSessions clears _none rows and rows pointing to scratch dirs (deduped, ignoring empties).
	nNorm, err := st.NormalizeScratchSessions([]string{"", "  ", "/data/scratch", "/data/scratch"})
	if err != nil || nNorm != 2 {
		t.Fatalf("NormalizeScratchSessions = (%d, %v), want (2, nil)", nNorm, err)
	}
	for _, sid := range []string{sScratchDirty.SessionID, sScratchByPath.SessionID} {
		got, _ := st.GetSession(sid)
		if got.WorkspaceID != "_none" || got.WorkspaceName != "" || got.WorkspacePath != "" {
			t.Fatalf("scratch session %s not normalized: %+v", sid, got)
		}
	}
	// Second run is idempotent (0 rows affected).
	if nAgain, err := st.NormalizeScratchSessions([]string{"/data/scratch"}); err != nil || nAgain != 0 {
		t.Fatalf("second NormalizeScratchSessions = (%d, %v), want (0, nil)", nAgain, err)
	}
}

func TestStoreCloudQueueCRUDAndSnapshotReset(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "queue.db")
	st, err := OpenStore(StoreOptions{DBPath: dbPath, NodeID: "n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	hub := NewHub(st, HubOptions{ReplayWindow: 3})
	defer hub.Close()

	s1, err := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Queue S1"})
	if err != nil {
		t.Fatalf("CreateSession s1: %v", err)
	}
	s2, err := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Queue S2"})
	if err != nil {
		t.Fatalf("CreateSession s2: %v", err)
	}

	// Enqueue 3 messages on s1.
	q1, err := st.EnqueueMessage(QueuedMessage{
		SessionID:       s1.SessionID,
		ClientMsgID:     "cmsg-1",
		Prompt:          "first",
		Images:          []string{"/tmp/a.png"},
		ModelRef:        "p/m1",
		ReasoningEffort: "high",
		ExecutionTier:   "standard",
		ApprovalPolicy:  "ask",
	})
	if err != nil || !strings.HasPrefix(q1.QueueID, "q_") || q1.Position != 1 {
		t.Fatalf("Enqueue q1 unexpected: q=%+v err=%v", q1, err)
	}

	// Idempotent dedup on same (session_id, client_msg_id).
	q1Dup, err := st.EnqueueMessage(QueuedMessage{
		SessionID:   s1.SessionID,
		ClientMsgID: "cmsg-1",
		Prompt:      "first duplicate",
	})
	if err != nil || q1Dup.QueueID != q1.QueueID || q1Dup.Prompt != "first" {
		t.Fatalf("expected idempotent dedup hit for q1, got q=%+v err=%v", q1Dup, err)
	}

	// Same client_msg_id on a different session is distinct.
	qOther, err := st.EnqueueMessage(QueuedMessage{
		SessionID:   s2.SessionID,
		ClientMsgID: "cmsg-1",
		Prompt:      "other session",
	})
	if err != nil || qOther.QueueID == q1.QueueID {
		t.Fatalf("expected separate queue item for s2, got q=%+v err=%v", qOther, err)
	}

	q2, err := st.EnqueueMessage(QueuedMessage{SessionID: s1.SessionID, Prompt: "second"})
	if err != nil || q2.Position != 2 {
		t.Fatalf("Enqueue q2 unexpected: q=%+v err=%v", q2, err)
	}
	q3, err := st.EnqueueMessage(QueuedMessage{SessionID: s1.SessionID, Prompt: "third"})
	if err != nil || q3.Position != 3 {
		t.Fatalf("Enqueue q3 unexpected: q=%+v err=%v", q3, err)
	}

	// QueuedCount populated on GetSession, ListSessions, and CountQueuedMessages.
	gotSess, err := st.GetSession(s1.SessionID)
	if err != nil || gotSess.QueuedCount != 3 {
		t.Fatalf("expected QueuedCount=3 on GetSession, got %+v err=%v", gotSess, err)
	}
	listSess, err := st.ListSessions(false)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	for _, s := range listSess {
		if s.SessionID == s1.SessionID && s.QueuedCount != 3 {
			t.Fatalf("expected QueuedCount=3 on ListSessions for s1, got %d", s.QueuedCount)
		}
		if s.SessionID == s2.SessionID && s.QueuedCount != 1 {
			t.Fatalf("expected QueuedCount=1 on ListSessions for s2, got %d", s.QueuedCount)
		}
	}
	if cnt, err := st.CountQueuedMessages(s1.SessionID); err != nil || cnt != 3 {
		t.Fatalf("CountQueuedMessages = (%d, %v), want (3, nil)", cnt, err)
	}

	// UpdateQueuedMessage patches only specified fields and can clear Images.
	newPrompt := "second edited"
	emptyImgs := []string{}
	newEffort := "ultra"
	updated, err := st.UpdateQueuedMessage(s1.SessionID, q2.QueueID, QueuePatch{
		Prompt:          &newPrompt,
		Images:          &emptyImgs,
		ReasoningEffort: &newEffort,
	})
	if err != nil || updated.Prompt != "second edited" || updated.ReasoningEffort != "ultra" || len(updated.Images) != 0 {
		t.Fatalf("UpdateQueuedMessage unexpected: %+v err=%v", updated, err)
	}

	// Clear Images on q1 too while verifying partial patch preserves Prompt.
	updQ1, err := st.UpdateQueuedMessage(s1.SessionID, q1.QueueID, QueuePatch{Images: &emptyImgs})
	if err != nil || updQ1.Prompt != "first" || len(updQ1.Images) != 0 {
		t.Fatalf("UpdateQueuedMessage clear images failed: %+v err=%v", updQ1, err)
	}

	// Snapshot reset includes queued_messages in FIFO order.
	for i := 0; i < 6; i++ {
		_, _ = hub.Publish(s1.SessionID, "t1", "", EventSystemNotice, map[string]any{"msg": "fill"})
	}
	sub, err := hub.Subscribe(s1.SessionID, 0)
	if err != nil || sub.SnapshotReset == nil {
		t.Fatalf("expected snapshot reset, sub=%+v err=%v", sub, err)
	}
	defer sub.Cancel()
	var snap map[string]any
	if err := json.Unmarshal(sub.SnapshotReset.Payload, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	rawQM, err := json.Marshal(snap["queued_messages"])
	if err != nil {
		t.Fatalf("marshal queued_messages: %v", err)
	}
	var snapQM []QueuedMessage
	if err := json.Unmarshal(rawQM, &snapQM); err != nil || len(snapQM) != 3 || snapQM[0].QueueID != q1.QueueID || snapQM[1].Prompt != "second edited" {
		t.Fatalf("unexpected snapshot queued_messages: %+v err=%v", snapQM, err)
	}

	// DeleteQueuedMessage removes middle item and returns deleted + remaining.
	del, rem, err := st.DeleteQueuedMessage(s1.SessionID, q2.QueueID)
	if err != nil || del.QueueID != q2.QueueID || len(rem) != 2 || rem[0].QueueID != q1.QueueID || rem[1].QueueID != q3.QueueID {
		t.Fatalf("DeleteQueuedMessage unexpected: del=%+v rem=%+v err=%v", del, rem, err)
	}
	if _, _, err := st.DeleteQueuedMessage(s1.SessionID, "q_missing"); err != ErrQueueItemNotFound {
		t.Fatalf("expected ErrQueueItemNotFound, got %v", err)
	}

	// PopNextQueuedMessage atomically pops FIFO head.
	head, remAfterPop, err := st.PopNextQueuedMessage(s1.SessionID)
	if err != nil || head == nil || head.QueueID != q1.QueueID || len(remAfterPop) != 1 || remAfterPop[0].QueueID != q3.QueueID {
		t.Fatalf("PopNextQueuedMessage unexpected: head=%+v rem=%+v err=%v", head, remAfterPop, err)
	}

	// RequeueMessageFront puts head back ahead of q3 preserving QueueID and CreatedAt.
	requeued, err := st.RequeueMessageFront(*head)
	if err != nil || requeued.QueueID != q1.QueueID || requeued.CreatedAt != q1.CreatedAt {
		t.Fatalf("RequeueMessageFront unexpected: %+v err=%v", requeued, err)
	}
	itemsAfterRequeue, _ := st.ListQueuedMessages(s1.SessionID)
	if len(itemsAfterRequeue) != 2 || itemsAfterRequeue[0].QueueID != q1.QueueID || itemsAfterRequeue[1].QueueID != q3.QueueID {
		t.Fatalf("expected [q1, q3] after requeue front, got %+v", itemsAfterRequeue)
	}

	// Pop both, then empty pop returns (nil, [], nil).
	_, _, _ = st.PopNextQueuedMessage(s1.SessionID)
	_, _, _ = st.PopNextQueuedMessage(s1.SessionID)
	emptyHead, emptyRem, err := st.PopNextQueuedMessage(s1.SessionID)
	if err != nil || emptyHead != nil || len(emptyRem) != 0 {
		t.Fatalf("expected empty pop (nil, [], nil), got (%+v, %+v, %v)", emptyHead, emptyRem, err)
	}

	// ClearSessionQueue clears only target session.
	_, _ = st.EnqueueMessage(QueuedMessage{SessionID: s1.SessionID, Prompt: "clear me"})
	if err := st.ClearSessionQueue(s1.SessionID); err != nil {
		t.Fatalf("ClearSessionQueue: %v", err)
	}
	if cnt, _ := st.CountQueuedMessages(s1.SessionID); cnt != 0 {
		t.Fatalf("expected s1 queue empty after clear, got %d", cnt)
	}
	if cnt2, _ := st.CountQueuedMessages(s2.SessionID); cnt2 != 1 {
		t.Fatalf("expected s2 queue untouched after clearing s1, got %d", cnt2)
	}
}

func TestNodeEventNoAmplification_WS_And_SSE(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{DBPath: filepath.Join(tmp, "t.db"), NodeID: "ed25519:n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	hub := NewHub(st, HubOptions{})
	defer hub.Close()

	s1, _ := st.CreateSession(Session{WorkspaceID: "ws1", Title: "S1"})
	s2, _ := st.CreateSession(Session{WorkspaceID: "ws1", Title: "S2"})
	s3, _ := st.CreateSession(Session{WorkspaceID: "ws1", Title: "S3"})

	// Direct hub subscriber check: session-specific subscribers must NOT receive _node events.
	subS1, _ := hub.Subscribe(s1.SessionID, 0)
	defer subS1.Cancel()
	subNode, _ := hub.Subscribe(NodeSessionID, 0)
	defer subNode.Cancel()
	subAll, _ := hub.Subscribe("*", 0)
	defer subAll.Cancel()

	_, _ = hub.Publish(NodeSessionID, "", "", EventSessionUpdated, map[string]any{"marker": "once"})
	select {
	case ev := <-subNode.Live:
		if ev.SessionID != NodeSessionID {
			t.Fatalf("unexpected node event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for _node event on NodeSessionID subscriber")
	}
	select {
	case ev := <-subAll.Live:
		if ev.SessionID != NodeSessionID {
			t.Fatalf("unexpected wildcard event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for _node event on wildcard subscriber")
	}
	select {
	case ev := <-subS1.Live:
		t.Fatalf("session-specific subscriber must NOT receive _node event, got %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// Transport WS & SSE: subscribe to 3 sessions, publish 1 _node event -> exactly 1 delivery on each.
	tr := NewTransport(hub, func(context.Context, string, ClientFrame) (any, error) { return nil, nil })
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ws", func(w http.ResponseWriter, r *http.Request) { tr.ServeWS(w, r, "dev1") })
	mux.HandleFunc("/api/v1/events/sse", tr.ServeSSE)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/ws", nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer conn.CloseNow()
	for _, s := range []*Session{s1, s2, s3} {
		_ = wsjson.Write(ctx, conn, map[string]any{"id": "sub_" + s.SessionID, "method": "session.subscribe", "params": map[string]any{"session_id": s.SessionID, "last_seq": 0}})
		var ack map[string]any
		if err := wsjson.Read(ctx, conn, &ack); err != nil {
			t.Fatalf("read sub ack: %v", err)
		}
	}

	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseURL := srv.URL + "/api/v1/events/sse?sessions=" + s1.SessionID + ":0," + s2.SessionID + ":0," + s3.SessionID + ":0"
	sseResp, err := http.DefaultClient.Do(mustNewReq(sseCtx, http.MethodGet, sseURL))
	if err != nil {
		t.Fatalf("SSE open: %v", err)
	}
	defer sseResp.Body.Close()

	time.Sleep(50 * time.Millisecond)
	_, _ = hub.Publish(NodeSessionID, "", "", EventSessionUpdated, map[string]any{"marker": "single"})
	// Follow with a session event so we can detect any duplicate _node event delivered before it.
	_, _ = hub.Publish(s1.SessionID, "t1", "", EventMessageCompleted, map[string]any{"text": "sentinel"})

	wsNodeCount := 0
	for {
		var env EventEnvelope
		if err := wsjson.Read(ctx, conn, &env); err != nil {
			t.Fatalf("WS read: %v", err)
		}
		if env.SessionID == NodeSessionID && env.Type == EventSessionUpdated {
			wsNodeCount++
		}
		if env.SessionID == s1.SessionID && env.Type == EventMessageCompleted {
			break
		}
	}
	if wsNodeCount != 1 {
		t.Fatalf("expected exactly 1 _node event over WS across 3 sessions, got %d", wsNodeCount)
	}

	sseNodeCount := 0
	sc := bufio.NewScanner(sseResp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") {
			var env EventEnvelope
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env) == nil {
				if env.SessionID == NodeSessionID && env.Type == EventSessionUpdated {
					sseNodeCount++
				}
				if env.SessionID == s1.SessionID && env.Type == EventMessageCompleted {
					break
				}
			}
		}
	}
	if sseNodeCount != 1 {
		t.Fatalf("expected exactly 1 _node event over SSE across 3 sessions, got %d", sseNodeCount)
	}

	// Verify after_seq alias works on ServeSSE.
	_, _ = hub.Publish(s2.SessionID, "t2", "", EventMessageCompleted, map[string]any{"text": "first"})
	_, _ = hub.Publish(s2.SessionID, "t2", "", EventMessageCompleted, map[string]any{"text": "second"})
	afterCtx, afterCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer afterCancel()
	afterResp, err := http.DefaultClient.Do(mustNewReq(afterCtx, http.MethodGet, srv.URL+"/api/v1/events/sse?session_id="+s2.SessionID+"&after_seq=1"))
	if err != nil {
		t.Fatalf("SSE after_seq: %v", err)
	}
	defer afterResp.Body.Close()
	asc := bufio.NewScanner(afterResp.Body)
	var firstReplayID string
	for asc.Scan() {
		line := asc.Text()
		if strings.HasPrefix(line, "id: ") {
			firstReplayID = strings.TrimPrefix(line, "id: ")
			break
		}
	}
	if firstReplayID != s2.SessionID+":2" {
		t.Fatalf("expected SSE after_seq=1 to replay seq 2 first, got %q", firstReplayID)
	}
}

func mustNewReq(ctx context.Context, method, url string) *http.Request {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		panic(err)
	}
	return req
}

type codedTestError struct {
	code int
	msg  string
}

func (e codedTestError) Error() string   { return e.msg }
func (e codedTestError) HTTPStatus() int { return e.code }

func TestServeRPCStatusCodes(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{DBPath: filepath.Join(tmp, "t.db"), NodeID: "ed25519:n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	hub := NewHub(st, HubOptions{})
	defer hub.Close()

	tr := NewTransport(hub, func(_ context.Context, _ string, frame ClientFrame) (any, error) {
		switch frame.Method {
		case "not_found":
			return nil, ErrSessionNotFound
		case "conflict":
			return nil, codedTestError{code: http.StatusConflict, msg: "busy"}
		case "internal":
			return nil, bytes.ErrTooLarge // unused; use explicit message below
		default:
			if frame.Method == "sqlite_err" {
				return nil, codedTestError{code: http.StatusInternalServerError, msg: "db fail"}
			}
			return nil, codedTestError{code: http.StatusBadRequest, msg: "bad input"}
		}
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { tr.ServeRPC(w, r, "dev1") }))
	defer srv.Close()

	for method, want := range map[string]int{
		"not_found":  http.StatusNotFound,
		"conflict":   http.StatusConflict,
		"sqlite_err": http.StatusInternalServerError,
		"bad":        http.StatusBadRequest,
	} {
		resp, err := http.Post(srv.URL, "application/json", strings.NewReader(`{"id":"1","method":"`+method+`"}`))
		if err != nil {
			t.Fatalf("post %s: %v", method, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("method %s: got status %d want %d", method, resp.StatusCode, want)
		}
	}
}

func TestPendingApprovalMetadataPersistence(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenStore(StoreOptions{DBPath: filepath.Join(tmp, "t.db"), NodeID: "ed25519:n1"})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()
	hub := NewHub(st, HubOptions{})
	defer hub.Close()

	sess, _ := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Meta test"})
	in := PendingApproval{
		ApprovalID:       "apr_meta_1",
		SessionID:        sess.SessionID,
		TurnID:           "trn_1",
		Kind:             "user_input",
		RiskLevel:        "L0",
		Title:            "Pick target env",
		CallID:           "call_42",
		MCPArgs:          map[string]any{"env": "staging"},
		Rationale:        "Needs confirmation",
		AllowedDecisions: []string{"allow_once", "deny"},
		Questions: []map[string]any{
			{"id": "q1", "question": "Which env?", "isOther": true, "options": []map[string]any{{"label": "staging"}}},
		},
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}
	if err := st.SavePendingApproval(in); err != nil {
		t.Fatalf("SavePendingApproval: %v", err)
	}
	list, err := st.ListPendingApprovals(sess.SessionID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListPendingApprovals: %+v err=%v", list, err)
	}
	got := list[0]
	if got.Title != "Pick target env" || got.CallID != "call_42" || got.Rationale != "Needs confirmation" || len(got.AllowedDecisions) != 2 || len(got.Questions) != 1 {
		t.Fatalf("approval metadata lost: %+v", got)
	}
	if m, ok := got.MCPArgs.(map[string]any); !ok || m["env"] != "staging" {
		t.Fatalf("mcp_args lost: %#v", got.MCPArgs)
	}
	// Verify snapshot_reset carries metadata cleanly.
	snap, err := hub.buildSnapshotReset(sess.SessionID, 5)
	if err != nil {
		t.Fatalf("buildSnapshotReset: %v", err)
	}
	if !strings.Contains(string(snap.Payload), "Which env?") || !strings.Contains(string(snap.Payload), "Pick target env") {
		t.Fatalf("snapshot_reset missing approval metadata: %s", string(snap.Payload))
	}
}
