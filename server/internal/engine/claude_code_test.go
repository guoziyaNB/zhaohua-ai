package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
)

func writeMockClaudeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mock-claude")
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write mock claude: %v", err)
	}
	return p
}

func TestClaudeCodeRuntimeIsolationFilesAndCapabilities(t *testing.T) {
	mockBin := writeMockClaudeScript(t, "#!/bin/sh\necho '2.1.76 (Claude Code)'\n")
	codexHome := t.TempDir()
	skillsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(skillsDir, "deploy.md"), []byte("# Deploy\n"), 0o644); err != nil {
		t.Fatalf("write flat skill: %v", err)
	}
	nested := filepath.Join(skillsDir, "review-pr")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir nested skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "SKILL.md"), []byte("# Review PR\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	adapter := &ClaudeCodeAdapter{BinaryPath: mockBin}
	if adapter.ID() != EngineClaudeCode {
		t.Fatalf("ID() = %q, want %q", adapter.ID(), EngineClaudeCode)
	}
	caps := adapter.Capabilities()
	if !caps.Available || !caps.ThreadFork || !caps.StructuredDiff || !caps.GranularApproval || !caps.MCPNative || !caps.ImageInput || !caps.CostTelemetry || caps.MidTurnSteer || caps.ProtocolVersion != "stream-json-v1" {
		t.Fatalf("unexpected ClaudeCodeAdapter capabilities: %+v", caps)
	}

	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_files",
		WorkspacePath:  t.TempDir(),
		CodexHome:      codexHome,
		ProxyAddr:      "127.0.0.1:41234",
		ProviderID:     "p-anthropic",
		SessionToken:   "mht_v1.files.tok",
		ApprovalPolicy: "full_bypass",
		MCPServers: []MCPProxyTarget{
			{ID: "mcp_gh", Name: "GitHub", URL: "http://127.0.0.1:41234/mcp/mcp_gh"},
		},
		SkillsDirs: []string{skillsDir},
	}, Callbacks{})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	cfgDir := filepath.Join(codexHome, "claude_home")
	for _, fname := range []string{".claude.json", "settings.json", "mcp.json", "CLAUDE.md"} {
		info, err := os.Stat(filepath.Join(cfgDir, fname))
		if err != nil {
			t.Fatalf("missing %s: %v", fname, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 0600", fname, info.Mode().Perm())
		}
	}

	rawState, _ := os.ReadFile(filepath.Join(cfgDir, ".claude.json"))
	if !strings.Contains(string(rawState), `"hasCompletedOnboarding": true`) || !strings.Contains(string(rawState), `"bypassPermissionsModeAccepted": true`) {
		t.Fatalf("unexpected .claude.json: %s", string(rawState))
	}
	rawSettings, _ := os.ReadFile(filepath.Join(cfgDir, "settings.json"))
	if !strings.Contains(string(rawSettings), `"Bash"`) || !strings.Contains(string(rawSettings), `"mcp__*"`) {
		t.Fatalf("unexpected full_bypass settings.json: %s", string(rawSettings))
	}
	rawMCP, _ := os.ReadFile(filepath.Join(cfgDir, "mcp.json"))
	var mcpDoc struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(rawMCP, &mcpDoc); err != nil {
		t.Fatalf("unmarshal mcp.json: %v", err)
	}
	for _, name := range []string{"mcp_gh", "mewhub_web"} {
		srv, ok := mcpDoc.MCPServers[name]
		if !ok || srv.Type != "http" || srv.Headers["Authorization"] != "Bearer mht_v1.files.tok" {
			t.Fatalf("bad mcp server %q: %+v", name, srv)
		}
	}
	if mcpDoc.MCPServers["mewhub_web"].URL != "http://127.0.0.1:41234/mcp/mewhub_web" {
		t.Fatalf("unexpected mewhub_web url: %q", mcpDoc.MCPServers["mewhub_web"].URL)
	}
	for _, skillFile := range []string{"deploy.md", "review-pr.md"} {
		if _, err := os.Stat(filepath.Join(cfgDir, "commands", skillFile)); err != nil {
			t.Fatalf("expected synced skill command %s: %v", skillFile, err)
		}
	}

	// Configured MCP statuses before first turn.
	statuses, err := w.(MCPInspectableWorker).ListMCPStatus(context.Background())
	if err != nil || len(statuses) != 2 {
		t.Fatalf("ListMCPStatus before init = %+v, err=%v", statuses, err)
	}
	if err := w.(MCPInspectableWorker).ReloadMCPServers(context.Background()); err != nil {
		t.Fatalf("ReloadMCPServers: %v", err)
	}
}

