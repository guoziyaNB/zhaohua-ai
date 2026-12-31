package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mizaawa/mewhub/server/internal/auth"
	"github.com/mizaawa/mewhub/server/internal/config"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/sandbox"
)

const (
	maxScratchPreviewBytes = 128 * 1024
	maxStorageWalkEntries  = 50000
	maxStorageWalkDuration = 750 * time.Millisecond
	maxScratchListEntries  = 500
)

var (
	errScratchPathEscape = errors.New("path escapes scratch directory")
	allowedCacheDirMap   = map[string]string{
		"node_modules": "node_modules",
		"build":        "build",
		"dart_tool":    ".dart_tool",
		"target":       "target",
		"pycache":      "__pycache__",
		"dist":         "dist",
		"gradle":       ".gradle",
	}
	cacheDirNameToCategory = map[string]string{
		"node_modules": "node_modules",
		"build":        "build",
		".dart_tool":   "dart_tool",
		"target":       "target",
		"__pycache__":  "pycache",
		"dist":         "dist",
		".gradle":      "gradle",
	}
)

// WorkspaceStorageItem summarizes disk usage and cache detection for one workspace entry.
type WorkspaceStorageItem struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Path           string   `json:"path"`
	Exists         bool     `json:"exists"`
	SizeBytes      int64    `json:"size_bytes"`
	FileCount      int      `json:"file_count"`
	CacheBytes     int64    `json:"cache_bytes"`
	CacheDirs      []string `json:"cache_dirs"`
	IsGitRepo      bool     `json:"is_git_repo"`
	SessionCount   int      `json:"session_count"`
	LastModifiedMs int64    `json:"last_modified_ms"`
	Registered     bool     `json:"registered"`
	Source         string   `json:"source,omitempty"`
}

// ScratchFileEntry describes one file or directory under the daemon scratch directory.
type ScratchFileEntry struct {
	Name       string `json:"name"`
	RelPath    string `json:"rel_path"`
	SizeBytes  int64  `json:"size_bytes"`
	IsDir      bool   `json:"is_dir"`
	ModifiedMs int64  `json:"modified_ms"`
}

