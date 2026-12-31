package httpapi

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
)

type policyTestWorker struct {
	mu       sync.Mutex
	policies []string
	resolved []struct{ id, decision, steer string }
	cb       engine.Callbacks
}

func (w *policyTestWorker) EngineID() string                            { return "policy-mock" }
func (w *policyTestWorker) StartThread(context.Context) (string, error) { return "thr_pol", nil }
func (w *policyTestWorker) ResumeThread(context.Context, string) error  { return nil }
func (w *policyTestWorker) ForkThread(context.Context, string) (string, error) {
	return "thr_fork", nil
}
func (w *policyTestWorker) StartTurn(context.Context, engine.TurnRequest) (string, error) {
	return "trn_pol_1", nil
}
func (w *policyTestWorker) SteerTurn(context.Context, string, string) error { return nil }
func (w *policyTestWorker) InterruptTurn(context.Context, string) error     { return nil }
func (w *policyTestWorker) ResolveApproval(_ context.Context, approvalID, decision, steerText string) error {
	w.mu.Lock()
	w.resolved = append(w.resolved, struct{ id, decision, steer string }{approvalID, decision, steerText})
	w.mu.Unlock()
	return nil
}
func (w *policyTestWorker) SetApprovalPolicy(policy string) {
	w.mu.Lock()
	w.policies = append(w.policies, policy)
	w.mu.Unlock()
}
func (w *policyTestWorker) PID() int     { return 0 }
func (w *policyTestWorker) Close() error { return nil }

type policyTestAdapter struct {
	mu         sync.Mutex
	lastWorker *policyTestWorker
}

func (a *policyTestAdapter) ID() string { return "policy-mock" }
func (a *policyTestAdapter) Capabilities() engine.EngineCapabilities {
	return engine.EngineCapabilities{ID: "policy-mock", Name: "Policy Mock", GranularApproval: true, Available: true}
}
func (a *policyTestAdapter) StartWorker(_ context.Context, _ engine.LaunchConfig, cb engine.Callbacks) (engine.Worker, error) {
	w := &policyTestWorker{cb: cb}
	a.mu.Lock()
	a.lastWorker = w
	a.mu.Unlock()
	return w, nil
}

