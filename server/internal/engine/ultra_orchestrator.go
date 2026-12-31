package engine

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mizaawa/mewhub/server/internal/workspace"
)

// WorkspaceScan holds lightweight read-only context collected by the Ultra researcher agent.
type WorkspaceScan struct {
	Root         string   `json:"root"`
	TopLevel     []string `json:"top_level"`
	Stacks       []string `json:"stacks"`
	FileCount    int      `json:"file_count"`
	Truncated    bool     `json:"truncated"`
	IsGitRepo    bool     `json:"is_git_repo"`
	GitBranch    string   `json:"git_branch,omitempty"`
	DirtyFiles   int      `json:"dirty_files"`
	DirtySamples []string `json:"dirty_samples,omitempty"`
	Summary      string   `json:"summary"`
}

// WorkspaceVerification captures git diff/status facts collected by the Ultra verifier agent.
type WorkspaceVerification struct {
	IsGitRepo      bool     `json:"is_git_repo"`
	GitBranch      string   `json:"git_branch,omitempty"`
	Clean          bool     `json:"clean"`
	FilesChanged   int      `json:"files_changed"`
	TotalAdditions int      `json:"total_additions"`
	TotalDeletions int      `json:"total_deletions"`
	ChangedPaths   []string `json:"changed_paths,omitempty"`
	Summary        string   `json:"summary"`
}

var skippedScanDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".dart_tool":   true,
	"build":        true,
	"dist":         true,
	".next":        true,
	"__pycache__":  true,
	"vendor":       true,
	".venv":        true,
}

var stackMarkers = map[string]string{
	"go.mod":         "Go",
	"pubspec.yaml":   "Flutter/Dart",
	"package.json":   "Node/JS",
	"Cargo.toml":     "Rust",
	"pyproject.toml": "Python",
	"Makefile":       "Make",
	"Dockerfile":     "Docker",
}

// ScanWorkspace performs a bounded read-only scan of top-level layout, stack markers, and git status.
func ScanWorkspace(ctx context.Context, root string) WorkspaceScan {
	scan := WorkspaceScan{
		Root:     root,
		TopLevel: []string{},
		Stacks:   []string{},
	}
	if strings.TrimSpace(root) == "" {
		scan.Summary = "No workspace directory provided."
		return scan
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		scan.Summary = fmt.Sprintf("Workspace scan skipped: %v", err)
		return scan
	}
	for _, e := range entries {
		name := e.Name()
		if skippedScanDirs[name] {
			continue
		}
		display := name
		if e.IsDir() {
			display += "/"
		}
		scan.TopLevel = append(scan.TopLevel, display)
		if stack, ok := stackMarkers[name]; ok {
			scan.Stacks = append(scan.Stacks, stack)
		}
	}
	sort.Strings(scan.TopLevel)
	sort.Strings(scan.Stacks)
	if len(scan.TopLevel) > 24 {
		scan.TopLevel = scan.TopLevel[:24]
	}

	// Bounded walk to keep Ultra startup fast even on large monorepos.
	const maxWalkEntries = 400
	walkCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if walkCtx.Err() != nil {
			scan.Truncated = true
			return fs.SkipAll
		}
		if d.IsDir() && path != root && skippedScanDirs[d.Name()] {
			return fs.SkipDir
		}
		if !d.IsDir() {
			scan.FileCount++
			if scan.FileCount >= maxWalkEntries {
				scan.Truncated = true
				return fs.SkipAll
			}
		}
		return nil
	})

	if st, err := workspace.GitStatus(ctx, root); err == nil && st.IsGitRepo {
		scan.IsGitRepo = true
		scan.GitBranch = st.Branch
		scan.DirtyFiles = len(st.Files)
		for i, f := range st.Files {
			if i >= 10 {
				break
			}
			scan.DirtySamples = append(scan.DirtySamples, fmt.Sprintf("%s (%s)", f.Path, f.Status))
		}
	}

	var parts []string
	if len(scan.Stacks) > 0 {
		parts = append(parts, "Stack: "+strings.Join(scan.Stacks, ", "))
	}
	countSuffix := ""
	if scan.Truncated {
		countSuffix = "+"
	}
	parts = append(parts, fmt.Sprintf("Files: %d%s", scan.FileCount, countSuffix))
	if len(scan.TopLevel) > 0 {
		sample := scan.TopLevel
		if len(sample) > 8 {
			sample = sample[:8]
		}
		parts = append(parts, "Top-level: "+strings.Join(sample, ", "))
	}
	if scan.IsGitRepo {
		branch := scan.GitBranch
		if branch == "" {
			branch = "(detached)"
		}
		parts = append(parts, fmt.Sprintf("Git: %s (%d dirty)", branch, scan.DirtyFiles))
	} else {
		parts = append(parts, "Git: not initialized")
	}
	scan.Summary = strings.Join(parts, " | ")
	return scan
}