// SessionStorageItem joins session metadata with SQLite event count and serialized byte size.
type SessionStorageItem struct {
	SessionID     string `json:"session_id"`
	Title         string `json:"title"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	State         string `json:"state"`
	Archived      bool   `json:"archived"`
	EventCount    int64  `json:"event_count"`
	ApproxBytes   int64  `json:"approx_bytes"`
	UpdatedAtMs   int64  `json:"updated_at_ms"`
}

func (s *Server) scratchDir() string {
	if s.paths.DataDir != "" {
		return filepath.Join(s.paths.DataDir, "scratch")
	}
	return filepath.Join(os.TempDir(), "mewhub-scratch")
}

func (s *Server) nodeMetricsSnapshot() any {
	var activeSessions int
	if s.store != nil {
		if list, err := s.store.ListSessions(false); err == nil {
			activeSessions = len(list)
		}
	}
	s.workMu.Lock()
	runningTurns := len(s.activeTurns)
	s.workMu.Unlock()
	return s.metrics.Snapshot(activeSessions, runningTurns)
}

func (s *Server) handleNodeMetrics(w http.ResponseWriter, _ *http.Request, _ *auth.Device) {
	writeJSON(w, http.StatusOK, s.nodeMetricsSnapshot())
}

func canonicalAbsPaths(raw string) []string {
	exp := expandUserPath(raw)
	if exp == "" || !filepath.IsAbs(exp) {
		return nil
	}
	cleaned, err := cleanWorkspacePath(exp)
	if err != nil || cleaned == "" {
		return nil
	}
	out := uniquePaths(cleaned)
	if len(out) == 0 {
		return []string{cleaned}
	}
	return out
}

const storageOverviewCacheTTL = 5 * time.Second

func (s *Server) invalidateStorageOverviewCache() {
	s.storageCacheMu.Lock()
	s.storageOverviewCache = nil
	s.storageOverviewCacheAt = time.Time{}
	s.storageCacheMu.Unlock()
}

func (s *Server) handleStorageOverview(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	forceRefresh := r != nil && (r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true"))
	if !forceRefresh {
		s.storageCacheMu.Lock()
		if len(s.storageOverviewCache) > 0 && time.Since(s.storageOverviewCacheAt) < storageOverviewCacheTTL {
			cached := append([]byte(nil), s.storageOverviewCache...)
			s.storageCacheMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cached)
			return
		}
		s.storageCacheMu.Unlock()
	}

	dataDirBytes, _, _ := dirStatsBounded(s.paths.DataDir, maxStorageWalkEntries, maxStorageWalkDuration)
	runtimesBytes, _, _ := dirStatsBounded(s.paths.RuntimesDir, maxStorageWalkEntries, maxStorageWalkDuration)
	releasesBytes, _, _ := dirStatsBounded(s.paths.ReleasesDir, maxStorageWalkEntries, maxStorageWalkDuration)
	stagingBytes, _, _ := dirStatsBounded(s.paths.StagingDir, maxStorageWalkEntries, maxStorageWalkDuration)

	scratchDir := s.scratchDir()
	scratchBytes, scratchFileCount, _ := dirStatsBounded(scratchDir, maxStorageWalkEntries, maxStorageWalkDuration)
	scratchFiles := listScratchEntries(scratchDir)

	var dbBytes int64
	var blobsCount int
	var blobsBytes int64
	statBySession := make(map[string]protocol.SessionStorageStat)
	allSessions := []protocol.Session{}

	if s.store != nil {
		dbBytes = s.store.DBFileBytes()
		blobsCount, blobsBytes = s.store.BlobsStats()
		if stats, err := s.store.SessionStorageStats(); err == nil {
			for _, st := range stats {
				statBySession[st.SessionID] = st
			}
		}
		if list, err := s.store.ListSessions(true); err == nil {
			allSessions = list
		}
	}

	s.cfgMu.Lock()
	wsList := append([]config.WorkspaceConfig(nil), s.cfg.Workspaces...)
	s.cfgMu.Unlock()

	registeredByID := make(map[string]config.WorkspaceConfig, len(wsList))
	registeredByCleanPath := make(map[string]config.WorkspaceConfig, len(wsList))
	for _, ws := range wsList {
		registeredByID[ws.ID] = ws
		for _, cp := range canonicalAbsPaths(ws.Path) {
			registeredByCleanPath[cp] = ws
		}
	}

	scratchCleanSet := make(map[string]bool)
	for _, sp := range uniquePaths(scratchDir) {
		scratchCleanSet[sp] = true
	}

	type orphanGroup struct {
		key   string
		name  string
		path  string
		count int
	}
	orphanGroups := make(map[string]*orphanGroup)
	wsSessionCounts := make(map[string]int)
	sessionItems := make([]SessionStorageItem, 0, len(allSessions))

	for _, sess := range allSessions {
		st := statBySession[sess.SessionID]
		sessionItems = append(sessionItems, SessionStorageItem{
			SessionID:     sess.SessionID,
			Title:         sess.Title,
			WorkspaceID:   sess.WorkspaceID,
			WorkspaceName: sess.WorkspaceName,
			State:         sess.State,
			Archived:      sess.Archived,
			EventCount:    st.EventCount,
			ApproxBytes:   st.ApproxBytes,
			UpdatedAtMs:   sess.UpdatedAt,
		})

		sessPathCands := canonicalAbsPaths(sess.WorkspacePath)
		sessIDCands := canonicalAbsPaths(sess.WorkspaceID)
		isScratch := sess.WorkspaceID == NoProjectWorkspaceID
		if !isScratch {
			for _, cp := range sessPathCands {
				if scratchCleanSet[cp] {
					isScratch = true
					break
				}
			}
		}
		if !isScratch {
			for _, cp := range sessIDCands {
				if scratchCleanSet[cp] {
					isScratch = true
					break
				}
			}
		}
		if isScratch {
			continue
		}

		matched, ok := registeredByID[sess.WorkspaceID]
		if !ok {
			for _, cp := range sessPathCands {
				if ws, hit := registeredByCleanPath[cp]; hit {
					matched = ws
					ok = true
					break
				}
			}
		}
		if !ok {
			for _, cp := range sessIDCands {
				if ws, hit := registeredByCleanPath[cp]; hit {
					matched = ws
					ok = true
					break
				}
			}
		}
		if ok {
			wsSessionCounts[matched.ID]++
			continue
		}

		groupKey := strings.TrimSpace(sess.WorkspaceID)
		if groupKey == "" && len(sessPathCands) > 0 {
			groupKey = sessPathCands[0]
		}
		if groupKey == "" {
			continue
		}
		g, exists := orphanGroups[groupKey]
		if !exists {
			g = &orphanGroup{key: groupKey}
			orphanGroups[groupKey] = g
		}
		g.count++
		if g.name == "" && strings.TrimSpace(sess.WorkspaceName) != "" {
			g.name = strings.TrimSpace(sess.WorkspaceName)
		}
		if g.path == "" {
			if len(sessPathCands) > 0 {
				g.path = sessPathCands[0]
			} else if len(sessIDCands) > 0 {
				g.path = sessIDCands[0]
			}
		}
	}

	seenPaths := make(map[string]bool)
	markSeen := func(cands []string) {
		for _, c := range cands {
			seenPaths[c] = true
		}
	}
	hasSeen := func(cands []string) bool {
		for _, c := range cands {
			if seenPaths[c] {
				return true
			}
		}
		return false
	}

	wsItems := make([]WorkspaceStorageItem, 0, len(wsList)+len(orphanGroups))
	var workspacesTotalBytes int64
	for _, ws := range wsList {
		item := scanWorkspaceStorage(ws, wsSessionCounts[ws.ID])
		item.Registered = true
		item.Source = "registered"
		markSeen(canonicalAbsPaths(ws.Path))
		workspacesTotalBytes += item.SizeBytes
		wsItems = append(wsItems, item)
	}

	orphanKeys := make([]string, 0, len(orphanGroups))
	for k := range orphanGroups {
		orphanKeys = append(orphanKeys, k)
	}
	sort.Strings(orphanKeys)
	for _, k := range orphanKeys {
		g := orphanGroups[k]
		name := g.name
		if name == "" {
			if g.path != "" {
				name = filepath.Base(g.path)
			} else {
				name = g.key
			}
		}
		var item WorkspaceStorageItem
		cands := canonicalAbsPaths(g.path)
		canScan := len(cands) > 0 && !hasSeen(cands) && !isForbiddenWorkspaceDir(cands[0], s.paths)
		if canScan {
			for _, c := range cands {
				if scratchCleanSet[c] {
					canScan = false
					break
				}
			}
		}
		if canScan {
			if fi, err := os.Stat(cands[0]); err == nil && fi.IsDir() {
				item = scanWorkspaceStorage(config.WorkspaceConfig{
					ID:   g.key,
					Name: name,
					Path: cands[0],
				}, g.count)
				markSeen(cands)
			} else {
				canScan = false
			}
		}
		if !canScan {
			item = WorkspaceStorageItem{
				ID:           g.key,
				Name:         name,
				Path:         g.path,
				Exists:       false,
				CacheDirs:    []string{},
				SessionCount: g.count,
			}
		}
		item.Registered = false
		item.Source = "orphan_session"
		workspacesTotalBytes += item.SizeBytes
		wsItems = append(wsItems, item)
	}

	var scanBases []string
	if strings.TrimSpace(s.paths.HomeDir) != "" {
		scanBases = append(scanBases, filepath.Join(s.paths.HomeDir, "workspaces"))
	}
	if projDir := expandUserPath("~/projects"); projDir != "" && filepath.IsAbs(projDir) {
		scanBases = append(scanBases, projDir)
	}
	seenBases := make(map[string]bool)
	for _, base := range scanBases {
		baseCands := canonicalAbsPaths(base)
		if len(baseCands) == 0 {
			continue
		}
		dupBase := false
		for _, bc := range baseCands {
			if seenBases[bc] {
				dupBase = true
				break
			}
		}
		if dupBase {
			continue
		}
		for _, bc := range baseCands {
			seenBases[bc] = true
		}
		dirEntries, err := os.ReadDir(baseCands[0])
		if err != nil {
			continue
		}
		for _, e := range dirEntries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
				continue
			}
			absChild, cErr := cleanWorkspacePath(filepath.Join(baseCands[0], name))
			if cErr != nil || absChild == "" {
				continue
			}
			childCands := uniquePaths(absChild)
			if len(childCands) == 0 {
				childCands = []string{absChild}
			}
			if hasSeen(childCands) {
				continue
			}
			inScratch := false
			for _, cc := range childCands {
				if scratchCleanSet[cc] {
					inScratch = true
					break
				}
			}
			if inScratch || isForbiddenWorkspaceDir(absChild, s.paths) {
				continue
			}
			item := scanWorkspaceStorage(config.WorkspaceConfig{
				ID:   absChild,
				Name: filepath.Base(absChild),
				Path: absChild,
			}, 0)
			item.Registered = false
			item.Source = "discovered_dir"
			markSeen(childCands)
			workspacesTotalBytes += item.SizeBytes
			wsItems = append(wsItems, item)
		}
	}

	diskSnap := s.metrics.Snapshot(0, 0).Disk
	payload := map[string]any{
		"data_dir_bytes":         dataDirBytes,
		"db_bytes":               dbBytes,
		"blobs_bytes":            blobsBytes,
		"blobs_count":            blobsCount,
		"runtimes_bytes":         runtimesBytes,
		"releases_bytes":         releasesBytes,
		"staging_bytes":          stagingBytes,
		"scratch_dir":            scratchDir,
		"scratch_bytes":          scratchBytes,
		"scratch_file_count":     scratchFileCount,
		"workspaces_total_bytes": workspacesTotalBytes,
		"disk_total_bytes":       diskSnap.TotalBytes,
		"disk_free_bytes":        diskSnap.FreeBytes,
		"workspaces":             wsItems,
		"scratch_files":          scratchFiles,
		"sessions":               sessionItems,
	}
	if encoded, err := json.Marshal(payload); err == nil {
		s.storageCacheMu.Lock()
		s.storageOverviewCache = encoded
		s.storageOverviewCacheAt = time.Now()
		s.storageCacheMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(encoded)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleListScratch(w http.ResponseWriter, _ *http.Request, _ *auth.Device) {
	scratchDir := s.scratchDir()
	scratchBytes, scratchFileCount, _ := dirStatsBounded(scratchDir, maxStorageWalkEntries, maxStorageWalkDuration)
	files := listScratchEntries(scratchDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"scratch_dir":        scratchDir,
		"scratch_bytes":      scratchBytes,
		"scratch_file_count": scratchFileCount,
		"files":              files,
	})
}

func (s *Server) handleReadScratchFile(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	rel := r.URL.Query().Get("path")
	cleaned, target, err := resolveScratchPath(s.scratchDir(), rel, true)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, errScratchPathEscape):
			status = http.StatusForbidden
		case errors.Is(err, os.ErrNotExist):
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	fi, err := os.Lstat(target)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		writeError(w, http.StatusForbidden, errScratchPathEscape.Error())
		return
	}
	if fi.IsDir() {
		writeError(w, http.StatusBadRequest, "path is a directory")
		return
	}

	f, err := os.Open(target)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxScratchPreviewBytes+1))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	truncated := len(data) > maxScratchPreviewBytes || fi.Size() > maxScratchPreviewBytes
	if len(data) > maxScratchPreviewBytes {
		data = data[:maxScratchPreviewBytes]
	}
	isBinary := !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0

	content := ""
	if !isBinary {
		content = string(data)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":       filepath.ToSlash(cleaned),
		"content":    content,
		"size_bytes": fi.Size(),
		"truncated":  truncated,
		"is_binary":  isBinary,
	})
}

func (s *Server) handleDeleteScratch(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	scratchDir := s.scratchDir()
	if r.URL.Query().Get("all") == "1" {
		freed, removed := clearDirContents(scratchDir)
		if s.metrics != nil {
			s.metrics.InvalidateDirSizeCache()
			s.invalidateStorageOverviewCache()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"cleared_all":   true,
			"freed_bytes":   freed,
			"removed_count": removed,
		})
		return
	}

	rel := r.URL.Query().Get("path")
	if strings.TrimSpace(rel) == "" {
		writeError(w, http.StatusBadRequest, "path or all=1 is required")
		return
	}
	cleaned, target, err := resolveScratchPath(scratchDir, rel, true)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, errScratchPathEscape):
			status = http.StatusForbidden
		case errors.Is(err, os.ErrNotExist):
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	fi, err := os.Lstat(target)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		writeError(w, http.StatusForbidden, errScratchPathEscape.Error())
		return
	}

	var freed int64
	if fi.IsDir() {
		freed, _, _ = dirStatsBounded(target, maxStorageWalkEntries, maxStorageWalkDuration)
	} else {
		freed = fi.Size()
	}
	if err := os.RemoveAll(target); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.metrics != nil {
		s.metrics.InvalidateDirSizeCache()
		s.invalidateStorageOverviewCache()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"path":          filepath.ToSlash(cleaned),
		"freed_bytes":   freed,
		"removed_count": 1,
	})
}

func (s *Server) handleCleanWorkspace(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	wid := r.PathValue("wid")
	ws, ok := s.findRegisteredWorkspaceByID(wid)
	if !ok {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}

	var req struct {
		Categories []string `json:"categories"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid json body")
			return
		}
	}

	selectedNames := make(map[string]bool)
	if len(req.Categories) == 0 {
		for _, dirName := range allowedCacheDirMap {
			selectedNames[dirName] = true
		}
	} else {
		for _, cat := range req.Categories {
			key := strings.TrimSpace(cat)
			dirName, valid := allowedCacheDirMap[key]
			if !valid {
				writeError(w, http.StatusBadRequest, "unknown cache category: "+key)
				return
			}
			selectedNames[dirName] = true
		}
	}

	absRoot, err := filepath.Abs(ws.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"freed_bytes":   int64(0),
			"removed_paths": []string{},
		})
		return
	}

	var freedBytes int64
	removedPaths := []string{}
	_ = filepath.WalkDir(realRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() || path == realRoot {
			return nil
		}
		if d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !selectedNames[d.Name()] {
			return nil
		}
		fi, lErr := os.Lstat(path)
		if lErr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return nil
		}
		realTarget, eErr := filepath.EvalSymlinks(path)
		if eErr != nil {
			return nil
		}
		rel, rErr := filepath.Rel(realRoot, realTarget)
		if rErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.SkipDir
		}
		sz, _, _ := dirStatsBounded(realTarget, maxStorageWalkEntries, maxStorageWalkDuration)
		if rmErr := os.RemoveAll(realTarget); rmErr == nil {
			freedBytes += sz
			removedPaths = append(removedPaths, filepath.ToSlash(rel))
		}
		return filepath.SkipDir
	})

	sort.Strings(removedPaths)
	writeJSON(w, http.StatusOK, map[string]any{
		"freed_bytes":   freedBytes,
		"removed_paths": removedPaths,
	})
}

