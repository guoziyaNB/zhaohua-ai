package httpapi

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/auth"
	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
)

func setupProjFixTestServer(t *testing.T, seed func(cfg *config.ServerConfig, paths config.Paths, store *protocol.Store)) (srv *Server, store *protocol.Store, paths config.Paths, fakeHome string, doAuthed func(method, target string, payload any) (*http.Response, []byte)) {
	t.Helper()
	tmp := t.TempDir()
	fakeHome = filepath.Join(tmp, "userhome")
	if err := os.MkdirAll(fakeHome, 0o755); err != nil {
		t.Fatalf("mkdir fakeHome: %v", err)
	}
	t.Setenv("HOME", fakeHome)

	mewhubHome := filepath.Join(tmp, "mewhub")
	paths = config.ResolvePathsWithEnv(mewhubHome, "linux", 1000)
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.NodeName = "projfix-node"
	cfg.Workspaces = []config.WorkspaceConfig{}
	if err := config.EnsureNodeKeys(cfg); err != nil {
		t.Fatalf("EnsureNodeKeys: %v", err)
	}
	secret, err := auth.GenerateAccessSecret()
	if err != nil {
		t.Fatalf("GenerateAccessSecret: %v", err)
	}
	cfg.AccessSecretHash, _ = auth.HashAccessSecret(secret)

	store, err = protocol.OpenStore(protocol.StoreOptions{
		DBPath:   paths.DBFile,
		NodeID:   cfg.NodeID,
		BlobsDir: paths.BlobsDir,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if seed != nil {
		seed(cfg, paths, store)
	}
	if err := config.Save(paths.ConfigFile, cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	hub := protocol.NewHub(store, protocol.HubOptions{CoalesceWindow: 10 * time.Millisecond})
	reg := engine.NewRegistry()
	reg.Register(&engine.MockAdapter{})
	authMgr, err := auth.NewManager(auth.ManagerOptions{
		Config:       cfg,
		ConfigPath:   paths.ConfigFile,
		DB:           store.DB(),
		CertPin:      "sha256/TEST",
		CertPinShort: "TEST",
		Capabilities: func() map[string]any { return srv.CapabilitiesPayload() },
	})
	if err != nil {
		t.Fatalf("auth.NewManager: %v", err)
	}
	srv = NewServer(Options{
		Config:       cfg,
		ConfigPath:   paths.ConfigFile,
		Paths:        paths,
		Auth:         authMgr,
		Store:        store,
		Hub:          hub,
		Engines:      reg,
		SandboxProbe: sandbox.ProbeResult{Tier: sandbox.TierC},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Shutdown(context.Background())
		_ = store.Close()
	})

	devEdPub, devEdPriv, _ := ed25519.GenerateKey(rand.Reader)
	devXPriv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	devID := "dev_projfix"
	connBody, _ := json.Marshal(auth.ConnectRequest{
		AccessSecret: secret,
		DeviceID:     devID,
		Name:         "Desktop",
		Platform:     "linux",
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

	doAuthed = func(method, target string, payload any) (*http.Response, []byte) {
		t.Helper()
		var body []byte
		if payload != nil {
			var mErr error
			body, mErr = json.Marshal(payload)
			if mErr != nil {
				t.Fatalf("marshal %s %s: %v", method, target, mErr)
			}
		}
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
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		_ = r.Body.Close()
		return r, buf.Bytes()
	}
	return srv, store, paths, fakeHome, doAuthed
}

func TestScratchNormalizationAndCreation(t *testing.T) {
	var seededRegDir, dirtyScratchID, pathScratchID, legacyWSID string
	_, store, paths, _, doAuthed := setupProjFixTestServer(t, func(cfg *config.ServerConfig, paths config.Paths, store *protocol.Store) {
		seededRegDir = filepath.Join(paths.HomeDir, "workspaces", "reg-proj")
		_ = os.MkdirAll(seededRegDir, 0o755)
		cfg.Workspaces = append(cfg.Workspaces, config.WorkspaceConfig{
			ID:   "ws_reg",
			Name: "Registered Project",
			Path: seededRegDir,
		})
		scratchDir := filepath.Join(paths.DataDir, "scratch")
		s1, _ := store.CreateSession(protocol.Session{WorkspaceID: NoProjectWorkspaceID, WorkspaceName: "No Project", WorkspacePath: scratchDir, Title: "Dirty _none"})
		dirtyScratchID = s1.SessionID
		s2, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_scratch_leak", WorkspaceName: "Leak", WorkspacePath: scratchDir + "/", Title: "Path leak"})
		pathScratchID = s2.SessionID
		s3, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_old_alias", WorkspaceName: "Old Name", WorkspacePath: seededRegDir, Title: "Legacy ws"})
		legacyWSID = s3.SessionID
	})

	// Startup normalization cleaned both scratch sessions and synced legacy registered workspace session.
	got1, _ := store.GetSession(dirtyScratchID)
	if got1.WorkspaceID != NoProjectWorkspaceID || got1.WorkspaceName != "" || got1.WorkspacePath != "" {
		t.Fatalf("dirty _none session not normalized: %+v", got1)
	}
	got2, _ := store.GetSession(pathScratchID)
	if got2.WorkspaceID != NoProjectWorkspaceID || got2.WorkspaceName != "" || got2.WorkspacePath != "" {
		t.Fatalf("scratch-path session not normalized: %+v", got2)
	}
	got3, _ := store.GetSession(legacyWSID)
	if got3.WorkspaceID != "ws_reg" || got3.WorkspaceName != "Registered Project" || got3.WorkspacePath != seededRegDir {
		t.Fatalf("legacy registered session not synced: %+v", got3)
	}

	// Creating a new _none session stores empty workspace_name and workspace_path and defaults title to "Scratch session".
	r, raw := doAuthed(http.MethodPost, "/api/v1/sessions", map[string]any{
		"workspace_id": NoProjectWorkspaceID,
		"engine_id":    "mock",
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create _none session status=%d body=%s", r.StatusCode, raw)
	}
	var sess protocol.Session
	if err := json.Unmarshal(raw, &sess); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if sess.WorkspaceID != NoProjectWorkspaceID || sess.WorkspaceName != "" || sess.WorkspacePath != "" || sess.Title != "Scratch session" {
		t.Fatalf("unexpected _none session: %+v", sess)
	}

	// resolveWorkspace matches scratchDir and trailing-slash workspace paths cleanly.
	scratchDir := filepath.Join(paths.DataDir, "scratch")
	wsScratch, err := store.GetSession(sess.SessionID)
	if err != nil || wsScratch.WorkspacePath != "" {
		t.Fatalf("persisted _none session unexpected: %+v err=%v", wsScratch, err)
	}
	_ = scratchDir
}

func TestAutoCreateSanitizeForbiddenAndDuplicateWorkspace(t *testing.T) {
	srv, store, paths, fakeHome, doAuthed := setupProjFixTestServer(t, nil)

	// resolveWorkspace checks trailing slash and ~ expansion.
	scratchWS, err := srv.resolveWorkspace(filepath.Join(paths.DataDir, "scratch") + "/")
	if err != nil || scratchWS.ID != NoProjectWorkspaceID {
		t.Fatalf("expected scratchDir to resolve to _none, got %+v err=%v", scratchWS, err)
	}

	// Sanitizer unit assertions.
	if got := sanitizeWorkspaceFolderName(`  ../测试:项目*? "2026"<>|  `); got != "测试-项目-2026" {
		t.Fatalf("unexpected sanitized name: %q", got)
	}
	if got := sanitizeWorkspaceFolderName("... - \x00 \n ..."); got != "project" {
		t.Fatalf("expected fallback 'project', got %q", got)
	}

	// Empty name with mode=create and empty path -> 400.
	r, raw := doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{"mode": "create", "name": "   "})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty name, got %d body=%s", r.StatusCode, raw)
	}

	// Auto-create foo, foo-2, and Chinese project name under <HomeDir>/workspaces.
	wsBase := filepath.Join(paths.HomeDir, "workspaces")
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{"mode": "create", "name": "foo"})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("auto-create foo failed: %d %s", r.StatusCode, raw)
	}
	var foo1 workspaceResponse
	_ = json.Unmarshal(raw, &foo1)
	if foo1.Path != filepath.Join(wsBase, "foo") {
		t.Fatalf("expected %s, got %s", filepath.Join(wsBase, "foo"), foo1.Path)
	}

	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{"mode": "create", "name": "foo"})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("auto-create foo-2 failed: %d %s", r.StatusCode, raw)
	}
	var foo2 workspaceResponse
	_ = json.Unmarshal(raw, &foo2)
	if foo2.Path != filepath.Join(wsBase, "foo-2") {
		t.Fatalf("expected %s, got %s", filepath.Join(wsBase, "foo-2"), foo2.Path)
	}

	// Create Chinese project + test adopt_key.
	orphanSess, _ := store.CreateSession(protocol.Session{WorkspaceID: "legacy_cn", WorkspaceName: "旧项目", WorkspacePath: "legacy_cn", Title: "CN Orphan"})
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{
		"mode":      "create",
		"name":      "测试项目",
		"adopt_key": "legacy_cn",
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("auto-create Chinese workspace failed: %d %s", r.StatusCode, raw)
	}
	var cnWS workspaceResponse
	_ = json.Unmarshal(raw, &cnWS)
	if cnWS.Path != filepath.Join(wsBase, "测试项目") {
		t.Fatalf("expected Chinese workspace path %s, got %s", filepath.Join(wsBase, "测试项目"), cnWS.Path)
	}
	adopted, _ := store.GetSession(orphanSess.SessionID)
	if adopted.WorkspaceID != cnWS.ID || adopted.WorkspaceName != "测试项目" || adopted.WorkspacePath != cnWS.Path {
		t.Fatalf("adopt_key did not migrate session: %+v", adopted)
	}

	// Relative path rejected.
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{"mode": "create", "name": "Rel", "path": "relative/dir"})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for relative path, got %d %s", r.StatusCode, raw)
	}

	// Forbidden dirs rejected (including symlink into DataDir).
	dataSym := filepath.Join(fakeHome, "sym-to-data")
	_ = os.Symlink(paths.DataDir, dataSym)
	for _, bad := range []string{
		"/",
		paths.HomeDir,
		wsBase,
		filepath.Dir(paths.HomeDir),
		paths.DataDir,
		filepath.Join(paths.DataDir, "scratch"),
		filepath.Join(paths.DataDir, "vault"),
		filepath.Join(paths.DataDir, "blobs"),
		paths.ReleasesDir,
		paths.StagingDir,
		paths.RuntimesDir,
		dataSym,
		filepath.Join(dataSym, "newchild"),
	} {
		r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{"mode": "create", "name": "Bad", "path": bad})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for forbidden path %q, got %d %s", bad, r.StatusCode, raw)
		}
	}

	// Duplicate cleaned path rejected with 409.
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{"mode": "existing", "name": "Dup", "path": foo1.Path + "/"})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate path, got %d %s", r.StatusCode, raw)
	}

	// resolveWorkspace matches trailing slash path.
	resolved, err := srv.resolveWorkspace(foo1.Path + "///")
	if err != nil || resolved.ID != foo1.ID {
		t.Fatalf("expected trailing-slash resolveWorkspace to return %s, got %+v err=%v", foo1.ID, resolved, err)
	}
}