// BuildUltraPlan drafts a concise structured execution plan from the user prompt and workspace scan.
func BuildUltraPlan(prompt string, scan WorkspaceScan) string {
	goal := strings.Join(strings.Fields(strings.TrimSpace(prompt)), " ")
	if runes := []rune(goal); len(runes) > 160 {
		goal = string(runes[:160]) + "…"
	}
	if goal == "" {
		goal = "Execute requested workspace task"
	}

	stackNote := "general repository"
	if len(scan.Stacks) > 0 {
		stackNote = strings.Join(scan.Stacks, "/")
	}
	gitNote := "no git tracking detected"
	if scan.IsGitRepo {
		branch := scan.GitBranch
		if branch == "" {
			branch = "HEAD"
		}
		gitNote = fmt.Sprintf("branch %s with %d dirty file(s)", branch, scan.DirtyFiles)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "1. Scope goal: %s\n", goal)
	fmt.Fprintf(&b, "2. Inspect %s context (%s; %d file(s) scanned).\n", stackNote, gitNote, scan.FileCount)
	b.WriteString("3. Apply minimal, targeted changes following repository conventions.\n")
	b.WriteString("4. Verify modified files with git diff/status and summarize outcomes.")
	return b.String()
}

// BuildCoderContext wraps the original prompt with concise read-only context for the Ultra coder worker.
func BuildCoderContext(prompt string, scan WorkspaceScan, plan string) string {
	var b strings.Builder
	b.WriteString("[MewHub Ultra Multi-Agent Context]\n")
	if scan.Summary != "" {
		fmt.Fprintf(&b, "Workspace: %s\n", scan.Summary)
	}
	if len(scan.DirtySamples) > 0 {
		fmt.Fprintf(&b, "Pre-existing changes: %s\n", strings.Join(scan.DirtySamples, ", "))
	}
	if strings.TrimSpace(plan) != "" {
		fmt.Fprintf(&b, "Plan:\n%s\n", strings.TrimSpace(plan))
	}
	b.WriteString("[User Request]\n")
	b.WriteString(prompt)
	return b.String()
}

// VerifyWorkspaceChanges inspects git status and diff after a turn completes.
func VerifyWorkspaceChanges(ctx context.Context, root string) WorkspaceVerification {
	res := WorkspaceVerification{Clean: true}
	if strings.TrimSpace(root) == "" {
		res.Summary = "No workspace directory to verify."
		return res
	}
	st, err := workspace.GitStatus(ctx, root)
	if err != nil || !st.IsGitRepo {
		res.Summary = "Workspace is not a git repository; skipping diff verification."
		return res
	}
	res.IsGitRepo = true
	res.GitBranch = st.Branch
	res.Clean = st.Clean

	diff, err := workspace.GitDiff(ctx, root, "")
	if err != nil {
		res.Summary = fmt.Sprintf("Branch %s checked (diff unavailable: %v)", st.Branch, err)
		return res
	}
	res.FilesChanged = diff.FilesChanged
	res.TotalAdditions = diff.TotalAdditions
	res.TotalDeletions = diff.TotalDeletions
	for i, f := range diff.Files {
		if i >= 12 {
			break
		}
		res.ChangedPaths = append(res.ChangedPaths, f.Path)
	}
	if res.FilesChanged == 0 {
		res.Summary = fmt.Sprintf("Verified branch %s: working tree clean (0 changed files).", st.Branch)
	} else {
		sample := strings.Join(res.ChangedPaths, ", ")
		res.Summary = fmt.Sprintf("Verified branch %s: %d file(s) changed (+%d/-%d): %s",
			st.Branch, res.FilesChanged, res.TotalAdditions, res.TotalDeletions, sample)
	}
	return res
}

// IsCollabItemType returns true when a Codex item type represents a spawned sub-agent / collab tool call.
func IsCollabItemType(itemType string) bool {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "collabagenttoolcall", "collab_agent_tool_call", "subagent", "spawn_agent", "subagentactivity", "sub_agent_activity":
		return true
	default:
		return false
	}
}

// CleanCollabAgentName strips leading "/root/" or "/" path prefixes from collab agent names.
func CleanCollabAgentName(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		if strings.HasPrefix(s, "/root/") {
			s = strings.TrimPrefix(s, "/root/")
			continue
		}
		if strings.HasPrefix(s, "/") {
			s = strings.TrimLeft(s, "/")
			continue
		}
		break
	}
	return strings.TrimSpace(s)
}

func isCollabControlTool(tool string) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "wait", "close_agent", "close", "send_input", "resume_agent", "list_agents":
		return true
	default:
		return false
	}
}

func isCollabToolPlaceholder(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	return s == "spawn_agent" || s == "spawn" || isCollabControlTool(s)
}

