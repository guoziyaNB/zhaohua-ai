package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/protocol"
)

func TestWriteCodexConfigTOMLAndNoProxyEnv(t *testing.T) {
	home := t.TempDir()
	cfg := LaunchConfig{
		WorkspacePath:  t.TempDir(),
		CodexHome:      home,
		ProxyAddr:      "127.0.0.1:42100",
		ProviderID:     "p-anthropic",
		ModelID:        "claude-sonnet-4",
		SessionToken:   "mht_v1.s1.deadbeef",
		ApprovalPolicy: "ask",
		MCPServers: []MCPProxyTarget{
			{ID: "mcp-github", Name: "GitHub", URL: "http://127.0.0.1:42100/mcp/mcp-github"},
		},
	}

	path, err := WriteCodexConfigTOML(cfg)
	if err != nil {
		t.Fatalf("WriteCodexConfigTOML: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		`base_url = "http://127.0.0.1:42100/p/p-anthropic/v1"`,
		`wire_api = "responses"`,
		`env_key = "MEWHUB_SESSION_TOKEN"`,
		`[mcp_servers.mcp-github]`,
		`url = "http://127.0.0.1:42100/mcp/mcp-github"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("config.toml missing %q:\n%s", want, text)
		}
	}

	t.Setenv("OPENAI_API_KEY", "sk-must-not-leak")
	t.Setenv("CODEX_API_KEY", "sk-codex-must-not-leak")
	t.Setenv("OPENROUTER_API_KEY", "sk-or-must-not-leak")
	t.Setenv("DEEPSEEK_API_KEY", "sk-ds-must-not-leak")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "ant-must-not-leak")
	cfg.ExtraEnv = []string{"CODEX_API_KEY=extra-secret", "SAFE_EXTRA=ok"}
	env := BuildSubprocessEnv(cfg)
	var sawNoProxy, sawToken, sawSafeExtra bool
	for _, kv := range env {
		for _, banned := range []string{"OPENAI_API_KEY=", "CODEX_API_KEY=", "OPENROUTER_API_KEY=", "DEEPSEEK_API_KEY=", "ANTHROPIC_AUTH_TOKEN="} {
			if strings.HasPrefix(kv, banned) {
				t.Fatalf("%s leaked into subprocess env: %q", banned, kv)
			}
		}
		if kv == "NO_PROXY=127.0.0.1,localhost,::1,*.mewhub.internal" {
			sawNoProxy = true
		}
		if kv == "MEWHUB_SESSION_TOKEN=mht_v1.s1.deadbeef" {
			sawToken = true
		}
		if kv == "SAFE_EXTRA=ok" {
			sawSafeExtra = true
		}
	}
	if !sawNoProxy || !sawToken || !sawSafeExtra {
		t.Fatalf("missing required env vars: noProxy=%v token=%v safeExtra=%v", sawNoProxy, sawToken, sawSafeExtra)
	}
}

func TestCodexAppServerFullLifecycleApprovalTimeoutAndIdleWake(t *testing.T) {
	// Build a fake `codex` script using python3 to simulate `codex app-server --listen stdio://`.
	fakeBin := filepath.Join(t.TempDir(), "fake-codex")
	script := `#!/usr/bin/env python3
import sys, json

resumed = []
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    m = msg.get("method")
    rid = msg.get("id")
    params = msg.get("params") or {}
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"serverInfo":{"name":"fake-codex"}}}), flush=True)
    elif m == "thread/start":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"thread":{"id":"thr_real_1"}}}), flush=True)
    elif m == "thread/resume":
        resumed.append(params.get("threadId"))
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"thread":{"id":params.get("threadId")}}}), flush=True)
        print(json.dumps({"jsonrpc":"2.0","method":"turn/plan/updated","params":{"steps":[{"id":"resumed","title":"Resumed "+str(params.get("threadId")),"status":"completed"}]}}), flush=True)
    elif m == "thread/fork":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"thread":{"id":"thr_fork_2"}}}), flush=True)
    elif m == "turn/start":
        prompt = params["input"][0]["text"]
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"turn":{"id":"trn_1"}}}), flush=True)
        print(json.dumps({"jsonrpc":"2.0","method":"turn/started","params":{"turnId":"trn_1"}}), flush=True)
        if prompt == "trigger_approval":
            # Server-initiated approval request for L2 command.
            print(json.dumps({"jsonrpc":"2.0","id":"srv_apr_1","method":"item/commandExecution/requestApproval","params":{"turnId":"trn_1","command":"npm install express"}}), flush=True)
            # Wait for daemon's response on stdin.
            ans = json.loads(sys.stdin.readline())
            dec = ans.get("result", {}).get("decision", "unknown")
            print(json.dumps({"jsonrpc":"2.0","method":"item/completed","params":{"turnId":"trn_1","item":{"id":"m_apr","type":"agentMessage","text":"decision="+dec}}}), flush=True)
            print(json.dumps({"jsonrpc":"2.0","method":"turn/completed","params":{"turnId":"trn_1","status":"completed"}}), flush=True)
        else:
            print(json.dumps({"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"turnId":"trn_1","itemId":"m1","delta":"draft"}}), flush=True)
            print(json.dumps({"jsonrpc":"2.0","method":"item/completed","params":{"turnId":"trn_1","item":{"id":"m1","type":"agentMessage","text":"authoritative final"}}}), flush=True)
            print(json.dumps({"jsonrpc":"2.0","method":"turn/completed","params":{"turnId":"trn_1","status":"completed"}}), flush=True)
    elif m == "turn/steer":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"ok":True}}), flush=True)
    elif m == "turn/interrupt":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"ok":True}}), flush=True)
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	var mu sync.Mutex
	var events []Event
	var pending []ApprovalNotice

	adapter := &CodexAppServerAdapter{DefaultBinaryPath: fakeBin}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:        "ses_1",
		WorkspacePath:    t.TempDir(),
		CodexHome:        t.TempDir(),
		ProxyAddr:        "127.0.0.1:41901",
		ProviderID:       "p-openai",
		SessionToken:     "mht_v1.s1.abc",
		ApprovalPolicy:   "ask",
		ApprovalTimeout:  150 * time.Millisecond, // fast timeout test!
		IdleSleepTimeout: 250 * time.Millisecond, // fast idle sleep test!
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		OnApprovalRequest: func(req ApprovalNotice) {
			mu.Lock()
			pending = append(pending, req)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()

	// 1. Start thread & normal turn -> verify authoritative item/completed message.
	tid, err := w.StartThread(context.Background())
	if err != nil || tid != "thr_real_1" {
		t.Fatalf("StartThread: tid=%q err=%v", tid, err)
	}
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "hello"}); err != nil {
		t.Fatalf("StartTurn 1: %v", err)
	}

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventMessageCompleted && e.Payload["text"] == "authoritative final" {
				return true
			}
		}
		return false
	}, "authoritative item/completed event")

	// 2. Trigger L2 approval and let the timeout fire -> auto-replies "decline" to prevent zombie worker!
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "trigger_approval"}); err != nil {
		t.Fatalf("StartTurn approval: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventMessageCompleted && e.Payload["text"] == "decision=decline" {
				return true
			}
		}
		return false
	}, "approval timeout auto-decline")

	// 3. Wait for idle sleep (250ms) and verify worker sleeps silently (PID == 0, no idle sleep notice).
	waitFor(t, 2*time.Second, func() bool {
		return w.PID() == 0
	}, "idle sleep process shutdown")
	mu.Lock()
	for _, e := range events {
		if e.Type == protocol.EventSystemNotice {
			code, _ := e.Payload["code"].(string)
			msg, _ := e.Payload["message"].(string)
			if code == "worker_idle_sleep" || strings.Contains(strings.ToLower(msg), "idle sleep") {
				mu.Unlock()
				t.Fatalf("unexpected idle sleep system.notice: %+v", e)
			}
		}
	}
	mu.Unlock()

	// 4. Transparent wake: next turn respawns process and calls thread/resume with "thr_real_1"!
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "wake up"}); err != nil {
		t.Fatalf("StartTurn after wake: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventPlanUpdated {
				return true
			}
		}
		return false
	}, "transparent thread/resume on wake")
}

func TestShellAdapterExecutesL0AndGatesL3(t *testing.T) {
	var mu sync.Mutex
	var events []Event
	var aprCh = make(chan ApprovalNotice, 1)

	ad := &ShellAdapter{}
	w, err := ad.StartWorker(context.Background(), LaunchConfig{
		SessionID:       "ses_sh",
		WorkspacePath:   t.TempDir(),
		ApprovalPolicy:  "sandbox_auto",
		ApprovalTimeout: 2 * time.Second,
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		OnApprovalRequest: func(req ApprovalNotice) {
			aprCh <- req
		},
	})
	if err != nil {
		t.Fatalf("StartWorker shell: %v", err)
	}
	defer w.Close()

	// L0 command runs immediately without approval.
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "echo hello-shell"}); err != nil {
		t.Fatalf("StartTurn L0: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventToolCompleted && strings.Contains(firstString(e.Payload, "output"), "hello-shell") {
				return true
			}
		}
		return false
	}, "L0 shell output")

	// L3 command MUST request approval even under sandbox_auto!
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "sudo echo nope"}); err != nil {
		t.Fatalf("StartTurn L3: %v", err)
	}
	select {
	case req := <-aprCh:
		if req.RiskLevel != "L3" {
			t.Fatalf("expected L3 risk, got %s", req.RiskLevel)
		}
		_ = w.ResolveApproval(context.Background(), req.ApprovalID, "deny", "")
	case <-time.After(2 * time.Second):
		t.Fatalf("expected L3 approval request")
	}
}

func TestCodexAppServer0180NotificationsAndTurnMeta(t *testing.T) {
	var mu sync.Mutex
	var events []Event

	w := &codexAppServerWorker{
		cfg: LaunchConfig{
			SessionID: "ses_0180",
		},
		cb: Callbacks{
			OnEvent: func(ev Event) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		},
		pendingTurns: make(map[string]*pendingTurnMeta),
	}

	// 1. Nested error with willRetry: true -> warning codex_retrying with message + additionalDetails.
	w.handleNotification("error", []byte(`{
		"turnId":"trn_retry_1",
		"willRetry":true,
		"error":{"message":"Upstream temporarily unavailable","additionalDetails":"HTTP 503"}
	}`))
	// 2. Non-retrying error -> error codex_error.
	w.handleNotification("error", []byte(`{
		"turnId":"trn_retry_1",
		"willRetry":false,
		"error":{"message":"Model not supported"}
	}`))
	// 3. Blank error notifications MUST be skipped completely.
	w.handleNotification("error", []byte(`{"error":{"message":"   "},"willRetry":true}`))
	w.handleNotification("error", []byte(`{}`))

	// 4. Nested turn/completed with turn.status == "failed" and turn.error.message.
	w.handleNotification("turn/completed", []byte(`{
		"turn":{
			"id":"trn_nested_fail",
			"status":"failed",
			"error":{"message":"Model \"uuid\" is not supported","additionalDetails":"HTTP 404"}
		}
	}`))
	// 5. Nested turn/completed with interrupted status.
	w.handleNotification("turn/completed", []byte(`{
		"turn":{"id":"trn_nested_int","status":"interrupted"}
	}`))

	// 6. item/completed userMessage / user_message MUST be ignored (never tool.completed).
	w.handleNotification("item/completed", []byte(`{"turnId":"t1","item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"hi"}]}}`))
	w.handleNotification("item/completed", []byte(`{"turnId":"t1","item":{"id":"u2","type":"user_message","text":"hi2"}}`))

	// 7. Nested agentMessage.content[] and reasoning.summary[].
	w.handleNotification("item/completed", []byte(`{
		"turnId":"t1",
		"item":{"id":"a1","type":"agentMessage","content":[{"type":"text","text":"First"},{"type":"text","text":"Second"}]}
	}`))
	w.handleNotification("item/completed", []byte(`{
		"turnId":"t1",
		"item":{"id":"r1","type":"reasoning","summary":[{"type":"summary_text","text":"Step A"},{"type":"summary_text","text":"Step B"}]}
	}`))

	// 8. item/started normalizes case and includes call_id + args_preview.
	w.handleNotification("item/started", []byte(`{"turnId":"t1","item":{"id":"cmd_1","type":"commandExecution","command":"ls -la"}}`))
	w.handleNotification("item/started", []byte(`{"turnId":"t1","item":{"id":"ws_1","type":"webSearch","query":"mewhub codex"}}`))

	// 9. fileChange extracts changes -> files preserving path/diff/status/added/removed and emits tool.completed with call_id.
	w.handleNotification("item/completed", []byte(`{
		"turnId":"t1",
		"item":{
			"id":"fc_1",
			"type":"fileChange",
			"status":"completed",
			"changes":[{"path":"main.go","kind":{"type":"update"},"diff":"@@ -1 +1 @@\n-a\n+b","added":1,"removed":1}]
		}
	}`))

	// 10. Pending turn metadata attached once to turn/started (and not duplicated).
	meta := &pendingTurnMeta{
		prompt:      "hello codex",
		images:      []string{"data:image/png;base64,aaa"},
		clientMsgID: "cmsg-1",
	}
	w.pendingTurns["trn_meta_1"] = meta
	w.lastPendingTurn = meta
	w.handleNotification("turn/started", []byte(`{"turn":{"id":"trn_meta_1"}}`))
	w.handleNotification("turn/started", []byte(`{"turn":{"id":"trn_meta_1"}}`))

	// Helper checks for []string.
	if got := extractNestedText(map[string]any{"summary": []string{"one", "two"}}, "summary"); got != "one\ntwo" {
		t.Fatalf("extractNestedText([]string) = %q, want %q", got, "one\ntwo")
	}

	mu.Lock()
	defer mu.Unlock()

	var (
		sawRetrying, sawFatalErr, sawFailedTurn, sawInterrupted bool
		sawAgentMsg, sawReasoning                               bool
		sawCmdStart, sawSearchStart                             bool
		sawFileDiff, sawFileToolDone                            bool
		turnStartedWithPrompt, turnStartedTotal                 int
	)
	for _, ev := range events {
		switch ev.Type {
		case protocol.EventSystemNotice:
			msg, _ := ev.Payload["message"].(string)
			if strings.TrimSpace(msg) == "" {
				t.Fatalf("unexpected blank system.notice: %+v", ev.Payload)
			}
			if ev.Payload["code"] == "codex_retrying" && ev.Payload["severity"] == "warning" && ev.Payload["will_retry"] == true &&
				strings.Contains(msg, "Upstream temporarily unavailable") && strings.Contains(msg, "HTTP 503") {
				sawRetrying = true
			}
			if ev.Payload["code"] == "codex_error" && ev.Payload["severity"] == "error" && msg == "Model not supported" {
				sawFatalErr = true
			}
		case protocol.EventTurnFailed:
			if ev.TurnID == "trn_nested_fail" && ev.Payload["status"] == "failed" &&
				strings.Contains(firstString(ev.Payload, "error"), "HTTP 404") &&
				ev.Payload["error"] == ev.Payload["message"] {
				sawFailedTurn = true
			}
		case protocol.EventTurnInterrupted:
			if ev.TurnID == "trn_nested_int" {
				sawInterrupted = true
			}
		case protocol.EventMessageCompleted:
			if ev.ItemID == "a1" && ev.Payload["text"] == "First\nSecond" {
				sawAgentMsg = true
			}
		case protocol.EventReasoningCompleted:
			if ev.ItemID == "r1" && ev.Payload["text"] == "Step A\nStep B" {
				sawReasoning = true
			}
		case protocol.EventToolStarted:
			if ev.ItemID == "cmd_1" && ev.Payload["call_id"] == "cmd_1" && ev.Payload["kind"] == "shell" && ev.Payload["args_preview"] == "ls -la" {
				sawCmdStart = true
			}
			if ev.ItemID == "ws_1" && ev.Payload["call_id"] == "ws_1" && ev.Payload["kind"] == "web_search" && ev.Payload["args_preview"] == "mewhub codex" {
				sawSearchStart = true
			}
		case protocol.EventFileDiffUpdated:
			if ev.ItemID == "fc_1" {
				files, ok := ev.Payload["files"].([]map[string]any)
				if ok && len(files) == 1 && files[0]["path"] == "main.go" && files[0]["status"] == "update" && files[0]["diff"] != "" {
					sawFileDiff = true
				}
			}
		case protocol.EventToolCompleted:
			if ev.ItemID == "u1" || ev.ItemID == "u2" {
				t.Fatalf("userMessage must not emit tool.completed: %+v", ev)
			}
			if ev.ItemID == "fc_1" && ev.Payload["call_id"] == "fc_1" && ev.Payload["kind"] == "file_edit" {
				sawFileToolDone = true
			}
		case protocol.EventTurnStarted:
			turnStartedTotal++
			if ev.TurnID == "trn_meta_1" && ev.Payload["prompt"] == "hello codex" && ev.Payload["text"] == "hello codex" && ev.Payload["client_msg_id"] == "cmsg-1" {
				turnStartedWithPrompt++
			}
		}
	}

	if !sawRetrying || !sawFatalErr {
		t.Fatalf("error notices mismatch: retrying=%v fatal=%v events=%+v", sawRetrying, sawFatalErr, events)
	}
	if !sawFailedTurn || !sawInterrupted {
		t.Fatalf("turn completion mismatch: failed=%v interrupted=%v events=%+v", sawFailedTurn, sawInterrupted, events)
	}
	if !sawAgentMsg || !sawReasoning {
		t.Fatalf("nested text extraction mismatch: agent=%v reasoning=%v events=%+v", sawAgentMsg, sawReasoning, events)
	}
	if !sawCmdStart || !sawSearchStart {
		t.Fatalf("item/started mismatch: cmd=%v search=%v events=%+v", sawCmdStart, sawSearchStart, events)
	}
	if !sawFileDiff || !sawFileToolDone {
		t.Fatalf("fileChange mismatch: diff=%v toolDone=%v events=%+v", sawFileDiff, sawFileToolDone, events)
	}
	if turnStartedTotal != 2 || turnStartedWithPrompt != 1 {
		t.Fatalf("expected 2 turn/started events with prompt attached exactly once, got total=%d withPrompt=%d", turnStartedTotal, turnStartedWithPrompt)
	}
}

func TestWriteCodexConfigTOMLPoliciesEffortAndUltra(t *testing.T) {
	// full_bypass -> never + danger-full-access + no network disabled + ultra multi_agent + effort high
	homeBypass := t.TempDir()
	pathBypass, err := WriteCodexConfigTOML(LaunchConfig{
		CodexHome:       homeBypass,
		ApprovalPolicy:  "full_bypass",
		ReasoningEffort: "high",
		ExecutionTier:   "ultra",
		SandboxNetwork:  false,
	})
	if err != nil {
		t.Fatalf("WriteCodexConfigTOML full_bypass: %v", err)
	}
	rawBypass, _ := os.ReadFile(pathBypass)
	txtBypass := string(rawBypass)
	for _, want := range []string{
		`approval_policy = "never"`,
		`sandbox_mode = "danger-full-access"`,
		`web_search = "live"`,
		`model_reasoning_effort = "high"`,
		`[features]`,
		`multi_agent_v2 = true`,
	} {
		if !strings.Contains(txtBypass, want) {
			t.Fatalf("full_bypass config.toml missing %q:\n%s", want, txtBypass)
		}
	}
	if strings.Contains(txtBypass, "\nmulti_agent = true") {
		t.Fatalf("full_bypass config.toml must not emit deprecated multi_agent = true:\n%s", txtBypass)
	}
	if strings.Contains(txtBypass, "network_access = false") {
		t.Fatalf("full_bypass must NOT disable sandbox network:\n%s", txtBypass)
	}
	for _, kv := range BuildSubprocessEnv(LaunchConfig{CodexHome: homeBypass, ApprovalPolicy: "full_bypass"}) {
		if strings.HasPrefix(kv, "CODEX_SANDBOX_NETWORK_DISABLED=") {
			t.Fatalf("full_bypass env must NOT set CODEX_SANDBOX_NETWORK_DISABLED")
		}
	}

	// plan -> on-request + read-only + effort "none" omitted
	homePlan := t.TempDir()
	pathPlan, err := WriteCodexConfigTOML(LaunchConfig{
		CodexHome:       homePlan,
		ApprovalPolicy:  "plan",
		ReasoningEffort: "none",
		ExecutionTier:   "standard",
	})
	if err != nil {
		t.Fatalf("WriteCodexConfigTOML plan: %v", err)
	}
	rawPlan, _ := os.ReadFile(pathPlan)
	txtPlan := string(rawPlan)
	for _, want := range []string{`approval_policy = "on-request"`, `sandbox_mode = "read-only"`, `web_search = "cached"`, `network_access = false`} {
		if !strings.Contains(txtPlan, want) {
			t.Fatalf("plan config.toml missing %q:\n%s", want, txtPlan)
		}
	}
	if strings.Contains(txtPlan, "model_reasoning_effort") || strings.Contains(txtPlan, "multi_agent") {
		t.Fatalf("plan standard none config.toml should omit effort and multi_agent:\n%s", txtPlan)
	}
}

func TestCodexExecArgsAndCollabNotificationInterception(t *testing.T) {
	// Capture args passed to fake codex exec binary.
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	fakeBin := filepath.Join(t.TempDir(), "fake-exec")
	script := "#!/usr/bin/env python3\nimport sys, json\nwith open(" + `"` + argsFile + `"` + ", 'w') as f:\n    f.write('\\n'.join(sys.argv[1:]))\nprint(json.dumps({'type':'item.started','item':{'id':'sub1','type':'spawn_agent','name':'Helper','role':'researcher','task':'scan'}}), flush=True)\nprint(json.dumps({'type':'item.completed','item':{'id':'sub1','type':'spawn_agent','name':'Helper','role':'researcher','status':'completed','output':'done'}}), flush=True)\nprint(json.dumps({'type':'turn.completed'}), flush=True)\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake exec: %v", err)
	}

	var mu sync.Mutex
	var events []Event
	ad := &CodexExecAdapter{DefaultBinaryPath: fakeBin}
	w, err := ad.StartWorker(context.Background(), LaunchConfig{
		SessionID:       "ses_exec",
		WorkspacePath:   t.TempDir(),
		CodexHome:       t.TempDir(),
		ApprovalPolicy:  "full_bypass",
		ReasoningEffort: "xhigh",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker exec: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "run test"}); err != nil {
		t.Fatalf("StartTurn exec: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		var spawned, completed, turnCompleted bool
		for _, e := range events {
			if e.Type == protocol.EventAgentSpawned {
				spawned = true
			}
			if e.Type == protocol.EventAgentCompleted {
				completed = true
			}
			if e.Type == protocol.EventTurnCompleted {
				turnCompleted = true
			}
		}
		return spawned && completed && turnCompleted
	}, "codex exec collab agent events")

	rawArgs, _ := os.ReadFile(argsFile)
	argsStr := string(rawArgs)
	for _, want := range []string{"--ask-for-approval", "never", "--sandbox", "danger-full-access", "-c", "model_reasoning_effort=xhigh"} {
		if !strings.Contains(argsStr, want) {
			t.Fatalf("codex exec args missing %q:\n%s", want, argsStr)
		}
	}

	// Verify app-server collabAgentToolCall interception too using an isolated slice
	// so codexExecWorker callbacks can never race or pollute these assertions.
	var appMu sync.Mutex
	var appEvents []Event
	aw := &codexAppServerWorker{
		cfg:          LaunchConfig{SessionID: "ses_app_collab"},
		pendingTurns: make(map[string]*pendingTurnMeta),
		cb: Callbacks{
			OnEvent: func(ev Event) {
				appMu.Lock()
				appEvents = append(appEvents, ev)
				appMu.Unlock()
			},
		},
	}
	aw.handleNotification("item/started", []byte(`{"turnId":"t1","item":{"id":"c1","type":"collabAgentToolCall","agentName":"Analyzer","role":"researcher","prompt":"inspect"}}`))
	aw.handleNotification("item/completed", []byte(`{"turnId":"t1","item":{"id":"c1","type":"collabAgentToolCall","status":"failed","output":"err"}}`))
	appMu.Lock()
	defer appMu.Unlock()
	if len(appEvents) != 2 || appEvents[0].Type != protocol.EventAgentSpawned || appEvents[1].Type != protocol.EventAgentFailed {
		t.Fatalf("unexpected appserver collab events: %+v", appEvents)
	}
}

func TestUltraOrchestratorHelpers(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/demo\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644)

	scan := ScanWorkspace(context.Background(), ws)
	if len(scan.Stacks) != 1 || scan.Stacks[0] != "Go" || scan.FileCount != 2 {
		t.Fatalf("unexpected scan: %+v", scan)
	}
	plan := BuildUltraPlan("Add feature X", scan)
	if !strings.Contains(plan, "Add feature X") || !strings.Contains(plan, "Go") {
		t.Fatalf("unexpected plan: %s", plan)
	}
	wrapped := BuildCoderContext("Add feature X", scan, plan)
	if !strings.Contains(wrapped, "[User Request]\nAdd feature X") {
		t.Fatalf("unexpected coder context: %s", wrapped)
	}
	ver := VerifyWorkspaceChanges(context.Background(), ws)
	if ver.IsGitRepo || ver.Summary == "" {
		t.Fatalf("unexpected non-git verification: %+v", ver)
	}
}