func TestClaudeCodeStreamingToolsDiffCollabAndUsage(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "env.json")
	argsFile := filepath.Join(t.TempDir(), "args.json")
	mockBin := writeMockClaudeScript(t, fmt.Sprintf(`#!/usr/bin/env python3
import json, os, sys

with open(%q, "w") as f:
    json.dump(dict(os.environ), f)
with open(%q, "w") as f:
    json.dump(sys.argv[1:], f)

def emit(obj):
    print(json.dumps(obj), flush=True)

emit({"type": "system", "subtype": "init", "session_id": "claude-real-1", "mcp_servers": [{"name": "mewhub_web", "status": "connected"}]})
emit({"type": "stream_event", "event": {"type": "message_start", "message": {"id": "m1"}}})
emit({"type": "stream_event", "event": {"type": "content_block_start", "index": 0, "content_block": {"type": "thinking"}}})
emit({"type": "stream_event", "event": {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "Step 1. "}}})
emit({"type": "stream_event", "event": {"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "Step 2."}}})
emit({"type": "stream_event", "event": {"type": "content_block_start", "index": 1, "content_block": {"type": "text"}}})
emit({"type": "stream_event", "event": {"type": "content_block_delta", "index": 1, "delta": {"type": "text_delta", "text": "Hello "}}})
emit({"type": "stream_event", "event": {"type": "content_block_delta", "index": 1, "delta": {"type": "text_delta", "text": "Claude!"}}})
emit({
    "type": "assistant",
    "message": {
        "id": "m1",
        "model": "gemini-2.5-pro",
        "content": [
            {"type": "thinking", "thinking": "Step 1. Step 2."},
            {"type": "text", "text": "Hello Claude!"},
            {"type": "tool_use", "id": "tu_bash", "name": "Bash", "input": {"command": "echo hi", "description": "Run echo"}},
            {"type": "tool_use", "id": "tu_edit", "name": "Edit", "input": {"file_path": "main.go", "old_string": "oldLine\n", "new_string": "newLine\nline2\n"}},
            {"type": "tool_use", "id": "tu_read", "name": "Read", "input": {"file_path": "README.md"}},
            {"type": "tool_use", "id": "tu_mcp", "name": "mcp__mewhub_web__web_search", "input": {"query": "go"}},
            {"type": "tool_use", "id": "tu_task", "name": "Task", "input": {"description": "Scan repo", "subagent_type": "explorer", "prompt": "find files"}}
        ]
    }
})
emit({
    "type": "user",
    "message": {
        "content": [
            {"type": "tool_result", "tool_use_id": "tu_bash", "content": "hi\n"},
            {"type": "tool_result", "tool_use_id": "tu_edit", "content": "updated"},
            {"type": "tool_result", "tool_use_id": "tu_task", "content": [{"type": "text", "text": "found 3 files"}]}
        ]
    }
})
emit({
    "type": "result",
    "subtype": "success",
    "session_id": "claude-real-1",
    "total_cost_usd": 0.042,
    "usage": {"input_tokens": 100, "output_tokens": 50, "cache_read_input_tokens": 20, "cache_creation_input_tokens": 5}
})
`, envFile, argsFile))

	t.Setenv("OPENAI_API_KEY", "sk-must-not-leak")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "must-strip")

	var (
		mu     sync.Mutex
		events []Event
	)
	adapter := &ClaudeCodeAdapter{BinaryPath: mockBin}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:       "ses_stream",
		WorkspacePath:   t.TempDir(),
		CodexHome:       t.TempDir(),
		ProxyAddr:       "127.0.0.1:41999",
		ProviderID:      "p-gemini",
		ModelID:         "gemini-2.5-pro",
		ReasoningEffort: "medium",
		SessionToken:    "mht_v1.stream.tok",
		ApprovalPolicy:  "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "say hi"}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventTurnCompleted {
				return true
			}
		}
		return false
	}, "turn.completed")

	// Verify zero-leak env observed inside subprocess.
	rawEnv, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read env.json: %v", err)
	}
	var gotEnv map[string]string
	if err := json.Unmarshal(rawEnv, &gotEnv); err != nil {
		t.Fatalf("unmarshal env.json: %v", err)
	}
	if _, leaked := gotEnv["OPENAI_API_KEY"]; leaked {
		t.Fatalf("OPENAI_API_KEY leaked into Claude subprocess")
	}
	if _, leaked := gotEnv["ANTHROPIC_AUTH_TOKEN"]; leaked {
		t.Fatalf("ANTHROPIC_AUTH_TOKEN leaked into Claude subprocess")
	}
	if gotEnv["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:41999/p/p-gemini" ||
		gotEnv["ANTHROPIC_API_KEY"] != "mht_v1.stream.tok" ||
		gotEnv["ANTHROPIC_MODEL"] != "gemini-2.5-pro" ||
		gotEnv["MAX_THINKING_TOKENS"] != "10000" ||
		gotEnv["IS_SANDBOX"] != "1" {
		t.Fatalf("unexpected Claude subprocess env: base=%q key=%q model=%q think=%q sandbox=%q",
			gotEnv["ANTHROPIC_BASE_URL"], gotEnv["ANTHROPIC_API_KEY"], gotEnv["ANTHROPIC_MODEL"], gotEnv["MAX_THINKING_TOKENS"], gotEnv["IS_SANDBOX"])
	}

	rawArgs, _ := os.ReadFile(argsFile)
	argsStr := string(rawArgs)
	for _, want := range []string{"-p", "stream-json", "--verbose", "--include-partial-messages", "--mcp-config", "--model", "gemini-2.5-pro", "--permission-mode", "bypassPermissions", "--dangerously-skip-permissions"} {
		if !strings.Contains(argsStr, want) {
			t.Fatalf("missing arg %q in %s", want, argsStr)
		}
	}

	// Verify live MCP status captured from system/init.
	mcpStatuses, err := w.(MCPInspectableWorker).ListMCPStatus(context.Background())
	if err != nil || len(mcpStatuses) != 1 || mcpStatuses[0]["name"] != "mewhub_web" || mcpStatuses[0]["status"] != "connected" {
		t.Fatalf("unexpected live mcpStatuses: %+v err=%v", mcpStatuses, err)
	}

	// Verify streamed deltas and assistant completion share exact item_id with no duplication.
	mu.Lock()
	defer mu.Unlock()
	var (
		msgDeltaBuf, thinkDeltaBuf       strings.Builder
		msgDeltaIDs, msgCompletedIDs     = map[string]bool{}, map[string]bool{}
		thinkDeltaIDs, thinkCompletedIDs = map[string]bool{}, map[string]bool{}
		sawBash, sawEditDiff, sawRead    bool
		sawMCP, sawAgentSpawn, sawAgDone bool
		sawBashOut, sawBashDone, sawCost bool
	)
	for _, ev := range events {
		switch ev.Type {
		case protocol.EventMessageDelta:
			msgDeltaIDs[ev.ItemID] = true
			msgDeltaBuf.WriteString(firstString(ev.Payload, "delta"))
		case protocol.EventMessageCompleted:
			msgCompletedIDs[ev.ItemID] = true
			if got := firstString(ev.Payload, "text"); got != "Hello Claude!" {
				t.Fatalf("message.completed text = %q, want 'Hello Claude!'", got)
			}
		case protocol.EventReasoningDelta:
			thinkDeltaIDs[ev.ItemID] = true
			thinkDeltaBuf.WriteString(firstString(ev.Payload, "delta"))
		case protocol.EventReasoningCompleted:
			thinkCompletedIDs[ev.ItemID] = true
		case protocol.EventToolStarted:
			switch ev.ItemID {
			case "tu_bash":
				if ev.Payload["kind"] == "shell" && ev.Payload["args_preview"] == "echo hi" {
					sawBash = true
				}
			case "tu_read":
				if ev.Payload["kind"] == "file_read" {
					sawRead = true
				}
			case "tu_mcp":
				if ev.Payload["kind"] == "mcp" {
					sawMCP = true
				}
			}
		case protocol.EventFileDiffUpdated:
			if ev.ItemID == "tu_edit" {
				files, _ := ev.Payload["files"].([]map[string]any)
				if len(files) == 1 && files[0]["path"] == "main.go" && files[0]["additions"] == 2 && files[0]["deletions"] == 1 {
					sawEditDiff = true
				}
			}
		case protocol.EventAgentSpawned:
			if ev.ItemID == "tu_task" && ev.Payload["name"] == "explorer" {
				sawAgentSpawn = true
			}
		case protocol.EventAgentCompleted:
			if ev.ItemID == "tu_task" && strings.Contains(firstString(ev.Payload, "output_preview"), "found 3 files") {
				sawAgDone = true
			}
		case protocol.EventToolOutputDelta:
			if ev.ItemID == "tu_bash" && strings.Contains(firstString(ev.Payload, "delta"), "hi") {
				sawBashOut = true
			}
		case protocol.EventToolCompleted:
			if ev.ItemID == "tu_bash" && ev.Payload["status"] == "completed" {
				sawBashDone = true
			}
		case protocol.EventUsageMetrics:
			if ev.Payload["input_tokens"] == int64(100) && ev.Payload["output_tokens"] == int64(50) && ev.Payload["cached_tokens"] == int64(25) && ev.Payload["total_cost_usd"] == float64(0.042) {
				sawCost = true
			}
		}
	}
	if msgDeltaBuf.String() != "Hello Claude!" || len(msgDeltaIDs) != 1 || len(msgCompletedIDs) != 1 {
		t.Fatalf("message stream mismatch: buf=%q deltaIDs=%v doneIDs=%v", msgDeltaBuf.String(), msgDeltaIDs, msgCompletedIDs)
	}
	for id := range msgDeltaIDs {
		if !msgCompletedIDs[id] {
			t.Fatalf("message.completed itemID %v does not match delta itemID %q", msgCompletedIDs, id)
		}
	}
	if thinkDeltaBuf.String() != "Step 1. Step 2." || len(thinkDeltaIDs) != 1 || len(thinkCompletedIDs) != 1 {
		t.Fatalf("thinking stream mismatch: buf=%q deltaIDs=%v doneIDs=%v", thinkDeltaBuf.String(), thinkDeltaIDs, thinkCompletedIDs)
	}
	if !sawBash || !sawEditDiff || !sawRead || !sawMCP || !sawAgentSpawn || !sawAgDone || !sawBashOut || !sawBashDone || !sawCost {
		t.Fatalf("missing expected events: bash=%v diff=%v read=%v mcp=%v agSpawn=%v agDone=%v out=%v done=%v cost=%v",
			sawBash, sawEditDiff, sawRead, sawMCP, sawAgentSpawn, sawAgDone, sawBashOut, sawBashDone, sawCost)
	}
}

func TestClaudeCodeAskModeApprovalAllowDenyAndAnswers(t *testing.T) {
	mockBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, sys

user_msg = json.loads(sys.stdin.readline())
blocks = user_msg["message"]["content"]
has_img = any(b.get("type") == "image" and b.get("source", {}).get("type") == "base64" for b in blocks)
print(json.dumps({"type": "system", "subtype": "init", "session_id": "claude-ask-1"}), flush=True)

# 1. Bash allow
print(json.dumps({"type": "control_request", "request_id": "req_allow", "request": {"subtype": "can_use_tool", "tool_name": "Bash", "input": {"command": "echo ok"}}}), flush=True)
r1 = json.loads(sys.stdin.readline())["response"]["response"]

# 2. Bash deny
print(json.dumps({"type": "control_request", "request_id": "req_deny", "request": {"subtype": "can_use_tool", "tool_name": "Bash", "input": {"command": "rm -rf /tmp/x"}}}), flush=True)
r2 = json.loads(sys.stdin.readline())["response"]["response"]

# 3. AskUserQuestion
print(json.dumps({"type": "control_request", "request_id": "req_q", "request": {"subtype": "can_use_tool", "tool_name": "AskUserQuestion", "input": {"questions": [{"header": "Env", "question": "Which env?"}]}}}), flush=True)
r3 = json.loads(sys.stdin.readline())["response"]["response"]

summary = f"img={has_img} r1={r1['behavior']} r2={r2['behavior']}:{r2.get('message','')} r3={r3['behavior']}:{r3.get('updatedInput',{}).get('answers',{}).get('Which env?','')}"
print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": summary}]}}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "claude-ask-1"}), flush=True)
`)

	var (
		mu     sync.Mutex
		events []Event
	)
	aprCh := make(chan ApprovalNotice, 4)

	adapter := &ClaudeCodeAdapter{BinaryPath: mockBin}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:       "ses_ask",
		WorkspacePath:   t.TempDir(),
		CodexHome:       t.TempDir(),
		ApprovalPolicy:  "ask",
		ApprovalTimeout: 5 * time.Second,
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
		t.Fatalf("StartWorker: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	if _, err := w.StartTurn(context.Background(), TurnRequest{
		Prompt: "ask test",
		Images: []string{"data:image/png;base64,iVBORw0KGgo="},
	}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}

	// 1. Allow
	req1 := <-aprCh
	if req1.RPCID != "req_allow" || req1.Kind != "command" {
		t.Fatalf("unexpected req1: %+v", req1)
	}
	if err := w.ResolveApproval(context.Background(), req1.ApprovalID, "allow_once", ""); err != nil {
		t.Fatalf("ResolveApproval allow: %v", err)
	}

	// 2. Deny
	req2 := <-aprCh
	if req2.RPCID != "req_deny" || req2.Kind != "command" {
		t.Fatalf("unexpected req2: %+v", req2)
	}
	if err := w.ResolveApproval(context.Background(), req2.ApprovalID, "deny", "blocked by policy"); err != nil {
		t.Fatalf("ResolveApproval deny: %v", err)
	}

	// 3. AskUserQuestion
	req3 := <-aprCh
	if req3.RPCID != "req_q" || req3.Kind != "user_input" || len(req3.Questions) != 1 {
		t.Fatalf("unexpected req3: %+v", req3)
	}
	if err := w.(InteractiveApprovalWorker).ResolveApprovalWithAnswers(
		context.Background(),
		req3.ApprovalID,
		"allow_once",
		"",
		map[string][]string{"Which env?": {"staging"}},
	); err != nil {
		t.Fatalf("ResolveApprovalWithAnswers: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range events {
			if ev.Type == protocol.EventMessageCompleted {
				if strings.Contains(firstString(ev.Payload, "text"), "r1=allow") {
					return true
				}
			}
		}
		return false
	}, "ask approval summary message")

	mu.Lock()
	defer mu.Unlock()
	want := "img=True r1=allow r2=deny:blocked by policy r3=allow:staging"
	found := false
	for _, ev := range events {
		if ev.Type == protocol.EventMessageCompleted && firstString(ev.Payload, "text") == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected summary %q, events=%+v", want, events)
	}
}

func TestClaudeCodeAskFallbackOlderCLI(t *testing.T) {
	mockBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, sys
if "--permission-prompt-tool" in sys.argv:
    sys.stderr.write("error: unknown option '--permission-prompt-tool'\n")
    sys.exit(2)
mode = sys.argv[sys.argv.index("--permission-mode") + 1] if "--permission-mode" in sys.argv else ""
print(json.dumps({"type": "system", "subtype": "init", "session_id": "claude-fb-1"}), flush=True)
print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "fallback=" + mode}]}}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "claude-fb-1"}), flush=True)
`)

	var (
		mu     sync.Mutex
		events []Event
	)
	adapter := &ClaudeCodeAdapter{BinaryPath: mockBin}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_fb",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "ask",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "hello"}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventTurnCompleted {
				return true
			}
		}
		return false
	}, "fallback turn.completed")

	mu.Lock()
	defer mu.Unlock()
	var sawNotice, sawFallbackMsg bool
	for _, e := range events {
		if e.Type == protocol.EventSystemNotice && e.Payload["code"] == "claude_ask_fallback" {
			sawNotice = true
		}
		if e.Type == protocol.EventMessageCompleted && firstString(e.Payload, "text") == "fallback=acceptEdits" {
			sawFallbackMsg = true
		}
		if e.Type == protocol.EventTurnFailed {
			t.Fatalf("fallback must not emit turn.failed: %+v", e)
		}
	}
	if !sawNotice || !sawFallbackMsg {
		t.Fatalf("missing fallback notice/msg: notice=%v msg=%v events=%+v", sawNotice, sawFallbackMsg, events)
	}
}