func (s *Server) handleStoragePrune(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	var req struct {
		Blobs            bool `json:"blobs"`
		Staging          bool `json:"staging"`
		ArchivedSessions bool `json:"archived_sessions"`
		Scratch          bool `json:"scratch"`
		VacuumDB         bool `json:"vacuum_db"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	var freedBytes int64
	var purgedSessions int
	var removedBlobs int
	var vacuumed bool

	if req.ArchivedSessions && s.store != nil {
		purged, _, err := s.store.PurgeArchivedSessions()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		purgedSessions = purged
	}
	if req.Blobs && s.store != nil {
		cnt, bytes, err := s.store.PruneBlobs(false)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		removedBlobs = cnt
		freedBytes += bytes
	}
	if req.Staging && s.paths.StagingDir != "" {
		freed, _ := clearDirContents(s.paths.StagingDir)
		freedBytes += freed
	}
	if req.Scratch {
		freed, _ := clearDirContents(s.scratchDir())
		freedBytes += freed
	}
	if req.VacuumDB && s.store != nil {
		before := s.store.DBFileBytes()
		if err := s.store.Vacuum(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		after := s.store.DBFileBytes()
		if before > after {
			freedBytes += before - after
		}
		vacuumed = true
	}

	if s.metrics != nil {
		s.metrics.InvalidateDirSizeCache()
		s.invalidateStorageOverviewCache()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"freed_bytes":     freedBytes,
		"purged_sessions": purgedSessions,
		"removed_blobs":   removedBlobs,
		"vacuumed":        vacuumed,
	})
}

func (s *Server) handleBulkDeleteSessions(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	var req struct {
		SessionIDs []string `json:"session_ids"`
		HardDelete bool     `json:"hard_delete"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	seen := make(map[string]bool, len(req.SessionIDs))
	ids := make([]string, 0, len(req.SessionIDs))
	for _, raw := range req.SessionIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		ids = append(ids, sid)
	}
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "session_ids must not be empty")
		return
	}

	var deletedCount int
	var freedEvents int64
	if req.HardDelete {
		for _, sid := range ids {
			s.stopSessionWorkerQuiet(sid)
		}
		deleted, freed, err := s.store.HardDeleteSessions(ids)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		deletedCount = deleted
		freedEvents = freed
		for _, sid := range ids {
			_, _ = s.hub.Publish(protocol.NodeSessionID, "", "", protocol.EventSessionArchived, map[string]any{
				"session_id":   sid,
				"hard_deleted": true,
			})
		}
	} else {
		for _, sid := range ids {
			_ = s.hardKillSession(r.Context(), sid)
		}
		for _, sid := range ids {
			err := s.store.ArchiveSession(sid)
			if err != nil {
				if errors.Is(err, protocol.ErrSessionNotFound) {
					continue
				}
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			deletedCount++
			_, _ = s.hub.Publish(protocol.NodeSessionID, "", "", protocol.EventSessionArchived, map[string]any{
				"session_id": sid,
			})
		}
	}

	if s.metrics != nil {
		s.metrics.InvalidateDirSizeCache()
		s.invalidateStorageOverviewCache()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted_count": deletedCount,
		"freed_events":  freedEvents,
	})
}

