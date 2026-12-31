package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestResolveBeneathBlocksEscapeAndSymlinks(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	_ = os.WriteFile(secretFile, []byte("top-secret"), 0o600)

	// Create symlink inside workspace pointing outside.
	linkPath := filepath.Join(ws, "escape-link")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if _, err := ResolveBeneath(ws, "../etc/passwd"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape for .. traversal, got %v", err)
	}
	if _, err := ResolveBeneath(ws, "escape-link/secret.txt"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape for symlink escape, got %v", err)
	}
	if _, err := ResolveBeneath(ws, "escape-link/new-file.txt"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape for non-existent target under escaping symlink, got %v", err)
	}

	// Legitimate nested new file path succeeds.
	okPath, err := ResolveBeneath(ws, "src/app/main.go")
	if err != nil {
		t.Fatalf("expected valid nested path, got %v", err)
	}
	if !strings.HasSuffix(okPath, filepath.Join("src", "app", "main.go")) {
		t.Fatalf("unexpected resolved path: %s", okPath)
	}

	// Protected .git write must be rejected.
	if _, err := WriteFileOptimistic(ws, ".git/config", []byte("evil"), ""); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath for .git/config, got %v", err)
	}
}

func TestOptimisticWriteRangeReadAndChunkUpload(t *testing.T) {
	ws := t.TempDir()
	staging := t.TempDir()

	etag1, err := WriteFileOptimistic(ws, "notes.txt", []byte("hello world"), "")
	if err != nil {
		t.Fatalf("WriteFileOptimistic: %v", err)
	}
	// Wrong ETag fails with ErrConflict.
	if _, err := WriteFileOptimistic(ws, "notes.txt", []byte("overwrite"), "bad-etag"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// Matching ETag succeeds.
	etag2, err := WriteFileOptimistic(ws, "notes.txt", []byte("0123456789abcdef"), etag1)
	if err != nil || etag2 == etag1 {
		t.Fatalf("expected updated etag, got %s err=%v", etag2, err)
	}

	// Range read bytes [4..9] -> "456789".
	rr, err := ReadFileRange(ws, "notes.txt", 4, 9)
	if err != nil {
		t.Fatalf("ReadFileRange: %v", err)
	}
	if string(rr.Data) != "456789" || rr.ETag != etag2 || !rr.Truncated {
		t.Fatalf("unexpected range result: data=%q truncated=%v", string(rr.Data), rr.Truncated)
	}

	// Chunked upload with SHA-256 verification.
	fullPayload := []byte("chunk-one-and-chunk-two")
	sum := sha256.Sum256(fullPayload)
	wantSHA := hex.EncodeToString(sum[:])

	if _, err := UploadChunk(ws, staging, "uploads/data.bin", "up1", 0, fullPayload[:10], false, ""); err != nil {
		t.Fatalf("UploadChunk 1: %v", err)
	}
	res, err := UploadChunk(ws, staging, "uploads/data.bin", "up1", 10, fullPayload[10:], true, wantSHA)
	if err != nil || !res.Complete || res.SHA256 != wantSHA {
		t.Fatalf("UploadChunk final: res=%+v err=%v", res, err)
	}
	got, err := os.ReadFile(filepath.Join(ws, "uploads", "data.bin"))
	if err != nil || string(got) != string(fullPayload) {
		t.Fatalf("uploaded content mismatch: %q err=%v", string(got), err)
	}
}

func TestShadowGitSnapshotZeroHistoryPollutionAndRollback(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()

	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}

	git("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("line1\nline2\nline3\n"), 0o644)
	git("add", "app.txt")
	git("commit", "-m", "initial commit")

	headBefore := strings.TrimSpace(git("rev-parse", "HEAD"))

	// Make a pre-turn dirty edit + untracked file (simulating user's work before agent runs).
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("line1\nuser-edit\nline3\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "keep-me.txt"), []byte("user untracked"), 0o644)
	// Stage nothing — verify .git/index remains unstaged after shadow checkpoint!
	stagedBefore := strings.TrimSpace(git("diff", "--cached", "--name-only"))

	cp, err := CreateShadowCheckpoint(ctx, repo, "trn_001")
	if err != nil {
		t.Fatalf("CreateShadowCheckpoint: %v", err)
	}
	if cp.RefName != ShadowRefPrefix+"trn_001" || cp.TreeOID == "" {
		t.Fatalf("unexpected checkpoint: %+v", cp)
	}

	// Verify ZERO pollution to HEAD commit history and real .git/index!
	if headAfter := strings.TrimSpace(git("rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("HEAD changed! before=%s after=%s", headBefore, headAfter)
	}
	if stagedAfter := strings.TrimSpace(git("diff", "--cached", "--name-only")); stagedAfter != stagedBefore {
		t.Fatalf("real staging index was polluted! before=%q after=%q", stagedBefore, stagedAfter)
	}
	if logCnt := len(strings.Split(strings.TrimSpace(git("log", "--oneline")), "\n")); logCnt != 1 {
		t.Fatalf("expected exactly 1 commit in real history, got %d", logCnt)
	}

	// Simulate an agent wrecking app.txt and creating garbage.txt.
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("BROKEN BY AGENT\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "garbage.txt"), []byte("temp junk"), 0o644)

	// One-click rollback to shadow checkpoint restores exact pre-turn state!
	if err := RollbackShadowCheckpoint(ctx, repo, "trn_001"); err != nil {
		t.Fatalf("RollbackShadowCheckpoint: %v", err)
	}
	gotApp, _ := os.ReadFile(filepath.Join(repo, "app.txt"))
	if string(gotApp) != "line1\nuser-edit\nline3\n" {
		t.Fatalf("app.txt not restored: %q", string(gotApp))
	}
	gotKeep, _ := os.ReadFile(filepath.Join(repo, "keep-me.txt"))
	if string(gotKeep) != "user untracked" {
		t.Fatalf("keep-me.txt not preserved: %q", string(gotKeep))
	}
	if _, err := os.Stat(filepath.Join(repo, "garbage.txt")); !os.IsNotExist(err) {
		t.Fatalf("garbage.txt should have been removed on rollback")
	}

	// Also verify GitDiff and RevertHunk work cleanly.
	diffRes, err := GitDiff(ctx, repo, "app.txt")
	if err != nil || len(diffRes.Files) != 1 || len(diffRes.Files[0].Hunks) != 1 {
		t.Fatalf("unexpected GitDiff: %+v err=%v", diffRes, err)
	}
	if err := RevertHunk(ctx, repo, "app.txt", 0); err != nil {
		t.Fatalf("RevertHunk: %v", err)
	}
	gotReverted, _ := os.ReadFile(filepath.Join(repo, "app.txt"))
	if string(gotReverted) != "line1\nline2\nline3\n" {
		t.Fatalf("hunk revert failed, got: %q", string(gotReverted))
	}
}

func TestPreviewProxyStripsAuthBlocksReservedAndUpgradesWS(t *testing.T) {
	// Start a mock local dev server supporting both HTTP and WebSocket (HMR).
	var sawAuthHeader, sawDPoP, sawPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuthHeader = r.Header.Get("Authorization")
		sawDPoP = r.Header.Get("X-MewHub-DPoP")
		sawPath = r.URL.Path

		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			typ, msg, err := c.Read(r.Context())
			if err == nil {
				_ = c.Write(r.Context(), typ, append([]byte("hmr:"), msg...))
			}
			_ = c.Close(websocket.StatusNormalClosure, "ok")
			return
		}
		_, _ = io.WriteString(w, "dev-server-ok")
	}))
	defer upstream.Close()

	_, portStr, _ := net.SplitHostPort(upstream.Listener.Addr().String())
	var upPort int
	for _, c := range portStr {
		upPort = upPort*10 + int(c-'0')
	}

	pm := NewPreviewManager(8443, 41901)
	if _, err := pm.Register("ws1", 8443, "daemon", time.Minute); !errors.Is(err, ErrPortForbidden) {
		t.Fatalf("expected daemon port 8443 forbidden, got %v", err)
	}
	if _, err := pm.Register("ws1", 41901, "vault", time.Minute); !errors.Is(err, ErrPortForbidden) {
		t.Fatalf("expected vault port 41901 forbidden, got %v", err)
	}
	if _, err := pm.Register("ws1", 80, "priv", time.Minute); !errors.Is(err, ErrPortForbidden) {
		t.Fatalf("expected privileged port 80 forbidden, got %v", err)
	}

	entry, err := pm.Register("ws1", upPort, "vite", time.Minute)
	if err != nil {
		t.Fatalf("Register preview: %v", err)
	}

	proxySrv := httptest.NewServer(pm)
	defer proxySrv.Close()

	// HTTP request with Daemon auth headers -> headers MUST be stripped before reaching upstream!
	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+entry.PreviewPath+"index.html", nil)
	req.Header.Set("Authorization", "Bearer secret-daemon-token")
	req.Header.Set("X-MewHub-DPoP", "secret-dpop")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP preview request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "dev-server-ok" {
		t.Fatalf("unexpected preview response: %d %q", resp.StatusCode, string(body))
	}
	if sawAuthHeader != "" || sawDPoP != "" {
		t.Fatalf("daemon auth headers leaked to preview upstream! auth=%q dpop=%q", sawAuthHeader, sawDPoP)
	}
	if sawPath != "/index.html" {
		t.Fatalf("unexpected rewritten path: %q", sawPath)
	}

	// WebSocket Upgrade through /p/{token}/__vite_hmr must succeed.
	wsURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + entry.PreviewPath + "__vite_hmr"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WebSocket HMR dial through preview proxy failed: %v", err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, reply, err := conn.Read(ctx)
	if err != nil || string(reply) != "hmr:ping" {
		t.Fatalf("ws HMR reply mismatch: %q err=%v", string(reply), err)
	}
}