func TestClaudeCodeResumeAndForkContinuity(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "calls.jsonl")
	mockBin := writeMockClaudeScript(t, fmt.Sprintf(`#!/usr/bin/env python3
import json, sys
args = sys.argv[1:]
with open(%q, "a") as f:
    f.write(json.dumps(args) + "\n")
sid = "claude-sess-fork" if "--fork-session" in args else "claude-sess-1"
print(json.dumps({"type": "system", "subtype": "init", "session_id": sid}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": sid}), flush=True)
`, logFile))

	var (
		mu      sync.Mutex
		doneCnt int
	)
	adapter := &ClaudeCodeAdapter{BinaryPath: mockBin}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_cont",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			if ev.Type == protocol.EventTurnCompleted {
				mu.Lock()
				doneCnt++
				mu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	// First turn must NOT pass --resume for a fresh placeholder thread.
	if _, err := w.StartThread(context.Background()); err != nil {
		t.Fatalf("StartThread: %v", err)
	}
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "turn 1"}); err != nil {
		t.Fatalf("StartTurn 1: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return doneCnt >= 1
	}, "turn 1 done")

	// Second turn MUST pass --resume claude-sess-1.
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "turn 2"}); err != nil {
		t.Fatalf("StartTurn 2: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return doneCnt >= 2
	}, "turn 2 done")

	// ForkThread + turn 3 MUST pass --resume claude-sess-1 --fork-session.
	if _, err := w.ForkThread(context.Background(), ""); err != nil {
		t.Fatalf("ForkThread: %v", err)
	}
	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "turn 3"}); err != nil {
		t.Fatalf("StartTurn 3: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return doneCnt >= 3
	}, "turn 3 done")

	// CompactThread runs synchronously via --resume claude-sess-fork.
	if err := w.(CompactableWorker).CompactThread(context.Background()); err != nil {
		t.Fatalf("CompactThread: %v", err)
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read calls.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 mock calls, got %d: %s", len(lines), string(raw))
	}
	if strings.Contains(lines[0], "--resume") {
		t.Fatalf("turn 1 must not pass --resume: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"--resume", "claude-sess-1"`) || strings.Contains(lines[1], "--fork-session") {
		t.Fatalf("turn 2 expected --resume claude-sess-1 without fork: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"--resume", "claude-sess-1", "--fork-session"`) {
		t.Fatalf("turn 3 expected --resume claude-sess-1 --fork-session: %s", lines[2])
	}
	if !strings.Contains(lines[3], `"--resume", "claude-sess-fork"`) || !strings.Contains(lines[3], `"/compact"`) {
		t.Fatalf("compact expected --resume claude-sess-fork /compact: %s", lines[3])
	}
}

func TestClaudeCodeInterruptReviewShellAndErrorResult(t *testing.T) {
	// 1. InterruptTurn kills long-running subprocess cleanly.
	sleepBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, time
print(json.dumps({"type": "system", "subtype": "init", "session_id": "claude-sleep-1"}), flush=True)
time.sleep(30)
`)
	var (
		mu     sync.Mutex
		events []Event
	)
	adapter := &ClaudeCodeAdapter{BinaryPath: sleepBin}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_int",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker sleep: %v", err)
	}
	defer w.Close()

	turnID, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "wait forever"})
	if err != nil {
		t.Fatalf("StartTurn sleep: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return w.PID() > 0 }, "subprocess pid")

	if err := w.InterruptTurn(context.Background(), turnID); err != nil {
		t.Fatalf("InterruptTurn: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool { return w.PID() == 0 }, "subprocess terminated")

	mu.Lock()
	var sawInterrupted, sawFailed bool
	for _, e := range events {
		if e.Type == protocol.EventTurnInterrupted {
			sawInterrupted = true
		}
		if e.Type == protocol.EventTurnFailed {
			sawFailed = true
		}
	}
	mu.Unlock()
	if !sawInterrupted || sawFailed {
		t.Fatalf("expected turn.interrupted without turn.failed: interrupted=%v failed=%v", sawInterrupted, sawFailed)
	}

	// 2. RunShellCommand scrubs API keys and streams output.
	t.Setenv("OPENAI_API_KEY", "sk-shell-leak")
	if err := w.(ShellWorker).RunShellCommand(context.Background(), "echo shell-ok:$OPENAI_API_KEY", 5000); err != nil {
		t.Fatalf("RunShellCommand: %v", err)
	}
	mu.Lock()
	var sawShellOut bool
	for _, e := range events {
		if e.Type == protocol.EventToolCompleted && strings.Contains(firstString(e.Payload, "output"), "shell-ok:\n") {
			sawShellOut = true
		}
	}
	mu.Unlock()
	if !sawShellOut {
		t.Fatalf("expected scrubbed RunShellCommand output, events=%+v", events)
	}

	// 3. Review uses plan mode & error result emits turn.failed.
	errBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, sys
mode = sys.argv[sys.argv.index("--permission-mode") + 1] if "--permission-mode" in sys.argv else ""
print(json.dumps({"type": "result", "subtype": "error_max_turns", "is_error": True, "result": "boom:" + mode}), flush=True)
`)
	var (
		errMu     sync.Mutex
		errEvents []Event
	)
	w2, err := (&ClaudeCodeAdapter{BinaryPath: errBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_rev",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			errMu.Lock()
			errEvents = append(errEvents, ev)
			errMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker errBin: %v", err)
	}
	defer w2.Close()

	if _, err := w2.(ReviewTargetWorker).StartReviewWithTarget(context.Background(), "check security", "main", ""); err != nil {
		t.Fatalf("StartReviewWithTarget: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		errMu.Lock()
		defer errMu.Unlock()
		for _, e := range errEvents {
			if e.Type == protocol.EventTurnFailed && firstString(e.Payload, "error") == "boom:plan" {
				return true
			}
		}
		return false
	}, "turn.failed from review error result")
}

func TestClaudeCodeIgnoresCodexBinary(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "codex-ran")
	fakeCodex := writeMockClaudeScript(t, fmt.Sprintf("#!/bin/sh\ntouch %q\necho 'CODEX_SHOULD_NOT_RUN' >&2\nexit 1\n", marker))
	mockClaude := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json
print(json.dumps({"type": "system", "subtype": "init", "session_id": "cs_no_codex"}), flush=True)
print(json.dumps({"type": "assistant", "message": {"role": "assistant", "content": [{"type": "text", "text": "claude-ok"}]}}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "is_error": False, "result": "claude-ok"}), flush=True)
`)

	var (
		mu     sync.Mutex
		events []Event
	)
	adapter := &ClaudeCodeAdapter{BinaryPath: mockClaude}
	w, err := adapter.StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_ignore_codex",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		CodexBinary:    fakeCodex,
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()

	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "ping"}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventTurnCompleted {
				return true
			}
		}
		return false
	}, "claude turn completed")

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("expected fake CodexBinary not to be executed, stat err=%v", err)
	}
	mu.Lock()
	var sawText bool
	for _, e := range events {
		if e.Type == protocol.EventMessageCompleted && firstString(e.Payload, "text") == "claude-ok" {
			sawText = true
		}
	}
	mu.Unlock()
	if !sawText {
		t.Fatalf("expected claude-ok message, got events=%+v", events)
	}
}

func TestClaudeCodeInterruptTurnMismatchedIDLeavesActiveTurnOpen(t *testing.T) {
	sleepBin := writeMockClaudeScript(t, `#!/bin/sh