func TestHTTPAPIMidTurnPolicySwitchQueueSyncAndDefenseInDepth(t *testing.T) {
	ad := &policyTestAdapter{}
	env := newQueueTestEnv(t, ad)
	defer env.cleanup()

	sess, err := env.srv.createSessionWithOpts("ws_q", "Policy Switch", "policy-mock", "", "on-request", "high", "standard", false)
	if err != nil {
		t.Fatalf("createSessionWithOpts: %v", err)
	}
	if sess.ApprovalPolicy != "ask" {
		t.Fatalf("expected normalized approval_policy=ask, got %q", sess.ApprovalPolicy)
	}

	// Start turn so worker is active.
	rStart := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/turns", []byte(`{"prompt":"start"}`))
	if rStart.StatusCode != http.StatusAccepted {
		t.Fatalf("start turn HTTP %d", rStart.StatusCode)
	}
	_ = decodeJSONBody(t, rStart)

	ad.mu.Lock()
	w := ad.lastWorker
	ad.mu.Unlock()
	if w == nil {
		t.Fatalf("expected active policyTestWorker")
	}

	// Enqueue 2 items: one explicit "ask", one omitted "".
	rQ1 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/queue", []byte(`{"prompt":"q_explicit","approval_policy":"ask"}`))
	q1ID := decodeJSONBody(t, rQ1)["queue_item"].(map[string]any)["queue_id"].(string)
	rQ2 := env.doAuthed(http.MethodPost, "/api/v1/sessions/"+sess.SessionID+"/queue", []byte(`{"prompt":"q_inherit"}`))
	q2ID := decodeJSONBody(t, rQ2)["queue_item"].(map[string]any)["queue_id"].(string)

	// Emit one L2 command approval and one user_input request.
	env.srv.handleEngineApprovalRequest(engine.ApprovalNotice{
		ApprovalID: "apr_l2",
		SessionID:  sess.SessionID,
		TurnID:     "trn_pol_1",
		Kind:       "command",
		RiskLevel:  "L2",
		Command:    "curl https://example.com",
	})
	env.srv.handleEngineApprovalRequest(engine.ApprovalNotice{
		ApprovalID: "apr_input",
		SessionID:  sess.SessionID,
		TurnID:     "trn_pol_1",
		Kind:       "user_input",
		RiskLevel:  "L1",
		Command:    "Pick one",
	})

	// PATCH session to "fullbypass" alias -> normalizes to "full_bypass", updates live worker,
	// syncs q_explicit, auto-releases apr_l2, leaves apr_input pending (session stays waiting_input).
	rPatch := env.doAuthed(http.MethodPatch, "/api/v1/sessions/"+sess.SessionID, []byte(`{"approval_policy":"fullbypass"}`))
	if rPatch.StatusCode != http.StatusOK {
		t.Fatalf("patch approval_policy HTTP %d", rPatch.StatusCode)
	}
	patchBody := decodeJSONBody(t, rPatch)
	if patchBody["approval_policy"] != "full_bypass" {
		t.Fatalf("expected approval_policy=full_bypass, got %v", patchBody["approval_policy"])
	}
	if patchBody["state"] != protocol.SessionStateWaitingInput {
		t.Fatalf("expected state=waiting_input while user_input remains pending, got %v", patchBody["state"])
	}

	w.mu.Lock()
	pols := append([]string(nil), w.policies...)
	resCopy := append([]struct{ id, decision, steer string }(nil), w.resolved...)
	w.mu.Unlock()
	if len(pols) == 0 || pols[len(pols)-1] != "full_bypass" {
		t.Fatalf("expected worker.SetApprovalPolicy(full_bypass), got %v", pols)
	}
	var sawAutoL2 bool
	for _, r := range resCopy {
		if r.id == "apr_l2" && r.decision == "allow_session" {
			sawAutoL2 = true
		}
		if r.id == "apr_input" {
			t.Fatalf("user_input MUST NEVER be auto-approved: %+v", resCopy)
		}
	}
	if !sawAutoL2 {
		t.Fatalf("expected apr_l2 auto-approved with allow_session, got %+v", resCopy)
	}

	// Verify queued item sync.
	q1, _ := env.store.GetQueuedMessage(sess.SessionID, q1ID)
	q2, _ := env.store.GetQueuedMessage(sess.SessionID, q2ID)
	if q1.ApprovalPolicy != "full_bypass" {
		t.Fatalf("expected q1 explicit approval_policy synced to full_bypass, got %q", q1.ApprovalPolicy)
	}
	if q2.ApprovalPolicy != "" {
		t.Fatalf("expected q2 blank approval_policy left blank to inherit, got %q", q2.ApprovalPolicy)
	}

	// Resolving the final pending user_input returns session to running (active turn exists).
	if err := env.srv.respondApprovalWithAnswers(context.Background(), "apr_input", sess.SessionID, "allow_once", "", "dev_1", map[string][]string{"q": {"a"}}); err != nil {
		t.Fatalf("respondApprovalWithAnswers: %v", err)
	}
	afterInput, _ := env.store.GetSession(sess.SessionID)
	if afterInput.State != protocol.SessionStateRunning {
		t.Fatalf("expected state=running after resolving final pending input, got %q", afterInput.State)
	}

	// Defense-in-depth: L3 notice arriving while session is full_bypass is auto-approved without saving pending row.
	env.srv.handleEngineApprovalRequest(engine.ApprovalNotice{
		ApprovalID: "apr_l3_dod",
		SessionID:  sess.SessionID,
		TurnID:     "trn_pol_1",
		Kind:       "command",
		RiskLevel:  "L3",
		Command:    "rm -rf /",
	})
	pending, _ := env.store.ListPendingApprovals(sess.SessionID)
	if len(pending) != 0 {
		t.Fatalf("expected no pending approvals after full_bypass defense-in-depth, got %+v", pending)
	}

	// Switching to plan auto-denies incoming L1 notice immediately.
	rPlan := env.doAuthed(http.MethodPatch, "/api/v1/sessions/"+sess.SessionID, []byte(`{"approval_policy":"plan"}`))
	_ = decodeJSONBody(t, rPlan)
	env.srv.handleEngineApprovalRequest(engine.ApprovalNotice{
		ApprovalID: "apr_plan_dod",
		SessionID:  sess.SessionID,
		TurnID:     "trn_pol_1",
		Kind:       "file_change",
		RiskLevel:  "L1",
		Command:    "edit main.go",
	})
	w.mu.Lock()
	var sawPlanDeny bool
	for _, r := range w.resolved {
		if r.id == "apr_plan_dod" && r.decision == "deny" && strings.Contains(r.steer, "Plan mode") {
			sawPlanDeny = true
		}
	}
	w.mu.Unlock()
	if !sawPlanDeny {
		t.Fatalf("expected apr_plan_dod auto-denied by defense-in-depth")
	}
}