func TestGitDiffUntrackedAndGitOpsWithAskPassCleanup(t *testing.T) {
	ctx := context.Background()
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	if _, err := runGit(ctx, bareDir, nil, nil, "init", "--bare", "-b", "main"); err != nil {
		if _, err2 := runGit(ctx, bareDir, nil, nil, "init", "--bare"); err2 != nil {
			t.Fatalf("init bare: %v", err2)
		}
	}

	cloneDir := filepath.Join(t.TempDir(), "work")
	if err := GitClone(ctx, bareDir, cloneDir, "", GitAuth{Token: "ghp_ephemeral_test_token_123"}); err != nil {
		t.Fatalf("GitClone: %v", err)
	}

	// Ensure .git/config NEVER embeds token.
	gitCfg, _ := os.ReadFile(filepath.Join(cloneDir, ".git", "config"))
	if strings.Contains(string(gitCfg), "ghp_ephemeral_test_token_123") {
		t.Fatalf("token leaked into .git/config!")
	}

	// Create untracked file and verify GitDiff synthesizes added hunk + counts.
	if err := os.WriteFile(filepath.Join(cloneDir, "hello.txt"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	diffRes, err := GitDiff(ctx, cloneDir, "")
	if err != nil {
		t.Fatalf("GitDiff: %v", err)
	}
	if diffRes.FilesChanged != 1 || diffRes.TotalAdditions != 3 || diffRes.TotalDeletions != 0 {
		t.Fatalf("unexpected untracked diff totals: %+v", diffRes)
	}
	if diffRes.Files[0].Status != "added" || len(diffRes.Files[0].Hunks) != 1 {
		t.Fatalf("unexpected synthesized diff file: %+v", diffRes.Files[0])
	}

	// Stage, commit, push, branch checkout, pull.
	if err := GitStage(ctx, cloneDir, nil, true); err != nil {
		t.Fatalf("GitStage: %v", err)
	}
	commitRes, err := GitCommit(ctx, cloneDir, "initial commit", "Tester", "tester@example.com")
	if err != nil || commitRes.SHA == "" {
		t.Fatalf("GitCommit: %+v err=%v", commitRes, err)
	}
	if err := GitPush(ctx, cloneDir, "origin", commitRes.Branch, true, GitAuth{Token: "ghp_ephemeral_test_token_123"}); err != nil {
		t.Fatalf("GitPush: %v", err)
	}
	if err := GitCheckout(ctx, cloneDir, "feat/demo", true); err != nil {
		t.Fatalf("GitCheckout: %v", err)
	}
	branches, err := GitBranches(ctx, cloneDir)
	if err != nil || len(branches) < 2 {
		t.Fatalf("unexpected branches: %+v err=%v", branches, err)
	}
	if _, err := GitPull(ctx, cloneDir, "origin", commitRes.Branch, GitAuth{}); err != nil {
		t.Fatalf("GitPull: %v", err)
	}

	// Check ParseRepoSlugFromURL variants.
	for _, tc := range []struct {
		url, owner, repo string
	}{
		{"https://github.com/mizaawa/mewhub.git", "mizaawa", "mewhub"},
		{"git@github.com:mizaawa/mewhub.git", "mizaawa", "mewhub"},
		{"ssh://git@github.com/org/project", "org", "project"},
	} {
		o, r, err := ParseRepoSlugFromURL(tc.url)
		if err != nil || o != tc.owner || r != tc.repo {
			t.Fatalf("ParseRepoSlugFromURL(%q) = (%q,%q,%v)", tc.url, o, r, err)
		}
	}

	// Ensure askpass script is deleted immediately after cleanup and error scrubber removes token.
	env, cleanup, err := withAskPassEnv(GitAuth{Token: "ghp_cleanup_secret_999"})
	if err != nil {
		t.Fatalf("withAskPassEnv: %v", err)
	}
	var askPassPath string
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_ASKPASS=") {
			askPassPath = strings.TrimPrefix(kv, "GIT_ASKPASS=")
		}
	}
	if askPassPath == "" {
		t.Fatalf("expected GIT_ASKPASS in env")
	}
	info, err := os.Stat(askPassPath)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 askpass script, got info=%v err=%v", info, err)
	}
	cleanup()
	if _, err := os.Stat(askPassPath); !os.IsNotExist(err) {
		t.Fatalf("askpass script was not removed by cleanup")
	}
	scrubbed := scrubGitErr(errors.New("fatal: bad token ghp_cleanup_secret_999"), "ghp_cleanup_secret_999")
	if strings.Contains(scrubbed.Error(), "ghp_cleanup_secret_999") {
		t.Fatalf("token leaked in scrubbed error: %v", scrubbed)
	}
}