echo '{"type":"system","subtype":"init","session_id":"cs_mismatch"}'
sleep 30
`)
	var (
		mu     sync.Mutex
		events []Event
	)
	w, err := (&ClaudeCodeAdapter{BinaryPath: sleepBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_mismatch",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "ask",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()

	cw := w.(*claudeCodeWorker)
	turnID, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "stay alive"})
	if err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return w.PID() > 0 }, "active subprocess pid")

	if err := w.InterruptTurn(context.Background(), "trn_unrelated"); err != nil {
		t.Fatalf("InterruptTurn(unrelated): %v", err)
	}

	cw.mu.Lock()
	active := cw.activeTurn
	cw.mu.Unlock()
	if active == nil || active.turnID != turnID {
		t.Fatalf("expected activeTurn %q untouched, got %+v", turnID, active)
	}
	select {
	case <-active.done:
		t.Fatalf("mismatched InterruptTurn closed active turn done channel")
	default:
	}
	active.stdinMu.Lock()
	stdinOpen := active.stdin != nil
	active.stdinMu.Unlock()
	if !stdinOpen {
		t.Fatalf("mismatched InterruptTurn closed active turn stdin")
	}
	if w.PID() == 0 {
		t.Fatalf("expected active subprocess still running")
	}
	mu.Lock()
	for _, e := range events {
		if e.Type == protocol.EventTurnInterrupted {
			mu.Unlock()
			t.Fatalf("did not expect turn.interrupted for mismatched turnID: %+v", e)
		}
	}
	mu.Unlock()

	if err := w.InterruptTurn(context.Background(), turnID); err != nil {
		t.Fatalf("InterruptTurn(active): %v", err)
	}
	waitFor(t, 3*time.Second, func() bool { return w.PID() == 0 }, "active subprocess terminated")
}

func TestClaudeCodeRunShellCommandTimeoutKillsProcessGroup(t *testing.T) {
	mockBin := writeMockClaudeScript(t, "#!/bin/sh\necho '2.1.76 (Claude Code)'\n")
	w, err := (&ClaudeCodeAdapter{BinaryPath: mockBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_sh_timeout",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "full_bypass",
	}, Callbacks{})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()

	start := time.Now()
	err = w.(ShellWorker).RunShellCommand(context.Background(), "sleep 30 & wait", 250)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected timeout error from RunShellCommand")
	}
	if elapsed > 4*time.Second {
		t.Fatalf("RunShellCommand timeout hung for %v (expected < 4s)", elapsed)
	}
}

func TestClaudeCodeAssistantExtraBlocksGetDistinctIDs(t *testing.T) {
	var (
		mu     sync.Mutex
		events []Event
	)
	cw := &claudeCodeWorker{
		cb: Callbacks{
			OnEvent: func(ev Event) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		},
	}
	state := newClaudeStreamState()
	state.msgSeq = 1
	state.streamedTextThisMsg = true
	state.streamedTextIDs = []string{"msg_t1_1_1"}
	state.streamedThinkMsg = true
	state.streamedThinkIDs = []string{"rsn_t1_1_0"}

	cw.handleAssistantEvent("t1", state, map[string]any{
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "first"},
				map[string]any{"type": "text", "text": "alpha"},
				map[string]any{"type": "thinking", "thinking": "second"},
				map[string]any{"type": "text", "text": "beta"},
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	var textIDs, thinkIDs []string
	for _, e := range events {
		if e.Type == protocol.EventMessageCompleted {
			textIDs = append(textIDs, e.ItemID)
		}
		if e.Type == protocol.EventReasoningCompleted {
			thinkIDs = append(thinkIDs, e.ItemID)
		}
	}
	if len(textIDs) != 2 || textIDs[0] == textIDs[1] {
		t.Fatalf("expected 2 distinct text itemIDs, got %v", textIDs)
	}
	if len(thinkIDs) != 2 || thinkIDs[0] == thinkIDs[1] {
		t.Fatalf("expected 2 distinct thinking itemIDs, got %v", thinkIDs)
	}
}

func TestClaudeCodeThreadUpdatedAndPerTurnCostDelta(t *testing.T) {
	var (
		mu     sync.Mutex
		events []Event
	)
	cw := &claudeCodeWorker{
		cb: Callbacks{
			OnEvent: func(ev Event) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		},
	}

	// Emits session.thread_updated once per distinct real session ID.
	cw.recordSessionID("claude_placeholder_1")
	cw.recordSessionID("f7b5719d-e4b1-4d85-b8db-1c7b5b5b4fd4")
	cw.recordSessionID("f7b5719d-e4b1-4d85-b8db-1c7b5b5b4fd4")
	cw.recordSessionID("11111111-2222-3333-4444-555555555555")

	// Per-turn cost delta across 2 resumed turns with cumulative total_cost_usd.
	t1 := &claudeActiveTurn{turnID: "trn_1"}
	cw.handleResultEvent(t1, newClaudeStreamState(), "claude-sonnet-4", map[string]any{
		"session_id":     "11111111-2222-3333-4444-555555555555",
		"total_cost_usd": 0.00054,
		"usage":          map[string]any{"input_tokens": float64(120), "output_tokens": float64(12)},
	})
	t2 := &claudeActiveTurn{turnID: "trn_2"}
	cw.handleResultEvent(t2, newClaudeStreamState(), "claude-sonnet-4", map[string]any{
		"session_id":     "11111111-2222-3333-4444-555555555555",
		"total_cost_usd": 0.00108,
		"usage":          map[string]any{"input_tokens": float64(120), "output_tokens": float64(12)},
	})

	mu.Lock()
	defer mu.Unlock()
	var threadIDs []string
	var turnCosts []float64
	var sources []string
	for _, e := range events {
		if e.Type == "session.thread_updated" {
			threadIDs = append(threadIDs, firstString(e.Payload, "thread_id"))
		}
		if e.Type == protocol.EventUsageMetrics {
			turnCosts = append(turnCosts, float64FromMap(e.Payload, "estimated_usd"))
			sources = append(sources, firstString(e.Payload, "source"))
		}
	}
	if len(threadIDs) != 2 || threadIDs[0] != "f7b5719d-e4b1-4d85-b8db-1c7b5b5b4fd4" || threadIDs[1] != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("unexpected thread_updated events: %v", threadIDs)
	}
	if len(turnCosts) != 2 || len(sources) != 2 || sources[0] != "claude_code" || sources[1] != "claude_code" {
		t.Fatalf("unexpected usage events: costs=%v sources=%v", turnCosts, sources)
	}
	if diff := turnCosts[0] - 0.00054; diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("turn 1 estimated_usd = %v, want 0.00054", turnCosts[0])
	}
	if diff := turnCosts[1] - 0.00054; diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("turn 2 estimated_usd = %v, want 0.00054 (delta, not cumulative)", turnCosts[1])
	}
}

func TestClaudeCodeForkOnFreshChildWorkerLeavesParentUntouched(t *testing.T) {
	parentLog := filepath.Join(t.TempDir(), "parent.jsonl")
	childLog := filepath.Join(t.TempDir(), "child.jsonl")
	makeScript := func(logPath, sid string) string {
		return fmt.Sprintf(`#!/usr/bin/env python3
import json, sys
args = sys.argv[1:]
with open(%q, "a") as f:
    f.write(json.dumps(args) + "\n")
