package engine

import (
	"encoding/json"
	"testing"
)

func TestIsGenericEngineTitle(t *testing.T) {
	for _, g := range []string{
		"", "   ", "Scratch session", "Work session in Repo", "Untitled",
		"New chat", "New conversation", "New work task", "新对话", "新工作任务",
		"New session - 2026-12-30T11:28:00.000Z", "new session #3",
	} {
		if !IsGenericEngineTitle(g) {
			t.Fatalf("expected %q to be generic", g)
		}
	}
	for _, real := range []string{"Fix Calc Bug", "Debug SQLite WAL Lock", "日常问候"} {
		if IsGenericEngineTitle(real) {
			t.Fatalf("expected %q not to be generic", real)
		}
	}
}

func TestOpenCodeTitleCallbacks(t *testing.T) {
	var titles []string
	var evs []Event
	w := &openCodeWorker{
		cb: Callbacks{
			OnEvent:        func(ev Event) { evs = append(evs, ev) },
			OnTitleUpdated: func(title string) { titles = append(titles, title) },
		},
	}

	// Generic OpenCode title is stored silently without triggering OnTitleUpdated.
	genericParams, _ := json.Marshal(map[string]any{
		"sessionId": "ses_1",
		"update":    map[string]any{"sessionUpdate": "session_info_update", "title": "New session - 2026-12-30T10:00:00Z"},
	})
	w.handleACPNotification(nil, openCodeRPCMessage{Method: "session/update", Params: genericParams})
	if len(titles) != 0 || len(evs) != 0 {
		t.Fatalf("expected generic title ignored, titles=%v evs=%v", titles, evs)
	}

	// Real title triggers OnTitleUpdated without emitting OnEvent noise.
	realParams, _ := json.Marshal(map[string]any{
		"sessionId": "ses_1",
		"update":    map[string]any{"sessionUpdate": "session_info_update", "title": "Refactor Auth Middleware"},
	})
	w.handleACPNotification(nil, openCodeRPCMessage{Method: "session/update", Params: realParams})
	if len(evs) != 0 || len(titles) != 1 || titles[0] != "Refactor Auth Middleware" {
		t.Fatalf("expected silent OnTitleUpdated, titles=%v evs=%v", titles, evs)
	}

	// CLI JSON extractor ignores tool titles and extracts session-level titles.
	if got := extractOpenCodeCLISessionTitle(map[string]any{"type": "tool_use", "title": "Read file"}, "tool_use"); got != "" {
		t.Fatalf("tool_use title must be ignored, got %q", got)
	}
	if got := extractOpenCodeCLISessionTitle(map[string]any{"type": "session_updated", "title": "Add Cache"}, "session_updated"); got != "Add Cache" {
		t.Fatalf("expected session_updated title, got %q", got)
	}
	if got := extractOpenCodeCLISessionTitle(map[string]any{"type": "text", "session": map[string]any{"title": "Fix Parser"}}, "text"); got != "Fix Parser" {
		t.Fatalf("expected nested session.title, got %q", got)
	}
}

func TestCodexTitleCallbacks(t *testing.T) {
	var titles []string
	w := &codexAppServerWorker{
		threadID: "thr_main",
		cb: Callbacks{
			OnTitleUpdated: func(title string) { titles = append(titles, title) },
		},
	}

	// thread/name/updated on main thread fires callback.
	p1, _ := json.Marshal(map[string]any{"threadId": "thr_main", "threadName": "Implement Rate Limiter"})
	w.handleNotification("thread/name/updated", p1)
	if len(titles) != 1 || titles[0] != "Implement Rate Limiter" {
		t.Fatalf("expected thread/name/updated title, got %v", titles)
	}

	// thread/updated with nested thread.name fires callback.
	p2, _ := json.Marshal(map[string]any{"thread": map[string]any{"id": "thr_main", "name": "Tune SQLite Pragmas"}})
	w.handleNotification("thread/updated", p2)
	if len(titles) != 2 || titles[1] != "Tune SQLite Pragmas" {
		t.Fatalf("expected thread/updated nested name, got %v", titles)
	}

	// Generic title and child thread updates are ignored.
	p3, _ := json.Marshal(map[string]any{"threadId": "thr_main", "name": "New chat"})
	w.handleNotification("thread/name/updated", p3)
	p4, _ := json.Marshal(map[string]any{"threadId": "thr_child", "threadName": "Child Task"})
	w.handleNotification("thread/name/updated", p4)
	if len(titles) != 2 {
		t.Fatalf("expected generic & child titles ignored, got %v", titles)
	}
}