func TestMapCodexReasoningEffortAndUltraConfig(t *testing.T) {
	if EngineClaudeCode != "claude-code" {
		t.Fatalf("EngineClaudeCode = %q, want claude-code", EngineClaudeCode)
	}
	if !IsUltraEffort("ultra") || !IsUltraEffort(" ULTRA ") || IsUltraEffort("high") {
		t.Fatal("IsUltraEffort returned unexpected result")
	}

	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"none", ""},
		{"NONE", ""},
		{"minimal", "low"},
		{"min", "low"},
		{"low", "low"},
		{"medium", "medium"},
		{"med", "medium"},
		{"middle", "medium"},
		{"moddle", "medium"},
		{"high", "high"},
		{"xhigh", "xhigh"},
		{"x_high", "xhigh"},
		{"max", "max"},
		{"ultra", "ultra"},
		{"ULTRA", "ultra"},
		{"custom_level", "custom_level"},
	}
	for _, tc := range cases {
		if got := MapCodexReasoningEffort(tc.in); got != tc.want {
			t.Fatalf("MapCodexReasoningEffort(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	ultraHome := t.TempDir()
	ultraPath, err := WriteCodexConfigTOML(LaunchConfig{
		CodexHome:       ultraHome,
		ReasoningEffort: "ultra",
		ExecutionTier:   "standard",
	})
	if err != nil {
		t.Fatalf("WriteCodexConfigTOML ultra: %v", err)
	}
	ultraRaw, _ := os.ReadFile(ultraPath)
	ultraTxt := string(ultraRaw)
	for _, want := range []string{`model_reasoning_effort = "ultra"`, `[features]`, `multi_agent_v2 = true`, `web_search = "cached"`, `[sandbox_workspace_write]`, `network_access = false`} {
		if !strings.Contains(ultraTxt, want) {
			t.Fatalf("ultra effort config.toml missing %q:\n%s", want, ultraTxt)
		}
	}
	if strings.Contains(ultraTxt, "\nmulti_agent = true") {
		t.Fatalf("ultra effort config.toml must use multi_agent_v2 instead of multi_agent:\n%s", ultraTxt)
	}

	maxHome := t.TempDir()
	maxPath, err := WriteCodexConfigTOML(LaunchConfig{
		CodexHome:       maxHome,
		ReasoningEffort: "max",
		ExecutionTier:   "standard",
		SandboxNetwork:  true,
	})
	if err != nil {
		t.Fatalf("WriteCodexConfigTOML max: %v", err)
	}
	maxRaw, _ := os.ReadFile(maxPath)
	maxTxt := string(maxRaw)
	for _, want := range []string{`model_reasoning_effort = "max"`, `web_search = "live"`, `[sandbox_workspace_write]`, `network_access = true`} {
		if !strings.Contains(maxTxt, want) {
			t.Fatalf("max effort config.toml missing %q:\n%s", want, maxTxt)
		}
	}
	if strings.Contains(maxTxt, "multi_agent") {
		t.Fatalf("max effort with standard tier must not enable multi_agent:\n%s", maxTxt)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestResolveCanonicalBinaryAndBuildSubprocessEnvPath(t *testing.T) {
	root := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	goBinDir := filepath.Join(fakeHome, "go", "bin")
	optGoBinDir := filepath.Join(fakeHome, ".local", "opt", "go", "bin")
	optNodeBinDir := filepath.Join(fakeHome, ".local", "opt", "node", "bin")
	localBinDir := filepath.Join(fakeHome, ".local", "bin")
	cargoBinDir := filepath.Join(fakeHome, ".cargo", "bin")
	nvmOld := filepath.Join(fakeHome, ".nvm", "versions", "node", "v20.9.0", "bin")
	nvmNew := filepath.Join(fakeHome, ".nvm", "versions", "node", "v22.10.0", "bin")
	for _, d := range []string{goBinDir, optGoBinDir, optNodeBinDir, localBinDir, cargoBinDir, nvmOld, nvmNew} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	realRelease := filepath.Join(root, "releases", "2.3.2")
	realBinDir := filepath.Join(realRelease, "bin")
	realCodexPath := filepath.Join(realRelease, "codex-path")
	if err := os.MkdirAll(realBinDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(realCodexPath, 0o755); err != nil {
		t.Fatalf("mkdir codex-path: %v", err)
	}
	realCodex := filepath.Join(realBinDir, "codex")
	if err := os.WriteFile(realCodex, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write codex: %v", err)
	}
	currentLink := filepath.Join(root, "current")
	if err := os.Symlink(realRelease, currentLink); err != nil {
		t.Fatalf("symlink current: %v", err)
	}
	linkCodex := filepath.Join(currentLink, "bin", "codex")

	// ResolveCanonicalBinary must resolve symlinked release paths (and resolve via PATH).
	got := ResolveCanonicalBinary(linkCodex)
	want, err := filepath.EvalSymlinks(realCodex)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if got != want {
		t.Fatalf("ResolveCanonicalBinary(%q) = %q, want %q", linkCodex, got, want)
	}

	// BuildSubprocessEnv must strip CODEX_CLI_PATH and prepend canonical bin + codex-path without duplicates,
	// then append existing standard toolchain dirs (including newest nvm node bin).
	otherDir := filepath.Join(root, "other-bin")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatalf("mkdir other-bin: %v", err)
	}
	t.Setenv("CODEX_CLI_PATH", "/stale/override/codex")
	t.Setenv("PATH", strings.Join([]string{otherDir, realBinDir + string(os.PathSeparator), realCodexPath, otherDir}, string(os.PathListSeparator)))

	// Verify PATH lookup branch of ResolveCanonicalBinary too.
	if gotByName := ResolveCanonicalBinary("codex"); gotByName != want {
		t.Fatalf("ResolveCanonicalBinary(\"codex\") = %q, want %q", gotByName, want)
	}

	env := BuildSubprocessEnv(LaunchConfig{
		CodexHome:   t.TempDir(),
		CodexBinary: linkCodex,
	})
	var gotPath string
	var pathCount int
	for _, kv := range env {
		if strings.HasPrefix(kv, "CODEX_CLI_PATH=") {
			t.Fatalf("CODEX_CLI_PATH must be stripped, got %q", kv)
		}
		if eq := strings.IndexByte(kv, '='); eq > 0 && strings.EqualFold(kv[:eq], "PATH") {
			pathCount++
			gotPath = kv[eq+1:]
		}
	}
	if pathCount != 1 {
		t.Fatalf("expected exactly 1 PATH entry, got %d", pathCount)
	}
	wantPrefix := []string{filepath.Dir(want), filepath.Join(filepath.Dir(filepath.Dir(want)), "codex-path"), otherDir}
	parts := filepath.SplitList(gotPath)
	if len(parts) < len(wantPrefix) {
		t.Fatalf("PATH entries = %v, want prefix %v", parts, wantPrefix)
	}
	for i := range wantPrefix {
		if filepath.Clean(parts[i]) != filepath.Clean(wantPrefix[i]) {
			t.Fatalf("PATH[%d] = %q, want %q (full=%v)", i, parts[i], wantPrefix[i], parts)
		}
	}
	seen := map[string]bool{}
	for _, p := range parts {
		c := filepath.Clean(p)
		if seen[c] {
			t.Fatalf("duplicate PATH entry %q in %v", p, parts)
		}
		seen[c] = true
	}
	for _, wantDir := range []string{goBinDir, optGoBinDir, optNodeBinDir, localBinDir, cargoBinDir, nvmNew} {
		if !seen[filepath.Clean(wantDir)] {
			t.Fatalf("expected toolchain dir %q in PATH %v", wantDir, parts)
		}
	}
	candSet := map[string]bool{}
	for _, c := range standardToolchainPathCandidates(fakeHome) {
		candSet[filepath.Clean(c)] = true
	}
	for _, sysDir := range []string{"/usr/local/go/bin", "/usr/local/node/bin", optGoBinDir, optNodeBinDir} {
		if !candSet[filepath.Clean(sysDir)] {
			t.Fatalf("expected toolchain candidate %q in %v", sysDir, standardToolchainPathCandidates(fakeHome))
		}
	}
	if seen[filepath.Clean(nvmOld)] {
		t.Fatalf("expected only newest nvm node bin (%q), not %q, in PATH %v", nvmNew, nvmOld, parts)
	}
}

func TestV231DefaultAgentsMDChildIsolationCollabAndWarnings(t *testing.T) {
	// 1. Default CODEX_HOME/AGENTS.md created, updated when managed, preserved when user-authored.
	home := t.TempDir()
	cfgPath, err := WriteCodexConfigTOML(LaunchConfig{CodexHome: home, ExecutionTier: "ultra"})
	if err != nil {
		t.Fatalf("WriteCodexConfigTOML: %v", err)
	}
	if rawTOML, err := os.ReadFile(cfgPath); err != nil || !strings.Contains(string(rawTOML), `approvals_reviewer = "user"`) {
		t.Fatalf("expected approvals_reviewer=user in config.toml, err=%v:\n%s", err, string(rawTOML))
	}
	agentsPath := filepath.Join(home, "AGENTS.md")
	rawAgents, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	agentsTxt := string(rawAgents)
	if !strings.HasPrefix(agentsTxt, mewhubAgentsMDHeader) || !strings.Contains(agentsTxt, "mewhub_web") {
		t.Fatalf("unexpected default AGENTS.md:\n%s", agentsTxt)
	}
	// Stale managed AGENTS.md gets refreshed.
	if err := os.WriteFile(agentsPath, []byte(mewhubAgentsMDHeader+"\nold\n"), 0o600); err != nil {
		t.Fatalf("write stale managed AGENTS.md: %v", err)
	}
	if _, err := WriteCodexConfigTOML(LaunchConfig{CodexHome: home}); err != nil {
		t.Fatalf("WriteCodexConfigTOML refresh: %v", err)
	}
	refreshed, _ := os.ReadFile(agentsPath)
	if string(refreshed) != defaultMewHubAgentsMD {
		t.Fatalf("expected managed AGENTS.md refreshed, got:\n%s", string(refreshed))
	}
	// User-authored AGENTS.md is never overwritten.
	customAgents := "# Custom Repo Rules\nKeep my instructions.\n"
	if err := os.WriteFile(agentsPath, []byte(customAgents), 0o600); err != nil {
		t.Fatalf("write custom AGENTS.md: %v", err)
	}
	if _, err := WriteCodexConfigTOML(LaunchConfig{CodexHome: home}); err != nil {
		t.Fatalf("WriteCodexConfigTOML preserve: %v", err)
	}
	kept, _ := os.ReadFile(agentsPath)
	if string(kept) != customAgents {
		t.Fatalf("custom AGENTS.md was overwritten: %q", string(kept))
	}

	// 2. BuildCollabAgentPayload strips /root/ and / prefixes and computes stable canonical agent_id.
	p1 := BuildCollabAgentPayload("ses_1", "t1", "item_spawn", map[string]any{
		"name":              "/root/privacy_guidance",
		"agentPath":         "/root/privacy_guidance",
		"receiverThreadIds": []any{"thr_child_1"},
	}, "running")
	if p1["name"] != "privacy_guidance" || p1["agent_id"] != "thr_child_1" {
		t.Fatalf("unexpected BuildCollabAgentPayload single receiver: %+v", p1)
	}
	p2 := BuildCollabAgentPayload("ses_1", "t1", "item_wait", map[string]any{
		"agentPath":         "/root/privacy_guidance",
		"receiverThreadIds": []any{"thr_a", "thr_b"},
	}, "running")
	if p2["name"] != "privacy_guidance" || p2["agent_id"] != "collab:root/privacy_guidance" {
		t.Fatalf("unexpected BuildCollabAgentPayload multi receiver: %+v", p2)
	}

	// 3. Child-thread notification isolation, collab dedup, warning suppression/dedup, error dedup.
	var mu sync.Mutex
	var events []Event
	w := &codexAppServerWorker{
		cfg:          LaunchConfig{SessionID: "ses_iso"},
		threadID:     "thr_main",
		activeTurnID: "trn_main",
		cb: Callbacks{
			OnEvent: func(ev Event) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		},
	}

	// Spawn + subsequent send_input + wait for same child thread -> 1 spawned + 2 updated.
	w.handleNotification("item/started", []byte(`{"threadId":"thr_main","turnId":"trn_main","item":{"id":"i1","type":"collabAgentToolCall","tool":"spawn_agent","agentPath":"/root/researcher","receiverThreadIds":["thr_child_1"]}}`))
	w.handleNotification("item/started", []byte(`{"threadId":"thr_main","turnId":"trn_main","item":{"id":"i2","type":"collabAgentToolCall","tool":"send_input","agentPath":"/root/researcher","receiverThreadIds":["thr_child_1"]}}`))
	w.handleNotification("item/started", []byte(`{"threadId":"thr_main","turnId":"trn_main","item":{"id":"i3","type":"collabAgentToolCall","tool":"wait","agentPath":"/root/researcher","receiverThreadIds":["thr_child_1"]}}`))

	// Child-thread notifications must route to thr_child_1 agent events and NEVER emit main timeline events.
	w.handleNotification("item/agentMessage/delta", []byte(`{"threadId":"thr_child_1","turnId":"trn_c1","delta":"Hello "}`))
	w.handleNotification("item/agentMessage/delta", []byte(`{"threadId":"thr_child_1","turnId":"trn_c1","delta":"child"}`))
	w.handleNotification("item/completed", []byte(`{"threadId":"thr_child_1","turnId":"trn_c1","item":{"id":"cm1","type":"agentMessage","text":"Hello child final"}}`))
	w.handleNotification("item/started", []byte(`{"threadId":"thr_child_1","turnId":"trn_c1","item":{"id":"ct1","type":"commandExecution","command":"ls"}}`))
	w.handleNotification("warning", []byte(`{"threadId":"thr_child_1","message":"child warn"}`))
	w.handleNotification("configWarning", []byte(`{"threadId":"thr_child_1","message":"child cfg warn"}`))
	w.handleNotification("deprecationNotice", []byte(`{"threadId":"thr_child_1","message":"child dep"}`))
	w.handleNotification("error", []byte(`{"threadId":"thr_child_1","error":{"message":"child err"}}`))
	w.handleNotification("turn/completed", []byte(`{"thread":{"id":"thr_child_1"},"turn":{"id":"trn_c1","status":"failed","error":{"message":"child boom"}}}`))

	// Unmapped child thread falls back to "sub_<threadId>".
	w.handleNotification("turn/completed", []byte(`{"threadId":"thr_unmapped","turn":{"id":"trn_u1","status":"completed"}}`))

	// Main-thread warnings: deprecationNotice ignored, multi_agent configWarning suppressed, duplicate configWarning deduped.
	w.handleNotification("deprecationNotice", []byte(`{"threadId":"thr_main","message":"old feature"}`))
	w.handleNotification("configWarning", []byte(`{"threadId":"thr_main","message":"[features].multi_agent is deprecated; use multi_agent_v2"}`))
	w.handleNotification("configWarning", []byte(`{"threadId":"thr_main","message":"Custom warning once"}`))
	w.handleNotification("configWarning", []byte(`{"threadId":"thr_main","message":"Custom warning once"}`))

	// Error followed by turn/completed(failed) on active main turn emits ONLY EventTurnFailed (no duplicate codex_error).
	w.handleNotification("error", []byte(`{"threadId":"thr_main","turnId":"trn_main","willRetry":false,"error":{"message":"401 Unauthorized"}}`))
	w.handleNotification("turn/completed", []byte(`{"threadId":"thr_main","turn":{"id":"trn_main","status":"failed","error":{"message":"401 Unauthorized"}}}`))
	// Trailing identical error after turn/completed(failed) is also suppressed.
	w.handleNotification("error", []byte(`{"threadId":"thr_main","turnId":"trn_main","willRetry":false,"error":{"message":"401 Unauthorized"}}`))

	mu.Lock()
	defer mu.Unlock()
	var spawned, updated, outputs, agCompleted, agFailed, notices, turnFailed, turnCompleted, msgDelta, msgDone, toolStart int
	var lastOutput string
	var unmappedCompleted bool
	for _, ev := range events {
		switch ev.Type {
		case protocol.EventAgentSpawned:
			spawned++
		case protocol.EventAgentUpdated:
			updated++
		case protocol.EventAgentOutput:
			outputs++
			if ev.Payload["agent_id"] != "thr_child_1" {
				t.Fatalf("expected child output routed to thr_child_1, got %+v", ev.Payload)
			}
			lastOutput, _ = ev.Payload["output_preview"].(string)
		case protocol.EventAgentCompleted:
			agCompleted++
			if ev.Payload["agent_id"] == "sub_thr_unmapped" {
				unmappedCompleted = true
			}
		case protocol.EventAgentFailed:
			agFailed++
			if ev.Payload["agent_id"] != "thr_child_1" {
				t.Fatalf("expected child failure routed to thr_child_1, got %+v", ev.Payload)
			}
		case protocol.EventSystemNotice:
			notices++
			if ev.Payload["message"] != "Custom warning once" {
				t.Fatalf("unexpected system notice: %+v", ev.Payload)
			}
		case protocol.EventTurnFailed:
			turnFailed++
		case protocol.EventTurnCompleted:
			turnCompleted++
		case protocol.EventMessageDelta:
			msgDelta++
		case protocol.EventMessageCompleted:
			msgDone++
		case protocol.EventToolStarted:
			toolStart++
		}
	}
	if spawned != 1 || updated != 2 {
		t.Fatalf("expected 1 spawned and 2 updated, got spawned=%d updated=%d", spawned, updated)
	}
	if outputs != 3 || lastOutput != "Hello child final" {
		t.Fatalf("expected 3 child outputs ending with final text, got count=%d last=%q", outputs, lastOutput)
	}
	if agFailed != 1 || agCompleted != 1 || !unmappedCompleted {
		t.Fatalf("expected 1 child failed + 1 unmapped completed, got failed=%d completed=%d unmapped=%v", agFailed, agCompleted, unmappedCompleted)
	}
	if msgDelta != 0 || msgDone != 0 || toolStart != 0 || turnCompleted != 0 {
		t.Fatalf("child-thread events leaked to main timeline: msgDelta=%d msgDone=%d toolStart=%d turnCompleted=%d", msgDelta, msgDone, toolStart, turnCompleted)
	}
	if notices != 1 || turnFailed != 1 {
		t.Fatalf("expected 1 deduped configWarning notice and 1 turn.failed (no duplicate error card), got notices=%d turnFailed=%d", notices, turnFailed)
	}
}

func TestResolveClaudeBinary(t *testing.T) {
	root := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("MEWHUB_HOME", "")
	t.Setenv("PATH", t.TempDir())

	// Missing everywhere -> "".
	if got := ResolveClaudeBinary("", root); got != "" {
		t.Fatalf("expected empty when missing, got %q", got)
	}

	// Directory matching candidate name must be ignored.
	dirCandidate := filepath.Join(root, "current", "bin", "claude")
	if err := os.MkdirAll(dirCandidate, 0o755); err != nil {
		t.Fatalf("mkdir dirCandidate: %v", err)
	}
	if got := ResolveClaudeBinary("", root); got != "" {
		t.Fatalf("directory candidate must be ignored, got %q", got)
	}

	// $MEWHUB_HOME/bin/claude fallback when current/bin/claude is unusable.
	mhBin := filepath.Join(root, "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(mhBin), 0o755); err != nil {
		t.Fatalf("mkdir mhBin: %v", err)
	}
	if err := os.WriteFile(mhBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write mhBin: %v", err)
	}
	if got := ResolveClaudeBinary("", root); got != mhBin {
		t.Fatalf("ResolveClaudeBinary = %q, want %q", got, mhBin)
	}

	// Explicit path takes precedence.
	expBin := filepath.Join(t.TempDir(), "custom-claude")
	if err := os.WriteFile(expBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write expBin: %v", err)
	}
	if got := ResolveClaudeBinary(expBin, root); got != expBin {
		t.Fatalf("explicit ResolveClaudeBinary = %q, want %q", got, expBin)
	}

	// User ~/.claude/local/claude and PATH fallback.
	localClaude := filepath.Join(fakeHome, ".claude", "local", "claude")
	if err := os.MkdirAll(filepath.Dir(localClaude), 0o755); err != nil {
		t.Fatalf("mkdir localClaude: %v", err)
	}
	if err := os.WriteFile(localClaude, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write localClaude: %v", err)
	}
	if got := ResolveClaudeBinary("", ""); got != localClaude {
		// On machines with /usr/local/bin/claude or /usr/local/node/bin/claude installed, allow those higher-priority system paths.
		if got != "/usr/local/bin/claude" && got != "/usr/local/node/bin/claude" {
			t.Fatalf("home ResolveClaudeBinary = %q, want %q", got, localClaude)
		}
	}

	// PATH lookup when explicit is bare name.
	pathDir := t.TempDir()
	pathBin := filepath.Join(pathDir, "my-claude-cli")
	if err := os.WriteFile(pathBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write pathBin: %v", err)
	}
	t.Setenv("PATH", pathDir)
	if got := ResolveClaudeBinary("my-claude-cli", ""); got != pathBin {
		t.Fatalf("PATH ResolveClaudeBinary = %q, want %q", got, pathBin)
	}
}

func TestDetectClaudeVersion(t *testing.T) {
	if got := DetectClaudeVersion(context.Background(), ""); got != "" {
		t.Fatalf("empty binary should return empty version, got %q", got)
	}
	dir := t.TempDir()
	okBin := filepath.Join(dir, "claude-ok")
	if err := os.WriteFile(okBin, []byte("#!/bin/sh\necho '2.1.76 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatalf("write okBin: %v", err)
	}
	if got := DetectClaudeVersion(context.Background(), okBin); got != "2.1.76" {
		t.Fatalf("DetectClaudeVersion(okBin) = %q, want 2.1.76", got)
	}

	preBin := filepath.Join(dir, "claude-pre")
	if err := os.WriteFile(preBin, []byte("#!/bin/sh\necho 'v2.4.0-beta.1'\n"), 0o755); err != nil {
		t.Fatalf("write preBin: %v", err)
	}
	if got := DetectClaudeVersion(context.Background(), preBin); got != "2.4.0-beta.1" {
		t.Fatalf("DetectClaudeVersion(preBin) = %q, want 2.4.0-beta.1", got)
	}

	failBin := filepath.Join(dir, "claude-fail")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write failBin: %v", err)
	}
	if got := DetectClaudeVersion(context.Background(), failBin); got != "" {
		t.Fatalf("DetectClaudeVersion(failBin) = %q, want empty", got)
	}

	garbageBin := filepath.Join(dir, "claude-garbage")
	if err := os.WriteFile(garbageBin, []byte("#!/bin/sh\necho 'not a version'\n"), 0o755); err != nil {
		t.Fatalf("write garbageBin: %v", err)
	}
	if got := DetectClaudeVersion(context.Background(), garbageBin); got != "" {
		t.Fatalf("DetectClaudeVersion(garbageBin) = %q, want empty", got)
	}
}

func TestNormalizeClaudePermissionMode(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plan", "plan"},
		{" PLAN ", "plan"},
		{"full_bypass", "bypassPermissions"},
		{"never", "bypassPermissions"},
		{"yolo", "bypassPermissions"},
		{"sandbox_auto", "acceptEdits"},
		{"ask", "default"},
		{"", "default"},
		{"unknown", "default"},
	}
	for _, tc := range cases {
		if got := NormalizeClaudePermissionMode(tc.in); got != tc.want {
			t.Fatalf("NormalizeClaudePermissionMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildClaudeSubprocessEnvZeroLeakAndPinning(t *testing.T) {
	fakeHome := t.TempDir()
	optNode := filepath.Join(fakeHome, ".local", "opt", "node", "bin")
	localBin := filepath.Join(fakeHome, ".local", "bin")
	for _, d := range []string{optNode, localBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	t.Setenv("HOME", fakeHome)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "stale-auth-token")
	t.Setenv("GEMINI_API_KEY", "AIza-secret")
	t.Setenv("GOOGLE_API_KEY", "google-secret")
	t.Setenv("OPENROUTER_API_KEY", "or-secret")
	t.Setenv("ANTHROPIC_FOUNDRY_API_KEY", "foundry-secret")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	t.Setenv("IS_SANDBOX", "1")

	claudeCfg := t.TempDir()
	cfg := LaunchConfig{
		ProxyAddr:       "127.0.0.1:42100",
		ProviderID:      "p-gemini/v1/",
		ModelID:         "gemini-2.5-pro",
		ReasoningEffort: "high",
		SessionToken:    "mht_v1.s1.ephemeral",
		ApprovalPolicy:  "ask",
		ExtraEnv:        []string{"ANTHROPIC_AUTH_TOKEN=injected-stale", "CUSTOM_OK=yes"},
	}

	toMap := func(env []string) map[string]string {
		m := make(map[string]string, len(env))
		for _, kv := range env {
			if eq := strings.IndexByte(kv, '='); eq > 0 {
				m[kv[:eq]] = kv[eq+1:]
			}
		}
		return m
	}

	envAsk := toMap(BuildClaudeSubprocessEnv(cfg, claudeCfg, "", "", ""))
	for _, banned := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_AUTH_TOKEN", "GEMINI_API_KEY", "GOOGLE_API_KEY",
		"OPENROUTER_API_KEY", "ANTHROPIC_FOUNDRY_API_KEY", "CLAUDE_CODE_USE_BEDROCK", "IS_SANDBOX",
	} {
		if _, leaked := envAsk[banned]; leaked {
			t.Fatalf("expected %s to be scrubbed from Claude env, got %q", banned, envAsk[banned])
		}
	}
	wantPairs := map[string]string{
		"ANTHROPIC_BASE_URL":                       "http://127.0.0.1:42100/p/p-gemini",
		"ANTHROPIC_API_KEY":                        "mht_v1.s1.ephemeral",
		"CLAUDE_CONFIG_DIR":                        claudeCfg,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"DISABLE_TELEMETRY":                        "1",
		"DISABLE_ERROR_REPORTING":                  "1",
		"DISABLE_AUTOUPDATER":                      "1",
		"NO_PROXY":                                 "127.0.0.1,localhost,::1",
		"ANTHROPIC_MODEL":                          "gemini-2.5-pro",
		"ANTHROPIC_SMALL_FAST_MODEL":               "gemini-2.5-pro",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":            "gemini-2.5-pro",
		"ANTHROPIC_DEFAULT_SONNET_MODEL":           "gemini-2.5-pro",
		"ANTHROPIC_DEFAULT_OPUS_MODEL":             "gemini-2.5-pro",
		"MAX_THINKING_TOKENS":                      "20000",
		"CUSTOM_OK":                                "yes",
	}
	for k, want := range wantPairs {
		if got := envAsk[k]; got != want {
			t.Fatalf("env[%s] = %q, want %q", k, got, want)
		}
	}
	for _, dir := range []string{"/usr/local/node/bin", "/usr/local/go/bin", "/usr/local/bin", optNode, localBin} {
		if !strings.Contains(envAsk["PATH"], dir) {
			t.Fatalf("expected PATH %q to include %q", envAsk["PATH"], dir)
		}
	}

	// Verify effort mapping and full_bypass IS_SANDBOX=1 override.
	effortCases := map[string]string{
		"low":    "4096",
		"medium": "10000",
		"high":   "20000",
		"xhigh":  "31999",
		"max":    "31999",
		"ultra":  "31999",
	}
	for eff, wantTok := range effortCases {
		m := toMap(BuildClaudeSubprocessEnv(cfg, claudeCfg, "custom-model", eff, "full_bypass"))
		if m["MAX_THINKING_TOKENS"] != wantTok {
			t.Fatalf("effort %q: MAX_THINKING_TOKENS = %q, want %q", eff, m["MAX_THINKING_TOKENS"], wantTok)
		}
		if m["ANTHROPIC_MODEL"] != "custom-model" || m["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "custom-model" {
			t.Fatalf("model override failed for effort %q: %+v", eff, m)
		}
		if m["IS_SANDBOX"] != "1" {
			t.Fatalf("expected IS_SANDBOX=1 for full_bypass")
		}
	}
}
