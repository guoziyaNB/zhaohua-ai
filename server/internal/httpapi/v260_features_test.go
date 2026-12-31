package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/protocol"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestV260WorkspacePinningAndPersistence(t *testing.T) {
	_, _, paths, _, doAuthed := setupProjFixTestServer(t, nil)

	dirA := filepath.Join(t.TempDir(), "alpha")
	dirB := filepath.Join(t.TempDir(), "beta")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create workspace A with pinned: true.
	resp, body := doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{
		"id":     "ws_alpha",
		"name":   "Alpha",
		"path":   dirA,
		"pinned": true,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create ws_alpha status=%d body=%s", resp.StatusCode, string(body))
	}
	var wsA workspaceResponse
	if err := json.Unmarshal(body, &wsA); err != nil {
		t.Fatalf("unmarshal ws_alpha: %v", err)
	}
	if !wsA.Pinned {
		t.Fatalf("expected ws_alpha pinned=true, got %+v", wsA)
	}

	// Create workspace B without pinned (defaults false).
	resp, body = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{
		"id":   "ws_beta",
		"name": "Beta",
		"path": dirB,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create ws_beta status=%d body=%s", resp.StatusCode, string(body))
	}
	var wsB workspaceResponse
	if err := json.Unmarshal(body, &wsB); err != nil {
		t.Fatalf("unmarshal ws_beta: %v", err)
	}
	if wsB.Pinned {
		t.Fatalf("expected ws_beta pinned=false, got %+v", wsB)
	}

	// Pin ws_beta via PATCH.
	resp, body = doAuthed(http.MethodPatch, "/api/v1/workspaces/ws_beta", map[string]any{
		"pinned": true,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch ws_beta pin status=%d body=%s", resp.StatusCode, string(body))
	}
	var patchResp struct {
		Workspace workspaceResponse `json:"workspace"`
	}
	if err := json.Unmarshal(body, &patchResp); err != nil {
		t.Fatalf("unmarshal patch ws_beta: %v", err)
	}
	if !patchResp.Workspace.Pinned {
		t.Fatalf("expected patched ws_beta pinned=true, got %+v", patchResp.Workspace)
	}

	// Verify persistence after reload from disk.
	reloaded, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	pinByID := map[string]bool{}
	for _, ws := range reloaded.Workspaces {
		pinByID[ws.ID] = ws.Pinned
	}
	if !pinByID["ws_alpha"] || !pinByID["ws_beta"] {
		t.Fatalf("expected both workspaces pinned after reload, got %+v", pinByID)
	}

	// Unpin ws_alpha via PATCH and verify reload persistence.
	resp, body = doAuthed(http.MethodPatch, "/api/v1/workspaces/ws_alpha", map[string]any{
		"pinned": false,
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch ws_alpha unpin status=%d body=%s", resp.StatusCode, string(body))
	}
	var unpinResp struct {
		Workspace workspaceResponse `json:"workspace"`
	}
	if err := json.Unmarshal(body, &unpinResp); err != nil {
		t.Fatalf("unmarshal patch ws_alpha: %v", err)
	}
	if unpinResp.Workspace.Pinned {
		t.Fatalf("expected patched ws_alpha pinned=false, got %+v", unpinResp.Workspace)
	}
	reloaded, err = config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatalf("config.Load after unpin: %v", err)
	}
	pinByID = map[string]bool{}
	for _, ws := range reloaded.Workspaces {
		pinByID[ws.ID] = ws.Pinned
	}
	if pinByID["ws_alpha"] || !pinByID["ws_beta"] {
		t.Fatalf("expected ws_alpha=false, ws_beta=true after reload, got %+v", pinByID)
	}
}