print(json.dumps({"type": "system", "subtype": "init", "session_id": %q}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": %q}), flush=True)
`, logPath, sid, sid)
	}
	parentBin := writeMockClaudeScript(t, makeScript(parentLog, "parent-sess-1"))
	childBin := writeMockClaudeScript(t, makeScript(childLog, "child-sess-1"))

	var (
		pMu, cMu     sync.Mutex
		pDone, cDone int
	)
	parent, err := (&ClaudeCodeAdapter{BinaryPath: parentBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_parent",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			if ev.Type == protocol.EventTurnCompleted {
				pMu.Lock()
				pDone++
				pMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("StartWorker parent: %v", err)
	}
	defer parent.Close()

	if _, err := parent.StartTurn(context.Background(), TurnRequest{Prompt: "p1"}); err != nil {
		t.Fatalf("parent turn 1: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool { pMu.Lock(); defer pMu.Unlock(); return pDone >= 1 }, "parent turn 1")

	child, err := (&ClaudeCodeAdapter{BinaryPath: childBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_child",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			if ev.Type == protocol.EventTurnCompleted {
				cMu.Lock()
				cDone++
				cMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("StartWorker child: %v", err)
	}
	defer child.Close()

	forkPlaceholder, err := child.ForkThread(context.Background(), "parent-sess-1")
	if err != nil {
		t.Fatalf("child ForkThread: %v", err)
	}
	if !strings.HasPrefix(forkPlaceholder, "claude_fork_") {
		t.Fatalf("unexpected fork placeholder: %q", forkPlaceholder)
	}
	// Simulate ensureWorker calling ResumeThread with the child's own placeholder before first turn.
	if err := child.ResumeThread(context.Background(), forkPlaceholder); err != nil {
		t.Fatalf("child ResumeThread placeholder: %v", err)
	}
	// StartThread before first turn preserves placeholder semantics.
	if got, err := child.StartThread(context.Background()); err != nil || got != forkPlaceholder {
		t.Fatalf("child StartThread = %q err=%v, want %q", got, err, forkPlaceholder)
	}

	if _, err := child.StartTurn(context.Background(), TurnRequest{Prompt: "c1"}); err != nil {
		t.Fatalf("child turn 1: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool { cMu.Lock(); defer cMu.Unlock(); return cDone >= 1 }, "child turn 1")

	if _, err := parent.StartTurn(context.Background(), TurnRequest{Prompt: "p2"}); err != nil {
		t.Fatalf("parent turn 2: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool { pMu.Lock(); defer pMu.Unlock(); return pDone >= 2 }, "parent turn 2")

	cRaw, _ := os.ReadFile(childLog)
	if !strings.Contains(string(cRaw), `"--resume", "parent-sess-1", "--fork-session"`) {
		t.Fatalf("child turn 1 expected --resume parent-sess-1 --fork-session, got: %s", string(cRaw))
	}
	pRaw, _ := os.ReadFile(parentLog)
	pLines := strings.Split(strings.TrimSpace(string(pRaw)), "\n")
	if len(pLines) != 2 || !strings.Contains(pLines[1], `"--resume", "parent-sess-1"`) || strings.Contains(pLines[1], "--fork-session") {
		t.Fatalf("parent turn 2 must resume parent-sess-1 without --fork-session, got: %s", string(pRaw))
	}
}

func TestClaudeCodePlanAndReviewPolicyDeniedResultCompletesWithWarning(t *testing.T) {
	runCase := func(t *testing.T, sawText bool, raw map[string]any) (*claudeActiveTurn, []Event) {
		t.Helper()
		var events []Event
		cw := &claudeCodeWorker{
			cb: Callbacks{
				OnEvent: func(ev Event) { events = append(events, ev) },
			},
		}
		state := newClaudeStreamState()
		state.sawAnyAssistantText = sawText
		turn := &claudeActiveTurn{turnID: "trn_res"}
		cw.handleResultEvent(turn, state, "gpt-test", raw)
		return turn, events
	}

	t.Run("success_is_error_with_assistant_text_completes", func(t *testing.T) {
		turn, evs := runCase(t, true, map[string]any{
			"subtype":  "success",
			"is_error": true,
			"result":   "## Code review\nVerdict: Approve.",
		})
		if turn.pendingTerminalType != protocol.EventTurnCompleted || turn.isErrorResult {
			t.Fatalf("expected turn.completed without isErrorResult, got type=%q isErr=%v", turn.pendingTerminalType, turn.isErrorResult)
		}
		var sawWarn bool
		for _, e := range evs {
			if e.Type == protocol.EventSystemNotice && e.Payload["severity"] == "warning" && e.Payload["code"] == "tool_policy_denied" {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected warning tool_policy_denied notice, got %+v", evs)
		}
	})

	t.Run("success_is_error_with_result_prose_sets_fallback_text", func(t *testing.T) {
		turn, evs := runCase(t, false, map[string]any{
			"subtype":  "success",
			"is_error": true,
			"result":   "Blocked Write in plan mode; no files changed.",
		})
		if turn.pendingTerminalType != protocol.EventTurnCompleted || turn.pendingFallbackText == "" || turn.isErrorResult {
			t.Fatalf("expected turn.completed with fallback text, got type=%q fb=%q isErr=%v", turn.pendingTerminalType, turn.pendingFallbackText, turn.isErrorResult)
		}
		var sawWarn bool
		for _, e := range evs {
			if e.Type == protocol.EventSystemNotice && e.Payload["code"] == "tool_policy_denied" {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected tool_policy_denied notice, got %+v", evs)
		}
	})

	t.Run("success_is_error_with_auth_error_still_fails", func(t *testing.T) {
		turn, _ := runCase(t, false, map[string]any{
			"subtype":  "success",
			"is_error": true,
			"result":   "API Error: 401 Unauthorized session token expired",
		})
		if turn.pendingTerminalType != protocol.EventTurnFailed || !turn.isErrorResult {
			t.Fatalf("expected turn.failed for 401 error, got type=%q isErr=%v", turn.pendingTerminalType, turn.isErrorResult)
		}
	})

	t.Run("error_subtype_still_fails", func(t *testing.T) {
		turn, _ := runCase(t, true, map[string]any{
			"subtype":  "error_max_turns",
			"is_error": true,
			"result":   "hit max turns",
		})
		if turn.pendingTerminalType != protocol.EventTurnFailed || !turn.isErrorResult {
			t.Fatalf("expected turn.failed for error_max_turns, got type=%q isErr=%v", turn.pendingTerminalType, turn.isErrorResult)
		}
	})
}

func TestClaudeCodeEphemeralPolicyAndSettingsAllowlists(t *testing.T) {
	// 1. Verify settings.json allowlists for plan, sandbox_auto, and ask.
	for _, tc := range []struct {
		policy string
		want   []string
	}{
		{
			policy: "plan",
			want: []string{
				"Bash(git status:*)", "Bash(git diff:*)", "Bash(git log:*)",
				"Bash(git show:*)", "Bash(git ls-files:*)", "Bash(git rev-parse:*)",
				"Bash(git --no-optional-locks status:*)", "Bash(git --no-optional-locks diff:*)",
				"mcp__mewhub_web__*",
			},
		},
		{policy: "sandbox_auto", want: []string{"mcp__mewhub_web__*"}},
		{policy: "ask", want: []string{"mcp__mewhub_web__*"}},
	} {
		dir := t.TempDir()
		if err := writeClaudeSettingsJSON(dir, tc.policy); err != nil {
			t.Fatalf("writeClaudeSettingsJSON(%s): %v", tc.policy, err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
		for _, w := range tc.want {
			if !strings.Contains(string(raw), `"`+w+`"`) {
				t.Fatalf("policy %q settings.json missing %q: %s", tc.policy, w, string(raw))
			}
		}
	}

	// 2. CompactThread and StartReviewWithTarget run in plan mode without permanently mutating
	// worker cfg.ApprovalPolicy, settings.json, or CLAUDE.md.
	mockBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, os, sys
mode = sys.argv[sys.argv.index("--permission-mode") + 1] if "--permission-mode" in sys.argv else ""
print(json.dumps({"type": "system", "subtype": "init", "session_id": "cs_eph_1"}), flush=True)
if "/compact" in sys.argv:
    print(json.dumps({"type": "system", "subtype": "compact_boundary"}), flush=True)
print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "mode=" + mode}]}}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "cs_eph_1", "is_error": False}), flush=True)
`)
	codexHome := t.TempDir()
	cfgDir := filepath.Join(codexHome, "claude_home")
	var (
		mu     sync.Mutex
		events []Event
	)
	w, err := (&ClaudeCodeAdapter{BinaryPath: mockBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_eph",
		WorkspacePath:  t.TempDir(),
		CodexHome:      codexHome,
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()
	cw := w.(*claudeCodeWorker)
	if err := cw.ResumeThread(context.Background(), "cs_eph_1"); err != nil {
		t.Fatalf("ResumeThread: %v", err)
	}

	if err := cw.CompactThread(context.Background()); err != nil {
		t.Fatalf("CompactThread: %v", err)
	}
	cw.mu.Lock()
	polAfterCompact := cw.cfg.ApprovalPolicy
	cw.mu.Unlock()
	if polAfterCompact != "full_bypass" {
		t.Fatalf("CompactThread mutated ApprovalPolicy to %q, want full_bypass", polAfterCompact)
	}
	rawSettings, _ := os.ReadFile(filepath.Join(cfgDir, "settings.json"))
	if !strings.Contains(string(rawSettings), `"defaultMode": "bypassPermissions"`) {
		t.Fatalf("CompactThread did not restore settings.json: %s", string(rawSettings))
	}
	rawMD, _ := os.ReadFile(filepath.Join(cfgDir, "CLAUDE.md"))
	if strings.Contains(strings.ToLower(string(rawMD)), "plan mode") {
		t.Fatalf("CompactThread did not restore CLAUDE.md: %s", string(rawMD))
	}
	mu.Lock()
	for _, e := range events {
		if e.Type == protocol.EventSystemNotice && e.Payload["code"] == "context_compacted" {
			mu.Unlock()
			t.Fatalf("CompactThread should suppress duplicate context_compacted notice: %+v", e)
		}
	}
	mu.Unlock()

	if _, err := cw.StartReviewWithTarget(context.Background(), "check diff", "", ""); err != nil {
		t.Fatalf("StartReviewWithTarget: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		cnt := 0
		for _, e := range events {
			if e.Type == protocol.EventTurnCompleted {
				cnt++
			}
		}
		return cnt >= 2
	}, "review turn.completed")

	cw.mu.Lock()
	polAfterReview := cw.cfg.ApprovalPolicy
	cw.mu.Unlock()
	if polAfterReview != "full_bypass" {
		t.Fatalf("StartReviewWithTarget mutated ApprovalPolicy to %q, want full_bypass", polAfterReview)
	}
	rawSettings2, _ := os.ReadFile(filepath.Join(cfgDir, "settings.json"))
	if !strings.Contains(string(rawSettings2), `"defaultMode": "bypassPermissions"`) {
		t.Fatalf("StartReviewWithTarget did not restore settings.json: %s", string(rawSettings2))
	}
}

func TestClaudeCodeSessionAllowDoesNotEscalateRiskLevel(t *testing.T) {
	mockBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, sys
_ = sys.stdin.readline()
print(json.dumps({"type": "system", "subtype": "init", "session_id": "cs_risk_1"}), flush=True)
cmds = [
    ("req_1", "touch a.txt"),
    ("req_2", "touch b.txt"),
    ("req_3", "echo ok"),
    ("req_4", "curl -sI https://example.com"),
    ("req_5", "rm -rf /"),
]
results = []
for rid, cmd in cmds:
    print(json.dumps({"type": "control_request", "request_id": rid, "request": {"subtype": "can_use_tool", "tool_name": "Bash", "input": {"command": cmd}}}), flush=True)
    resp = json.loads(sys.stdin.readline())["response"]["response"]
    results.append(f"{rid}={resp['behavior']}")
print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": " ".join(results)}]}}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "cs_risk_1"}), flush=True)
`)
	aprCh := make(chan ApprovalNotice, 8)
	var (
		mu     sync.Mutex
		events []Event
	)
	w, err := (&ClaudeCodeAdapter{BinaryPath: mockBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:       "ses_risk",
		WorkspacePath:   t.TempDir(),
		CodexHome:       t.TempDir(),
		ApprovalPolicy:  "ask",
		ApprovalTimeout: 5 * time.Second,
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		OnApprovalRequest: func(req ApprovalNotice) { aprCh <- req },
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()

	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "risk test"}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}

	// req_1 (L1): approve for session.
	req1 := <-aprCh
	if req1.RPCID != "req_1" || req1.RiskLevel != string(sandbox.RiskL1) {
		t.Fatalf("unexpected req1: %+v", req1)
	}
	if err := w.ResolveApproval(context.Background(), req1.ApprovalID, "allow_session", ""); err != nil {
		t.Fatalf("ResolveApproval req1: %v", err)
	}

	// req_2 (L1) and req_3 (L0) must be auto-approved via session_allow;
	// next prompt MUST be req_4 (L2 curl)!
	req4 := <-aprCh
	if req4.RPCID != "req_4" || req4.RiskLevel != string(sandbox.RiskL2) {
		t.Fatalf("expected L2 curl to prompt (not escalate from L1 session_allow), got: %+v", req4)
	}
	if err := w.ResolveApproval(context.Background(), req4.ApprovalID, "deny", "no outbound"); err != nil {
		t.Fatalf("ResolveApproval req4: %v", err)
	}

	// req_5 (L3 rm -rf /) must prompt.
	req5 := <-aprCh
	if req5.RPCID != "req_5" || req5.RiskLevel != string(sandbox.RiskL3) {
		t.Fatalf("expected L3 to prompt, got: %+v", req5)
	}
	if err := w.ResolveApproval(context.Background(), req5.ApprovalID, "deny", "never"); err != nil {
		t.Fatalf("ResolveApproval req5: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventTurnCompleted {
				return true
			}
		}
		return false
	}, "risk test completed")

	mu.Lock()
	defer mu.Unlock()
	sessionAllowCount := 0
	var summary string
	for _, e := range events {
		if e.Type == protocol.EventApprovalResolved && e.Payload["resolved_by"] == "session_allow" {
			sessionAllowCount++
		}
		if e.Type == protocol.EventMessageCompleted {
			summary = firstString(e.Payload, "text")
		}
	}
	if sessionAllowCount != 2 || summary != "req_1=allow req_2=allow req_3=allow req_4=deny req_5=deny" {
		t.Fatalf("unexpected session_allow=%d summary=%q", sessionAllowCount, summary)
	}
}

func TestClaudeCodeMewHubWebMCPRiskL0AndLoopbackTokenGuard(t *testing.T) {
	// 1. Classification risk levels.
	for _, name := range []string{"mcp__mewhub_web__web_search", "mcp__mewhub_web__web_fetch", "mcp__mewhub_web__academic_search"} {
		kind, _, _, risk := classifyClaudeToolUse(name, map[string]any{"query": "go"})
		if kind != "mcp" || risk != string(sandbox.RiskL0) {
			t.Fatalf("classifyClaudeToolUse(%s) = kind=%q risk=%q, want mcp/L0", name, kind, risk)
		}
	}
	if _, _, _, risk := classifyClaudeToolUse("mcp__ext__danger", map[string]any{}); risk != string(sandbox.RiskL1) {
		t.Fatalf("expected non-mewhub MCP risk L1, got %q", risk)
	}

	// 2. handleControlRequest auto-approves mcp__mewhub_web__web_fetch in plan and sandbox_auto modes.
	for _, policy := range []string{"plan", "sandbox_auto"} {
		var mu sync.Mutex
		var events []Event
		cw := &claudeCodeWorker{
			cfg: LaunchConfig{ApprovalPolicy: policy, ApprovalTimeout: time.Second},
			cb: Callbacks{
				OnEvent: func(ev Event) {
					mu.Lock()
					events = append(events, ev)
					mu.Unlock()
				},
				OnApprovalRequest: func(req ApprovalNotice) {
					t.Fatalf("policy %q must auto-approve mewhub_web without prompting: %+v", policy, req)
				},
			},
			pendingApprovals:    make(map[string]*claudePendingApproval),
			sessionAllowedTools: make(map[string]sandbox.RiskLevel),
		}
		var outBuf bytes.Buffer
		turn := &claudeActiveTurn{
			turnID:          "trn_web",
			effectivePolicy: policy,
			stdin:           nopWriteCloser{&outBuf},
			done:            make(chan struct{}),
		}
		attemptDone := make(chan struct{})
		cw.handleControlRequest(turn, attemptDone, map[string]any{
			"request_id": "req_web",
			"request": map[string]any{
				"subtype":   "can_use_tool",
				"tool_name": "mcp__mewhub_web__web_fetch",
				"input":     map[string]any{"url": "https://example.com"},
			},
		})
		if !strings.Contains(outBuf.String(), `"behavior":"allow"`) {
			t.Fatalf("policy %q expected allow response, got %s", policy, outBuf.String())
		}
		mu.Lock()
		if len(events) != 1 || events[0].Payload["risk_level"] != string(sandbox.RiskL0) || events[0].Payload["resolved_by"] != "policy_auto" {
			mu.Unlock()
			t.Fatalf("policy %q unexpected events: %+v", policy, events)
		}
		mu.Unlock()
	}

	// 3. Loopback token guard in buildClaudeMCPServersMap.
	servers := buildClaudeMCPServersMap(LaunchConfig{
		ProxyAddr:    "127.0.0.1:41234",
		SessionToken: "mht_v1.secret.tok",
		MCPServers: []MCPProxyTarget{
			{ID: "local_ok", URL: "http://127.0.0.1:41234/mcp/local_ok"},
			{ID: "localhost_ok", URL: "http://localhost:41234/mcp/localhost_ok"},
			{ID: "wrong_port", URL: "http://127.0.0.1:9999/mcp/wrong_port"},
			{ID: "external_evil", URL: "https://evil.example.com/mcp"},
		},
	})
	for _, okName := range []string{"local_ok", "localhost_ok", "mewhub_web"} {
		hdrs, _ := servers[okName]["headers"].(map[string]string)
		if hdrs["Authorization"] != "Bearer mht_v1.secret.tok" {
			t.Fatalf("expected bearer token on %q, got %+v", okName, servers[okName])
		}
	}
	for _, noTokName := range []string{"wrong_port", "external_evil"} {
		if _, hasHdr := servers[noTokName]["headers"]; hasHdr {
			t.Fatalf("must NOT forward session token to %q: %+v", noTokName, servers[noTokName])
		}
	}
}

func TestClaudeCodeEventFidelityFixes(t *testing.T) {
	// 1. turn.started emits "attachments" (not "images").
	mockBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, sys
_ = sys.stdin.readline()
print(json.dumps({"type": "system", "subtype": "init", "session_id": "cs_fid", "mcp_servers": [{"name": "mewhub_web", "status": "connected"}]}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "cs_fid"}), flush=True)
`)
	var (
		mu     sync.Mutex
		events []Event
	)
	w, err := (&ClaudeCodeAdapter{BinaryPath: mockBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_fid",
		WorkspacePath:  t.TempDir(),
		CodexHome:      t.TempDir(),
		ProxyAddr:      "127.0.0.1:41888",
		ApprovalPolicy: "full_bypass",
	}, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()

	if _, err := w.StartTurn(context.Background(), TurnRequest{Prompt: "img", Images: []string{"data:image/png;base64,iVBOR="}}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Type == protocol.EventTurnCompleted {
				return true
			}
		}
		return false
	}, "fidelity turn done")
	mu.Lock()
	var sawAttachments bool
	for _, e := range events {
		if e.Type == protocol.EventTurnStarted {
			if _, hasOld := e.Payload["images"]; hasOld {
				mu.Unlock()
				t.Fatalf("turn.started should not emit legacy 'images' key: %+v", e.Payload)
			}
			if atts, ok := e.Payload["attachments"].([]string); ok && len(atts) == 1 {
				sawAttachments = true
			}
		}
	}
	mu.Unlock()
	if !sawAttachments {
		t.Fatalf("expected turn.started attachments field")
	}

	// 2. ListMCPStatus populates url even when live status omits it.
	statuses, err := w.(MCPInspectableWorker).ListMCPStatus(context.Background())
	if err != nil || len(statuses) != 1 || statuses[0]["url"] != "http://127.0.0.1:41888/mcp/mewhub_web" {
		t.Fatalf("expected live ListMCPStatus to populate url, got %+v err=%v", statuses, err)
	}

	// 3. Deferred diff only on !isErr, error output dedupe + name in tool.completed, TodoWrite -> plan.updated.
	var evs []Event
	ws := t.TempDir()
	existingFile := filepath.Join(ws, "exists.txt")
	if err := os.WriteFile(existingFile, []byte("old"), 0o644); err != nil {
		t.Fatalf("write existingFile: %v", err)
	}
	cw := &claudeCodeWorker{
		cfg: LaunchConfig{SessionID: "ses_u", WorkspacePath: ws},
		cb:  Callbacks{OnEvent: func(ev Event) { evs = append(evs, ev) }},
	}
	st := newClaudeStreamState()
	cw.handleToolUseBlock("t1", st, map[string]any{"id": "w_deny", "name": "Write", "input": map[string]any{"file_path": "/tmp/denied.txt", "content": "nope\n"}})
	cw.handleToolUseBlock("t1", st, map[string]any{"id": "w_ok", "name": "Write", "input": map[string]any{"file_path": "exists.txt", "content": "new\n"}})
	cw.handleToolUseBlock("t1", st, map[string]any{"id": "b_err", "name": "Bash", "input": map[string]any{"command": "false"}})
	cw.handleToolUseBlock("t1", st, map[string]any{"id": "b_ok", "name": "Bash", "input": map[string]any{"command": "echo hi"}})
	cw.handleToolUseBlock("t1", st, map[string]any{"id": "todo_1", "name": "TodoWrite", "input": map[string]any{
		"todos": []any{
			map[string]any{"content": "Step A", "status": "completed"},
			map[string]any{"content": "Step B", "status": "in_progress", "activeForm": "Doing B"},
		},
	}})

	// No speculative diff before tool_result.
	for _, e := range evs {
		if e.Type == protocol.EventFileDiffUpdated {
			t.Fatalf("unexpected speculative file.diff_updated before tool_result: %+v", e)
		}
	}

	cw.handleUserEvent("t1", st, map[string]any{
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "w_deny", "is_error": true, "content": "permission denied"},
				map[string]any{"type": "tool_result", "tool_use_id": "w_ok", "is_error": false, "content": "ok"},
				map[string]any{"type": "tool_result", "tool_use_id": "b_err", "is_error": true, "content": "exit 2 boom"},
				map[string]any{"type": "tool_result", "tool_use_id": "b_ok", "is_error": false, "content": "hi"},
				map[string]any{"type": "tool_result", "tool_use_id": "todo_1", "is_error": false, "content": "updated"},
			},
		},
	})

	var sawOkDiff, sawErrDelta, sawErrDone, sawOkDone, sawPlan bool
	for _, e := range evs {
		switch e.Type {
		case protocol.EventFileDiffUpdated:
			if e.ItemID == "w_deny" {
				t.Fatalf("denied Write must not emit file.diff_updated")
			}
			if e.ItemID == "w_ok" {
				files := e.Payload["files"].([]map[string]any)
				if files[0]["status"] != "M" {
					t.Fatalf("expected existing relative file to be status M, got %+v", files[0])
				}
				sawOkDiff = true
			}
		case protocol.EventToolOutputDelta:
			if e.ItemID == "b_err" && e.Payload["stream"] == "stderr" && e.Payload["delta"] == "exit 2 boom" {
				sawErrDelta = true
			}
		case protocol.EventToolCompleted:
			if e.ItemID == "b_err" {
				if _, dup := e.Payload["output"]; dup {
					t.Fatalf("error tool.completed must omit duplicated output: %+v", e.Payload)
				}
				if e.Payload["name"] != "Bash" {
					t.Fatalf("expected name=Bash on tool.completed, got %+v", e.Payload)
				}
				sawErrDone = true
			}
			if e.ItemID == "b_ok" {
				if e.Payload["name"] != "Bash" || e.Payload["output"] != "hi" {
					t.Fatalf("unexpected ok tool.completed: %+v", e.Payload)
				}
				sawOkDone = true
			}
			if e.ItemID == "todo_1" {
				t.Fatalf("TodoWrite must not emit tool.completed")
			}
		case protocol.EventPlanUpdated:
			steps, _ := e.Payload["steps"].([]map[string]any)
			if len(steps) == 2 && steps[0]["title"] == "Step A" && steps[0]["status"] == "completed" && steps[1]["title"] == "Step B" && steps[1]["status"] == "in_progress" && steps[1]["detail"] == "Doing B" {
				sawPlan = true
			}
		}
	}
	if !sawOkDiff || !sawErrDelta || !sawErrDone || !sawOkDone || !sawPlan {
		t.Fatalf("missing fidelity events: diff=%v errDelta=%v errDone=%v okDone=%v plan=%v", sawOkDiff, sawErrDelta, sawErrDone, sawOkDone, sawPlan)
	}

	// 4. buildClaudeDiffFileEntry avoids double-slash for absolute paths.
	absDiff := buildClaudeDiffFileEntry("Write", map[string]any{"file_path": "/tmp/mewhub-audit-claude/ask_deny.txt", "content": "hi\n"}, ws)
	rawDiff := firstString(absDiff, "raw_diff")
	if strings.Contains(rawDiff, "b//") || !strings.Contains(rawDiff, "+++ b/tmp/mewhub-audit-claude/ask_deny.txt") {
		t.Fatalf("unexpected abs diff header: %q", rawDiff)
	}

	// 5. normalizeClaudeQuestions sets isOther and mirrors multiSelect/multi_select.
	qs := normalizeClaudeQuestions([]any{
		map[string]any{"question": "Pick", "multiSelect": true},
		map[string]any{"question": "Strict", "is_other": false, "multi_select": true},
	})
	if len(qs) != 2 || qs[0]["isOther"] != true || qs[0]["multi_select"] != true || qs[1]["isOther"] != false || qs[1]["multiSelect"] != true {
		t.Fatalf("unexpected normalized questions: %+v", qs)
	}

	// 6. cleanClaudeAgentOutputPreview strips live wrapper, agentId, and <usage> XML.
	rawAgent := "[Subagent hand-back] The text below is the final report of a subagent this session delegated to. The report follows:\n  `HELLO_MEWHUB_AUDIT`\nagentId: a1d64599528e0434c (use SendMessage with to: 'a1d64599528e0434c')\n<usage>subagent_tokens: 5641\ntool_uses: 2\nduration_ms: 9472</usage>"
	if got := cleanClaudeAgentOutputPreview(rawAgent); got != "`HELLO_MEWHUB_AUDIT`" {
		t.Fatalf("cleanClaudeAgentOutputPreview = %q, want %q", got, "`HELLO_MEWHUB_AUDIT`")
	}
}

