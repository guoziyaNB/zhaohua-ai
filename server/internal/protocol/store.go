package protocol

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const (
	// BlobOffloadThresholdBytes offloads event payloads larger than 256 KiB into $MEWHUB_HOME/blobs/.
	BlobOffloadThresholdBytes = 256 * 1024
	DefaultBlobCacheLimit     = 256 * 1024 * 1024
	blobPreviewBytes          = 4096
)

var (
	ErrSessionNotFound   = errors.New("session not found")
	ErrApprovalNotFound  = errors.New("approval not found")
	ErrQueueItemNotFound = errors.New("queued message not found")
	ErrInvalidBlobRef    = errors.New("invalid blob reference")
)

// Store wraps pure-Go modernc.org/sqlite WAL storage plus LRU blob offloading.
type Store struct {
	db             *sql.DB
	dbPath         string
	nodeID         string
	blobsDir       string
	maxBlobBytes   int64
	seqMu          sync.Mutex
	blobMu         sync.Mutex
	inflightBlobs  map[string]int
	dedupRetention time.Duration
}

// SessionStorageStat summarizes event row count and approximate byte footprint for one session.
type SessionStorageStat struct {
	SessionID   string `json:"session_id"`
	EventCount  int64  `json:"event_count"`
	ApproxBytes int64  `json:"approx_bytes"`
}

// StoreOptions configures a protocol SQLite Store.
type StoreOptions struct {
	DBPath         string
	NodeID         string
	BlobsDir       string
	MaxBlobBytes   int64
	DedupRetention time.Duration
}

// OpenStore opens or creates the SQLite WAL authoritative ledger.
func OpenStore(opts StoreOptions) (*Store, error) {
	if opts.DBPath == "" {
		return nil, errors.New("db path is required")
	}
	if err := os.MkdirAll(filepath.Dir(opts.DBPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	if opts.BlobsDir != "" {
		if err := os.MkdirAll(opts.BlobsDir, 0o755); err != nil {
			return nil, fmt.Errorf("create blobs dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single writer pool prevents SQLITE_BUSY under concurrent goroutines while WAL allows parallel reads.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", pragma, err)
		}
	}

	if err := migrateSchema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate protocol schema: %w", err)
	}

	maxBlob := opts.MaxBlobBytes
	if maxBlob <= 0 {
		maxBlob = DefaultBlobCacheLimit
	}
	dedupTTL := opts.DedupRetention
	if dedupTTL <= 0 {
		dedupTTL = 24 * time.Hour
	}

	return &Store{
		db:             db,
		dbPath:         opts.DBPath,
		nodeID:         opts.NodeID,
		blobsDir:       opts.BlobsDir,
		maxBlobBytes:   maxBlob,
		inflightBlobs:  make(map[string]int),
		dedupRetention: dedupTTL,
	}, nil
}

func migrateSchema(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			session_id TEXT PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			engine_id TEXT NOT NULL DEFAULT 'codex-appserver',
			thread_id TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'idle',
			model_ref TEXT NOT NULL DEFAULT '',
			approval_policy TEXT NOT NULL DEFAULT 'ask',
			worktree_path TEXT NOT NULL DEFAULT '',
			last_seq INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			archived INTEGER NOT NULL DEFAULT 0,
			meta_json TEXT NOT NULL DEFAULT '{}'
		);`,
		`CREATE TABLE IF NOT EXISTS events (
			session_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			event_id TEXT NOT NULL UNIQUE,
			turn_id TEXT NOT NULL DEFAULT '',
			item_id TEXT NOT NULL DEFAULT '',
			ts_ms INTEGER NOT NULL,
			type TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (session_id, seq)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_events_session_ts ON events(session_id, ts_ms);`,
		`CREATE TABLE IF NOT EXISTS pending_approvals (
			approval_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			turn_id TEXT NOT NULL DEFAULT '',
			rpc_id TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL,
			risk_level TEXT NOT NULL,
			risk_reasons_json TEXT NOT NULL DEFAULT '[]',
			command TEXT NOT NULL DEFAULT '',
			diff_preview TEXT NOT NULL DEFAULT '',
			blast_radius_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL DEFAULT 'pending',
			decision TEXT NOT NULL DEFAULT '',
			resolved_by TEXT NOT NULL DEFAULT '',
			expires_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			resolved_at INTEGER NOT NULL DEFAULT 0,
			meta_json TEXT NOT NULL DEFAULT '{}'
		);`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_session_status ON pending_approvals(session_id, status);`,
		`CREATE TABLE IF NOT EXISTS client_dedup (
			client_msg_id TEXT PRIMARY KEY,
			response_json TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_dedup_created ON client_dedup(created_at);`,
		`CREATE TABLE IF NOT EXISTS session_queue (
			queue_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			client_msg_id TEXT NOT NULL DEFAULT '',
			prompt TEXT NOT NULL,
			images_json TEXT NOT NULL DEFAULT '[]',
			model_ref TEXT NOT NULL DEFAULT '',
			reasoning_effort TEXT NOT NULL DEFAULT '',
			execution_tier TEXT NOT NULL DEFAULT '',
			approval_policy TEXT NOT NULL DEFAULT '',
			position INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_session_queue_order ON session_queue(session_id, position ASC, created_at ASC);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_session_queue_dedup ON session_queue(session_id, client_msg_id) WHERE client_msg_id != '';`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}

	alterStmts := []string{
		`ALTER TABLE sessions ADD COLUMN workspace_name TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE sessions ADD COLUMN workspace_path TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE sessions ADD COLUMN git_branch TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE sessions ADD COLUMN reasoning_effort TEXT NOT NULL DEFAULT 'medium';`,
		`ALTER TABLE sessions ADD COLUMN execution_tier TEXT NOT NULL DEFAULT 'standard';`,
		`ALTER TABLE sessions ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN total_input_tokens INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN total_output_tokens INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN estimated_usd REAL NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN last_preview TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE sessions ADD COLUMN active_agent_count INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN files_changed INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN additions INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN deletions INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN last_completed_seq INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN last_completed_at INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN last_read_seq INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE sessions ADD COLUMN last_read_at INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE pending_approvals ADD COLUMN meta_json TEXT NOT NULL DEFAULT '{}';`,
	}
	for _, stmt := range alterStmts {
		if _, err := db.Exec(stmt); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue
			}
			return err
		}
	}
	return nil
}

// SessionUpdate specifies optional fields to update on a session row.
type SessionUpdate struct {
	Title           *string
	ModelRef        *string
	ApprovalPolicy  *string
	ReasoningEffort *string
	ExecutionTier   *string
	Pinned          *bool
	Archived        *bool
	WorkspaceID     *string
	WorkspaceName   *string
	WorkspacePath   *string
	GitBranch       *string
	MetaJSON        *string
}

const sessionSelectColumns = `session_id, workspace_id, workspace_name, workspace_path, git_branch, title, engine_id, thread_id, state, model_ref, approval_policy, reasoning_effort, execution_tier, pinned, worktree_path, last_seq, total_input_tokens, total_output_tokens, estimated_usd, last_preview, active_agent_count, files_changed, additions, deletions, created_at, updated_at, archived, last_completed_seq, last_completed_at, last_read_seq, last_read_at, (SELECT COUNT(*) FROM session_queue q WHERE q.session_id = sessions.session_id), EXISTS (SELECT 1 FROM events e WHERE e.session_id = sessions.session_id AND (e.turn_id != '' OR e.type IN ('turn.started','message.delta','message.completed','turn.completed','turn.failed','turn.interrupted','tool.started','tool.completed','terminal.output','terminal.chunk'))), meta_json`

