package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
)

// ShellAdapter implements Tier-3 lightweight workspace shell execution with L0-L3 approval enforcement.
type ShellAdapter struct{}

func (a *ShellAdapter) ID() string { return EngineShell }

func (a *ShellAdapter) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		ID:               EngineShell,
		Name:             "Workspace Shell",
		GranularApproval: true,
		PtyAttach:        true,
		ProtocolVersion:  "shell-v1",
		Available:        true,
	}
}

func (a *ShellAdapter) StartWorker(_ context.Context, cfg LaunchConfig, cb Callbacks) (Worker, error) {
	if cfg.ApprovalTimeout <= 0 {
		cfg.ApprovalTimeout = DefaultApprovalTimeout
	}
	return &shellWorker{
		cfg:       cfg,
		cb:        cb,
		approvals: make(map[string]chan string),
	}, nil
}

type shellWorker struct {
	cfg       LaunchConfig
	cb        Callbacks
	mu        sync.Mutex
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	approvals map[string]chan string
}

func (w *shellWorker) EngineID() string { return EngineShell }

func (w *shellWorker) StartThread(_ context.Context) (string, error) {
	return "sh_" + uuid.NewString(), nil
}
func (w *shellWorker) ResumeThread(_ context.Context, _ string) error { return nil }
func (w *shellWorker) ForkThread(_ context.Context, _ string) (string, error) {
	return "sh_" + uuid.NewString(), nil
}

func (w *shellWorker) StartTurn(_ context.Context, req TurnRequest) (string, error) {
	turnID := req.TurnID
	if turnID == "" {
		turnID = "trn_" + uuid.NewString()
	}
	cmdStr := strings.TrimSpace(req.Prompt)
	policy := req.ApprovalPolicy
	if policy == "" {
		policy = w.cfg.ApprovalPolicy
	}

	w.emit(protocol.EventTurnStarted, turnID, "", map[string]any{"prompt": cmdStr})

	go func() {
		risk := sandbox.ClassifyCommand(cmdStr, w.cfg.WorkspacePath)
		if !sandbox.ShouldAutoApprove(policy, risk.Level) {
			apprID := "apr_" + uuid.NewString()
			ch := make(chan string, 1)
			w.mu.Lock()
			w.approvals[apprID] = ch
			w.mu.Unlock()

			expiresAt := time.Now().Add(w.cfg.ApprovalTimeout).UnixMilli()
			if w.cb.OnApprovalRequest != nil {
				w.cb.OnApprovalRequest(ApprovalNotice{
					ApprovalID:  apprID,
					SessionID:   w.cfg.SessionID,
					TurnID:      turnID,
					Kind:        "command",
					Command:     cmdStr,
					RiskLevel:   string(risk.Level),
					RiskReasons: risk.Reasons,
					ExpiresAt:   expiresAt,
				})
			}
			w.emit(protocol.EventApprovalRequested, turnID, "", map[string]any{
				"approval_id":  apprID,
				"kind":         "command",
				"risk_level":   string(risk.Level),
				"risk_reasons": risk.Reasons,
				"command":      cmdStr,
				"expires_at":   expiresAt,
			})

			var decision string
			select {
			case decision = <-ch:
			case <-time.After(w.cfg.ApprovalTimeout):
				decision = "deny"
				if w.cb.OnApprovalResolved != nil {
					w.cb.OnApprovalResolved(apprID, decision, "timeout")
				}
				w.emit(protocol.EventApprovalResolved, turnID, "", map[string]any{
					"approval_id": apprID,
					"decision":    "deny",
					"resolved_by": "timeout",
				})
			}

			w.mu.Lock()
			delete(w.approvals, apprID)
			w.mu.Unlock()

			if mapDecisionToCodex(decision) == "decline" {
				w.emit(protocol.EventMessageCompleted, turnID, "msg_"+turnID, map[string]any{
					"text": fmt.Sprintf("Command declined (%s): %s", decision, cmdStr),
				})
				w.emit(protocol.EventTurnCompleted, turnID, "", map[string]any{"status": "declined"})
				return
			}
		}

		itemID := "cmd_" + uuid.NewString()
		w.emit(protocol.EventToolStarted, turnID, itemID, map[string]any{
			"kind":       "shell",
			"title":      cmdStr,
			"risk_level": string(risk.Level),
		})

		runCtx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(runCtx, "sh", "-c", cmdStr)
		if w.cfg.WorkspacePath != "" {
			cmd.Dir = w.cfg.WorkspacePath
		}
		cmd.Env = BuildSubprocessEnv(w.cfg)
		sandbox.ConfigureProcessGroup(cmd)

		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			cancel()
			w.emit(protocol.EventToolCompleted, turnID, itemID, map[string]any{"status": "failed", "error": err.Error()})
			w.emit(protocol.EventTurnFailed, turnID, "", map[string]any{"error": err.Error()})
			return
		}

		w.mu.Lock()
		w.cmd = cmd
		w.cancel = cancel
		w.mu.Unlock()

		var outBuf strings.Builder
		var wg sync.WaitGroup
		streamPipe := func(r io.Reader, name string) {
			defer wg.Done()
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				line := sc.Text() + "\n"
				outBuf.WriteString(line)
				w.emit(protocol.EventToolOutputDelta, turnID, itemID, map[string]any{
					"stream": name,
					"delta":  line,
				})
			}
		}
		wg.Add(2)
		go streamPipe(stdout, "stdout")
		go streamPipe(stderr, "stderr")
		wg.Wait()

		err := cmd.Wait()
		cancel()

		w.mu.Lock()
		w.cmd = nil
		w.cancel = nil
		w.mu.Unlock()

		exitCode := 0
		status := "completed"
		if err != nil {
			status = "failed"
			if ee, ok := err.(*exec.ExitError); ok {
				exitCode = ee.ExitCode()
			} else {
				exitCode = 1
			}
		}
		w.emit(protocol.EventToolCompleted, turnID, itemID, map[string]any{
			"kind":      "shell",
			"status":    status,
			"exit_code": exitCode,
			"output":    outBuf.String(),
		})
		w.emit(protocol.EventMessageCompleted, turnID, "msg_"+turnID, map[string]any{
			"text": fmt.Sprintf("Command exited with code %d", exitCode),
		})
		w.emit(protocol.EventTurnCompleted, turnID, "", map[string]any{"status": status, "exit_code": exitCode})
	}()

	return turnID, nil
}

