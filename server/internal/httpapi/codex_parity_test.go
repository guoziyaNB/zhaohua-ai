package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/vault"
	"github.com/mizaawa/mewhub/server/internal/workspace"
)

type fakeParityWorker struct {
	lastImages       []string
	lastApprovalID   string
	lastDecision     string
	lastAnswers      map[string][]string
	lastReviewCommit string
	lastReviewBase   string
	lastReviewInst   string
	lastRevertTurn   string
	lastShellCmd     string
	lastShellTimeout int64
	reloadedMCP      bool
	terminatedPID    string
	cleanedBGTerms   bool
}

func (f *fakeParityWorker) EngineID() string                                   { return "fake-parity" }
func (f *fakeParityWorker) StartThread(context.Context) (string, error)        { return "thr_p", nil }
func (f *fakeParityWorker) ResumeThread(context.Context, string) error         { return nil }
func (f *fakeParityWorker) ForkThread(context.Context, string) (string, error) { return "thr_p2", nil }
func (f *fakeParityWorker) StartTurn(_ context.Context, req engine.TurnRequest) (string, error) {
	f.lastImages = append([]string(nil), req.Images...)
	return "trn_p1", nil
}
func (f *fakeParityWorker) SteerTurn(context.Context, string, string) error { return nil }
func (f *fakeParityWorker) InterruptTurn(context.Context, string) error     { return nil }
func (f *fakeParityWorker) ResolveApproval(_ context.Context, id, dec, _ string) error {
	f.lastApprovalID = id
	f.lastDecision = dec
	return nil
}
func (f *fakeParityWorker) ResolveApprovalWithAnswers(_ context.Context, id, dec, _ string, ans map[string][]string) error {
	f.lastApprovalID = id
	f.lastDecision = dec
	f.lastAnswers = ans
	return nil
}
func (f *fakeParityWorker) StartReview(_ context.Context, inst, base string) (string, error) {
	return f.StartReviewWithTarget(context.Background(), inst, base, "")
}
func (f *fakeParityWorker) StartReviewWithTarget(_ context.Context, inst, base, sha string) (string, error) {
	f.lastReviewInst = inst
	f.lastReviewBase = base
	f.lastReviewCommit = sha
	return "trn_rev_commit", nil
}
func (f *fakeParityWorker) RevertThread(_ context.Context, beforeTurnID string) error {
	f.lastRevertTurn = beforeTurnID
	return nil
}
func (f *fakeParityWorker) RunShellCommand(_ context.Context, cmd string, timeoutMs int64) error {
	f.lastShellCmd = cmd
	f.lastShellTimeout = timeoutMs
	return nil
}
func (f *fakeParityWorker) ListMCPStatus(context.Context) ([]map[string]any, error) {
	return []map[string]any{
		{
			"name":       "mcp_gh",
			"authStatus": "authenticated",
			"tools":      map[string]any{"search": map[string]any{}, "create_pr": map[string]any{}},
		},
		{
			"name":       "local_custom",
			"tools":      []any{map[string]any{"name": "ping"}},
			"toolsError": "auth expired",
		},
	}, nil
}
func (f *fakeParityWorker) ReloadMCPServers(context.Context) error {
	f.reloadedMCP = true
	return nil
}
func (f *fakeParityWorker) ListBackgroundTerminals(context.Context) ([]map[string]any, error) {
	return []map[string]any{{"processId": "proc_42", "command": "go test ./...", "osPid": 999}}, nil
}
func (f *fakeParityWorker) TerminateBackgroundTerminal(_ context.Context, pid string) error {
	f.terminatedPID = pid
	return nil
}
func (f *fakeParityWorker) CleanBackgroundTerminals(context.Context) error {
	f.cleanedBGTerms = true
	return nil
}
func (f *fakeParityWorker) PID() int     { return 0 }
func (f *fakeParityWorker) Close() error { return nil }

