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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/mizaawa/mewhub/server/internal/auth"
	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
	"github.com/mizaawa/mewhub/server/internal/vault"
)

type steerTestWorker struct {
	mu                sync.Mutex
	engineID          string
	cb                engine.Callbacks
	threadID          string
	resumed           []string
	turns             []engine.TurnRequest
	steers            []string
	interrupts        []string
	steerErr          error
	emitInterruptSync bool
	startTurnErr      error
}

func (w *steerTestWorker) EngineID() string { return w.engineID }
func (w *steerTestWorker) StartThread(context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.threadID == "" {
		w.threadID = "thr_" + w.engineID + "_1"
	}
	return w.threadID, nil
}
func (w *steerTestWorker) ResumeThread(_ context.Context, tid string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resumed = append(w.resumed, tid)
	w.threadID = tid
	return nil
}
func (w *steerTestWorker) ForkThread(context.Context, string) (string, error) {
	return "thr_fork_1", nil
}
func (w *steerTestWorker) StartTurn(_ context.Context, req engine.TurnRequest) (string, error) {
	w.mu.Lock()
	if w.startTurnErr != nil {
		err := w.startTurnErr
		w.mu.Unlock()
		return "", err
	}
	w.turns = append(w.turns, req)
	w.mu.Unlock()
	return req.TurnID, nil
}
func (w *steerTestWorker) SteerTurn(_ context.Context, turnID, text string) error {
	w.mu.Lock()
	err := w.steerErr
	if err == nil {
		w.steers = append(w.steers, turnID+":"+text)
	}
	cb := w.cb
	w.mu.Unlock()
	if err == nil && cb.OnEvent != nil {
		cb.OnEvent(engine.Event{
			TurnID:  turnID,
			Type:    protocol.EventTurnSteered,
			Payload: map[string]any{"text": text, "mode": "native"},
		})
	}
	return err
}
func (w *steerTestWorker) InterruptTurn(_ context.Context, turnID string) error {
	w.mu.Lock()
	w.interrupts = append(w.interrupts, turnID)
	syncEmit := w.emitInterruptSync
	cb := w.cb
	w.mu.Unlock()
	if syncEmit && cb.OnEvent != nil {
		cb.OnEvent(engine.Event{
			TurnID:  turnID,
			Type:    protocol.EventTurnInterrupted,
			Payload: map[string]any{"reason": "interrupted"},
		})
	}
	return nil
}
func (w *steerTestWorker) ResolveApproval(context.Context, string, string, string) error {
	return nil
}
func (w *steerTestWorker) PID() int     { return 0 }
func (w *steerTestWorker) Close() error { return nil }

func (w *steerTestWorker) snapshot() (turns []engine.TurnRequest, steers []string, interrupts []string, threadID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]engine.TurnRequest(nil), w.turns...),
		append([]string(nil), w.steers...),
		append([]string(nil), w.interrupts...),
		w.threadID
}

func (w *steerTestWorker) emitEvent(ev engine.Event) {
	w.mu.Lock()
	cb := w.cb
	w.mu.Unlock()
	if cb.OnEvent != nil {
		cb.OnEvent(ev)
	}
}

type steerTestAdapter struct {
	mu                sync.Mutex
	id                string
	midTurnSteer      bool
	emitInterruptSync bool
	workers           []*steerTestWorker
}

func (a *steerTestAdapter) ID() string { return a.id }
func (a *steerTestAdapter) Capabilities() engine.EngineCapabilities {
	return engine.EngineCapabilities{
		ID:           a.id,
		Name:         a.id,
		MidTurnSteer: a.midTurnSteer,
		Available:    true,
	}
}
func (a *steerTestAdapter) StartWorker(_ context.Context, _ engine.LaunchConfig, cb engine.Callbacks) (engine.Worker, error) {
	w := &steerTestWorker{
		engineID:          a.id,
		cb:                cb,
		emitInterruptSync: a.emitInterruptSync,
	}
	a.mu.Lock()
	a.workers = append(a.workers, w)
	a.mu.Unlock()
	return w, nil
}
func (a *steerTestAdapter) lastWorker() *steerTestWorker {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.workers) == 0 {
		return nil
	}
	return a.workers[len(a.workers)-1]
}