func (w *shellWorker) SteerTurn(_ context.Context, _, _ string) error {
	return errors.New("steer unsupported in shell adapter")
}

func (w *shellWorker) InterruptTurn(_ context.Context, turnID string) error {
	w.mu.Lock()
	cmd := w.cmd
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = sandbox.KillProcessGroup(cmd.Process.Pid, 500*time.Millisecond)
	}
	w.emit(protocol.EventTurnInterrupted, turnID, "", map[string]any{"reason": "user_interrupt"})
	return nil
}

func (w *shellWorker) ResolveApproval(_ context.Context, approvalID, decision, _ string) error {
	w.mu.Lock()
	ch, ok := w.approvals[approvalID]
	w.mu.Unlock()
	if !ok {
		return fmt.Errorf("approval %s not pending", approvalID)
	}
	select {
	case ch <- decision:
	default:
	}
	if w.cb.OnApprovalResolved != nil {
		w.cb.OnApprovalResolved(approvalID, decision, "user")
	}
	w.emit(protocol.EventApprovalResolved, "", "", map[string]any{
		"approval_id": approvalID,
		"decision":    decision,
		"resolved_by": "user",
	})
	return nil
}

func (w *shellWorker) PID() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cmd != nil && w.cmd.Process != nil {
		return w.cmd.Process.Pid
	}
	return 0
}

func (w *shellWorker) Close() error {
	return w.InterruptTurn(context.Background(), "")
}

func (w *shellWorker) emit(evType, turnID, itemID string, payload map[string]any) {
	if w.cb.OnEvent != nil {
		w.cb.OnEvent(Event{
			SessionID: w.cfg.SessionID,
			TurnID:    turnID,
			ItemID:    itemID,
			Type:      evType,
			Payload:   payload,
		})
	}
}

// MockAdapter provides a deterministic zero-binary engine for integration tests and offline dry runs.
type MockAdapter struct{}

func (a *MockAdapter) ID() string { return EngineMock }

func (a *MockAdapter) Capabilities() EngineCapabilities {
	return EngineCapabilities{
		ID:               EngineMock,
		Name:             "Mock Agent Engine",
		MidTurnSteer:     true,
		ThreadFork:       true,
		StructuredDiff:   true,
		GranularApproval: true,
		CostTelemetry:    true,
		ProtocolVersion:  "mock-v1",
		Available:        true,
	}
}

func (a *MockAdapter) StartWorker(_ context.Context, cfg LaunchConfig, cb Callbacks) (Worker, error) {
	if cfg.ApprovalTimeout <= 0 {
		cfg.ApprovalTimeout = DefaultApprovalTimeout
	}
	return &mockWorker{
		cfg:       cfg,
		cb:        cb,
		approvals: make(map[string]chan string),
	}, nil
}

type mockWorker struct {
	cfg       LaunchConfig
	cb        Callbacks
	mu        sync.Mutex
	threadID  string
	steered   string
	approvals map[string]chan string
}

func (w *mockWorker) EngineID() string { return EngineMock }
func (w *mockWorker) PID() int         { return 0 }
func (w *mockWorker) Close() error     { return nil }

func (w *mockWorker) StartThread(_ context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.threadID == "" {
		w.threadID = "mock_thr_" + uuid.NewString()
	}
	return w.threadID, nil
}

func (w *mockWorker) ResumeThread(_ context.Context, threadID string) error {
	w.mu.Lock()
	w.threadID = threadID
	w.mu.Unlock()
	return nil
}

func (w *mockWorker) ForkThread(_ context.Context, _ string) (string, error) {
	return "mock_fork_" + uuid.NewString(), nil
}