func TestV260WorkspaceBranchMetadata(t *testing.T) {
	base := t.TempDir()
	nonGitDir := filepath.Join(base, "nongit")
	unbornDir := filepath.Join(base, "unborn")
	multiDir := filepath.Join(base, "multi")
	for _, d := range []string{nonGitDir, unbornDir, multiDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Unborn git init repo (no commits, no refs).
	runTestGit(t, unbornDir, "init", "-b", "main")

	// Multi-branch git repo (3 local branches).
	runTestGit(t, multiDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(multiDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, multiDir, "add", ".")
	runTestGit(t, multiDir, "commit", "-m", "initial")
	runTestGit(t, multiDir, "branch", "feat/alpha")
	runTestGit(t, multiDir, "branch", "fix/beta")

	_, _, _, _, doAuthed := setupProjFixTestServer(t, func(cfg *config.ServerConfig, _ config.Paths, _ *protocol.Store) {
		cfg.Workspaces = []config.WorkspaceConfig{
			{ID: "ws_nongit", Name: "NonGit", Path: nonGitDir},
			{ID: "ws_unborn", Name: "Unborn", Path: unbornDir},
			{ID: "ws_multi", Name: "Multi", Path: multiDir},
		}
	})

	resp, body := doAuthed(http.MethodGet, "/api/v1/workspaces", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list workspaces status=%d body=%s", resp.StatusCode, string(body))
	}
	var listResp struct {
		Workspaces []workspaceResponse `json:"workspaces"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatalf("unmarshal workspaces: %v", err)
	}
	byID := map[string]workspaceResponse{}
	for _, ws := range listResp.Workspaces {
		byID[ws.ID] = ws
	}

	ng := byID["ws_nongit"]
	if ng.IsGitRepo || ng.BranchCount != 0 || ng.HasBranches {
		t.Fatalf("unexpected non-git workspace metadata: %+v", ng)
	}

	ub := byID["ws_unborn"]
	if !ub.IsGitRepo || ub.BranchCount != 0 || ub.HasBranches || ub.GitBranch != "main" {
		t.Fatalf("unexpected unborn repo metadata: %+v", ub)
	}

	mb := byID["ws_multi"]
	if !mb.IsGitRepo || !mb.HasBranches || mb.BranchCount != 3 || mb.GitBranch != "main" {
		t.Fatalf("unexpected multi-branch repo metadata: %+v", mb)
	}
}

func TestV260SmartGitCheckoutAndSessionBranchSync(t *testing.T) {
	base := t.TempDir()
	bareDir := filepath.Join(base, "origin.git")
	seedDir := filepath.Join(base, "seed")
	workDir := filepath.Join(base, "work")

	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, bareDir, "init", "--bare", "-b", "main")

	// Seed origin with main and remote-only branch.
	runTestGit(t, base, "clone", bareDir, seedDir)
	runTestGit(t, seedDir, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(seedDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seedDir, "add", ".")
	runTestGit(t, seedDir, "commit", "-m", "init main")
	runTestGit(t, seedDir, "push", "-u", "origin", "main")

	runTestGit(t, seedDir, "checkout", "-b", "remote/feature")
	if err := os.WriteFile(filepath.Join(seedDir, "b.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seedDir, "add", ".")
	runTestGit(t, seedDir, "commit", "-m", "add remote feature")
	runTestGit(t, seedDir, "push", "-u", "origin", "remote/feature")

	// Clone into workspace so only local "main" exists initially; origin/remote/feature is remote-only.
	runTestGit(t, base, "clone", bareDir, workDir)

	var sessByID, sessByPath, sessWorktree *protocol.Session
	_, store, _, _, doAuthed := setupProjFixTestServer(t, func(cfg *config.ServerConfig, _ config.Paths, st *protocol.Store) {
		cfg.Workspaces = []config.WorkspaceConfig{
			{ID: "ws_repo", Name: "Repo", Path: workDir},
		}
		var err error
		sessByID, err = st.CreateSession(protocol.Session{
			SessionID:     "ses_by_id",
			WorkspaceID:   "ws_repo",
			WorkspaceName: "Repo",
			WorkspacePath: workDir,
			GitBranch:     "main",
			Title:         "By ID",
		})
		if err != nil {
			t.Fatal(err)
		}
		sessByPath, err = st.CreateSession(protocol.Session{
			SessionID:     "ses_by_path",
			WorkspaceID:   "legacy_id",
			WorkspaceName: "Repo",
			WorkspacePath: workDir,
			GitBranch:     "main",
			Title:         "By Path",
		})
		if err != nil {
			t.Fatal(err)
		}
		sessWorktree, err = st.CreateSession(protocol.Session{
			SessionID:     "ses_wt",
			WorkspaceID:   "ws_repo",
			WorkspaceName: "Repo",
			WorkspacePath: workDir,
			GitBranch:     "wt-branch",
			WorktreePath:  filepath.Join(base, "wt"),
			Title:         "Worktree",
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	checkout := func(branch string, create bool) map[string]any {
		t.Helper()
		resp, body := doAuthed(http.MethodPost, "/api/v1/workspaces/ws_repo/git/checkout", map[string]any{
			"branch": branch,
			"create": create,
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("checkout(%q, create=%v) status=%d body=%s", branch, create, resp.StatusCode, string(body))
		}
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("unmarshal checkout resp: %v", err)
		}
		return out
	}

	assertSynced := func(wantBranch string) {
		t.Helper()
		gotID, err := store.GetSession(sessByID.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		gotPath, err := store.GetSession(sessByPath.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		gotWT, err := store.GetSession(sessWorktree.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if gotID.GitBranch != wantBranch {
			t.Fatalf("ses_by_id branch=%q, want %q", gotID.GitBranch, wantBranch)
		}
		if gotPath.GitBranch != wantBranch {
			t.Fatalf("ses_by_path branch=%q, want %q", gotPath.GitBranch, wantBranch)
		}
		if gotWT.GitBranch != "wt-branch" {
			t.Fatalf("worktree session branch mutated to %q", gotWT.GitBranch)
		}
	}

	// 1. Create new branch with -b.
	res := checkout("feat/local-new", true)
	if res["ok"] != true || res["branch"] != "feat/local-new" {
		t.Fatalf("unexpected create checkout response: %+v", res)
	}
	wsMap, ok := res["workspace"].(map[string]any)
	if !ok || wsMap["git_branch"] != "feat/local-new" || wsMap["has_branches"] != true {
		t.Fatalf("unexpected workspace in checkout response: %+v", res["workspace"])
	}
	assertSynced("feat/local-new")

	// 2. Switch to existing local branch.
	res = checkout("main", false)
	if res["branch"] != "main" {
		t.Fatalf("expected branch=main, got %+v", res)
	}
	assertSynced("main")

	// 3. Checkout remote-only branch origin/remote/feature -> creates local tracking branch "remote/feature" (not detached HEAD).
	_, beforeNodeMax, _, err := store.EventBounds(protocol.NodeSessionID)
	if err != nil {
		t.Fatal(err)
	}
	res = checkout("origin/remote/feature", false)
	if res["branch"] != "remote/feature" {
		t.Fatalf("expected resolved local branch remote/feature, got %+v", res)
	}
	headRef := runTestGit(t, workDir, "symbolic-ref", "--short", "HEAD")
	if headRef != "remote/feature" {
		t.Fatalf("expected HEAD attached to remote/feature, got %q", headRef)
	}
	upstream := runTestGit(t, workDir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	if upstream != "origin/remote/feature" {
		t.Fatalf("expected upstream origin/remote/feature, got %q", upstream)
	}
	assertSynced("remote/feature")

	// Verify session.updated events were broadcast for both non-worktree sessions.
	evs, err := store.ListEventsAfter(protocol.NodeSessionID, beforeNodeMax, 100)
	if err != nil {
		t.Fatal(err)
	}
	updatedSeen := map[string]string{}
	for _, ev := range evs {
		if ev.Type != protocol.EventSessionUpdated {
			continue
		}
		var payload struct {
			Session protocol.Session `json:"session"`
		}
		if json.Unmarshal(ev.Payload, &payload) == nil {
			updatedSeen[payload.Session.SessionID] = payload.Session.GitBranch
		}
	}
	if updatedSeen["ses_by_id"] != "remote/feature" || updatedSeen["ses_by_path"] != "remote/feature" {
		t.Fatalf("expected session.updated events for both non-worktree sessions, got %+v", updatedSeen)
	}

	// 4. Checkout origin/remote/feature again after switching back to main (local branch now exists).
	_ = checkout("main", false)
	res = checkout("origin/remote/feature", false)
	if res["branch"] != "remote/feature" {
		t.Fatalf("expected existing local branch remote/feature, got %+v", res)
	}
	if got := runTestGit(t, workDir, "symbolic-ref", "--short", "HEAD"); got != "remote/feature" {
		t.Fatalf("expected HEAD on remote/feature, got %q", got)
	}
	assertSynced("remote/feature")
}

func TestV260EmptySessionWorkspaceRebinding(t *testing.T) {
	base := t.TempDir()
	nonGitDir := filepath.Join(base, "nongit")
	unbornDir := filepath.Join(base, "unborn")
	gitDir := filepath.Join(base, "repo")
	for _, d := range []string{nonGitDir, unbornDir, gitDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, unbornDir, "init", "-b", "main")
	runTestGit(t, gitDir, "init", "-b", "develop")
	if err := os.WriteFile(filepath.Join(gitDir, "file.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, gitDir, "add", ".")
	runTestGit(t, gitDir, "commit", "-m", "initial")

	_, store, _, _, doAuthed := setupProjFixTestServer(t, func(cfg *config.ServerConfig, _ config.Paths, _ *protocol.Store) {
		cfg.Workspaces = []config.WorkspaceConfig{
			{ID: "ws_nongit", Name: "NonGit", Path: nonGitDir},
			{ID: "ws_unborn", Name: "Unborn", Path: unbornDir},
			{ID: "ws_git", Name: "GitRepo", Path: gitDir},
		}
	})

	createSession := func(wid string) protocol.Session {
		t.Helper()
		resp, body := doAuthed(http.MethodPost, "/api/v1/sessions", map[string]any{
			"workspace_id": wid,
			"engine_id":    "mock",
		})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create session status=%d body=%s", resp.StatusCode, string(body))
		}
		var sess protocol.Session
		if err := json.Unmarshal(body, &sess); err != nil {
			t.Fatal(err)
		}
		return sess
	}

	patchSession := func(sid string, payload map[string]any) (int, []byte) {
		t.Helper()
		resp, body := doAuthed(http.MethodPatch, "/api/v1/sessions/"+sid, payload)
		_ = resp.Body.Close()
		return resp.StatusCode, body
	}

	// Start as scratch session (_none).
	sess := createSession(NoProjectWorkspaceID)
	if sess.Title != "Scratch session" || sess.WorkspaceID != NoProjectWorkspaceID {
		t.Fatalf("unexpected initial scratch session: %+v", sess)
	}

	decodeSession := func(b []byte) protocol.Session {
		t.Helper()
		var out protocol.Session
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Rebind scratch -> git repo (updates workspace fields, git_branch, and default title).
	code, body := patchSession(sess.SessionID, map[string]any{"workspace_id": "ws_git"})
	if code != http.StatusOK {
		t.Fatalf("rebind to ws_git status=%d body=%s", code, string(body))
	}
	updated := decodeSession(body)
	if updated.WorkspaceID != "ws_git" || updated.WorkspaceName != "GitRepo" || updated.WorkspacePath != gitDir || updated.GitBranch != "develop" || updated.Title != "Work session in GitRepo" {
		t.Fatalf("unexpected rebound ws_git session: %+v", updated)
	}

	// Rebind git repo -> unborn repo (clears git_branch because no branches exist yet).
	code, body = patchSession(sess.SessionID, map[string]any{"workspace_id": "ws_unborn"})
	if code != http.StatusOK {
		t.Fatalf("rebind to ws_unborn status=%d body=%s", code, string(body))
	}
	updated = decodeSession(body)
	if updated.WorkspaceID != "ws_unborn" || updated.GitBranch != "" || updated.Title != "Work session in Unborn" {
		t.Fatalf("unexpected rebound ws_unborn session: %+v", updated)
	}

	// Rebind unborn -> non-git dir (clears git_branch).
	code, body = patchSession(sess.SessionID, map[string]any{"workspace_id": "ws_nongit"})
	if code != http.StatusOK {
		t.Fatalf("rebind to ws_nongit status=%d body=%s", code, string(body))
	}
	updated = decodeSession(body)
	if updated.WorkspaceID != "ws_nongit" || updated.GitBranch != "" || updated.Title != "Work session in NonGit" {
		t.Fatalf("unexpected rebound ws_nongit session: %+v", updated)
	}

	// Rebind non-git -> _none (clears name, path, branch; restores "Scratch session").
	code, body = patchSession(sess.SessionID, map[string]any{"workspace_id": NoProjectWorkspaceID})
	if code != http.StatusOK {
		t.Fatalf("rebind to _none status=%d body=%s", code, string(body))
	}
	updated = decodeSession(body)
	if updated.WorkspaceID != NoProjectWorkspaceID || updated.WorkspaceName != "" || updated.WorkspacePath != "" || updated.GitBranch != "" || updated.Title != "Scratch session" {
		t.Fatalf("unexpected rebound _none session: %+v", updated)
	}

	// Custom title must be preserved when rebinding.
	code, body = patchSession(sess.SessionID, map[string]any{"title": "Custom Session Title"})
	if code != http.StatusOK {
		t.Fatalf("set custom title status=%d body=%s", code, string(body))
	}
	code, body = patchSession(sess.SessionID, map[string]any{"workspace_id": "ws_git"})
	if code != http.StatusOK {
		t.Fatalf("rebind with custom title status=%d body=%s", code, string(body))
	}
	updated = decodeSession(body)
	if updated.Title != "Custom Session Title" || updated.WorkspaceID != "ws_git" || updated.GitBranch != "develop" {
		t.Fatalf("expected custom title preserved on rebind, got %+v", updated)
	}

	// Explicit git_branch update on non-rebind PATCH works.
	code, body = patchSession(sess.SessionID, map[string]any{"git_branch": "custom-branch"})
	if code != http.StatusOK {
		t.Fatalf("patch git_branch status=%d body=%s", code, string(body))
	}
	updated = decodeSession(body)
	if updated.GitBranch != "custom-branch" {
		t.Fatalf("expected git_branch=custom-branch, got %+v", updated)
	}

	// Non-empty session (last_seq > 0) returns HTTP 409 Conflict.
	nonEmpty := createSession("ws_git")
	if _, err := store.AppendEvent(nonEmpty.SessionID, "trn_1", "", protocol.EventTurnStarted, map[string]any{"prompt": "hi"}); err != nil {
		t.Fatal(err)
	}
	code, body = patchSession(nonEmpty.SessionID, map[string]any{"workspace_id": "ws_nongit"})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for non-empty session, got %d body=%s", code, string(body))
	}

	// Running session (last_seq == 0, state == running) returns HTTP 409 Conflict.
	running := createSession("ws_git")
	if err := store.UpdateSessionState(running.SessionID, protocol.SessionStateRunning, ""); err != nil {
		t.Fatal(err)
	}
	code, body = patchSession(running.SessionID, map[string]any{"workspace_id": "ws_nongit"})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for running session, got %d body=%s", code, string(body))
	}
}