func TestClaudeCodeStalePendingApprovalsResolveOnCancelAndExit(t *testing.T) {
	runScenario := func(t *testing.T, name string, trigger func(cw *claudeCodeWorker, turn *claudeActiveTurn, attemptDone chan struct{}), wantResolvedBy string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var (
				mu       sync.Mutex
				resolved []string
				evRes    []Event
			)
			reqCh := make(chan ApprovalNotice, 1)
			cw := &claudeCodeWorker{
				cfg: LaunchConfig{SessionID: "ses_stale", ApprovalPolicy: "ask", ApprovalTimeout: 5 * time.Second},
				cb: Callbacks{
					OnApprovalRequest: func(req ApprovalNotice) { reqCh <- req },
					OnApprovalResolved: func(approvalID, decision, resolvedBy string) {
						mu.Lock()
						resolved = append(resolved, decision+":"+resolvedBy)
						mu.Unlock()
					},
					OnEvent: func(ev Event) {
						if ev.Type == protocol.EventApprovalResolved {
							mu.Lock()
							evRes = append(evRes, ev)
							mu.Unlock()
						}
					},
				},
				pendingApprovals:    make(map[string]*claudePendingApproval),
				sessionAllowedTools: make(map[string]sandbox.RiskLevel),
			}
			var outBuf bytes.Buffer
			turn := &claudeActiveTurn{
				turnID:          "trn_stale",
				effectivePolicy: "ask",
				stdin:           nopWriteCloser{&outBuf},
				done:            make(chan struct{}),
			}
			attemptDone := make(chan struct{})
			doneCh := make(chan struct{})
			go func() {
				defer close(doneCh)
				cw.handleControlRequest(turn, attemptDone, map[string]any{
					"request_id": "req_stale",
					"request": map[string]any{
						"subtype":   "can_use_tool",
						"tool_name": "Bash",
						"input":     map[string]any{"command": "touch x"},
					},
				})
			}()
			<-reqCh
			trigger(cw, turn, attemptDone)
			select {
			case <-doneCh:
			case <-time.After(2 * time.Second):
				t.Fatalf("handleControlRequest did not exit")
			}
			mu.Lock()
			defer mu.Unlock()
			want := "deny:" + wantResolvedBy
			if len(resolved) != 1 || resolved[0] != want {
				t.Fatalf("OnApprovalResolved = %v, want [%s]", resolved, want)
			}
			if len(evRes) != 1 || evRes[0].Payload["decision"] != "deny" || evRes[0].Payload["resolved_by"] != wantResolvedBy {
				t.Fatalf("EventApprovalResolved = %+v, want deny/%s", evRes, wantResolvedBy)
			}
		})
	}

	runScenario(t, "cancel_request", func(cw *claudeCodeWorker, _ *claudeActiveTurn, _ chan struct{}) {
		cw.handleControlCancelRequest(map[string]any{"request_id": "req_stale"})
	}, "cancelled")

	runScenario(t, "attemptDone", func(_ *claudeCodeWorker, _ *claudeActiveTurn, attemptDone chan struct{}) {
		close(attemptDone)
	}, "turn_ended")

	runScenario(t, "turnDone_interrupted", func(_ *claudeCodeWorker, turn *claudeActiveTurn, _ chan struct{}) {
		turn.interrupted = true
		turn.closeDone()
	}, "turn_interrupted")
}