func (w *mockWorker) StartTurn(_ context.Context, req TurnRequest) (string, error) {
	turnID := req.TurnID
	if turnID == "" {
		turnID = "trn_" + uuid.NewString()
	}
	go func() {
		w.emit(protocol.EventTurnStarted, turnID, "", map[string]any{"prompt": req.Prompt})
		w.emit(protocol.EventPlanUpdated, turnID, "", map[string]any{
			"steps": []map[string]any{
				{"id": "1", "title": "Inspect workspace", "status": "completed"},
				{"id": "2", "title": "Respond to user request", "status": "in_progress"},
			},
		})
		w.emit(protocol.EventReasoningDelta, turnID, "rsn_"+turnID, map[string]any{"delta": "Analyzing request..."})
		w.emit(protocol.EventReasoningCompleted, turnID, "rsn_"+turnID, map[string]any{"text": "Analyzing request..."})

		// If prompt begins with "[approve:<cmd>]", simulate a pending approval workflow.
		if strings.HasPrefix(req.Prompt, "[approve:") {
			end := strings.IndexByte(req.Prompt, ']')
			cmd := "npm install demo"
			if end > len("[approve:") {
				cmd = req.Prompt[len("[approve:"):end]
			}
			risk := sandbox.ClassifyCommand(cmd, w.cfg.WorkspacePath)
			apprID := "apr_" + uuid.NewString()
			ch := make(chan string, 1)
			w.mu.Lock()
			w.approvals[apprID] = ch
			w.mu.Unlock()

			expiresAt := time.Now().Add(w.cfg.ApprovalTimeout).UnixMilli()
			if w.cb.OnApprovalRequest != nil {
				w.cb.OnApprovalRequest(ApprovalNotice{
					ApprovalID:  apprID,
					SessionID:   w.cfg.SessionID,
					TurnID:      turnID,
					Kind:        "command",
					Command:     cmd,
					RiskLevel:   string(risk.Level),
					RiskReasons: risk.Reasons,
					ExpiresAt:   expiresAt,
				})
			}
			w.emit(protocol.EventApprovalRequested, turnID, "", map[string]any{
				"approval_id":  apprID,
				"kind":         "command",
				"risk_level":   string(risk.Level),
				"risk_reasons": risk.Reasons,
				"command":      cmd,
				"expires_at":   expiresAt,
			})
			select {
			case dec := <-ch:
				w.emit(protocol.EventMessageCompleted, turnID, "msg_"+turnID, map[string]any{
					"text": fmt.Sprintf("Mock approval result: %s for %s", dec, cmd),
				})
			case <-time.After(w.cfg.ApprovalTimeout):
				w.emit(protocol.EventApprovalResolved, turnID, "", map[string]any{
					"approval_id": apprID,
					"decision":    "deny",
					"resolved_by": "timeout",
				})
				w.emit(protocol.EventMessageCompleted, turnID, "msg_"+turnID, map[string]any{
					"text": "Mock approval timed out",
				})
			}
			w.emit(protocol.EventTurnCompleted, turnID, "", map[string]any{"status": "completed"})
			return
		}

		reply := "Mock response for: " + req.Prompt
		w.emit(protocol.EventMessageDelta, turnID, "msg_"+turnID, map[string]any{"delta": reply})
		w.emit(protocol.EventMessageCompleted, turnID, "msg_"+turnID, map[string]any{"text": reply})
		w.emit(protocol.EventUsageMetrics, turnID, "", map[string]any{
			"input_tokens":  120,
			"output_tokens": 42,
			"estimated_usd": 0.001,
			"provider_id":   w.cfg.ProviderID,
			"model_id":      w.cfg.ModelID,
		})
		w.emit(protocol.EventTurnCompleted, turnID, "", map[string]any{"status": "completed"})
	}()
	return turnID, nil
}

func (w *mockWorker) SteerTurn(_ context.Context, turnID, text string) error {
	w.mu.Lock()
	w.steered = text
	w.mu.Unlock()
	w.emit(protocol.EventTurnSteered, turnID, "", map[string]any{"text": text})
	return nil
}

func (w *mockWorker) InterruptTurn(_ context.Context, turnID string) error {
	w.emit(protocol.EventTurnInterrupted, turnID, "", map[string]any{"reason": "user_interrupt"})
	return nil
}

func (w *mockWorker) ResolveApproval(_ context.Context, approvalID, decision, _ string) error {
	w.mu.Lock()
	ch, ok := w.approvals[approvalID]
	delete(w.approvals, approvalID)
	w.mu.Unlock()
	if !ok {
		return fmt.Errorf("approval %s not pending", approvalID)
	}
	ch <- decision
	if w.cb.OnApprovalResolved != nil {
		w.cb.OnApprovalResolved(approvalID, decision, "user")
	}
	w.emit(protocol.EventApprovalResolved, "", "", map[string]any{
		"approval_id": approvalID,
		"decision":    decision,
		"resolved_by": "user",
	})
	return nil
}

func (w *mockWorker) emit(evType, turnID, itemID string, payload map[string]any) {
	if w.cb.OnEvent != nil {
		w.cb.OnEvent(Event{
			SessionID: w.cfg.SessionID,
			TurnID:    turnID,
			ItemID:    itemID,
			Type:      evType,
			Payload:   payload,
		})
	}
}