func TestListTreeModTimeMilliseconds(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ListTree(ws, "", 2)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListTree: %+v err=%v", entries, err)
	}
	if entries[0].ModTime < 1_000_000_000_000 {
		t.Fatalf("expected mod_time in Unix milliseconds (>=1e12), got %d", entries[0].ModTime)
	}
	single, err := ListTree(ws, "hello.txt", 1)
	if err != nil || len(single) != 1 || single[0].ModTime < 1_000_000_000_000 {
		t.Fatalf("single-file ListTree expected UnixMilli mod_time, got %+v err=%v", single, err)
	}
}

func TestGitStatusCheckpointsAndRevertHunkStagedUntracked(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	git("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644)
	git("add", "a.txt")
	git("commit", "-m", "init")

	if _, err := CreateShadowCheckpoint(ctx, repo, "trn_cp_1"); err != nil {
		t.Fatalf("CreateShadowCheckpoint: %v", err)
	}
	st, err := GitStatus(ctx, repo)
	if err != nil || !st.IsGitRepo || len(st.Checkpoints) != 1 || st.Checkpoints[0].TurnID != "trn_cp_1" {
		t.Fatalf("expected GitStatus.Checkpoints to contain trn_cp_1, got %+v err=%v", st, err)
	}

	// Stage a change and revert it via RevertHunk.
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\nstaged-change\n"), 0o644)
	git("add", "a.txt")
	if err := RevertHunk(ctx, repo, "a.txt", 0); err != nil {
		t.Fatalf("RevertHunk staged: %v", err)
	}
	gotA, _ := os.ReadFile(filepath.Join(repo, "a.txt"))
	if string(gotA) != "one\ntwo\n" {
		t.Fatalf("expected staged revert to restore a.txt, got %q", string(gotA))
	}

	// Untracked file removed via RevertHunk(0).
	newFile := filepath.Join(repo, "untracked.txt")
	_ = os.WriteFile(newFile, []byte("new"), 0o644)
	if err := RevertHunk(ctx, repo, "untracked.txt", 0); err != nil {
		t.Fatalf("RevertHunk untracked: %v", err)
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Fatalf("expected untracked.txt removed by RevertHunk, err=%v", err)
	}
}

func TestDiffTreeToWorkingTree(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	git("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("ignored.log\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("line1\nline2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "remove.txt"), []byte("bye\n"), 0o644)
	git("add", ".gitignore", "tracked.txt", "remove.txt")
	git("commit", "-m", "init")

	// Pre-existing dirty tracked file + untracked file + ignored file before checkpoint.
	_ = os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("line1\nline2-dirty\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "pre_untracked.txt"), []byte("preexisting\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "ignored.log"), []byte("noise\n"), 0o644)

	idxPath := filepath.Join(repo, ".git", "index")
	idxBefore, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatalf("read .git/index before: %v", err)
	}

	cp, err := CreateShadowCheckpoint(ctx, repo, "trn_base")
	if err != nil {
		t.Fatalf("CreateShadowCheckpoint: %v", err)
	}

	// (a) Unchanged working tree relative to checkpoint yields 0 changed files.
	diff0, err := DiffTreeToWorkingTree(ctx, repo, cp.TreeOID)
	if err != nil {
		t.Fatalf("DiffTreeToWorkingTree(base): %v", err)
	}
	if diff0.FilesChanged != 0 || len(diff0.Files) != 0 || diff0.TotalAdditions != 0 || diff0.TotalDeletions != 0 {
		t.Fatalf("expected 0 changes against baseline checkpoint, got %+v", diff0)
	}
	// Ignored file mutation should still yield 0 changes.
	_ = os.WriteFile(filepath.Join(repo, "ignored.log"), []byte("noise2\n"), 0o644)
	diffIgnored, err := DiffTreeToWorkingTree(ctx, repo, cp.RefName)
	if err != nil {
		t.Fatalf("DiffTreeToWorkingTree(ref): %v", err)
	}
	if diffIgnored.FilesChanged != 0 {
		t.Fatalf("expected ignored file change to be ignored, got %+v", diffIgnored)
	}

	// (b) Modifying an already-dirty file shows ONLY the new delta relative to checkpoint.
	_ = os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("line1\nline2-dirty\nline3-new\n"), 0o644)
	diffDelta, err := DiffTreeToWorkingTree(ctx, repo, cp.TreeOID)
	if err != nil {
		t.Fatalf("DiffTreeToWorkingTree(delta): %v", err)
	}
	if diffDelta.FilesChanged != 1 || diffDelta.Files[0].Path != "tracked.txt" {
		t.Fatalf("expected only tracked.txt changed, got %+v", diffDelta)
	}
	if diffDelta.TotalAdditions != 1 || diffDelta.TotalDeletions != 0 {
		t.Fatalf("expected only +1/-0 delta vs dirty baseline, got +%d/-%d raw=%s", diffDelta.TotalAdditions, diffDelta.TotalDeletions, diffDelta.RawDiff)
	}

	// (c) Creating a new file and deleting a file after checkpoint shows only those files (plus tracked.txt delta).
	_ = os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("line1\nline2-dirty\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "created.txt"), []byte("alpha\nbeta\n"), 0o644)
	if err := os.Remove(filepath.Join(repo, "remove.txt")); err != nil {
		t.Fatal(err)
	}
	diffAddDel, err := DiffTreeToWorkingTree(ctx, repo, cp.TreeOID)
	if err != nil {
		t.Fatalf("DiffTreeToWorkingTree(add+del): %v", err)
	}
	if diffAddDel.FilesChanged != 2 {
		t.Fatalf("expected 2 files changed (created.txt, remove.txt), got %+v", diffAddDel)
	}
	gotByPath := map[string]DiffFile{}
	for _, f := range diffAddDel.Files {
		gotByPath[f.Path] = f
	}
	if gotByPath["created.txt"].Status != "added" || gotByPath["created.txt"].Additions != 2 {
		t.Fatalf("unexpected created.txt diff: %+v", gotByPath["created.txt"])
	}
	if gotByPath["remove.txt"].Status != "deleted" || gotByPath["remove.txt"].Deletions != 1 {
		t.Fatalf("unexpected remove.txt diff: %+v", gotByPath["remove.txt"])
	}

	// (d) .git/index must remain byte-for-byte untouched.
	idxAfter, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatalf("read .git/index after: %v", err)
	}
	if string(idxBefore) != string(idxAfter) {
		t.Fatalf(".git/index was modified by DiffTreeToWorkingTree")
	}
}