func extractReceiverThreadIDs(item map[string]any) []string {
	if item == nil {
		return nil
	}
	var raw any
	for _, key := range []string{
		"receiverThreadIds", "receiver_thread_ids",
		"receiverThreadId", "receiver_thread_id",
		"newThreadId", "new_thread_id",
		"childThreadId", "child_thread_id",
		"threadId", "thread_id",
		"agentThreadId", "agent_thread_id",
	} {
		if v, ok := item[key]; ok && v != nil {
			raw = v
			break
		}
	}
	var out []string
	switch list := raw.(type) {
	case []string:
		for _, s := range list {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
	case []any:
		for _, el := range list {
			if s, ok := el.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
	case string:
		if t := strings.TrimSpace(list); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		for _, key := range []string{"agentsStates", "agents_states"} {
			if states, ok := item[key].(map[string]any); ok && len(states) == 1 {
				for tid := range states {
					if t := strings.TrimSpace(tid); t != "" {
						out = append(out, t)
					}
				}
				break
			}
		}
	}
	return out
}

// CanonicalCollabAgentID derives a stable canonical agent ID across spawn/send_input/wait/close_agent.
func CanonicalCollabAgentID(itemID string, item map[string]any, fallbackName string) string {
	if recv := extractReceiverThreadIDs(item); len(recv) == 1 && recv[0] != "" {
		return recv[0]
	}
	agentPath := strings.TrimLeft(strings.TrimSpace(firstString(item, "agentPath", "agent_path")), "/")
	if agentPath != "" {
		return "collab:" + agentPath
	}
	if strings.TrimSpace(itemID) != "" {
		return strings.TrimSpace(itemID)
	}
	clean := CleanCollabAgentName(fallbackName)
	if clean == "" {
		clean = "Sub-Agent"
	}
	return "agent_sub_" + clean
}

// BuildCollabAgentPayload converts a Codex collab/subagent item into an AgentRecord-compatible event payload.
func BuildCollabAgentPayload(sessionID, turnID, itemID string, item map[string]any, status string) map[string]any {
	now := time.Now().UnixMilli()
	agentPath := firstString(item, "agentPath", "agent_path")
	// Prefer explicit agent names and agentPath over tool names (e.g. "wait" / "send_input" / "spawn_agent").
	name := CleanCollabAgentName(firstString(item, "name", "agentName", "agent_name", "agentPath", "agent_path", "role", "title"))
	if name == "" {
		if fallbackTool := CleanCollabAgentName(firstString(item, "tool")); fallbackTool != "" && !isCollabToolPlaceholder(fallbackTool) {
			name = fallbackTool
		}
	}
	if name == "" {
		name = "Sub-Agent"
	}
	role := strings.ToLower(strings.TrimSpace(firstString(item, "role", "agentRole", "agent_role")))
	if role == "" {
		role = "helper"
	}
	parentAgentID := firstString(item, "parentAgentId", "parent_agent_id")
	if parentAgentID == "" {
		parentAgentID = "agent_main"
	}
	prompt := firstString(item, "prompt", "task", "description", "summary", "query")
	summary := firstString(item, "task", "prompt", "description", "summary", "query")
	action := firstString(item, "action", "current_action", "tool", "status")
	if action == "" {
		action = status
	}
	out := firstString(item, "output", "result", "text", "aggregatedOutput")
	if runes := []rune(out); len(runes) > 8000 {
		out = string(runes[:8000]) + "…"
	}
	agentID := CanonicalCollabAgentID(itemID, item, name)
	payload := map[string]any{
		"agent_id":        agentID,
		"session_id":      sessionID,
		"turn_id":         turnID,
		"parent_agent_id": parentAgentID,
		"name":            name,
		"role":            role,
		"status":          status,
		"task_summary":    summary,
		"prompt":          prompt,
		"current_action":  action,
		"output_preview":  out,
		"started_at":      now,
		"updated_at":      now,
	}
	if agentPath != "" {
		payload["agent_path"] = agentPath
	}
	if model := firstString(item, "model"); model != "" {
		payload["model_ref"] = model
		payload["model"] = model
	}
	if effort := firstString(item, "reasoningEffort", "reasoning_effort"); effort != "" {
		payload["reasoning_effort"] = effort
	}
	if recv, ok := item["receiverThreadIds"]; ok && recv != nil {
		payload["receiver_thread_ids"] = recv
	} else if recv, ok := item["receiver_thread_ids"]; ok && recv != nil {
		payload["receiver_thread_ids"] = recv
	}
	if states, ok := item["agentsStates"]; ok && states != nil {
		payload["agents_states"] = states
	} else if states, ok := item["agents_states"]; ok && states != nil {
		payload["agents_states"] = states
	}
	if status == "completed" || status == "failed" || status == "error" || status == "cancelled" {
		payload["completed_at"] = now
	}
	return payload
}