type queueTestEnv struct {
	srv      *Server
	store    *protocol.Store
	hub      *protocol.Hub
	ts       *httptest.Server
	doAuthed func(method, target string, body []byte) *http.Response
	wsURL    string
	wsHeader http.Header
	cleanup  func()
}

func newQueueTestEnv(t *testing.T, adapters ...engine.AgentEngineAdapter) *queueTestEnv {
	t.Helper()
	tmp := t.TempDir()
	paths := config.ResolvePathsWithEnv(tmp, "linux", 1000)
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	wsDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.NodeName = "queue-test-node"
	cfg.Workspaces = []config.WorkspaceConfig{
		{ID: "ws_q", Name: "QueueRepo", Path: wsDir},
	}
	if err := config.EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	secret, err := auth.GenerateAccessSecret()
	if err != nil {
		t.Fatalf("GenerateAccessSecret: %v", err)
	}
	cfg.AccessSecretHash, _ = auth.HashAccessSecret(secret)
	_ = config.Save(paths.ConfigFile, cfg)

	store, err := protocol.OpenStore(protocol.StoreOptions{
		DBPath:   paths.DBFile,
		NodeID:   cfg.NodeID,
		BlobsDir: paths.BlobsDir,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	hub := protocol.NewHub(store, protocol.HubOptions{CoalesceWindow: 10 * time.Millisecond})
	vaultStore, err := vault.NewStore(paths.VaultDir, "machine_sealed")
	if err != nil {
		t.Fatalf("vault.NewStore: %v", err)
	}
	tokMgr := vault.NewTokenManager()

	var apiSrv *Server
	authMgr, err := auth.NewManager(auth.ManagerOptions{
		Config:       cfg,
		ConfigPath:   paths.ConfigFile,
		DB:           store.DB(),
		CertPin:      "sha256/TESTPIN",
		CertPinShort: "A1B2-C3D4-E5F6-7890",
		Capabilities: func() map[string]any { return apiSrv.CapabilitiesPayload() },
	})
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}

	reg := engine.NewRegistry()
	for _, ad := range adapters {
		reg.Register(ad)
	}

	apiSrv = NewServer(Options{
		Config:       cfg,
		ConfigPath:   paths.ConfigFile,
		Paths:        paths,
		Auth:         authMgr,
		Store:        store,
		Hub:          hub,
		Vault:        vaultStore,
		Tokens:       tokMgr,
		Engines:      reg,
		SandboxProbe: sandbox.ProbeSandbox(context.Background()),
	})
	ts := httptest.NewServer(apiSrv.Handler())

	devEdPub, devEdPriv, _ := ed25519.GenerateKey(rand.Reader)
	devXPriv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	devID := "dev_queue_1"
	connBody, _ := json.Marshal(auth.ConnectRequest{
		AccessSecret: secret,
		DeviceID:     devID,
		Name:         "QueuePhone",
		Platform:     "ios",
		Ed25519Pub:   base64.RawURLEncoding.EncodeToString(devEdPub),
		X25519Pub:    base64.RawURLEncoding.EncodeToString(devXPriv.PublicKey().Bytes()),
	})
	resp, err := http.Post(ts.URL+"/api/v1/auth/connect", "application/json", bytes.NewReader(connBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connect failed: resp=%v err=%v", resp, err)
	}
	var connResp auth.ConnectResponse
	_ = json.NewDecoder(resp.Body).Decode(&connResp)
	_ = resp.Body.Close()

	doAuthed := func(method, target string, body []byte) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+target, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		dpop, err := auth.SignDPoPHeader(devID, devEdPriv, method, req.URL.Path, time.Now().Unix(), "")
		if err != nil {
			t.Fatalf("SignDPoPHeader: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+connResp.AccessToken)
		req.Header.Set(auth.DPoPHeaderName, dpop)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, target, err)
		}
		return r
	}

	wsDPoP, _ := auth.SignDPoPHeader(devID, devEdPriv, http.MethodGet, "/api/v1/ws", time.Now().Unix(), "")
	wsHeaders := http.Header{}
	wsHeaders.Set("Authorization", "Bearer "+connResp.AccessToken)
	wsHeaders.Set(auth.DPoPHeaderName, wsDPoP)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/ws"

	return &queueTestEnv{
		srv:      apiSrv,
		store:    store,
		hub:      hub,
		ts:       ts,
		doAuthed: doAuthed,
		wsURL:    wsURL,
		wsHeader: wsHeaders,
		cleanup: func() {
			ts.Close()
			apiSrv.Shutdown(context.Background())
			_ = store.Close()
		},
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func decodeJSONBody(t *testing.T, r *http.Response) map[string]any {
	t.Helper()
	defer r.Body.Close()
	raw, _ := io.ReadAll(r.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode json (%s): %v", string(raw), err)
	}
	return m
}

func TestCloudQueueREST_RPC_AutoEnqueueAndFIFODrain(t *testing.T) {
	codexAd := &steerTestAdapter{id: engine.EngineCodexAppServer, midTurnSteer: true}
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	sess, err := env.srv.createSessionWithOpts("ws_q", "Queue Lifecycle", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	if err != nil {
		t.Fatalf("createSession: %v", err)
	}

	// 1. Start turn 1 via REST with client_msg_id; retry returns cached 202 response (dedup hygiene).
	r1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"turn one","client_msg_id":"rest-cmsg-1"}`))
	if r1.StatusCode != http.StatusAccepted {
		t.Fatalf("turn 1 status %d", r1.StatusCode)
	}
	body1 := decodeJSONBody(t, r1)
	r1Dup := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"turn one retry","client_msg_id":"rest-cmsg-1"}`))
	if r1Dup.StatusCode != http.StatusAccepted {
		t.Fatalf("turn 1 dup status %d", r1Dup.StatusCode)
	}
	body1Dup := decodeJSONBody(t, r1Dup)
	if body1Dup["turn_id"] != body1["turn_id"] {
		t.Fatalf("expected cached turn_id %v on REST retry, got %v", body1["turn_id"], body1Dup["turn_id"])
	}

	w := codexAd.lastWorker()
	if w == nil {
		t.Fatalf("expected worker launched")
	}
	turns, _, _, _ := w.snapshot()
	if len(turns) != 1 || turns[0].Prompt != "turn one" {
		t.Fatalf("expected exactly 1 running turn, got %+v", turns)
	}

	// 2. Busy turn.start via REST auto-enqueues into session_queue.
	rBusy := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"queued via busy turn","images":["/tmp/img1.png"],"client_msg_id":"busy-1"}`))
	if rBusy.StatusCode != http.StatusAccepted {
		t.Fatalf("busy turn status %d", rBusy.StatusCode)
	}
	busyBody := decodeJSONBody(t, rBusy)
	if busyBody["queued"] != true {
		t.Fatalf("expected queued=true on busy turn.start, got %+v", busyBody)
	}
	qItem1 := busyBody["queue_item"].(map[string]any)
	qid1 := qItem1["queue_id"].(string)

	// 3. Explicit POST /queue enqueue (and idempotent duplicate client_msg_id).
	rEnq := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/queue", []byte(`{"prompt":"queued explicit 2","client_msg_id":"q-dup-2"}`))
	if rEnq.StatusCode != http.StatusCreated {
		t.Fatalf("enqueue status %d", rEnq.StatusCode)
	}
	enqBody := decodeJSONBody(t, rEnq)
	qid2 := enqBody["queue_item"].(map[string]any)["queue_id"].(string)

	rEnqDup := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/queue", []byte(`{"prompt":"queued explicit 2 dup","client_msg_id":"q-dup-2"}`))
	if rEnqDup.StatusCode != http.StatusCreated {
		t.Fatalf("enqueue dup status %d", rEnqDup.StatusCode)
	}
	enqDupBody := decodeJSONBody(t, rEnqDup)
	if enqDupBody["queue_item"].(map[string]any)["queue_id"] != qid2 {
		t.Fatalf("expected dedup queue_id %s, got %+v", qid2, enqDupBody)
	}

	// 4. GET /api/v1/sessions/{sid} returns queued_messages and session.queued_count.
	rGetSess := env.doAuthed(http.MethodGet, "/api/v1/sessions/"+sess.SessionID, nil)
	if rGetSess.StatusCode != http.StatusOK {
		t.Fatalf("get session status %d", rGetSess.StatusCode)
	}
	getSessBody := decodeJSONBody(t, rGetSess)
	if getSessBody["session"].(map[string]any)["queued_count"] != float64(2) {
		t.Fatalf("expected queued_count=2, got %+v", getSessBody["session"])
	}
	if len(getSessBody["queued_messages"].([]any)) != 2 {
		t.Fatalf("expected 2 queued_messages, got %+v", getSessBody["queued_messages"])
	}

	// 5. PATCH edit qid1, POST pop qid2 for composer re-edit, DELETE a temp item via WS RPC.
	rPatch := env.doAuthed(http.MethodPatch, "/api/v1/sessions/"+sess.SessionID+"/queue/"+qid1, []byte(`{"prompt":"queued edited 1"}`))
	if rPatch.StatusCode != http.StatusOK {
		t.Fatalf("patch queue status %d", rPatch.StatusCode)
	}
	patchBody := decodeJSONBody(t, rPatch)
	if patchBody["queue_item"].(map[string]any)["prompt"] != "queued edited 1" {
		t.Fatalf("unexpected patched prompt: %+v", patchBody)
	}

	rPop := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/queue/"+qid2+"/pop", nil)
	if rPop.StatusCode != http.StatusOK {
		t.Fatalf("pop queue status %d", rPop.StatusCode)
	}
	popBody := decodeJSONBody(t, rPop)
	if popBody["queue_item"].(map[string]any)["prompt"] != "queued explicit 2" || len(popBody["items"].([]any)) != 1 {
		t.Fatalf("unexpected pop body: %+v", popBody)
	}

	// Re-enqueue via WS RPC and test queue.list / queue.edit / queue.delete + busy turn.start over WS.
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	conn, _, err := websocket.Dial(wsCtx, env.wsURL, &websocket.DialOptions{HTTPHeader: env.wsHeader})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.CloseNow()

	rpcCall := func(id, method string, params map[string]any) map[string]any {
		t.Helper()
		if err := wsjson.Write(wsCtx, conn, map[string]any{"id": id, "method": method, "params": params}); err != nil {
			t.Fatalf("ws write %s: %v", method, err)
		}
		for {
			var resp map[string]any
			if err := wsjson.Read(wsCtx, conn, &resp); err != nil {
				t.Fatalf("ws read %s: %v", method, err)
			}
			if resp["type"] != "rpc.result" || resp["id"] != id {
				continue
			}
			if resp["ok"] != true {
				t.Fatalf("rpc %s failed: %+v", method, resp)
			}
			return resp["result"].(map[string]any)
		}
	}

	wsBusy := rpcCall("b1", "turn.start", map[string]any{"session_id": sess.SessionID, "prompt": "ws busy turn 2"})
	if wsBusy["queued"] != true {
		t.Fatalf("expected ws busy turn.start queued=true, got %+v", wsBusy)
	}
	qidWS := wsBusy["queue_item"].(map[string]any)["queue_id"].(string)

	enqTemp := rpcCall("e1", "queue.enqueue", map[string]any{"session_id": sess.SessionID, "prompt": "temp delete me"})
	qidTemp := enqTemp["queue_item"].(map[string]any)["queue_id"].(string)

	editedWS := rpcCall("ed1", "queue.edit", map[string]any{"session_id": sess.SessionID, "queue_id": qidWS, "prompt": "ws turn 2 edited"})
	if editedWS["queue_item"].(map[string]any)["prompt"] != "ws turn 2 edited" {
		t.Fatalf("unexpected ws edit result: %+v", editedWS)
	}

	delWS := rpcCall("d1", "queue.delete", map[string]any{"session_id": sess.SessionID, "queue_id": qidTemp})
	if delWS["deleted"] != true || len(delWS["items"].([]any)) != 2 {
		t.Fatalf("unexpected ws delete result: %+v", delWS)
	}

	listWS := rpcCall("l1", "queue.list", map[string]any{"session_id": sess.SessionID})
	if len(listWS["items"].([]any)) != 2 {
		t.Fatalf("expected 2 items in queue.list, got %+v", listWS)
	}

	// 6. Auto-drain FIFO on EventTurnCompleted: turn 1 completes -> qid1 ("queued edited 1") dispatches -> qidWS ("ws turn 2 edited") dispatches.
	w.emitEvent(engine.Event{TurnID: turns[0].TurnID, Type: protocol.EventTurnCompleted})
	waitForCondition(t, 2*time.Second, "FIFO head 1 dispatched", func() bool {
		ts, _, _, _ := w.snapshot()
		return len(ts) == 2 && ts[1].Prompt == "queued edited 1"
	})

	ts2, _, _, _ := w.snapshot()
	w.emitEvent(engine.Event{TurnID: ts2[1].TurnID, Type: protocol.EventTurnCompleted})
	waitForCondition(t, 2*time.Second, "FIFO head 2 dispatched", func() bool {
		ts, _, _, _ := w.snapshot()
		return len(ts) == 3 && ts[2].Prompt == "ws turn 2 edited"
	})

	ts3, _, _, _ := w.snapshot()
	w.emitEvent(engine.Event{TurnID: ts3[2].TurnID, Type: protocol.EventTurnCompleted})

	if cnt, _ := env.store.CountQueuedMessages(sess.SessionID); cnt != 0 {
		t.Fatalf("expected empty queue after FIFO drain, got %d", cnt)
	}

	// Verify EventQueueUpdated actions were persisted.
	evs, _ := env.store.ListEventsAfter(sess.SessionID, 0, 200)
	actions := map[string]bool{}
	for _, ev := range evs {
		if ev.Type == protocol.EventQueueUpdated {
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			if act, ok := p["action"].(string); ok {
				actions[act] = true
			}
		}
	}
	for _, want := range []string{"enqueued", "edited", "popped", "deleted", "dispatched"} {
		if !actions[want] {
			t.Fatalf("expected queue.updated action %q, saw %v", want, actions)
		}
	}
}

func TestCloudQueuePauseOnStopKillAndFailure(t *testing.T) {
	codexAd := &steerTestAdapter{id: engine.EngineCodexAppServer, midTurnSteer: true}
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Pause Test", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)

	// Start turn 1 and enqueue follow-up.
	r1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"active"}`))
	_ = decodeJSONBody(t, r1)
	rQ := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"wait safely"}`))
	_ = decodeJSONBody(t, rQ)

	// Manual interrupt MUST keep queued item in session_queue.
	if err := env.srv.interruptSession(context.Background(), sess.SessionID); err != nil {
		t.Fatalf("interruptSession: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if cnt, _ := env.store.CountQueuedMessages(sess.SessionID); cnt != 1 {
		t.Fatalf("expected queued item kept after interrupt, got %d", cnt)
	}

	// Start turn 2, fail it -> queued item MUST remain in session_queue.
	r2 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"will fail"}`))
	body2 := decodeJSONBody(t, r2)
	codexAd.lastWorker().emitEvent(engine.Event{
		TurnID:  body2["turn_id"].(string),
		Type:    protocol.EventTurnFailed,
		Payload: map[string]any{"error": "boom"},
	})
	time.Sleep(100 * time.Millisecond)
	if cnt, _ := env.store.CountQueuedMessages(sess.SessionID); cnt != 1 {
		t.Fatalf("expected queued item kept after turn.failed, got %d", cnt)
	}

	// Start turn 3, hardKillSession -> queued item MUST remain in session_queue.
	r3 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"will hard kill"}`))
	_ = decodeJSONBody(t, r3)
	_ = env.srv.hardKillSession(context.Background(), sess.SessionID)
	time.Sleep(100 * time.Millisecond)
	if cnt, _ := env.store.CountQueuedMessages(sess.SessionID); cnt != 1 {
		t.Fatalf("expected queued item kept after hardKillSession, got %d", cnt)
	}

	// Failed auto-dispatch re-queues item at front and emits system.notice warning.
	r4 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"trigger failed dispatch"}`))
	body4 := decodeJSONBody(t, r4)
	w := codexAd.lastWorker()
	w.mu.Lock()
	w.startTurnErr = errors.New("dispatch boom")
	w.mu.Unlock()
	w.emitEvent(engine.Event{TurnID: body4["turn_id"].(string), Type: protocol.EventTurnCompleted})
	waitForCondition(t, 2*time.Second, "queue_dispatch_failed system.notice", func() bool {
		evs, _ := env.store.ListEventsAfter(sess.SessionID, 0, 200)
		for _, ev := range evs {
			if ev.Type == protocol.EventSystemNotice && strings.Contains(string(ev.Payload), "queue_dispatch_failed") {
				return true
			}
		}
		return false
	})
	if cnt, _ := env.store.CountQueuedMessages(sess.SessionID); cnt != 1 {
		t.Fatalf("expected failed dispatch item requeued, got count=%d", cnt)
	}
}

