package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreStorageStatsHardDeletePurgeVacuumAndPruneBlobs(t *testing.T) {
	tmp := t.TempDir()
	blobsDir := filepath.Join(tmp, "blobs")
	st, err := OpenStore(StoreOptions{
		DBPath:       filepath.Join(tmp, "mewhub.db"),
		NodeID:       "ed25519:node1",
		BlobsDir:     blobsDir,
		MaxBlobBytes: 10 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	s1, err := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Active with blob"})
	if err != nil {
		t.Fatalf("CreateSession s1: %v", err)
	}
	s2, err := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Archived with blob"})
	if err != nil {
		t.Fatalf("CreateSession s2: %v", err)
	}
	s3, err := st.CreateSession(Session{WorkspaceID: "ws1", Title: "Empty session"})
	if err != nil {
		t.Fatalf("CreateSession s3: %v", err)
	}

	ev1, err := st.AppendEvent(s1.SessionID, "t1", "i1", EventToolCompleted, map[string]any{"output": strings.Repeat("X", 280*1024)})
	if err != nil {
		t.Fatalf("AppendEvent s1: %v", err)
	}
	ev2, err := st.AppendEvent(s2.SessionID, "t2", "i2", EventToolCompleted, map[string]any{"output": strings.Repeat("Y", 280*1024)})
	if err != nil {
		t.Fatalf("AppendEvent s2: %v", err)
	}
	_, _ = st.AppendEvent(s2.SessionID, "t2", "i3", EventMessageCompleted, map[string]any{"text": "done"})

	_ = st.SavePendingApproval(PendingApproval{
		ApprovalID: "apr_del_1",
		SessionID:  s2.SessionID,
		Kind:       "command",
		RiskLevel:  "L2",
		ExpiresAt:  9999999999999,
	})
	if _, err := st.EnqueueMessage(QueuedMessage{SessionID: s2.SessionID, Prompt: "queued on archived"}); err != nil {
		t.Fatalf("EnqueueMessage s2: %v", err)
	}
	if _, err := st.EnqueueMessage(QueuedMessage{SessionID: s1.SessionID, Prompt: "queued on active"}); err != nil {
		t.Fatalf("EnqueueMessage s1: %v", err)
	}
	if err := st.ArchiveSession(s2.SessionID); err != nil {
		t.Fatalf("ArchiveSession s2: %v", err)
	}

	var stub1, stub2 struct {
		BlobRef string `json:"_blob_ref"`
	}
	_ = json.Unmarshal(ev1.Payload, &stub1)
	_ = json.Unmarshal(ev2.Payload, &stub2)
	if len(stub1.BlobRef) != 64 || len(stub2.BlobRef) != 64 {
		t.Fatalf("expected 64-hex blob refs, got %q and %q", stub1.BlobRef, stub2.BlobRef)
	}

	if dbBytes := st.DBFileBytes(); dbBytes <= 0 {
		t.Fatalf("expected positive DBFileBytes, got %d", dbBytes)
	}
	blobCnt, blobBytes := st.BlobsStats()
	if blobCnt != 2 || blobBytes <= 0 {
		t.Fatalf("expected 2 blobs with positive bytes, got count=%d bytes=%d", blobCnt, blobBytes)
	}

	stats, err := st.SessionStorageStats()
	if err != nil {
		t.Fatalf("SessionStorageStats: %v", err)
	}
	byID := map[string]SessionStorageStat{}
	for _, s := range stats {
		byID[s.SessionID] = s
	}
	if byID[s1.SessionID].EventCount != 1 || byID[s1.SessionID].ApproxBytes <= 0 {
		t.Fatalf("unexpected s1 stat: %+v", byID[s1.SessionID])
	}
	if byID[s2.SessionID].EventCount != 2 {
		t.Fatalf("expected 2 events for s2, got %+v", byID[s2.SessionID])
	}
	if byID[s3.SessionID].EventCount != 0 {
		t.Fatalf("expected 0 events for empty s3, got %+v", byID[s3.SessionID])
	}

	// PurgeArchivedSessions removes s2 (2 events + 1 pending approval + 1 queued message) only.
	purged, freedEvents, err := st.PurgeArchivedSessions()
	if err != nil {
		t.Fatalf("PurgeArchivedSessions: %v", err)
	}
	if purged != 1 || freedEvents != 2 {
		t.Fatalf("expected purged=1 freedEvents=2, got %d %d", purged, freedEvents)
	}
	if _, err := st.GetSession(s2.SessionID); err != ErrSessionNotFound {
		t.Fatalf("expected s2 deleted, got err=%v", err)
	}
	approvals, _ := st.ListPendingApprovals(s2.SessionID)
	if len(approvals) != 0 {
		t.Fatalf("expected s2 approvals removed, got %d", len(approvals))
	}
	if cnt, _ := st.CountQueuedMessages(s2.SessionID); cnt != 0 {
		t.Fatalf("expected s2 queued messages removed, got %d", cnt)
	}
	if cnt, _ := st.CountQueuedMessages(s1.SessionID); cnt != 1 {
		t.Fatalf("expected s1 queued message preserved, got %d", cnt)
	}

	// PruneBlobs(false) deletes s2's unreferenced blob while keeping s1's referenced blob.
	removed, freedBytes, err := st.PruneBlobs(false)
	if err != nil {
		t.Fatalf("PruneBlobs(false): %v", err)
	}
	if removed != 1 || freedBytes <= 0 {
		t.Fatalf("expected 1 unreferenced blob pruned, got removed=%d freed=%d", removed, freedBytes)
	}
	if _, err := os.Stat(filepath.Join(blobsDir, stub1.BlobRef+".blob")); err != nil {
		t.Fatalf("referenced blob should still exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(blobsDir, stub2.BlobRef+".blob")); !os.IsNotExist(err) {
		t.Fatalf("unreferenced blob should be deleted, err=%v", err)
	}

	// HardDeleteSessions removes s3 and s1 (including s1's queued message).
	deleted, freedEvs, err := st.HardDeleteSessions([]string{s1.SessionID, s3.SessionID, s3.SessionID})
	if err != nil {
		t.Fatalf("HardDeleteSessions: %v", err)
	}
	if deleted != 2 || freedEvs != 1 {
		t.Fatalf("expected deleted=2 freedEvs=1, got %d %d", deleted, freedEvs)
	}
	if cnt, _ := st.CountQueuedMessages(s1.SessionID); cnt != 0 {
		t.Fatalf("expected s1 queued messages removed on hard delete, got %d", cnt)
	}

	// PruneBlobs(true) removes everything remaining.
	removedAll, _, err := st.PruneBlobs(true)
	if err != nil {
		t.Fatalf("PruneBlobs(true): %v", err)
	}
	if removedAll != 1 {
		t.Fatalf("expected 1 remaining blob removed, got %d", removedAll)
	}

	if err := st.Vacuum(); err != nil {
		t.Fatalf("Vacuum: %v", err)
	}
}