func (s *Server) stopSessionWorkerQuiet(sessionID string) {
	s.workMu.Lock()
	w, ok := s.workers[sessionID]
	delete(s.workers, sessionID)
	delete(s.workerSigs, sessionID)
	delete(s.activeTurns, sessionID)
	s.workMu.Unlock()

	s.agentsMu.Lock()
	prefix := sessionID + "\x00"
	for k, cancel := range s.agentCancels {
		if strings.HasPrefix(k, prefix) {
			cancel()
			delete(s.agentCancels, k)
		}
	}
	delete(s.agents, sessionID)
	s.agentsMu.Unlock()

	if ok && w != nil {
		if pid := w.PID(); pid > 0 {
			_ = sandbox.KillProcessGroup(pid, 1500*time.Millisecond)
		}
		_ = w.Close()
	}
}

func (s *Server) findRegisteredWorkspaceByID(wid string) (config.WorkspaceConfig, bool) {
	if wid == "" || wid == NoProjectWorkspaceID {
		return config.WorkspaceConfig{}, false
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	for _, ws := range s.cfg.Workspaces {
		if ws.ID == wid {
			return ws, true
		}
	}
	return config.WorkspaceConfig{}, false
}

func (s *Server) handleScratchFileDownload(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	rel := r.URL.Query().Get("path")
	cleaned, target, err := resolveScratchPath(s.scratchDir(), rel, true)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, errScratchPathEscape):
			status = http.StatusForbidden
		case errors.Is(err, os.ErrNotExist):
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	serveDownloadFile(w, r, target, filepath.Base(cleaned))
}

