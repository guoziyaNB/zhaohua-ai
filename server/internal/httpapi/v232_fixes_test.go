package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/updater"
)

func TestV232RealSubAgentsOnlyAndLegacySyntheticFilter(t *testing.T) {
	_, srv, store, _, _, doAuthed := setupV22TestServer(t)

	sessA := &protocol.Session{
		SessionID:       "ses_v232_a",
		WorkspaceID:     NoProjectWorkspaceID,
		EngineID:        "mock",
		ExecutionTier:   "ultra",
		ReasoningEffort: "high",
		State:           protocol.SessionStateIdle,
	}
	sessB := &protocol.Session{
		SessionID:       "ses_v232_b",
		WorkspaceID:     NoProjectWorkspaceID,
		EngineID:        "mock",
		ExecutionTier:   "standard",
		ReasoningEffort: "medium",
		State:           protocol.SessionStateIdle,
	}
	if _, err := store.CreateSession(*sessA); err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	if _, err := store.CreateSession(*sessB); err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}

	// Seed legacy synthetic agents (primary + Ultra placeholders) into sessA.
	legacyAgents := []protocol.AgentRecord{
		{AgentID: "agent_main", SessionID: sessA.SessionID, Name: "Primary Agent", Role: "coder", Status: "running", CurrentAction: "Running turn"},
		{AgentID: "coordinator", SessionID: sessA.SessionID, Name: "Coordinator", Role: "coordinator", Status: "running", CurrentAction: "Orchestrating parallel sub-agents"},
		{AgentID: "researcher", SessionID: sessA.SessionID, ParentAgentID: "coordinator", Name: "Researcher", Role: "researcher", Status: "running", TaskSummary: "Scan workspace structure and git state", CurrentAction: "Workspace scan completed"},
		{AgentID: "planner", SessionID: sessA.SessionID, ParentAgentID: "coordinator", Name: "Planner", Role: "planner", Status: "completed", TaskSummary: "Draft structured execution plan", CurrentAction: "Plan ready"},
		{AgentID: "coder", SessionID: sessA.SessionID, ParentAgentID: "coordinator", Name: "Coder", Role: "coder", Status: "running", CurrentAction: "Executing primary worker turn"},
		{AgentID: "verifier", SessionID: sessA.SessionID, ParentAgentID: "coordinator", Name: "Verifier", Role: "verifier", Status: "queued", TaskSummary: "Inspect git diff and status on turn completion", CurrentAction: "Waiting for coder turn completion"},
	}
	for _, rec := range legacyAgents {
		srv.upsertAgent(rec, protocol.EventAgentSpawned)
	}

	// Legacy synthetic agents MUST be excluded from GET /sessions/{sid}/agents and active_agent_count.
	agents, active, total := srv.listSessionAgents(sessA.SessionID)
	if len(agents) != 0 || active != 0 || total != 0 {
		t.Fatalf("expected 0 visible legacy synthetic agents, got active=%d total=%d agents=%+v", active, total, agents)
	}
	reloadedA, _ := store.GetSession(sessA.SessionID)
	if reloadedA.ActiveAgentCount != 0 {
		t.Fatalf("expected active_agent_count=0 after synthetic agents, got %d", reloadedA.ActiveAgentCount)
	}

	// Real collabAgentToolCall / agent.spawned event creates a real sub-agent visible ONLY in sessA.
	srv.handleEngineEvent(sessA.SessionID, engine.Event{
		SessionID: sessA.SessionID,
		TurnID:    "trn_real_1",
		ItemID:    "item_collab_1",
		Type:      protocol.EventAgentSpawned,
		Payload: map[string]any{
			"agent_id":        "collab:worker-1",
			"parent_agent_id": "agent_main",
			"name":            "worker-1",
			"role":            "helper",
			"status":          "running",
			"task_summary":    "Inspect parser edge cases",
		},
	})

	respA := doAuthed(http.MethodGet, "/api/v1/sessions/"+sessA.SessionID+"/agents", nil)
	var outA struct {
		Agents      []protocol.AgentRecord `json:"agents"`
		ActiveCount int                    `json:"active_count"`
		TotalCount  int                    `json:"total_count"`
	}
	_ = json.NewDecoder(respA.Body).Decode(&outA)
	_ = respA.Body.Close()
	if outA.TotalCount != 1 || outA.ActiveCount != 1 || outA.Agents[0].AgentID != "collab:worker-1" {
		t.Fatalf("unexpected sessA agents: %+v", outA)
	}
	reloadedA, _ = store.GetSession(sessA.SessionID)
	if reloadedA.ActiveAgentCount != 1 {
		t.Fatalf("expected active_agent_count=1 for real sub-agent, got %d", reloadedA.ActiveAgentCount)
	}

	respB := doAuthed(http.MethodGet, "/api/v1/sessions/"+sessB.SessionID+"/agents", nil)
	var outB struct {
		TotalCount int `json:"total_count"`
	}
	_ = json.NewDecoder(respB.Body).Decode(&outB)
	_ = respB.Body.Close()
	if outB.TotalCount != 0 {
		t.Fatalf("expected session isolation (0 agents in sessB), got %d", outB.TotalCount)
	}

	// Completing the turn finishes still-active real sub-agents cleanly.
	srv.finishTurnAgents(sessA.SessionID, "trn_real_1", true, "")
	agents, active, total = srv.listSessionAgents(sessA.SessionID)
	if total != 1 || active != 0 || agents[0].Status != "completed" {
		t.Fatalf("expected real sub-agent completed on turn finish, got active=%d total=%d agents=%+v", active, total, agents)
	}

	// Fresh Ultra turn on sessB produces 0 sub-agents and does not crash on finishTurnAgents.
	turnResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sessB.SessionID+"/turns", []byte(`{"prompt":"Quick check","execution_tier":"ultra"}`))
	if turnResp.StatusCode != http.StatusAccepted {
		t.Fatalf("start ultra turn status=%d", turnResp.StatusCode)
	}
	_ = turnResp.Body.Close()
	srv.finishTurnAgents(sessB.SessionID, "trn_none", true, "")
	if _, _, totalB := srv.listSessionAgents(sessB.SessionID); totalB != 0 {
		t.Fatalf("expected 0 sub-agents in sessB after Ultra turn, got %d", totalB)
	}
}