func computeHasUnreadCompletion(sess *Session) bool {
	return sess.LastCompletedSeq > 0 &&
		sess.LastCompletedSeq > sess.LastReadSeq &&
		sess.State != SessionStateRunning &&
		sess.State != SessionStateWaitingApproval &&
		sess.State != SessionStateDraining
}

func computeHasHistory(sess *Session, hasTurnEvent bool) bool {
	return hasTurnEvent ||
		strings.TrimSpace(sess.LastPreview) != "" ||
		sess.LastCompletedSeq > 0 ||
		sess.TotalInputTokens > 0 ||
		sess.TotalOutputTokens > 0 ||
		sess.FilesChanged > 0 ||
		sess.Additions > 0 ||
		sess.Deletions > 0 ||
		sess.QueuedCount > 0 ||
		sess.ActiveAgentCount > 0 ||
		sess.State == SessionStateRunning ||
		sess.State == SessionStateWaitingApproval
}

func extractTitleSource(metaJSON string) string {
	metaJSON = strings.TrimSpace(metaJSON)
	if metaJSON == "" || metaJSON == "{}" {
		return ""
	}
	var meta struct {
		TitleSource string `json:"title_source"`
	}
	if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
		return ""
	}
	return strings.TrimSpace(meta.TitleSource)
}

func extractForkFromThreadID(metaJSON string) string {
	metaJSON = strings.TrimSpace(metaJSON)
	if metaJSON == "" || metaJSON == "{}" {
		return ""
	}
	var meta struct {
		ForkFromThreadID string `json:"fork_from_thread_id"`
	}
	if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
		return ""
	}
	return strings.TrimSpace(meta.ForkFromThreadID)
}

// IsPlaceholderSessionTitle reports whether title is empty or a default placeholder title.
func IsPlaceholderSessionTitle(title string) bool {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" || trimmed == "Scratch session" || strings.HasPrefix(trimmed, "Work session in ") {
		return true
	}
	switch trimmed {
	case "新对话", "New conversation", "新工作任务", "New work task":
		return true
	default:
		return false
	}
}

func scanSession(scanner interface{ Scan(dest ...any) error }) (Session, error) {
	var sess Session
	var pinned, archived, hasTurnEvent int
	err := scanner.Scan(
		&sess.SessionID, &sess.WorkspaceID, &sess.WorkspaceName, &sess.WorkspacePath, &sess.GitBranch,
		&sess.Title, &sess.EngineID, &sess.ThreadID, &sess.State, &sess.ModelRef, &sess.ApprovalPolicy,
		&sess.ReasoningEffort, &sess.ExecutionTier, &pinned, &sess.WorktreePath, &sess.LastSeq,
		&sess.TotalInputTokens, &sess.TotalOutputTokens, &sess.EstimatedUSD, &sess.LastPreview,
		&sess.ActiveAgentCount, &sess.FilesChanged, &sess.Additions, &sess.Deletions,
		&sess.CreatedAt, &sess.UpdatedAt, &archived,
		&sess.LastCompletedSeq, &sess.LastCompletedAt, &sess.LastReadSeq, &sess.LastReadAt,
		&sess.QueuedCount, &hasTurnEvent, &sess.MetaJSON,
	)
	sess.Pinned = pinned != 0
	sess.Archived = archived != 0
	sess.HasUnreadCompletion = computeHasUnreadCompletion(&sess)
	sess.HasHistory = computeHasHistory(&sess, hasTurnEvent != 0)
	sess.TitleSource = extractTitleSource(sess.MetaJSON)
	return sess, err
}

// DB exposes the underlying *sql.DB (so internal/auth can share the same WAL SQLite file).
func (s *Store) DB() *sql.DB { return s.db }

// Close closes the SQLite connection.
func (s *Store) Close() error { return s.db.Close() }

// BackupTo executes SQLite VACUUM INTO for hot atomic snapshots prior to upgrades.
func (s *Store) BackupTo(destPath string) error {
	_ = os.Remove(destPath)
	_, err := s.db.Exec(`VACUUM INTO ?`, destPath)
	return err
}