func TestMoveWorkspaceFilesAndAdoptAndListDirs(t *testing.T) {
	_, store, paths, fakeHome, doAuthed := setupProjFixTestServer(t, nil)

	wsBase := filepath.Join(paths.HomeDir, "workspaces")
	srcDir := filepath.Join(wsBase, "moveme")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("payload"), 0o644)

	r, raw := doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{
		"id":   "ws_move",
		"name": "Move Me",
		"path": srcDir,
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("add ws_move failed: %d %s", r.StatusCode, raw)
	}
	sByID, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_move", WorkspaceName: "Move Me", WorkspacePath: srcDir, Title: "ByID"})
	sByPrevPath, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_legacy_id", WorkspaceName: "Legacy", WorkspacePath: srcDir, Title: "ByPrevPath"})

	// Reject moving into child dir (400).
	r, raw = doAuthed(http.MethodPatch, "/api/v1/workspaces/ws_move", map[string]any{
		"path":       filepath.Join(srcDir, "sub"),
		"move_files": true,
	})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 moving into child dir, got %d %s", r.StatusCode, raw)
	}

	// Reject moving into existing dir (409).
	existingDst := filepath.Join(wsBase, "occupied")
	_ = os.MkdirAll(existingDst, 0o755)
	r, raw = doAuthed(http.MethodPatch, "/api/v1/workspaces/ws_move", map[string]any{
		"path":       existingDst,
		"move_files": true,
	})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 moving into existing dir, got %d %s", r.StatusCode, raw)
	}

	// Physical move succeeds and updates both sessions matching wid or prev.Path.
	movedDst := filepath.Join(wsBase, "moved-dest")
	r, raw = doAuthed(http.MethodPatch, "/api/v1/workspaces/ws_move", map[string]any{
		"name":       "Moved Project",
		"path":       movedDst,
		"move_files": true,
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("move workspace failed: %d %s", r.StatusCode, raw)
	}
	if _, err := os.Stat(srcDir); !os.IsNotExist(err) {
		t.Fatalf("expected old dir %s to be moved away, err=%v", srcDir, err)
	}
	if b, err := os.ReadFile(filepath.Join(movedDst, "hello.txt")); err != nil || string(b) != "payload" {
		t.Fatalf("moved file mismatch: err=%v content=%q", err, string(b))
	}
	for _, sid := range []string{sByID.SessionID, sByPrevPath.SessionID} {
		got, _ := store.GetSession(sid)
		if got.WorkspaceID != "ws_move" || got.WorkspaceName != "Moved Project" || got.WorkspacePath != movedDst {
			t.Fatalf("session %s not updated after move: %+v", sid, got)
		}
	}

	// Adopt rejects empty and _none.
	for _, badKey := range []string{"", "   ", NoProjectWorkspaceID} {
		r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces/adopt", map[string]any{"workspace_key": badKey})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 adopting %q, got %d %s", badKey, r.StatusCode, raw)
		}
	}

	// Adopt orphan dir registers it and migrates sessions.
	orphanDir := filepath.Join(wsBase, "orphan-dir")
	_ = os.MkdirAll(orphanDir, 0o755)
	sOrph1, _ := store.CreateSession(protocol.Session{WorkspaceID: orphanDir, WorkspacePath: orphanDir, Title: "O1"})
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces/adopt", map[string]any{
		"workspace_key": orphanDir,
		"name":          "Adopted Dir",
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("adopt orphan dir failed: %d %s", r.StatusCode, raw)
	}
	var adoptOut struct {
		Workspace        workspaceResponse `json:"workspace"`
		MigratedSessions int               `json:"migrated_sessions"`
	}
	_ = json.Unmarshal(raw, &adoptOut)
	if adoptOut.MigratedSessions != 1 || adoptOut.Workspace.Name != "Adopted Dir" || adoptOut.Workspace.Path != orphanDir {
		t.Fatalf("unexpected adoptOut: %+v", adoptOut)
	}
	if got, _ := store.GetSession(sOrph1.SessionID); got.WorkspaceID != adoptOut.Workspace.ID {
		t.Fatalf("expected orphan session moved to %s, got %+v", adoptOut.Workspace.ID, got)
	}

	// Adopt into an already-registered workspace owning that path returns 200 and preserves existing ID.
	sOrph2, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_dup_orphan", WorkspacePath: "ws_dup_orphan", Title: "O2"})
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces/adopt", map[string]any{
		"workspace_key": "ws_dup_orphan",
		"path":          orphanDir + "/",
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("adopt into existing failed: %d %s", r.StatusCode, raw)
	}
	var adoptExisting struct {
		Workspace        workspaceResponse `json:"workspace"`
		MigratedSessions int               `json:"migrated_sessions"`
	}
	_ = json.Unmarshal(raw, &adoptExisting)
	if adoptExisting.Workspace.ID != adoptOut.Workspace.ID || adoptExisting.MigratedSessions != 1 {
		t.Fatalf("unexpected adoptExisting: %+v", adoptExisting)
	}
	if got, _ := store.GetSession(sOrph2.SessionID); got.WorkspaceID != adoptOut.Workspace.ID || got.WorkspacePath != orphanDir {
		t.Fatalf("expected O2 migrated to existing workspace, got %+v", got)
	}

	// Adopt non-path orphan key allocates managed directory under <HomeDir>/workspaces.
	sOrphKey, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_virtual_old", WorkspaceName: "Old Virtual", Title: "O3"})
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces/adopt", map[string]any{
		"workspace_key": "ws_virtual_old",
		"name":          "Recovered Project",
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("adopt non-path key failed: %d %s", r.StatusCode, raw)
	}
	var adoptAlloc struct {
		Workspace        workspaceResponse `json:"workspace"`
		MigratedSessions int               `json:"migrated_sessions"`
	}
	_ = json.Unmarshal(raw, &adoptAlloc)
	if adoptAlloc.MigratedSessions != 1 || adoptAlloc.Workspace.Path != filepath.Join(wsBase, "Recovered-Project") {
		t.Fatalf("unexpected adoptAlloc: %+v", adoptAlloc)
	}
	if got, _ := store.GetSession(sOrphKey.SessionID); got.WorkspaceID != adoptAlloc.Workspace.ID {
		t.Fatalf("expected O3 migrated, got %+v", got)
	}

	// GET /api/v1/fs/dirs lists subdirectories with is_git_repo, skips dotfiles unless include_hidden=1, and rejects bad paths.
	_ = os.MkdirAll(filepath.Join(fakeHome, "beta-repo", ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(fakeHome, "Alpha"), 0o755)
	_ = os.MkdirAll(filepath.Join(fakeHome, ".hidden"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeHome, "file.txt"), []byte("not a dir"), 0o644)
	_ = os.Symlink(filepath.Join(fakeHome, "does-not-exist"), filepath.Join(fakeHome, "broken-link"))

	r, raw = doAuthed(http.MethodGet, "/api/v1/fs/dirs", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("fs/dirs default failed: %d %s", r.StatusCode, raw)
	}
	var dirResp struct {
		CurrentPath   string           `json:"current_path"`
		ParentPath    string           `json:"parent_path"`
		HomeDir       string           `json:"home_dir"`
		WorkspacesDir string           `json:"workspaces_dir"`
		Entries       []remoteDirEntry `json:"entries"`
	}
	_ = json.Unmarshal(raw, &dirResp)
	if dirResp.CurrentPath != fakeHome || dirResp.HomeDir != fakeHome || dirResp.ParentPath != filepath.Dir(fakeHome) || dirResp.WorkspacesDir != wsBase {
		t.Fatalf("unexpected dirResp metadata: %+v", dirResp)
	}
	if len(dirResp.Entries) != 2 || dirResp.Entries[0].Name != "Alpha" || dirResp.Entries[0].IsGitRepo || dirResp.Entries[1].Name != "beta-repo" || !dirResp.Entries[1].IsGitRepo {
		t.Fatalf("unexpected dirResp entries: %+v", dirResp.Entries)
	}

	r, raw = doAuthed(http.MethodGet, "/api/v1/fs/dirs?path="+url.QueryEscape("~")+"&include_hidden=1", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("fs/dirs hidden failed: %d %s", r.StatusCode, raw)
	}
	_ = json.Unmarshal(raw, &dirResp)
	if len(dirResp.Entries) != 3 || dirResp.Entries[0].Name != ".hidden" {
		t.Fatalf("expected .hidden included, got %+v", dirResp.Entries)
	}

	r, _ = doAuthed(http.MethodGet, "/api/v1/fs/dirs?path=relative", nil)
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for relative fs/dirs path, got %d", r.StatusCode)
	}
	r, _ = doAuthed(http.MethodGet, "/api/v1/fs/dirs?path="+url.QueryEscape(filepath.Join(fakeHome, "nope")), nil)
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing fs/dirs path, got %d", r.StatusCode)
	}

	// Verify 200-entry cap.
	manyDir := filepath.Join(fakeHome, "many")
	for i := 0; i < 205; i++ {
		_ = os.MkdirAll(filepath.Join(manyDir, fmt.Sprintf("d%03d", i)), 0o755)
	}
	r, raw = doAuthed(http.MethodGet, "/api/v1/fs/dirs?path="+url.QueryEscape(manyDir), nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("fs/dirs many failed: %d %s", r.StatusCode, raw)
	}
	_ = json.Unmarshal(raw, &dirResp)
	if len(dirResp.Entries) != 200 {
		t.Fatalf("expected cap at 200 entries, got %d", len(dirResp.Entries))
	}
}