func TestHTTPAPICodexFullParityEndpointsAndRPCs(t *testing.T) {
	ts, srv, store, paths, tmp, doAuthed := setupV22TestServer(t)
	defer ts.Close()
	defer srv.Shutdown(context.Background())
	defer store.Close()

	// Initialize workspace git repo for shadow checkpoint revert test.
	wsDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write app.txt: %v", err)
	}
	runCmd := func(args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = wsDir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runCmd("init")
	runCmd("config", "user.email", "test@example.com")
	runCmd("config", "user.name", "Test")
	runCmd("add", ".")
	runCmd("commit", "-m", "init")

	srv.cfgMu.Lock()
	srv.cfg.Workspaces = []config.WorkspaceConfig{{ID: "ws_parity", Name: "Parity", Path: wsDir}}
	srv.cfgMu.Unlock()

	// Seed Vault MCP entry to test merge with live Codex MCP status.
	vs, err := vault.NewStore(paths.VaultDir, vault.ModeRAMOnly)
	if err != nil {
		t.Fatalf("vault.NewStore: %v", err)
	}
	mcpJSON, _ := json.Marshal(vault.MCPEntry{
		ID:      "mcp_gh",
		Name:    "GitHub",
		URL:     "https://mcp.example.com",
		Enabled: true,
	})
	if _, err := vs.ApplySnapshotReplace([]vault.SyncEntity{{
		EntityID: "mcp:mcp_gh",
		Kind:     "mcp",
		HLC:      "1000:1:dev",
		Payload:  mcpJSON,
	}}); err != nil {
		t.Fatalf("ApplySnapshotReplace mcp: %v", err)
	}
	srv.vault = vs

	// 1. Capabilities feature flag.
	capResp := doAuthed(http.MethodGet, "/api/v1/node/capabilities", nil)
	capRaw, _ := io.ReadAll(capResp.Body)
	_ = capResp.Body.Close()
	if capResp.StatusCode != http.StatusOK || !strings.Contains(string(capRaw), `"codex_full_parity_v1"`) {
		t.Fatalf("capabilities missing codex_full_parity_v1: %d %s", capResp.StatusCode, string(capRaw))
	}

	sess, err := srv.createSession("ws_parity", "Parity Test", engine.EngineMock, "", "ask")
	if err != nil {
		t.Fatalf("createSession: %v", err)
	}
	sid := sess.SessionID

	// 2. Attachment upload (JSON base64 + raw body + sanitization + 0600 mode).
	jsonBody, _ := json.Marshal(map[string]any{
		"filename":    `../../evil name?.png`,
		"mime_type":   "image/png",
		"data_base64": "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("PNGDATA")),
	})
	attResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/attachments", jsonBody)
	var attOut struct {
		Path     string `json:"path"`
		Filename string `json:"filename"`
		MimeType string `json:"mime_type"`
		Size     int    `json:"size"`
	}
	_ = json.NewDecoder(attResp.Body).Decode(&attOut)
	_ = attResp.Body.Close()
	if attResp.StatusCode != http.StatusCreated || attOut.Size != 7 || attOut.MimeType != "image/png" || strings.Contains(attOut.Filename, "..") || strings.Contains(attOut.Filename, "/") {
		t.Fatalf("unexpected attachment JSON upload: status=%d out=%+v", attResp.StatusCode, attOut)
	}
	if !strings.HasPrefix(attOut.Path, filepath.Join(paths.RuntimesDir, sid, "attachments")) {
		t.Fatalf("attachment stored outside runtimes dir: %s", attOut.Path)
	}
	if info, err := os.Stat(attOut.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected attachment mode 0600, err=%v mode=%v", err, info.Mode().Perm())
	}

	rawReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sid+"/attachments?filename=notes.txt", strings.NewReader("hello raw"))
	rawReq.SetPathValue("sid", sid)
	rawReq.Header.Set("Content-Type", "text/plain")
	rawRR := httptest.NewRecorder()
	srv.handleUploadSessionAttachment(rawRR, rawReq, nil)
	var rawAttOut struct {
		Path     string `json:"path"`
		Filename string `json:"filename"`
		MimeType string `json:"mime_type"`
		Size     int    `json:"size"`
	}
	_ = json.NewDecoder(rawRR.Body).Decode(&rawAttOut)
	if rawRR.Code != http.StatusCreated || rawAttOut.Size != 9 || rawAttOut.Filename != "notes.txt" || rawAttOut.MimeType != "text/plain" {
		t.Fatalf("unexpected raw attachment upload: status=%d out=%+v body=%s", rawRR.Code, rawAttOut, rawRR.Body.String())
	}

	// 3. Direct workspace shell (no active Codex worker) strips OPENAI_API_KEY and emits events.
	t.Setenv("OPENAI_API_KEY", "sk-leak-check")
	shResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/shell", []byte(`{"command":"echo OUT:$OPENAI_API_KEY && cat app.txt"}`))
	var shOut map[string]any
	_ = json.NewDecoder(shResp.Body).Decode(&shOut)
	_ = shResp.Body.Close()
	if shResp.StatusCode != http.StatusOK || shOut["mode"] != "workspace_shell" || shOut["exit_code"] != float64(0) {
		t.Fatalf("direct shell failed: %d %#v", shResp.StatusCode, shOut)
	}
	if strings.Contains(shOut["output"].(string), "sk-leak-check") || !strings.Contains(shOut["output"].(string), "v1") {
		t.Fatalf("unexpected shell output: %#v", shOut["output"])
	}
	srv.hub.FlushSession(sid)
	evs, _ := store.ListEventsAfter(sid, 0, 50)
	var sawStarted, sawChunk, sawCompleted bool
	for _, ev := range evs {
		switch ev.Type {
		case protocol.EventToolStarted:
			sawStarted = true
		case protocol.EventTerminalChunk:
			sawChunk = true
		case protocol.EventToolCompleted:
			sawCompleted = true
		}
	}
	if !sawStarted || !sawChunk || !sawCompleted {
		t.Fatalf("expected tool.started+terminal.chunk+tool.completed, got %v/%v/%v", sawStarted, sawChunk, sawCompleted)
	}

	// terminal.input & terminal.resize RPCs.
	tiResp := doAuthed(http.MethodPost, "/api/v1/rpc", []byte(`{"method":"terminal.input","params":{"session_id":"`+sid+`","data":"echo ok\n"}}`))
	_ = tiResp.Body.Close()
	if tiResp.StatusCode != http.StatusOK {
		t.Fatalf("terminal.input status %d", tiResp.StatusCode)
	}
	trResp := doAuthed(http.MethodPost, "/api/v1/rpc", []byte(`{"method":"terminal.resize","params":{"cols":120,"rows":40}}`))
	_ = trResp.Body.Close()
	if trResp.StatusCode != http.StatusOK {
		t.Fatalf("terminal.resize status %d", trResp.StatusCode)
	}

	// 4. Create shadow checkpoint, mutate file, then test revert with revert_files=true.
	if _, err := workspace.CreateShadowCheckpoint(context.Background(), wsDir, "trn_cp_1"); err != nil {
		t.Fatalf("CreateShadowCheckpoint: %v", err)
	}
	_, _ = srv.hub.Publish(sid, "trn_cp_1", "", protocol.EventCheckpointCreated, map[string]any{
		"checkpoint_id": "trn_cp_1",
		"turn_id":       "trn_cp_1",
	})
	if err := os.WriteFile(filepath.Join(wsDir, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("mutate app.txt: %v", err)
	}

	// Attach fake parity worker implementing all optional interfaces.
	fw := &fakeParityWorker{}
	srv.workMu.Lock()
	srv.workers[sid] = fw
	srv.workerSigs[sid] = workerLaunchSig{
		approvalPolicy:  "ask",
		sandboxClass:    engine.NormalizeCodexSandboxMode("ask", ""),
		sandboxNetwork:  true,
		executionTier:   "standard",
		reasoningEffort: engine.MapCodexReasoningEffort("high"),
	}
	srv.workMu.Unlock()

	// 5. turn.start merges & deduplicates images + attachments.
	turnRPC := doAuthed(http.MethodPost, "/api/v1/rpc", []byte(`{"method":"turn.start","params":{"session_id":"`+sid+`","prompt":"look","images":["/a.png","/b.png"],"attachments":["/b.png","`+attOut.Path+`"]}}`))
	_ = turnRPC.Body.Close()
	if turnRPC.StatusCode != http.StatusOK {
		t.Fatalf("turn.start rpc status %d", turnRPC.StatusCode)
	}
	wantImgs := []string{"/a.png", "/b.png", attOut.Path}
	if !reflect.DeepEqual(fw.lastImages, wantImgs) {
		t.Fatalf("merged images = %v, want %v", fw.lastImages, wantImgs)
	}

	// 6. user_input approval sets waiting_input & forwards answers.
	srv.handleEngineApprovalRequest(engine.ApprovalNotice{
		ApprovalID: "apr_ui_1",
		SessionID:  sid,
		TurnID:     "trn_p1",
		Kind:       "user_input",
		Title:      "Pick color",
	})
	cur, _ := store.GetSession(sid)
	if cur.State != protocol.SessionStateWaitingInput {
		t.Fatalf("expected waiting_input state, got %q", cur.State)
	}
	apResp := doAuthed(http.MethodPost, "/api/v1/approvals/apr_ui_1/respond", []byte(`{"session_id":"`+sid+`","decision":"allow_once","answers":{"q1":["blue"]}}`))
	_ = apResp.Body.Close()
	if apResp.StatusCode != http.StatusOK || !reflect.DeepEqual(fw.lastAnswers, map[string][]string{"q1": {"blue"}}) {
		t.Fatalf("approval respond failed: status=%d answers=%#v", apResp.StatusCode, fw.lastAnswers)
	}

	// 7. session.review forwards commit_sha (finish previous turn first since review rejects active turns with 409).
	srv.handleEngineEvent(sid, engine.Event{Type: protocol.EventTurnCompleted})
	revResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/review", []byte(`{"commit_sha":"deadbeef","instructions":"focus"}`))
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK || fw.lastReviewCommit != "deadbeef" || fw.lastReviewInst != "focus" {
		t.Fatalf("review failed: status=%d sha=%q inst=%q", revResp.StatusCode, fw.lastReviewCommit, fw.lastReviewInst)
	}

	// 8. session.revert calls native RevertThread AND rolls back shadow checkpoint.
	// First verify omitted before_turn_id picks the latest checkpoint (trn_cp_2) and restores v2.
	if _, err := workspace.CreateShadowCheckpoint(context.Background(), wsDir, "trn_cp_2"); err != nil {
		t.Fatalf("CreateShadowCheckpoint trn_cp_2: %v", err)
	}
	_, _ = srv.hub.Publish(sid, "trn_cp_2", "", protocol.EventCheckpointCreated, map[string]any{
		"checkpoint_id": "trn_cp_2",
		"turn_id":       "trn_cp_2",
	})
	if err := os.WriteFile(filepath.Join(wsDir, "app.txt"), []byte("v3\n"), 0o644); err != nil {
		t.Fatalf("mutate app.txt to v3: %v", err)
	}
	rvtLatestResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/revert", []byte(`{"revert_files":true}`))
	var rvtLatestOut map[string]any
	_ = json.NewDecoder(rvtLatestResp.Body).Decode(&rvtLatestOut)
	_ = rvtLatestResp.Body.Close()
	if rvtLatestResp.StatusCode != http.StatusOK || rvtLatestOut["native_reverted"] != true || rvtLatestOut["files_reverted"] != true || rvtLatestOut["checkpoint_id"] != "trn_cp_2" {
		t.Fatalf("revert latest failed: %d %#v", rvtLatestResp.StatusCode, rvtLatestOut)
	}
	restoredLatest, _ := os.ReadFile(filepath.Join(wsDir, "app.txt"))
	if string(restoredLatest) != "v2\n" {
		t.Fatalf("expected app.txt restored to v2, got %q", string(restoredLatest))
	}
	// Then verify explicit before_turn_id=trn_cp_1 restores v1 and forwards before_turn_id to RevertThread.
	rvtResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/revert", []byte(`{"before_turn_id":"trn_cp_1","revert_files":true}`))
	var rvtOut map[string]any
	_ = json.NewDecoder(rvtResp.Body).Decode(&rvtOut)
	_ = rvtResp.Body.Close()
	if rvtResp.StatusCode != http.StatusOK || rvtOut["native_reverted"] != true || rvtOut["files_reverted"] != true || rvtOut["checkpoint_id"] != "trn_cp_1" || fw.lastRevertTurn != "trn_cp_1" {
		t.Fatalf("revert explicit failed: %d %#v lastRevertTurn=%q", rvtResp.StatusCode, rvtOut, fw.lastRevertTurn)
	}
	restored, _ := os.ReadFile(filepath.Join(wsDir, "app.txt"))
	if string(restored) != "v1\n" {
		t.Fatalf("expected app.txt restored to v1, got %q", string(restored))
	}

	// 9. Native shell routing via ShellWorker.
	nshResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/shell", []byte(`{"command":"pwd","timeout_ms":1234}`))
	_ = nshResp.Body.Close()
	if nshResp.StatusCode != http.StatusOK || fw.lastShellCmd != "pwd" || fw.lastShellTimeout != 1234 {
		t.Fatalf("native shell failed: %d cmd=%q timeout=%d", nshResp.StatusCode, fw.lastShellCmd, fw.lastShellTimeout)
	}

	// 10. MCP status + reload merge.
	mcpResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/mcp/reload", nil)
	var mcpOut struct {
		Reloaded bool             `json:"reloaded"`
		Servers  []map[string]any `json:"servers"`
	}
	_ = json.NewDecoder(mcpResp.Body).Decode(&mcpOut)
	_ = mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusOK || !mcpOut.Reloaded || !fw.reloadedMCP || len(mcpOut.Servers) != 2 {
		t.Fatalf("mcp reload failed: %d %+v", mcpResp.StatusCode, mcpOut)
	}
	if mcpOut.Servers[0]["id"] != "mcp_gh" || mcpOut.Servers[0]["auth_status"] != "authenticated" {
		t.Fatalf("unexpected merged vault MCP: %#v", mcpOut.Servers[0])
	}
	if mcpOut.Servers[1]["name"] != "local_custom" || mcpOut.Servers[1]["tools_error"] != "auth expired" {
		t.Fatalf("unexpected unmatched live MCP: %#v", mcpOut.Servers[1])
	}

	// 11. Background terminals list, terminate, clean.
	tlResp := doAuthed(http.MethodGet, "/api/v1/sessions/"+sid+"/terminals", nil)
	var tlOut struct {
		Terminals []map[string]any `json:"terminals"`
	}
	_ = json.NewDecoder(tlResp.Body).Decode(&tlOut)
	_ = tlResp.Body.Close()
	if tlResp.StatusCode != http.StatusOK || len(tlOut.Terminals) != 1 || tlOut.Terminals[0]["processId"] != "proc_42" {
		t.Fatalf("list terminals failed: %d %+v", tlResp.StatusCode, tlOut)
	}
	tdResp := doAuthed(http.MethodDelete, "/api/v1/sessions/"+sid+"/terminals/proc_42", nil)
	_ = tdResp.Body.Close()
	if tdResp.StatusCode != http.StatusOK || fw.terminatedPID != "proc_42" {
		t.Fatalf("terminate terminal failed: %d pid=%q", tdResp.StatusCode, fw.terminatedPID)
	}
	tcResp := doAuthed(http.MethodPost, "/api/v1/sessions/"+sid+"/terminals/clean", nil)
	_ = tcResp.Body.Close()
	if tcResp.StatusCode != http.StatusOK || !fw.cleanedBGTerms {
		t.Fatalf("clean terminals failed: %d cleaned=%v", tcResp.StatusCode, fw.cleanedBGTerms)
	}
}