// CreateSession inserts a new session row.
func (s *Store) CreateSession(sess Session) (*Session, error) {
	now := time.Now().UnixMilli()
	if sess.SessionID == "" {
		sess.SessionID = "ses_" + newEventUUID()
	}
	if sess.State == "" {
		sess.State = SessionStateIdle
	}
	if sess.ApprovalPolicy == "" {
		sess.ApprovalPolicy = "ask"
	}
	if sess.EngineID == "" {
		sess.EngineID = "codex-appserver"
	}
	if sess.ReasoningEffort == "" {
		sess.ReasoningEffort = "high"
	}
	if sess.ExecutionTier == "" {
		sess.ExecutionTier = "standard"
	}
	if sess.MetaJSON == "" {
		sess.MetaJSON = "{}"
	}
	if sess.CreatedAt == 0 {
		sess.CreatedAt = now
	}
	sess.UpdatedAt = now
	sess.HasUnreadCompletion = computeHasUnreadCompletion(&sess)
	sess.HasHistory = computeHasHistory(&sess, false)
	sess.TitleSource = extractTitleSource(sess.MetaJSON)

	_, err := s.db.Exec(`
		INSERT INTO sessions (session_id, workspace_id, workspace_name, workspace_path, git_branch, title, engine_id, thread_id, state, model_ref, approval_policy, reasoning_effort, execution_tier, pinned, worktree_path, last_seq, total_input_tokens, total_output_tokens, estimated_usd, last_preview, active_agent_count, files_changed, additions, deletions, created_at, updated_at, archived, last_completed_seq, last_completed_at, last_read_seq, last_read_at, meta_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.SessionID, sess.WorkspaceID, sess.WorkspaceName, sess.WorkspacePath, sess.GitBranch,
		sess.Title, sess.EngineID, sess.ThreadID, sess.State, sess.ModelRef, sess.ApprovalPolicy,
		sess.ReasoningEffort, sess.ExecutionTier, boolToInt(sess.Pinned), sess.WorktreePath, sess.LastSeq,
		sess.TotalInputTokens, sess.TotalOutputTokens, sess.EstimatedUSD, sess.LastPreview,
		sess.ActiveAgentCount, sess.FilesChanged, sess.Additions, sess.Deletions,
		sess.CreatedAt, sess.UpdatedAt, boolToInt(sess.Archived),
		sess.LastCompletedSeq, sess.LastCompletedAt, sess.LastReadSeq, sess.LastReadAt,
		sess.MetaJSON,
	)
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

// GetSession retrieves a session by ID.
func (s *Store) GetSession(sessionID string) (*Session, error) {
	sess, err := scanSession(s.db.QueryRow(`SELECT `+sessionSelectColumns+` FROM sessions WHERE session_id = ?`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

// ListSessions returns sessions ordered by pinned descending then updated_at descending.
func (s *Store) ListSessions(includeArchived bool) ([]Session, error) {
	q := `SELECT ` + sessionSelectColumns + ` FROM sessions`
	if !includeArchived {
		q += ` WHERE archived = 0`
	}
	q += ` ORDER BY pinned DESC, updated_at DESC`

	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// UpdateSessionState updates the state (and optionally thread_id) of a session.
func (s *Store) UpdateSessionState(sessionID, state, threadID string) error {
	now := time.Now().UnixMilli()
	if threadID != "" {
		_, err := s.db.Exec(`UPDATE sessions SET state = ?, thread_id = ?, updated_at = ? WHERE session_id = ?`, state, threadID, now, sessionID)
		return err
	}
	_, err := s.db.Exec(`UPDATE sessions SET state = ?, updated_at = ? WHERE session_id = ?`, state, now, sessionID)
	return err
}

// UpdateSessionMetadata updates non-nil metadata fields and updated_at, returning the updated Session.
func (s *Store) UpdateSessionMetadata(sessionID string, title, modelRef, approvalPolicy *string) (*Session, error) {
	return s.UpdateSessionFields(sessionID, SessionUpdate{
		Title:          title,
		ModelRef:       modelRef,
		ApprovalPolicy: approvalPolicy,
	})
}

// UpdateSessionFields updates any non-nil session metadata fields and returns the updated Session.
func (s *Store) UpdateSessionFields(sessionID string, opts SessionUpdate) (*Session, error) {
	now := time.Now().UnixMilli()
	setClauses := []string{"updated_at = ?"}
	args := []any{now}
	if opts.Title != nil {
		setClauses = append(setClauses, "title = ?")
		args = append(args, *opts.Title)
	}
	if opts.ModelRef != nil {
		setClauses = append(setClauses, "model_ref = ?")
		args = append(args, *opts.ModelRef)
	}
	if opts.ApprovalPolicy != nil {
		setClauses = append(setClauses, "approval_policy = ?")
		args = append(args, *opts.ApprovalPolicy)
	}
	if opts.ReasoningEffort != nil {
		setClauses = append(setClauses, "reasoning_effort = ?")
		args = append(args, *opts.ReasoningEffort)
	}
	if opts.ExecutionTier != nil {
		setClauses = append(setClauses, "execution_tier = ?")
		args = append(args, *opts.ExecutionTier)
	}
	if opts.Pinned != nil {
		setClauses = append(setClauses, "pinned = ?")
		args = append(args, boolToInt(*opts.Pinned))
	}
	if opts.Archived != nil {
		setClauses = append(setClauses, "archived = ?")
		args = append(args, boolToInt(*opts.Archived))
		if *opts.Archived {
			setClauses = append(setClauses, "state = ?")
			args = append(args, SessionStateArchived)
		} else {
			setClauses = append(setClauses, "state = CASE WHEN state = ? THEN ? ELSE state END")
			args = append(args, SessionStateArchived, SessionStateIdle)
		}
	}
	if opts.WorkspaceID != nil {
		setClauses = append(setClauses, "workspace_id = ?")
		args = append(args, *opts.WorkspaceID)
	}
	if opts.WorkspaceName != nil {
		setClauses = append(setClauses, "workspace_name = ?")
		args = append(args, *opts.WorkspaceName)
	}
	if opts.WorkspacePath != nil {
		setClauses = append(setClauses, "workspace_path = ?")
		args = append(args, *opts.WorkspacePath)
	}
	if opts.GitBranch != nil {
		setClauses = append(setClauses, "git_branch = ?")
		args = append(args, *opts.GitBranch)
	}
	if opts.MetaJSON != nil {
		setClauses = append(setClauses, "meta_json = ?")
		args = append(args, *opts.MetaJSON)
	}
	args = append(args, sessionID)

	query := "UPDATE sessions SET " + strings.Join(setClauses, ", ") + " WHERE session_id = ?"
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrSessionNotFound
	}
	return s.GetSession(sessionID)
}

// UpdateWorkspaceSessions updates cached workspace_name and workspace_path for all sessions belonging to workspaceID.
func (s *Store) UpdateWorkspaceSessions(workspaceID, newName, newPath string) error {
	if workspaceID == "" {
		return nil
	}
	_, err := s.db.Exec(
		`UPDATE sessions SET workspace_name = ?, workspace_path = ? WHERE workspace_id = ?`,
		newName, newPath, workspaceID,
	)
	return err
}

// UpdateWorkspaceSessionsMatching updates workspace_id, workspace_name, and workspace_path
// for all sessions matching workspaceID or a non-empty oldPath so edits never strand orphan rows.
func (s *Store) UpdateWorkspaceSessionsMatching(workspaceID, oldPath, newName, newPath string) error {
	oldPath = strings.TrimSpace(oldPath)
	if workspaceID == "" && oldPath == "" {
		return nil
	}
	_, err := s.db.Exec(
		`UPDATE sessions SET workspace_id = ?, workspace_name = ?, workspace_path = ? WHERE (? != '' AND workspace_id = ?) OR (? != '' AND workspace_path = ?)`,
		workspaceID, newName, newPath, workspaceID, workspaceID, oldPath, oldPath,
	)
	return err
}

// UpdateWorkspaceSessionsGitBranch updates git_branch on non-worktree sessions matching
// workspaceID or non-empty workspacePath when their branch differs, returning updated session IDs.
func (s *Store) UpdateWorkspaceSessionsGitBranch(workspaceID, workspacePath, branch string) ([]string, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	workspacePath = strings.TrimSpace(workspacePath)
	if workspaceID == "" && workspacePath == "" {
		return []string{}, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		`SELECT session_id FROM sessions
		 WHERE worktree_path = ''
		   AND ((? != '' AND workspace_id = ?) OR (? != '' AND workspace_path = ?))
		   AND git_branch != ?`,
		workspaceID, workspaceID, workspacePath, workspacePath, branch,
	)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, sid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(ids) == 0 {
		_ = tx.Commit()
		return ids, nil
	}

	if _, err := tx.Exec(
		`UPDATE sessions SET git_branch = ?
		 WHERE worktree_path = ''
		   AND ((? != '' AND workspace_id = ?) OR (? != '' AND workspace_path = ?))
		   AND git_branch != ?`,
		branch, workspaceID, workspaceID, workspacePath, workspacePath, branch,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// AdoptWorkspaceSessions reassigns all sessions matching oldKey (by workspace_id or workspace_path)
// to the target workspace and returns the number of updated rows.
func (s *Store) AdoptWorkspaceSessions(oldKey, newWorkspaceID, newName, newPath string) (int, error) {
	oldKey = strings.TrimSpace(oldKey)
	if oldKey == "" {
		return 0, nil
	}
	res, err := s.db.Exec(
		`UPDATE sessions SET workspace_id = ?, workspace_name = ?, workspace_path = ? WHERE workspace_id = ? OR workspace_path = ?`,
		newWorkspaceID, newName, newPath, oldKey, oldKey,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// NormalizeScratchSessions clears workspace_name and workspace_path on _none sessions and any
// session whose workspace_path points to one of scratchDirs (ignoring trailing slashes),
// preventing scratch paths from appearing as folders.
func (s *Store) NormalizeScratchSessions(scratchDirs []string) (int, error) {
	cleaned := make([]string, 0, len(scratchDirs))
	for _, raw := range scratchDirs {
		d := strings.TrimSpace(raw)
		if d == "" {
			continue
		}
		trimmed := strings.TrimRight(d, `/\`)
		if trimmed == "" {
			continue
		}
		cleaned = append(cleaned, trimmed)
	}
	dirs := dedupeNonEmptyStrings(cleaned)
	var (
		res sql.Result
		err error
	)
	if len(dirs) == 0 {
		res, err = s.db.Exec(
			`UPDATE sessions
			 SET workspace_id = '_none', workspace_name = '', workspace_path = ''
			 WHERE workspace_id = '_none'
			   AND (workspace_name != '' OR workspace_path != '')`,
		)
	} else {
		ph := make([]string, len(dirs))
		args := make([]any, len(dirs))
		for i, d := range dirs {
			ph[i] = "?"
			args[i] = d
		}
		res, err = s.db.Exec(
			`UPDATE sessions
			 SET workspace_id = '_none', workspace_name = '', workspace_path = ''
			 WHERE (workspace_id = '_none' OR RTRIM(workspace_path, '/\') IN (`+strings.Join(ph, ",")+`))
			   AND (workspace_id != '_none' OR workspace_name != '' OR workspace_path != '')`,
			args...,
		)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// AddSessionUsage increments cumulative token and cost totals on a session row.
func (s *Store) AddSessionUsage(sessionID string, inputTokens, outputTokens int64, estimatedUSD float64) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(`
		UPDATE sessions
		SET total_input_tokens = total_input_tokens + ?,
		    total_output_tokens = total_output_tokens + ?,
		    estimated_usd = estimated_usd + ?,
		    updated_at = ?
		WHERE session_id = ?`,
		inputTokens, outputTokens, estimatedUSD, now, sessionID,
	)
	return err
}

// UpdateSessionDiffStats updates cached diff counts and optional git branch on a session row.
func (s *Store) UpdateSessionDiffStats(sessionID string, filesChanged, additions, deletions int, gitBranch string) error {
	now := time.Now().UnixMilli()
	if gitBranch != "" {
		_, err := s.db.Exec(`
			UPDATE sessions
			SET files_changed = ?, additions = ?, deletions = ?, git_branch = ?, updated_at = ?
			WHERE session_id = ?`,
			filesChanged, additions, deletions, gitBranch, now, sessionID,
		)
		return err
	}
	_, err := s.db.Exec(`
		UPDATE sessions
		SET files_changed = ?, additions = ?, deletions = ?, updated_at = ?
		WHERE session_id = ?`,
		filesChanged, additions, deletions, now, sessionID,
	)
	return err
}

// UpdateSessionActiveAgents persists the current active sub-agent count for a session.
func (s *Store) UpdateSessionActiveAgents(sessionID string, count int) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(`UPDATE sessions SET active_agent_count = ?, updated_at = ? WHERE session_id = ?`, count, now, sessionID)
	return err
}

// UpdateSessionLastPreview persists a short preview snippet for the session list.
func (s *Store) UpdateSessionLastPreview(sessionID, preview string) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(`UPDATE sessions SET last_preview = ?, updated_at = ? WHERE session_id = ?`, preview, now, sessionID)
	return err
}

// MarkSessionCompleted monotonically advances last_completed_seq (falling back to last_seq when seq <= 0)
// and updates last_completed_at.
func (s *Store) MarkSessionCompleted(sessionID string, seq int64) (*Session, error) {
	now := time.Now().UnixMilli()
	var res sql.Result
	var err error
	if seq <= 0 {
		res, err = s.db.Exec(`
			UPDATE sessions
			SET last_completed_seq = MAX(last_completed_seq, last_seq),
			    last_completed_at = ?,
			    updated_at = ?
			WHERE session_id = ?`, now, now, sessionID)
	} else {
		res, err = s.db.Exec(`
			UPDATE sessions
			SET last_completed_seq = MAX(last_completed_seq, ?),
			    last_completed_at = ?,
			    updated_at = ?
			WHERE session_id = ?`, seq, now, now, sessionID)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrSessionNotFound
	}
	return s.GetSession(sessionID)
}

// MarkSessionRead monotonically advances last_read_seq (using MAX(last_seq, last_completed_seq) when seq <= 0)
// and last_read_at so older clients never overwrite a newer read cursor.
func (s *Store) MarkSessionRead(sessionID string, seq int64) (*Session, error) {
	now := time.Now().UnixMilli()
	var res sql.Result
	var err error
	if seq <= 0 {
		res, err = s.db.Exec(`
			UPDATE sessions
			SET last_read_seq = MAX(last_read_seq, MAX(last_seq, last_completed_seq)),
			    last_read_at = MAX(last_read_at, ?),
			    updated_at = ?
			WHERE session_id = ?`, now, now, sessionID)
	} else {
		res, err = s.db.Exec(`
			UPDATE sessions
			SET last_read_seq = MAX(last_read_seq, ?),
			    last_read_at = MAX(last_read_at, ?),
			    updated_at = ?
			WHERE session_id = ?`, seq, now, now, sessionID)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrSessionNotFound
	}
	return s.GetSession(sessionID)
}

// ListSessionIDsByWorkspace returns all session IDs (including archived) belonging to workspaceID or non-empty workspacePath.
func (s *Store) ListSessionIDsByWorkspace(workspaceID, workspacePath string) ([]string, error) {
	rows, err := s.db.Query(
		`SELECT session_id FROM sessions WHERE workspace_id = ? OR (? != '' AND workspace_path = ?)`,
		workspaceID, workspacePath, workspacePath,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := []string{}
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		ids = append(ids, sid)
	}
	return ids, rows.Err()
}

// ListEventsByTypePrefixes returns events for sessionID whose type starts with any prefix in prefixes, ordered ascending by seq.
func (s *Store) ListEventsByTypePrefixes(sessionID string, prefixes []string) ([]EventEnvelope, error) {
	if len(prefixes) == 0 {
		return []EventEnvelope{}, nil
	}
	clauses := make([]string, 0, len(prefixes))
	args := make([]any, 0, len(prefixes)+1)
	args = append(args, sessionID)
	for _, p := range prefixes {
		clauses = append(clauses, "type LIKE ?")
		args = append(args, p+"%")
	}
	query := `SELECT session_id, seq, event_id, turn_id, item_id, ts_ms, type, payload_json
		FROM events
		WHERE session_id = ? AND (` + strings.Join(clauses, " OR ") + `)
		ORDER BY seq ASC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []EventEnvelope{}
	for rows.Next() {
		var env EventEnvelope
		var payloadStr string
		if err := rows.Scan(&env.SessionID, &env.Seq, &env.EventID, &env.TurnID, &env.ItemID, &env.TSMs, &env.Type, &payloadStr); err != nil {
			return nil, err
		}
		env.Proto = ProtocolVersion
		env.NodeID = s.nodeID
		env.Payload = json.RawMessage(payloadStr)
		out = append(out, env)
	}
	return out, rows.Err()
}

// ArchiveSession marks a session archived.
func (s *Store) ArchiveSession(sessionID string) error {
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(`UPDATE sessions SET archived = 1, state = ?, updated_at = ? WHERE session_id = ?`, SessionStateArchived, now, sessionID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrSessionNotFound
	}
	return nil
}

// AppendEvent persists an event with strictly monotonic per-session seq, offloading >256KB payloads to blobs/.
func (s *Store) AppendEvent(sessionID, turnID, itemID, eventType string, payload any) (EventEnvelope, error) {
	var rawPayload []byte
	var err error
	switch v := payload.(type) {
	case nil:
		rawPayload = []byte("{}")
	case json.RawMessage:
		rawPayload = v
	case []byte:
		rawPayload = v
	default:
		rawPayload, err = json.Marshal(v)
		if err != nil {
			return EventEnvelope{}, fmt.Errorf("marshal event payload: %w", err)
		}
	}
	if len(rawPayload) == 0 {
		rawPayload = []byte("{}")
	}

	if len(rawPayload) > BlobOffloadThresholdBytes && s.blobsDir != "" {
		offloaded, hash, err := s.offloadBlob(rawPayload)
		if err != nil {
			return EventEnvelope{}, fmt.Errorf("offload large payload blob: %w", err)
		}
		defer s.releaseInflightBlob(hash)
		rawPayload = offloaded
	}

	s.seqMu.Lock()
	defer s.seqMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return EventEnvelope{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var maxSeq sql.NullInt64
	if err := tx.QueryRow(`SELECT MAX(seq) FROM events WHERE session_id = ?`, sessionID).Scan(&maxSeq); err != nil {
		return EventEnvelope{}, err
	}
	nextSeq := int64(1)
	if maxSeq.Valid {
		nextSeq = maxSeq.Int64 + 1
	}

	nowMs := time.Now().UnixMilli()
	env := EventEnvelope{
		Proto:     ProtocolVersion,
		EventID:   "evt_" + newEventUUID(),
		NodeID:    s.nodeID,
		SessionID: sessionID,
		TurnID:    turnID,
		ItemID:    itemID,
		Seq:       nextSeq,
		TSMs:      nowMs,
		Type:      eventType,
		Payload:   json.RawMessage(rawPayload),
	}

	if _, err := tx.Exec(`
		INSERT INTO events (session_id, seq, event_id, turn_id, item_id, ts_ms, type, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		env.SessionID, env.Seq, env.EventID, env.TurnID, env.ItemID, env.TSMs, env.Type, string(env.Payload),
	); err != nil {
		return EventEnvelope{}, err
	}

	_, _ = tx.Exec(`UPDATE sessions SET last_seq = ?, updated_at = ? WHERE session_id = ?`, env.Seq, nowMs, sessionID)

	if err := tx.Commit(); err != nil {
		return EventEnvelope{}, err
	}
	return env, nil
}

// EventBounds returns (minSeq, maxSeq, count) currently stored for sessionID.
func (s *Store) EventBounds(sessionID string) (minSeq, maxSeq, count int64, err error) {
	var minN, maxN sql.NullInt64
	err = s.db.QueryRow(`SELECT MIN(seq), MAX(seq), COUNT(*) FROM events WHERE session_id = ?`, sessionID).Scan(&minN, &maxN, &count)
	if err != nil {
		return 0, 0, 0, err
	}
	if minN.Valid {
		minSeq = minN.Int64
	}
	if maxN.Valid {
		maxSeq = maxN.Int64
	}
	return minSeq, maxSeq, count, nil
}

// ListEventsAfter returns events with seq > afterSeq in strictly ascending seq order.
func (s *Store) ListEventsAfter(sessionID string, afterSeq int64, limit int) ([]EventEnvelope, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.db.Query(`
		SELECT session_id, seq, event_id, turn_id, item_id, ts_ms, type, payload_json
		FROM events
		WHERE session_id = ? AND seq > ?
		ORDER BY seq ASC
		LIMIT ?`, sessionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []EventEnvelope{}
	for rows.Next() {
		var env EventEnvelope
		var payloadStr string
		if err := rows.Scan(&env.SessionID, &env.Seq, &env.EventID, &env.TurnID, &env.ItemID, &env.TSMs, &env.Type, &payloadStr); err != nil {
			return nil, err
		}
		env.Proto = ProtocolVersion
		env.NodeID = s.nodeID
		env.Payload = json.RawMessage(payloadStr)
		out = append(out, env)
	}
	return out, rows.Err()
}

// ListRecentEvents returns up to limit most recent events for snapshot building, ordered ascending by seq.
func (s *Store) ListRecentEvents(sessionID string, limit int) ([]EventEnvelope, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`
		SELECT session_id, seq, event_id, turn_id, item_id, ts_ms, type, payload_json
		FROM (
			SELECT session_id, seq, event_id, turn_id, item_id, ts_ms, type, payload_json
			FROM events WHERE session_id = ? ORDER BY seq DESC LIMIT ?
		) ORDER BY seq ASC`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []EventEnvelope{}
	for rows.Next() {
		var env EventEnvelope
		var payloadStr string
		if err := rows.Scan(&env.SessionID, &env.Seq, &env.EventID, &env.TurnID, &env.ItemID, &env.TSMs, &env.Type, &payloadStr); err != nil {
			return nil, err
		}
		env.Proto = ProtocolVersion
		env.NodeID = s.nodeID
		env.Payload = json.RawMessage(payloadStr)
		out = append(out, env)
	}
	return out, rows.Err()
}

type approvalMeta struct {
	Title            string           `json:"title,omitempty"`
	CallID           string           `json:"call_id,omitempty"`
	MCPArgs          any              `json:"mcp_args,omitempty"`
	Rationale        string           `json:"rationale,omitempty"`
	AllowedDecisions []string         `json:"allowed_decisions,omitempty"`
	Questions        []map[string]any `json:"questions,omitempty"`
}

// SavePendingApproval persists an approval request.
func (s *Store) SavePendingApproval(a PendingApproval) error {
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().UnixMilli()
	}
	if a.Status == "" {
		a.Status = "pending"
	}
	reasonsJSON, _ := json.Marshal(a.RiskReasons)
	brJSON, _ := json.Marshal(a.BlastRadius)
	metaJSON, _ := json.Marshal(approvalMeta{
		Title:            a.Title,
		CallID:           a.CallID,
		MCPArgs:          a.MCPArgs,
		Rationale:        a.Rationale,
		AllowedDecisions: a.AllowedDecisions,
		Questions:        a.Questions,
	})
	_, err := s.db.Exec(`
		INSERT INTO pending_approvals (approval_id, session_id, turn_id, rpc_id, kind, risk_level, risk_reasons_json, command, diff_preview, blast_radius_json, status, decision, resolved_by, expires_at, created_at, resolved_at, meta_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(approval_id) DO UPDATE SET
			status = excluded.status,
			decision = excluded.decision,
			resolved_by = excluded.resolved_by,
			resolved_at = excluded.resolved_at,
			meta_json = excluded.meta_json`,
		a.ApprovalID, a.SessionID, a.TurnID, a.RPCID, a.Kind, a.RiskLevel,
		string(reasonsJSON), a.Command, a.DiffPreview, string(brJSON),
		a.Status, a.Decision, a.ResolvedBy, a.ExpiresAt, a.CreatedAt, a.ResolvedAt, string(metaJSON),
	)
	return err
}

// ResolveApproval marks a pending approval resolved/expired/aborted.
func (s *Store) ResolveApproval(approvalID, status, decision, resolvedBy string) error {
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(`
		UPDATE pending_approvals
		SET status = ?, decision = ?, resolved_by = ?, resolved_at = ?
		WHERE approval_id = ?`, status, decision, resolvedBy, now, approvalID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrApprovalNotFound
	}
	return nil
}

// ListPendingApprovals returns all still-pending approvals (optionally filtered by sessionID).
func (s *Store) ListPendingApprovals(sessionID string) ([]PendingApproval, error) {
	var rows *sql.Rows
	var err error
	if sessionID != "" {
		rows, err = s.db.Query(`
			SELECT approval_id, session_id, turn_id, rpc_id, kind, risk_level, risk_reasons_json, command, diff_preview, blast_radius_json, status, decision, resolved_by, expires_at, created_at, resolved_at, meta_json
			FROM pending_approvals WHERE session_id = ? AND status = 'pending' ORDER BY created_at ASC`, sessionID)
	} else {
		rows, err = s.db.Query(`
			SELECT approval_id, session_id, turn_id, rpc_id, kind, risk_level, risk_reasons_json, command, diff_preview, blast_radius_json, status, decision, resolved_by, expires_at, created_at, resolved_at, meta_json
			FROM pending_approvals WHERE status = 'pending' ORDER BY created_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingApproval{}
	for rows.Next() {
		var a PendingApproval
		var reasonsStr, brStr, metaStr string
		if err := rows.Scan(&a.ApprovalID, &a.SessionID, &a.TurnID, &a.RPCID, &a.Kind, &a.RiskLevel,
			&reasonsStr, &a.Command, &a.DiffPreview, &brStr,
			&a.Status, &a.Decision, &a.ResolvedBy, &a.ExpiresAt, &a.CreatedAt, &a.ResolvedAt, &metaStr); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(reasonsStr), &a.RiskReasons)
		var br any
		if err := json.Unmarshal([]byte(brStr), &br); err == nil {
			a.BlastRadius = br
		}
		if metaStr != "" {
			var meta approvalMeta
			if err := json.Unmarshal([]byte(metaStr), &meta); err == nil {
				a.Title = meta.Title
				a.CallID = meta.CallID
				a.MCPArgs = meta.MCPArgs
				a.Rationale = meta.Rationale
				a.AllowedDecisions = meta.AllowedDecisions
				a.Questions = meta.Questions
			}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AbortStaleApprovalsOnRestart clears any pending approvals left over from a previous daemon run.
func (s *Store) AbortStaleApprovalsOnRestart() error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(`
		UPDATE pending_approvals
		SET status = 'aborted_on_restart', decision = 'decline', resolved_at = ?
		WHERE status = 'pending'`, now)
	return err
}

// QueuePatch specifies optional fields to update on a queued message row.
type QueuePatch struct {
	Prompt          *string
	Images          *[]string
	ModelRef        *string
	ReasoningEffort *string
	ExecutionTier   *string
	ApprovalPolicy  *string
}

const queueSelectColumns = `queue_id, session_id, client_msg_id, prompt, images_json, model_ref, reasoning_effort, execution_tier, approval_policy, position, created_at, updated_at`

func scanQueuedMessage(scanner interface{ Scan(dest ...any) error }) (QueuedMessage, error) {
	var msg QueuedMessage
	var imagesJSON string
	err := scanner.Scan(
		&msg.QueueID, &msg.SessionID, &msg.ClientMsgID, &msg.Prompt, &imagesJSON,
		&msg.ModelRef, &msg.ReasoningEffort, &msg.ExecutionTier, &msg.ApprovalPolicy,
		&msg.Position, &msg.CreatedAt, &msg.UpdatedAt,
	)
	if err != nil {
		return QueuedMessage{}, err
	}
	if strings.TrimSpace(imagesJSON) != "" {
		var imgs []string
		if json.Unmarshal([]byte(imagesJSON), &imgs) == nil && imgs != nil {
			msg.Images = imgs
		}
	}
	return msg, nil
}

func marshalQueueImages(images []string) string {
	if len(images) == 0 {
		return "[]"
	}
	raw, err := json.Marshal(images)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func listQueuedMessagesWithQuery(query func(q string, args ...any) (*sql.Rows, error), sessionID string) ([]QueuedMessage, error) {
	rows, err := query(
		`SELECT `+queueSelectColumns+` FROM session_queue WHERE session_id = ? ORDER BY position ASC, created_at ASC, queue_id ASC`,
		sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []QueuedMessage{}
	for rows.Next() {
		msg, err := scanQueuedMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

// EnqueueMessage appends a follow-up turn to a session's FIFO queue.
// When ClientMsgID is non-empty, duplicate enqueues for the same (session_id, client_msg_id)
// return the existing queued item without creating a second row.
func (s *Store) EnqueueMessage(msg QueuedMessage) (*QueuedMessage, error) {
	return s.enqueueMessageAt(msg, false)
}

// RequeueMessageFront re-inserts a previously popped message at the front of the FIFO queue
// (preserving QueueID, CreatedAt, and ClientMsgID deduplication).
func (s *Store) RequeueMessageFront(msg QueuedMessage) (*QueuedMessage, error) {
	return s.enqueueMessageAt(msg, true)
}

func (s *Store) enqueueMessageAt(msg QueuedMessage, front bool) (*QueuedMessage, error) {
	msg.SessionID = strings.TrimSpace(msg.SessionID)
	if msg.SessionID == "" {
		return nil, errors.New("session_id is required")
	}
	msg.ClientMsgID = strings.TrimSpace(msg.ClientMsgID)
	msg.QueueID = strings.TrimSpace(msg.QueueID)
	if msg.QueueID == "" {
		msg.QueueID = "q_" + newEventUUID()
	}
	now := time.Now().UnixMilli()
	if msg.CreatedAt == 0 {
		msg.CreatedAt = now
	}
	msg.UpdatedAt = now
	imagesJSON := marshalQueueImages(msg.Images)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if msg.ClientMsgID != "" {
		existing, err := scanQueuedMessage(tx.QueryRow(
			`SELECT `+queueSelectColumns+` FROM session_queue WHERE session_id = ? AND client_msg_id = ?`,
			msg.SessionID, msg.ClientMsgID,
		))
		if err == nil {
			_ = tx.Commit()
			return &existing, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	var nextPos int64
	if front {
		var minPos sql.NullInt64
		if err := tx.QueryRow(`SELECT MIN(position) FROM session_queue WHERE session_id = ?`, msg.SessionID).Scan(&minPos); err != nil {
			return nil, err
		}
		if minPos.Valid {
			nextPos = minPos.Int64 - 1
		} else {
			nextPos = 1
		}
	} else {
		var maxPos sql.NullInt64
		if err := tx.QueryRow(`SELECT MAX(position) FROM session_queue WHERE session_id = ?`, msg.SessionID).Scan(&maxPos); err != nil {
			return nil, err
		}
		if maxPos.Valid {
			nextPos = maxPos.Int64 + 1
		} else {
			nextPos = 1
		}
	}
	msg.Position = nextPos

	_, err = tx.Exec(`
		INSERT INTO session_queue (queue_id, session_id, client_msg_id, prompt, images_json, model_ref, reasoning_effort, execution_tier, approval_policy, position, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.QueueID, msg.SessionID, msg.ClientMsgID, msg.Prompt, imagesJSON,
		msg.ModelRef, msg.ReasoningEffort, msg.ExecutionTier, msg.ApprovalPolicy,
		msg.Position, msg.CreatedAt, msg.UpdatedAt,
	)
	if err != nil {
		if msg.ClientMsgID != "" && strings.Contains(strings.ToLower(err.Error()), "unique") {
			existing, sErr := scanQueuedMessage(tx.QueryRow(
				`SELECT `+queueSelectColumns+` FROM session_queue WHERE session_id = ? AND client_msg_id = ?`,
				msg.SessionID, msg.ClientMsgID,
			))
			if sErr == nil {
				_ = tx.Commit()
				return &existing, nil
			}
		}
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &msg, nil
}

// ListQueuedMessages returns all queued messages for sessionID in FIFO order.
func (s *Store) ListQueuedMessages(sessionID string) ([]QueuedMessage, error) {
	return listQueuedMessagesWithQuery(s.db.Query, sessionID)
}

// GetQueuedMessage retrieves a single queued message by (sessionID, queueID).
func (s *Store) GetQueuedMessage(sessionID, queueID string) (*QueuedMessage, error) {
	msg, err := scanQueuedMessage(s.db.QueryRow(
		`SELECT `+queueSelectColumns+` FROM session_queue WHERE session_id = ? AND queue_id = ?`,
		sessionID, queueID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrQueueItemNotFound
	}
	if err != nil {
		return nil, err
	}
	return &msg, nil
}

// UpdateQueuedMessage patches non-nil fields on a queued message and returns the updated item.
func (s *Store) UpdateQueuedMessage(sessionID, queueID string, patch QueuePatch) (*QueuedMessage, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(queueID) == "" {
		return nil, ErrQueueItemNotFound
	}
	now := time.Now().UnixMilli()
	setClauses := []string{"updated_at = ?"}
	args := []any{now}
	if patch.Prompt != nil {
		setClauses = append(setClauses, "prompt = ?")
		args = append(args, *patch.Prompt)
	}
	if patch.Images != nil {
		setClauses = append(setClauses, "images_json = ?")
		args = append(args, marshalQueueImages(*patch.Images))
	}
	if patch.ModelRef != nil {
		setClauses = append(setClauses, "model_ref = ?")
		args = append(args, *patch.ModelRef)
	}
	if patch.ReasoningEffort != nil {
		setClauses = append(setClauses, "reasoning_effort = ?")
		args = append(args, *patch.ReasoningEffort)
	}
	if patch.ExecutionTier != nil {
		setClauses = append(setClauses, "execution_tier = ?")
		args = append(args, *patch.ExecutionTier)
	}
	if patch.ApprovalPolicy != nil {
		setClauses = append(setClauses, "approval_policy = ?")
		args = append(args, *patch.ApprovalPolicy)
	}
	args = append(args, sessionID, queueID)

	res, err := s.db.Exec(
		`UPDATE session_queue SET `+strings.Join(setClauses, ", ")+` WHERE session_id = ? AND queue_id = ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrQueueItemNotFound
	}
	return s.GetQueuedMessage(sessionID, queueID)
}

// DeleteQueuedMessage atomically removes queueID from sessionID's queue and returns the deleted item plus the remaining queue.
func (s *Store) DeleteQueuedMessage(sessionID, queueID string) (*QueuedMessage, []QueuedMessage, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	item, err := scanQueuedMessage(tx.QueryRow(
		`SELECT `+queueSelectColumns+` FROM session_queue WHERE session_id = ? AND queue_id = ?`,
		sessionID, queueID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrQueueItemNotFound
	}
	if err != nil {
		return nil, nil, err
	}

	if _, err := tx.Exec(`DELETE FROM session_queue WHERE session_id = ? AND queue_id = ?`, sessionID, queueID); err != nil {
		return nil, nil, err
	}
	remaining, err := listQueuedMessagesWithQuery(tx.Query, sessionID)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &item, remaining, nil
}

// PopNextQueuedMessage atomically pops the FIFO head item from sessionID's queue and returns it plus the remaining queue.
// When the queue is empty, it returns (nil, []QueuedMessage{}, nil).
func (s *Store) PopNextQueuedMessage(sessionID string) (*QueuedMessage, []QueuedMessage, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	item, err := scanQueuedMessage(tx.QueryRow(
		`SELECT `+queueSelectColumns+` FROM session_queue WHERE session_id = ? ORDER BY position ASC, created_at ASC, queue_id ASC LIMIT 1`,
		sessionID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.Commit()
		return nil, []QueuedMessage{}, nil
	}
	if err != nil {
		return nil, nil, err
	}

	if _, err := tx.Exec(`DELETE FROM session_queue WHERE session_id = ? AND queue_id = ?`, sessionID, item.QueueID); err != nil {
		return nil, nil, err
	}
	remaining, err := listQueuedMessagesWithQuery(tx.Query, sessionID)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &item, remaining, nil
}

// ClearSessionQueue deletes all queued messages belonging to sessionID.
func (s *Store) ClearSessionQueue(sessionID string) error {
	_, err := s.db.Exec(`DELETE FROM session_queue WHERE session_id = ?`, sessionID)
	return err
}

// CountQueuedMessages returns the number of messages currently queued for sessionID.
func (s *Store) CountQueuedMessages(sessionID string) (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM session_queue WHERE session_id = ?`, sessionID).Scan(&count)
	return count, err
}

// CheckDedup checks whether client_msg_id was already processed; returns (found, cachedResponseJSON, err).
func (s *Store) CheckDedup(clientMsgID string) (bool, json.RawMessage, error) {
	if strings.TrimSpace(clientMsgID) == "" {
		return false, nil, nil
	}
	var resp string
	err := s.db.QueryRow(`SELECT response_json FROM client_dedup WHERE client_msg_id = ?`, clientMsgID).Scan(&resp)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, json.RawMessage(resp), nil
}

// RecordDedup records a processed client_msg_id and prunes expired dedup rows.
func (s *Store) RecordDedup(clientMsgID string, response any) error {
	if strings.TrimSpace(clientMsgID) == "" {
		return nil
	}
	raw, err := json.Marshal(response)
	if err != nil {
		raw = []byte("{}")
	}
	now := time.Now().UnixMilli()
	cutoff := now - s.dedupRetention.Milliseconds()
	_, _ = s.db.Exec(`DELETE FROM client_dedup WHERE created_at < ?`, cutoff)
	_, err = s.db.Exec(`
		INSERT INTO client_dedup (client_msg_id, response_json, created_at)
		VALUES (?, ?, ?)
		ON CONFLICT(client_msg_id) DO UPDATE SET response_json = excluded.response_json`,
		clientMsgID, string(raw), now)
	return err
}

func (s *Store) offloadBlob(raw []byte) ([]byte, string, error) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	blobPath := filepath.Join(s.blobsDir, hash+".blob")
	if _, err := os.Stat(blobPath); os.IsNotExist(err) {
		tmp := blobPath + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return nil, "", err
		}
		if err := os.Rename(tmp, blobPath); err != nil {
			_ = os.Remove(tmp)
			return nil, "", err
		}
	} else {
		now := time.Now()
		_ = os.Chtimes(blobPath, now, now)
	}

	if s.inflightBlobs == nil {
		s.inflightBlobs = make(map[string]int)
	}
	s.inflightBlobs[hash]++

	s.evictBlobsLRULocked()

	previewLen := len(raw)
	if previewLen > blobPreviewBytes {
		previewLen = blobPreviewBytes
	}
	stub := map[string]any{
		"_blob_ref": hash,
		"size":      len(raw),
		"preview":   string(raw[:previewLen]),
	}
	data, err := json.Marshal(stub)
	if err != nil {
		s.inflightBlobs[hash]--
		if s.inflightBlobs[hash] <= 0 {
			delete(s.inflightBlobs, hash)
		}
		return nil, "", err
	}
	return data, hash, nil
}

func (s *Store) releaseInflightBlob(hash string) {
	if hash == "" {
		return
	}
	s.blobMu.Lock()
	if s.inflightBlobs != nil {
		s.inflightBlobs[hash]--
		if s.inflightBlobs[hash] <= 0 {
			delete(s.inflightBlobs, hash)
		}
	}
	s.blobMu.Unlock()
}

func (s *Store) evictBlobsLRULocked() {
	entries, err := os.ReadDir(s.blobsDir)
	if err != nil {
		return
	}
	type blobInfo struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []blobInfo
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".blob") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		total += fi.Size()
		files = append(files, blobInfo{
			path:    filepath.Join(s.blobsDir, e.Name()),
			size:    fi.Size(),
			modTime: fi.ModTime(),
		})
	}
	if total <= s.maxBlobBytes {
		return
	}
	// Oldest mtime evicted first (LRU).
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, f := range files {
		if total <= s.maxBlobBytes {
			break
		}
		if err := os.Remove(f.path); err == nil {
			total -= f.size
		}
	}
}

// ReadBlob retrieves a previously offloaded payload blob by SHA-256 hash and touches its LRU mtime.
func (s *Store) ReadBlob(hash string) ([]byte, error) {
	if len(hash) != 64 {
		return nil, ErrInvalidBlobRef
	}
	for _, c := range hash {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return nil, ErrInvalidBlobRef
		}
	}
	if s.blobsDir == "" {
		return nil, ErrInvalidBlobRef
	}
	blobPath := filepath.Join(s.blobsDir, hash+".blob")
	data, err := os.ReadFile(blobPath)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	_ = os.Chtimes(blobPath, now, now)
	return data, nil
}

// DBFileBytes returns the total size in bytes of the SQLite database file plus its WAL and SHM sidecars.
func (s *Store) DBFileBytes() int64 {
	if s.dbPath == "" {
		return 0
	}
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if fi, err := os.Stat(s.dbPath + suffix); err == nil && !fi.IsDir() {
			total += fi.Size()
		}
	}
	return total
}

// BlobsStats returns the count and total size in bytes of offloaded *.blob files.
func (s *Store) BlobsStats() (count int, totalBytes int64) {
	if s.blobsDir == "" {
		return 0, 0
	}
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	entries, err := os.ReadDir(s.blobsDir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".blob") {
			continue
		}
		if fi, err := e.Info(); err == nil && !fi.IsDir() {
			count++
			totalBytes += fi.Size()
		}
	}
	return count, totalBytes
}

// SessionStorageStats returns event counts and approximate serialized byte sizes for every session.
func (s *Store) SessionStorageStats() ([]SessionStorageStat, error) {
	rows, err := s.db.Query(`
		SELECT s.session_id,
		       COUNT(e.seq),
		       COALESCE(SUM(
		           LENGTH(COALESCE(e.payload_json, '')) +
		           LENGTH(COALESCE(e.type, '')) +
		           LENGTH(COALESCE(e.event_id, '')) +
		           LENGTH(COALESCE(e.turn_id, '')) +
		           LENGTH(COALESCE(e.item_id, ''))
		       ), 0)
		FROM sessions s
		LEFT JOIN events e ON e.session_id = s.session_id
		GROUP BY s.session_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []SessionStorageStat{}
	for rows.Next() {
		var st SessionStorageStat
		if err := rows.Scan(&st.SessionID, &st.EventCount, &st.ApproxBytes); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// HardDeleteSessions transactionally deletes sessions along with their events and pending approvals.
func (s *Store) HardDeleteSessions(sessionIDs []string) (deleted int, freedEvents int64, err error) {
	ids := dedupeNonEmptyStrings(sessionIDs)
	if len(ids) == 0 {
		return 0, 0, nil
	}
	s.seqMu.Lock()
	defer s.seqMu.Unlock()
	return s.hardDeleteSessionsLocked(ids)
}

// PurgeArchivedSessions permanently deletes all archived sessions and their events/approvals.
func (s *Store) PurgeArchivedSessions() (purged int, freedEvents int64, err error) {
	s.seqMu.Lock()
	defer s.seqMu.Unlock()

	rows, err := s.db.Query(`SELECT session_id FROM sessions WHERE archived = 1`)
	if err != nil {
		return 0, 0, err
	}
	var ids []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		ids = append(ids, sid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, err
	}
	_ = rows.Close()

	if len(ids) == 0 {
		return 0, 0, nil
	}
	return s.hardDeleteSessionsLocked(ids)
}

// PruneStaleEmptySessions hard-deletes abandoned empty, unpinned, idle, non-archived
// placeholder sessions older than olderThan that are not forked or excluded.
func (s *Store) PruneStaleEmptySessions(olderThan time.Duration, excludeSessionIDs map[string]bool) ([]string, error) {
	cutoffMs := time.Now().Add(-olderThan).UnixMilli()
	s.seqMu.Lock()
	defer s.seqMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		`SELECT `+sessionSelectColumns+` FROM sessions WHERE archived = 0 AND pinned = 0 AND state = ? AND updated_at <= ?`,
		SessionStateIdle, cutoffMs,
	)
	if err != nil {
		return nil, err
	}
	var toDelete []string
	for rows.Next() {
		sess, scanErr := scanSession(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		if excludeSessionIDs[sess.SessionID] {
			continue
		}
		if sess.HasHistory {
			continue
		}
		if !IsPlaceholderSessionTitle(sess.Title) {
			continue
		}
		if sess.TitleSource == "user" {
			continue
		}
		if extractForkFromThreadID(sess.MetaJSON) != "" {
			continue
		}
		toDelete = append(toDelete, sess.SessionID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(toDelete) == 0 {
		return nil, nil
	}
	if _, _, err := s.hardDeleteSessionsInTx(tx, toDelete); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return toDelete, nil
}

func (s *Store) hardDeleteSessionsLocked(ids []string) (deleted int, freedEvents int64, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	deleted, freedEvents, err = s.hardDeleteSessionsInTx(tx, ids)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return deleted, freedEvents, nil
}

func (s *Store) hardDeleteSessionsInTx(tx *sql.Tx, ids []string) (deleted int, freedEvents int64, err error) {
	const chunkSize = 400
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			ph[i] = "?"
			args[i] = id
		}
		inClause := strings.Join(ph, ",")

		var cnt int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id IN (`+inClause+`)`, args...).Scan(&cnt); err != nil {
			return 0, 0, err
		}
		freedEvents += cnt

		if _, err := tx.Exec(`DELETE FROM pending_approvals WHERE session_id IN (`+inClause+`)`, args...); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`DELETE FROM session_queue WHERE session_id IN (`+inClause+`)`, args...); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`DELETE FROM events WHERE session_id IN (`+inClause+`)`, args...); err != nil {
			return 0, 0, err
		}
		res, err := tx.Exec(`DELETE FROM sessions WHERE session_id IN (`+inClause+`)`, args...)
		if err != nil {
			return 0, 0, err
		}
		if n, rErr := res.RowsAffected(); rErr == nil {
			deleted += int(n)
		}
	}
	return deleted, freedEvents, nil
}

// Vacuum checkpoints and truncates the WAL journal, then runs SQLite VACUUM to reclaim disk space.
func (s *Store) Vacuum() error {
	s.seqMu.Lock()
	defer s.seqMu.Unlock()
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`); err != nil {
		return fmt.Errorf("wal_checkpoint: %w", err)
	}
	if _, err := s.db.Exec(`VACUUM;`); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	return nil
}

// PruneBlobs deletes either all offloaded blobs (all=true) or only blobs unreferenced by any stored event (all=false).
func (s *Store) PruneBlobs(all bool) (removedCount int, freedBytes int64, err error) {
	if s.blobsDir == "" {
		return 0, 0, nil
	}

	var referenced map[string]bool
	if !all {
		// Acquire seqMu before blobMu to match acyclic lock order with AppendEvent.
		s.seqMu.Lock()
		defer s.seqMu.Unlock()
		referenced = make(map[string]bool)
		rows, qErr := s.db.Query(`SELECT payload_json FROM events WHERE payload_json LIKE '%"_blob_ref"%'`)
		if qErr != nil {
			return 0, 0, qErr
		}
		for rows.Next() {
			var raw string
			if sErr := rows.Scan(&raw); sErr != nil {
				_ = rows.Close()
				return 0, 0, sErr
			}
			var stub struct {
				BlobRef string `json:"_blob_ref"`
			}
			if json.Unmarshal([]byte(raw), &stub) == nil && stub.BlobRef != "" {
				referenced[stub.BlobRef] = true
			}
		}
		if rErr := rows.Err(); rErr != nil {
			_ = rows.Close()
			return 0, 0, rErr
		}
		_ = rows.Close()
	}

	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	entries, err := os.ReadDir(s.blobsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".blob") {
			continue
		}
		hash := strings.TrimSuffix(e.Name(), ".blob")
		if !all {
			if referenced[hash] || s.inflightBlobs[hash] > 0 {
				continue
			}
		}
		fullPath := filepath.Join(s.blobsDir, e.Name())
		var sz int64
		if fi, iErr := e.Info(); iErr == nil {
			sz = fi.Size()
		}
		if rErr := os.Remove(fullPath); rErr == nil {
			removedCount++
			freedBytes += sz
		}
	}
	return removedCount, freedBytes, nil
}

func dedupeNonEmptyStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func newEventUUID() string {
	if id, err := uuid.NewV7(); err == nil {
		return id.String()
	}
	return uuid.NewString()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