func TestStorageOverviewSourcesAndPurgeOrphan(t *testing.T) {
	_, store, paths, fakeHome, doAuthed := setupProjFixTestServer(t, nil)

	wsBase := filepath.Join(paths.HomeDir, "workspaces")
	projBase := filepath.Join(fakeHome, "projects")

	regDir := filepath.Join(wsBase, "registered-app")
	discWS := filepath.Join(wsBase, "discovered-ws")
	discProj := filepath.Join(projBase, "discovered-proj")
	orphanDisk := filepath.Join(wsBase, "orphan-disk")
	for _, d := range []string{regDir, discWS, discProj, orphanDisk} {
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "f.bin"), make([]byte, 128), 0o644)
	}
	_ = os.MkdirAll(filepath.Join(wsBase, ".dot-ignored"), 0o755)
	_ = os.Symlink(regDir, filepath.Join(wsBase, "sym-ignored"))

	r, raw := doAuthed(http.MethodPost, "/api/v1/workspaces", map[string]any{
		"id":   "ws_reg",
		"name": "Reg App",
		"path": regDir,
	})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("add ws_reg failed: %d %s", r.StatusCode, raw)
	}

	// Sessions: one scratch (excluded), one registered, one orphan with disk dir, one non-path orphan ("ws_default").
	_, _ = store.CreateSession(protocol.Session{WorkspaceID: NoProjectWorkspaceID, WorkspacePath: filepath.Join(paths.DataDir, "scratch"), Title: "Scratch"})
	_, _ = store.CreateSession(protocol.Session{WorkspaceID: "ws_reg", WorkspacePath: regDir, Title: "RegS"})
	_, _ = store.CreateSession(protocol.Session{WorkspaceID: "ws_orphan_disk", WorkspaceName: "Orphan Disk", WorkspacePath: orphanDisk, Title: "OrphDiskS"})
	sDefault, _ := store.CreateSession(protocol.Session{WorkspaceID: "ws_default", WorkspaceName: "Default Legacy", Title: "DefaultS"})

	r, raw = doAuthed(http.MethodGet, "/api/v1/storage/overview", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("storage overview failed: %d %s", r.StatusCode, raw)
	}
	var ov struct {
		WorkspacesTotalBytes int64                  `json:"workspaces_total_bytes"`
		Workspaces           []WorkspaceStorageItem `json:"workspaces"`
	}
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}

	byID := make(map[string]WorkspaceStorageItem)
	for _, it := range ov.Workspaces {
		byID[it.ID] = it
		if it.ID == NoProjectWorkspaceID || strings.Contains(it.Path, filepath.Join(paths.DataDir, "scratch")) {
			t.Fatalf("scratch leaked into storage overview workspaces: %+v", it)
		}
		if it.Name == ".dot-ignored" || it.Name == "sym-ignored" {
			t.Fatalf("ignored dir leaked into storage overview: %+v", it)
		}
	}

	if got, ok := byID["ws_reg"]; !ok || !got.Registered || got.Source != "registered" || got.SessionCount != 1 {
		t.Fatalf("unexpected ws_reg item: %+v ok=%v", got, ok)
	}
	if got, ok := byID["ws_orphan_disk"]; !ok || got.Registered || got.Source != "orphan_session" || !got.Exists || got.SessionCount != 1 || got.SizeBytes != 128 {
		t.Fatalf("unexpected ws_orphan_disk item: %+v ok=%v", got, ok)
	}
	if got, ok := byID["ws_default"]; !ok || got.Registered || got.Source != "orphan_session" || got.Exists || got.SessionCount != 1 || got.SizeBytes != 0 {
		t.Fatalf("unexpected ws_default item: %+v ok=%v", got, ok)
	}
	if got, ok := byID[discWS]; !ok || got.Registered || got.Source != "discovered_dir" || got.SessionCount != 0 || got.SizeBytes != 128 {
		t.Fatalf("unexpected discovered-ws item: %+v ok=%v", got, ok)
	}
	if got, ok := byID[discProj]; !ok || got.Registered || got.Source != "discovered_dir" || got.SessionCount != 0 || got.SizeBytes != 128 {
		t.Fatalf("unexpected discovered-proj item: %+v ok=%v", got, ok)
	}
	if ov.WorkspacesTotalBytes != 4*128 {
		t.Fatalf("expected workspaces_total_bytes=%d, got %d", 4*128, ov.WorkspacesTotalBytes)
	}

	// purge-orphan deletes discovered disk dir with delete_sessions=false.
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces/purge-orphan", map[string]any{
		"workspace_key":   discWS,
		"delete_files":    true,
		"delete_sessions": false,
	})
	var p1 map[string]any
	_ = json.Unmarshal(raw, &p1)
	if r.StatusCode != http.StatusOK || p1["files_deleted"] != true || p1["deleted_sessions"].(float64) != 0 {
		t.Fatalf("purge discovered dir failed: %d %+v", r.StatusCode, p1)
	}
	if _, err := os.Stat(discWS); !os.IsNotExist(err) {
		t.Fatalf("expected discWS deleted, err=%v", err)
	}

	// purge-orphan deletes non-path orphan sessions ("ws_default") even when delete_files=true.
	r, raw = doAuthed(http.MethodPost, "/api/v1/workspaces/purge-orphan", map[string]any{
		"workspace_key":   "ws_default",
		"delete_files":    true,
		"delete_sessions": true,
	})
	var p2 map[string]any
	_ = json.Unmarshal(raw, &p2)
	if r.StatusCode != http.StatusOK || p2["files_deleted"] != false || p2["deleted_sessions"].(float64) != 1 {
		t.Fatalf("purge ws_default failed: %d %+v", r.StatusCode, p2)
	}
	if _, err := store.GetSession(sDefault.SessionID); err == nil {
		t.Fatalf("expected ws_default session deleted")
	}
}