type nopWriteCloser struct {
	*bytes.Buffer
}

func (nopWriteCloser) Close() error { return nil }

func TestClaudeCodeWave31Hotfixes(t *testing.T) {
	// 1. plan mode launches with --permission-mode default --permission-prompt-tool stdio,
	//    while /compact keeps non-interactive --permission-mode plan -- /compact.
	argsFile := filepath.Join(t.TempDir(), "claude-args.jsonl")
	mockBin := writeMockClaudeScript(t, `#!/usr/bin/env python3
import json, sys
with open(`+`"`+argsFile+`"`+`, "a") as f:
    f.write(json.dumps(sys.argv[1:]) + "\n")
print(json.dumps({"type": "system", "subtype": "init", "session_id": "cs_plan_w31"}), flush=True)
if "/compact" in sys.argv:
    print(json.dumps({"type": "system", "subtype": "compact_boundary"}), flush=True)
print(json.dumps({"type": "result", "subtype": "success", "session_id": "cs_plan_w31", "is_error": False}), flush=True)
`)
	ws := t.TempDir()
	w, err := (&ClaudeCodeAdapter{BinaryPath: mockBin}).StartWorker(context.Background(), LaunchConfig{
		SessionID:      "ses_plan_w31",
		WorkspacePath:  ws,
		CodexHome:      t.TempDir(),
		ApprovalPolicy: "plan",
	}, Callbacks{})
	if err != nil {
		t.Fatalf("StartWorker: %v", err)
	}
	defer w.Close()
	cw := w.(*claudeCodeWorker)
	if _, err := cw.StartTurn(context.Background(), TurnRequest{Prompt: "search docs", ApprovalPolicy: "plan"}); err != nil {
		t.Fatalf("StartTurn plan: %v", err)
	}
	cw.mu.Lock()
	trn := cw.activeTurn
	cw.mu.Unlock()
	if trn != nil {
		<-trn.finished
	}
	if err := cw.CompactThread(context.Background()); err != nil {
		t.Fatalf("CompactThread: %v", err)
	}
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected 2 claude invocations, got %d: %s", len(lines), string(rawArgs))
	}
	var planArgs, compactArgs []string
	_ = json.Unmarshal([]byte(lines[0]), &planArgs)
	_ = json.Unmarshal([]byte(lines[1]), &compactArgs)
	planJoined := strings.Join(planArgs, " ")
	if !strings.Contains(planJoined, "--permission-mode default") || !strings.Contains(planJoined, "--permission-prompt-tool stdio") {
		t.Fatalf("expected plan turn to run interactive default+stdio, got: %v", planArgs)
	}
	compactJoined := strings.Join(compactArgs, " ")
	if !strings.Contains(compactJoined, "--permission-mode plan") || strings.Contains(compactJoined, "--permission-prompt-tool") || !strings.Contains(compactJoined, "-- /compact") {
		t.Fatalf("expected /compact to stay non-interactive plan mode, got: %v", compactArgs)
	}

	// 2. handleControlRequest in plan mode auto-allows mewhub_web, Read, TodoWrite, read-only Bash
	//    and auto-denies Write, Edit, mutating Bash.
	for _, tc := range []struct {
		name      string
		tool      string
		input     map[string]any
		wantAllow bool
	}{
		{"mewhub_web", "mcp__mewhub_web__web_search", map[string]any{"query": "go"}, true},
		{"Read", "Read", map[string]any{"file_path": "README.md"}, true},
		{"TodoWrite", "TodoWrite", map[string]any{"todos": []any{}}, true},
		{"Bash_ro", "Bash", map[string]any{"command": "git status"}, true},
		{"Write", "Write", map[string]any{"file_path": "x.txt", "content": "hi"}, false},
		{"Edit", "Edit", map[string]any{"file_path": "x.txt", "old_string": "a", "new_string": "b"}, false},
		{"Bash_mut", "Bash", map[string]any{"command": "rm -rf foo"}, false},
	} {
		t.Run("plan_"+tc.name, func(t *testing.T) {
			var outBuf bytes.Buffer
			turn := &claudeActiveTurn{
				turnID:          "trn_p_" + tc.name,
				effectivePolicy: "plan",
				stdin:           nopWriteCloser{&outBuf},
				done:            make(chan struct{}),
			}
			cw.handleControlRequest(turn, make(chan struct{}), map[string]any{
				"request_id": "req_" + tc.name,
				"request": map[string]any{
					"subtype":   "can_use_tool",
					"tool_name": tc.tool,
					"input":     tc.input,
				},
			})
			reply := outBuf.String()
			if tc.wantAllow && !strings.Contains(reply, `"behavior":"allow"`) {
				t.Fatalf("expected allow for %s, got %s", tc.tool, reply)
			}
			if !tc.wantAllow && (!strings.Contains(reply, `"behavior":"deny"`) || !strings.Contains(reply, "Blocked by MewHub Plan Mode (read-only).")) {
				t.Fatalf("expected plan-mode deny for %s, got %s", tc.tool, reply)
			}
		})
	}

	// 3. cleanClaudeAgentOutputPreview strips <tools-used-before-summary> above [Subagent hand-back].
	rawHandback := "<tools-used-before-summary>Read(a.go)\nGrep(foo)</tools-used-before-summary>\n  \n[Subagent hand-back] The text below is the final report of a subagent this session delegated to. The report follows:\n  Line 1\n  Line 2\nagentId: a1b2c3 (use SendMessage)\n<usage>subagent_tokens: 100</usage>"
	if got := cleanClaudeAgentOutputPreview(rawHandback); got != "Line 1\nLine 2" {
		t.Fatalf("cleanClaudeAgentOutputPreview = %q, want %q", got, "Line 1\nLine 2")
	}

	// 4. RunShellCommandDetailed captures separate stdout/stderr on exit 7 without returning error;
	//    RunShellCommand still returns non-nil error.
	res, err := w.(DetailedShellWorker).RunShellCommandDetailed(context.Background(), "echo out_line; echo err_line >&2; exit 7", 5000)
	if err != nil {
		t.Fatalf("RunShellCommandDetailed exit 7 returned unexpected err: %v", err)
	}
	if res.ExitCode != 7 || strings.TrimSpace(res.Stdout) != "out_line" || strings.TrimSpace(res.Stderr) != "err_line" ||
		!strings.Contains(res.Output, "out_line") || !strings.Contains(res.Output, "err_line") {
		t.Fatalf("unexpected RunShellCommandDetailed result: %+v", res)
	}
	if err := w.(ShellWorker).RunShellCommand(context.Background(), "exit 7", 5000); err == nil {
		t.Fatalf("expected RunShellCommand to return non-nil error on exit 7")
	}
}