func (s *Server) handlePurgeOrphanWorkspace(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	var req struct {
		WorkspaceKey   string `json:"workspace_key"`
		DeleteFiles    bool   `json:"delete_files"`
		DeleteSessions bool   `json:"delete_sessions"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	key := strings.TrimSpace(req.WorkspaceKey)
	if key == "" || key == NoProjectWorkspaceID {
		writeError(w, http.StatusBadRequest, "invalid workspace_key")
		return
	}
	expandedKey := expandUserPath(key)
	isAbsKey := filepath.IsAbs(expandedKey)
	cleanedKey := ""
	if isAbsKey {
		if c, err := cleanWorkspacePath(expandedKey); err == nil && c != "" {
			cleanedKey = c
		} else {
			cleanedKey = strings.TrimRight(expandedKey, `/\`)
			if cleanedKey == "" {
				cleanedKey = expandedKey
			}
		}
	}

	deletedSessions := 0
	var freedEvents int64
	if req.DeleteSessions && s.store != nil {
		pathMatch := key
		if cleanedKey != "" {
			pathMatch = cleanedKey
		}
		sids, err := s.store.ListSessionIDsByWorkspace(key, pathMatch)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if pathMatch != key {
			extra, eErr := s.store.ListSessionIDsByWorkspace(key, key)
			if eErr != nil {
				writeError(w, http.StatusInternalServerError, eErr.Error())
				return
			}
			seenSID := make(map[string]bool, len(sids))
			for _, id := range sids {
				seenSID[id] = true
			}
			for _, id := range extra {
				if !seenSID[id] {
					seenSID[id] = true
					sids = append(sids, id)
				}
			}
		}
		if len(sids) > 0 {
			for _, sid := range sids {
				s.stopSessionWorkerQuiet(sid)
			}
			deleted, freed, delErr := s.store.HardDeleteSessions(sids)
			if delErr != nil {
				writeError(w, http.StatusInternalServerError, delErr.Error())
				return
			}
			deletedSessions = deleted
			freedEvents = freed
			for _, sid := range sids {
				if s.hub != nil {
					_, _ = s.hub.Publish(protocol.NodeSessionID, "", "", protocol.EventSessionArchived, map[string]any{
						"session_id":   sid,
						"hard_deleted": true,
					})
				}
			}
		}
	}

	filesDeleted := false
	if req.DeleteFiles && isAbsKey {
		isRegistered := false
		keyCandidates := uniquePaths(cleanedKey)
		if len(keyCandidates) == 0 {
			keyCandidates = []string{cleanedKey}
		}
		s.cfgMu.Lock()
		for _, ws := range s.cfg.Workspaces {
			if ws.ID == key || cleanPathEquals(ws.Path, expandedKey) {
				isRegistered = true
				break
			}
			wsPath := strings.TrimRight(expandUserPath(ws.Path), `/\`)
			if wsPath == "" {
				continue
			}
			for _, wc := range uniquePaths(wsPath) {
				for _, kc := range keyCandidates {
					if wc == kc {
						isRegistered = true
						break
					}
				}
				if isRegistered {
					break
				}
			}
			if isRegistered {
				break
			}
		}
		s.cfgMu.Unlock()

		lstatPath := strings.TrimRight(expandedKey, `/\`)
		if lstatPath == "" {
			lstatPath = expandedKey
		}
		if !isRegistered && isSafeToDeleteWorkspaceDir(lstatPath, s.paths) {
			if fi, err := os.Lstat(lstatPath); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
				if rmErr := os.RemoveAll(lstatPath); rmErr != nil {
					writeError(w, http.StatusInternalServerError, rmErr.Error())
					return
				}
				filesDeleted = true
			}
		}
	}

	if (filesDeleted || deletedSessions > 0) && s.metrics != nil {
		s.metrics.InvalidateDirSizeCache()
		s.invalidateStorageOverviewCache()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"workspace_key":    key,
		"deleted_sessions": deletedSessions,
		"freed_events":     freedEvents,
		"files_deleted":    filesDeleted,
	})
}

func isSafeToDeleteWorkspaceDir(wsPath string, paths config.Paths) bool {
	trimmed := strings.TrimSpace(wsPath)
	if trimmed == "" {
		return false
	}
	lstatPath := strings.TrimRight(trimmed, `/\`)
	if lstatPath == "" {
		return false
	}
	if fi, err := os.Lstat(lstatPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return false
	}
	absTarget, err := filepath.Abs(lstatPath)
	if err != nil {
		return false
	}
	candidates := uniquePaths(absTarget)
	for _, c := range candidates {
		if c == "" || filepath.Dir(c) == c {
			return false
		}
	}

	// Refuse deleting os.TempDir() itself (children such as t.TempDir() are permitted).
	for _, tmp := range uniquePaths(os.TempDir()) {
		for _, c := range candidates {
			if c == tmp {
				return false
			}
		}
	}

	var protectedRoots []string
	if paths.HomeDir != "" {
		protectedRoots = append(protectedRoots, uniquePaths(paths.HomeDir)...)
		protectedRoots = append(protectedRoots, uniquePaths(filepath.Join(paths.HomeDir, "workspaces"))...)
	}
	if paths.DataDir != "" {
		protectedRoots = append(protectedRoots, uniquePaths(paths.DataDir)...)
	}
	if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
		protectedRoots = append(protectedRoots, uniquePaths(home)...)
	}
	for _, c := range candidates {
		for _, prot := range protectedRoots {
			if isSameOrAncestor(c, prot) {
				return false
			}
		}
		if paths.DataDir != "" {
			for _, dataRoot := range uniquePaths(paths.DataDir) {
				if isSameOrAncestor(dataRoot, c) {
					return false
				}
			}
		}
	}
	return true
}

func uniquePaths(p string) []string {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return nil
	}
	out := []string{filepath.Clean(abs)}
	if realP, rErr := filepath.EvalSymlinks(abs); rErr == nil {
		realClean := filepath.Clean(realP)
		if realClean != out[0] {
			out = append(out, realClean)
		}
	}
	return out
}

func isSameOrAncestor(ancestor, target string) bool {
	rel, err := filepath.Rel(ancestor, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveScratchPath(scratchDir, rel string, mustExist bool) (cleanedRel, absTarget string, err error) {
	if strings.TrimSpace(rel) == "" || strings.ContainsRune(rel, 0) {
		return "", "", errScratchPathEscape
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", "", errScratchPathEscape
	}
	normSlash := strings.ReplaceAll(rel, "\\", "/")
	for _, seg := range strings.Split(normSlash, "/") {
		if seg == ".." {
			return "", "", errScratchPathEscape
		}
	}
	cleaned := filepath.Clean(filepath.FromSlash(normSlash))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", "", errScratchPathEscape
	}

	absRoot, err := filepath.Abs(scratchDir)
	if err != nil {
		return "", "", err
	}
	absTarget = filepath.Join(absRoot, cleaned)
	relCheck, err := filepath.Rel(absRoot, absTarget)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", errScratchPathEscape
	}

	if _, err := os.Stat(absRoot); err != nil {
		if os.IsNotExist(err) && mustExist {
			return "", "", os.ErrNotExist
		}
		return "", "", err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", "", err
	}

	// Reject any symlink along the path inside scratchDir (both target and intermediate directories).
	cur := absRoot
	parts := strings.Split(cleaned, string(filepath.Separator))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, lErr := os.Lstat(cur)
		if lErr != nil {
			if os.IsNotExist(lErr) && !mustExist {
				break
			}
			return "", "", lErr
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", "", errScratchPathEscape
		}
	}

	if realTarget, eErr := filepath.EvalSymlinks(absTarget); eErr == nil {
		relReal, rErr := filepath.Rel(realRoot, realTarget)
		if rErr != nil || relReal == "." || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
			return "", "", errScratchPathEscape
		}
	} else if mustExist {
		return "", "", eErr
	}

	return cleaned, absTarget, nil
}

func scanWorkspaceStorage(ws config.WorkspaceConfig, sessionCount int) WorkspaceStorageItem {
	item := WorkspaceStorageItem{
		ID:           ws.ID,
		Name:         ws.Name,
		Path:         ws.Path,
		CacheDirs:    []string{},
		SessionCount: sessionCount,
	}
	fi, err := os.Stat(ws.Path)
	if err != nil || !fi.IsDir() {
		return item
	}
	item.Exists = true
	if _, gitErr := os.Stat(filepath.Join(ws.Path, ".git")); gitErr == nil {
		item.IsGitRepo = true
	}

	deadline := time.Now().Add(maxStorageWalkDuration)
	entries := 0
	detectedSet := make(map[string]bool)
	_ = filepath.WalkDir(ws.Path, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		entries++
		if entries > maxStorageWalkEntries || (entries&127 == 0 && time.Now().After(deadline)) {
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path == ws.Path {
				return nil
			}
			rel, _ := filepath.Rel(ws.Path, path)
			inGit := rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator))
			if !inGit {
				if cat, ok := cacheDirNameToCategory[d.Name()]; ok {
					detectedSet[cat] = true
					cSize, cFiles, cMod := dirStatsBounded(path, maxStorageWalkEntries, time.Until(deadline))
					item.CacheBytes += cSize
					item.SizeBytes += cSize
					item.FileCount += cFiles
					if cMod > item.LastModifiedMs {
						item.LastModifiedMs = cMod
					}
					return filepath.SkipDir
				}
			}
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		if info.Size() > 0 {
			item.SizeBytes += info.Size()
		}
		item.FileCount++
		if ms := info.ModTime().UnixMilli(); ms > item.LastModifiedMs {
			item.LastModifiedMs = ms
		}
		return nil
	})

	for cat := range detectedSet {
		item.CacheDirs = append(item.CacheDirs, cat)
	}
	sort.Strings(item.CacheDirs)
	return item
}

func listScratchEntries(scratchDir string) []ScratchFileEntry {
	out := []ScratchFileEntry{}
	fi, err := os.Lstat(scratchDir)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return out
	}
	deadline := time.Now().Add(maxStorageWalkDuration)
	_ = filepath.WalkDir(scratchDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || path == scratchDir {
			return nil
		}
		if len(out) >= maxScratchListEntries || time.Now().After(deadline) {
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(scratchDir, path)
		if rErr != nil || rel == "." {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		var sz int64
		if d.IsDir() {
			sz, _, _ = dirStatsBounded(path, 10000, time.Until(deadline))
		} else {
			sz = info.Size()
		}
		out = append(out, ScratchFileEntry{
			Name:       d.Name(),
			RelPath:    filepath.ToSlash(rel),
			SizeBytes:  sz,
			IsDir:      d.IsDir(),
			ModifiedMs: info.ModTime().UnixMilli(),
		})
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].RelPath < out[j].RelPath
	})
	return out
}

func dirStatsBounded(root string, maxEntries int, maxDuration time.Duration) (sizeBytes int64, fileCount int, lastModMs int64) {
	if root == "" || maxDuration <= 0 {
		return 0, 0, 0
	}
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return 0, 0, 0
	}
	deadline := time.Now().Add(maxDuration)
	entries := 0
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		entries++
		if entries > maxEntries || (entries&127 == 0 && time.Now().After(deadline)) {
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		if info.Size() > 0 {
			sizeBytes += info.Size()
		}
		fileCount++
		if ms := info.ModTime().UnixMilli(); ms > lastModMs {
			lastModMs = ms
		}
		return nil
	})
	return sizeBytes, fileCount, lastModMs
}

func clearDirContents(dir string) (freedBytes int64, removedCount int) {
	if dir == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		fi, lErr := os.Lstat(full)
		if lErr != nil {
			continue
		}
		var sz int64
		if fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
			sz, _, _ = dirStatsBounded(full, maxStorageWalkEntries, maxStorageWalkDuration)
		} else if fi.Mode()&os.ModeSymlink == 0 {
			sz = fi.Size()
		}
		if rmErr := os.RemoveAll(full); rmErr == nil {
			freedBytes += sz
			removedCount++
		}
	}
	return freedBytes, removedCount
}