func TestUniversalSteer_Idle_Native_And_InterruptResume(t *testing.T) {
	codexAd := &steerTestAdapter{id: engine.EngineCodexAppServer, midTurnSteer: true}
	claudeAd := &steerTestAdapter{id: engine.EngineClaudeCode, midTurnSteer: false, emitInterruptSync: true}
	opencodeAd := &steerTestAdapter{id: "opencode", midTurnSteer: false, emitInterruptSync: false}
	env := newQueueTestEnv(t, codexAd, claudeAd, opencodeAd)
	defer env.cleanup()

	// 1. queue.steer on IDLE session seamlessly starts a turn.
	idleSess, _ := env.srv.createSessionWithOpts("ws_q", "Idle Steer", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)
	rEnqIdle := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+idleSess.SessionID+"/queue", []byte(`{"prompt":"start from idle"}`))
	qidIdle := decodeJSONBody(t, rEnqIdle)["queue_item"].(map[string]any)["queue_id"].(string)
	rSteerIdle := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+idleSess.SessionID+"/queue/"+qidIdle+"/steer", nil)
	if rSteerIdle.StatusCode != http.StatusOK {
		t.Fatalf("idle queue.steer status %d", rSteerIdle.StatusCode)
	}
	steerIdleBody := decodeJSONBody(t, rSteerIdle)
	if steerIdleBody["mode"] != "started" || steerIdleBody["turn_id"] == "" {
		t.Fatalf("expected mode=started on idle queue.steer, got %+v", steerIdleBody)
	}

	// 2. Native MidTurnSteer on active codex-appserver turn.
	rEnqNative := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+idleSess.SessionID+"/queue", []byte(`{"prompt":"native steer note"}`))
	qidNative := decodeJSONBody(t, rEnqNative)["queue_item"].(map[string]any)["queue_id"].(string)
	rSteerNative := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+idleSess.SessionID+"/queue/"+qidNative+"/steer", nil)
	if rSteerNative.StatusCode != http.StatusOK {
		t.Fatalf("native queue.steer status %d", rSteerNative.StatusCode)
	}
	steerNativeBody := decodeJSONBody(t, rSteerNative)
	if steerNativeBody["mode"] != "native" {
		t.Fatalf("expected mode=native, got %+v", steerNativeBody)
	}
	wCodex := codexAd.lastWorker()
	_, steers, _, _ := wCodex.snapshot()
	if len(steers) != 1 || !strings.HasSuffix(steers[0], ":native steer note") {
		t.Fatalf("expected SteerTurn invoked, got %v", steers)
	}

	// 2b. Native MidTurnSteer race fallback when turn already finished.
	wCodex.mu.Lock()
	wCodex.steerErr = errors.New("no active turn")
	wCodex.mu.Unlock()
	rRace := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+idleSess.SessionID+"/steer", []byte(`{"text":"after race"}`))
	if rRace.StatusCode != http.StatusOK {
		t.Fatalf("race steer status %d", rRace.StatusCode)
	}
	raceBody := decodeJSONBody(t, rRace)
	if raceBody["mode"] != "started" {
		t.Fatalf("expected mode=started on steer race fallback, got %+v", raceBody)
	}

	// 3. Server-coordinated interrupt-and-resume steer on claude-code (synchronous EventTurnInterrupted).
	claudeSess, _ := env.srv.createSessionWithOpts("ws_q", "Claude Steer", engine.EngineClaudeCode, "", "ask", "high", "standard", false)
	rC1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+claudeSess.SessionID+"/turns", []byte(`{"prompt":"initial claude task"}`))
	c1TurnID := decodeJSONBody(t, rC1)["turn_id"].(string)
	wClaude := claudeAd.lastWorker()
	_, _, _, origThread := wClaude.snapshot()

	// Enqueue an extra item that must NOT be drained during steer handoff!
	rCq1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+claudeSess.SessionID+"/queue", []byte(`{"prompt":"do not drain during steer"}`))
	_ = decodeJSONBody(t, rCq1)
	rCq2 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+claudeSess.SessionID+"/queue", []byte(`{"prompt":"steer claude now"}`))
	qidClaudeSteer := decodeJSONBody(t, rCq2)["queue_item"].(map[string]any)["queue_id"].(string)

	rSteerClaude := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+claudeSess.SessionID+"/queue/"+qidClaudeSteer+"/steer", nil)
	if rSteerClaude.StatusCode != http.StatusOK {
		t.Fatalf("claude queue.steer status %d", rSteerClaude.StatusCode)
	}
	steerClaudeBody := decodeJSONBody(t, rSteerClaude)
	if steerClaudeBody["mode"] != "interrupt_resume" || steerClaudeBody["interrupted_turn_id"] != c1TurnID {
		t.Fatalf("unexpected claude steer body: %+v", steerClaudeBody)
	}
	cTurns, _, cInts, afterThread := wClaude.snapshot()
	if len(cInts) != 1 || cInts[0] != c1TurnID {
		t.Fatalf("expected InterruptTurn(%s), got %v", c1TurnID, cInts)
	}
	if afterThread != origThread {
		t.Fatalf("expected thread preserved (%s), got %s", origThread, afterThread)
	}
	if len(cTurns) != 2 || cTurns[1].Prompt != "steer claude now" {
		t.Fatalf("expected resumed turn with steer prompt, got %+v", cTurns)
	}
	if cnt, _ := env.store.CountQueuedMessages(claudeSess.SessionID); cnt != 1 {
		t.Fatalf("expected non-steered queued item untouched (1), got %d", cnt)
	}

	evsClaude, _ := env.store.ListEventsAfter(claudeSess.SessionID, 0, 200)
	var sawSteeredEvent, sawPrematureIdle bool
	for _, ev := range evsClaude {
		if ev.Type == protocol.EventTurnSteered && strings.Contains(string(ev.Payload), `"mode":"interrupt_resume"`) {
			sawSteeredEvent = true
		}
		if ev.Type == protocol.EventSessionStateChanged && strings.Contains(string(ev.Payload), `"state":"idle"`) {
			// Ignore the initial idle state emitted when the session was first created.
			if ev.TurnID != "" {
				sawPrematureIdle = true
			}
		}
	}
	if !sawSteeredEvent {
		t.Fatalf("expected EventTurnSteered with mode=interrupt_resume")
	}
	if sawPrematureIdle {
		t.Fatalf("interrupt_resume steer must NOT emit premature idle state_changed")
	}

	// 4. OpenCode delayed EventTurnInterrupted arriving AFTER resumed turn starts must not clobber activeTurns.
	ocSess, _ := env.srv.createSessionWithOpts("ws_q", "OpenCode Steer", "opencode", "", "ask", "high", "standard", false)
	rO1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+ocSess.SessionID+"/turns", []byte(`{"prompt":"initial opencode task"}`))
	o1TurnID := decodeJSONBody(t, rO1)["turn_id"].(string)
	wOC := opencodeAd.lastWorker()

	rSteerOC := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+ocSess.SessionID+"/steer", []byte(`{"text":"redirect opencode"}`))
	if rSteerOC.StatusCode != http.StatusOK {
		t.Fatalf("opencode steer status %d", rSteerOC.StatusCode)
	}
	ocBody := decodeJSONBody(t, rSteerOC)
	o2TurnID := ocBody["turn_id"].(string)
	if ocBody["mode"] != "interrupt_resume" || o2TurnID == "" || o2TurnID == o1TurnID {
		t.Fatalf("unexpected opencode steer body: %+v", ocBody)
	}

	// Delayed interrupt from o1TurnID arrives after o2TurnID is running.
	wOC.emitEvent(engine.Event{TurnID: o1TurnID, Type: protocol.EventTurnInterrupted})
	env.srv.workMu.Lock()
	activeAfterLateInt := env.srv.activeTurns[ocSess.SessionID]
	env.srv.workMu.Unlock()
	if activeAfterLateInt != o2TurnID {
		t.Fatalf("delayed interrupt clobbered active turn: got %q want %q", activeAfterLateInt, o2TurnID)
	}
	gotOC, _ := env.store.GetSession(ocSess.SessionID)
	if gotOC.State != protocol.SessionStateRunning {
		t.Fatalf("expected opencode session to remain running, got %s", gotOC.State)
	}
}

func TestConcurrentBusyTurnStartRaceSafety(t *testing.T) {
	codexAd := &steerTestAdapter{id: engine.EngineCodexAppServer, midTurnSteer: true}
	env := newQueueTestEnv(t, codexAd)
	defer env.cleanup()

	sess, _ := env.srv.createSessionWithOpts("ws_q", "Race Test", engine.EngineCodexAppServer, "", "ask", "high", "standard", false)

	const total = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	startedCount := 0
	queuedCount := 0

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := env.srv.startTurnOrEnqueue(context.Background(), sess.SessionID, "concurrent msg", nil, "", "", "", "", "")
			if err != nil {
				t.Errorf("call %d failed: %v", idx, err)
				return
			}
			mu.Lock()
			if res["queued"] == true {
				queuedCount++
			} else {
				startedCount++
			}
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	if startedCount != 1 || queuedCount != total-1 {
		t.Fatalf("expected 1 started and %d queued, got started=%d queued=%d", total-1, startedCount, queuedCount)
	}
	if cnt, _ := env.store.CountQueuedMessages(sess.SessionID); cnt != total-1 {
		t.Fatalf("expected %d rows in session_queue, got %d", total-1, cnt)
	}
}