func TestV232AdminUpgradeSurvivesClientCancelAndStartupPackEvents(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	tarBytes, tarSHA := buildHTTPTestTarGz(t, map[string]string{
		"pack.json":   `{"pack_version":"2.3.2","pack_serial":2300002,"codex_version":"0.180.0"}`,
		"bin/mewhubd": "v232",
	})

	dlEntered := make(chan struct{}, 1)
	dlRelease := make(chan struct{})
	var manifestBytes []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "workpack-manifest.json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(manifestBytes)
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			select {
			case dlEntered <- struct{}{}:
			default:
			}
			<-dlRelease
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	manifest := updater.PackManifest{
		ManifestVersion: 1,
		PackVersion:     "2.3.2",
		PackSerial:      2300002,
		Channel:         "stable",
		ReleasedAt:      now.Format(time.RFC3339),
		ExpiresAt:       now.Add(24 * time.Hour).Format(time.RFC3339),
		CodexVersion:    "0.180.0",
		Compat:          updater.PackCompat{MinAppVersion: "2.3.0", ProtocolVersion: 1, SchemaVersion: 3},
		Artifacts: map[string]updater.PackArtifact{
			"linux-x86_64":  {URL: upstream.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"linux-arm64":   {URL: upstream.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"darwin-arm64":  {URL: upstream.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
			"darwin-x86_64": {URL: upstream.URL + "/pkg.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes))},
		},
	}
	manifestBytes, _ = json.Marshal(manifest)

	upd := updater.NewManager(home, "2.3.1", "0.180.0", "stable", "", nil, nil)
	upd.SetBaseURLForTest(upstream.URL)

	_, apiSrv, store, _, _ := setupUpdaterTestServer(t, upd)

	// Invoke handleAdminUpgrade directly with a cancellable client request context.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/upgrade", bytes.NewReader([]byte(`{}`))).WithContext(reqCtx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		apiSrv.handleAdminUpgrade(rec, req, nil)
		close(done)
	}()

	select {
	case <-dlEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tarball download start")
	}

	// Simulate client disconnecting mid-download.
	cancelReq()
	close(dlRelease)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for handleAdminUpgrade to complete")
	}

	st := upd.Status()
	if st.CurrentVersion != "2.3.2" || !st.Tentative || st.State != "tentative" {
		t.Fatalf("expected upgrade to finish despite client cancel, got %+v", st)
	}

	// Verify startup announces pack.updated and watches tentative->confirmed -> pack.status_changed.
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()
	apiSrv.packVersion = "2.3.2"
	apiSrv.AnnounceStartupPackState(watchCtx)
	apiSrv.watchTentativeConfirmation(watchCtx, 25*time.Millisecond, 2*time.Second)

	// Flip updater-state.json on disk to confirmed as mewhub-watchdog does.
	statePath := filepath.Join(home, "state", "updater-state.json")
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var diskState map[string]any
	_ = json.Unmarshal(rawState, &diskState)
	diskState["tentative"] = false
	diskState["state"] = "confirmed"
	diskState["last_error"] = ""
	updatedBytes, _ := json.MarshalIndent(diskState, "", "  ")
	if err := os.WriteFile(statePath, updatedBytes, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var sawUpdated, sawStatusChanged bool
	for time.Now().Before(deadline) {
		apiSrv.hub.FlushSession(protocol.NodeSessionID)
		evs, _ := store.ListEventsAfter(protocol.NodeSessionID, 0, 100)
		for _, ev := range evs {
			if ev.Type == protocol.EventPackUpdated {
				sawUpdated = true
			}
			if ev.Type == protocol.EventPackStatusChanged {
				sawStatusChanged = true
			}
		}
		if sawUpdated && sawStatusChanged {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawUpdated || !sawStatusChanged {
		t.Fatalf("expected both pack.updated (%v) and pack.status_changed (%v) on _node", sawUpdated, sawStatusChanged)
	}
}
