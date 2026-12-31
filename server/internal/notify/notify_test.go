package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mizaawa/mewhub/server/internal/config"
)

func TestAllSixProvidersDelivery(t *testing.T) {
	var mu sync.Mutex
	received := map[string]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received[r.URL.Path] = string(body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	hooks := []config.WebhookConfig{
		{ID: "w1", Provider: "bark", URL: srv.URL + "/bark", Token: "bk123", Enabled: true},
		{ID: "w2", Provider: "ntfy", URL: srv.URL + "/ntfy/topic", Token: "ntfytok", Enabled: true},
		{ID: "w3", Provider: "gotify", URL: srv.URL + "/gotify", Token: "gtok", Enabled: true},
		{ID: "w4", Provider: "telegram", URL: srv.URL + "/telegram", Token: "bottok", ChatID: "999", Enabled: true},
		{ID: "w5", Provider: "pushdeer", URL: srv.URL + "/pushdeer", Token: "pdkey", Enabled: true},
		{ID: "w6", Provider: "custom", URL: srv.URL + "/generic", Token: "gentok", Enabled: true},
	}

	disp := NewDispatcher("tokyo-vps", hooks, nil)
	results := disp.SendAll(context.Background(), Notification{
		Event: "test",
		Title: "MewHub Test",
		Body:  "Waiting for approval (L2)",
	})
	if len(results) != 6 {
		t.Fatalf("expected 6 results, got %d", len(results))
	}
	for _, r := range results {
		if !r.OK {
			t.Fatalf("provider %s failed: %+v", r.Provider, r)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if _, ok := received["/bark/bk123"]; !ok {
		t.Fatalf("expected bark token appended to path, got keys: %v", received)
	}
	if _, ok := received["/gotify/message"]; !ok {
		t.Fatalf("expected gotify /message path")
	}
	var tg map[string]any
	if err := json.Unmarshal([]byte(received["/telegram"]), &tg); err != nil || tg["chat_id"] != "999" {
		t.Fatalf("unexpected telegram payload: %s", received["/telegram"])
	}
}

func TestScheduleIfUnackedRespectsStreamAck(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ackedSeq := map[string]int64{}
	var ackMu sync.Mutex
	disp := NewDispatcher("node-1", []config.WebhookConfig{
		{ID: "w1", Provider: "custom", URL: srv.URL, Enabled: true},
	}, func(sessionID string, targetSeq int64) bool {
		ackMu.Lock()
		defer ackMu.Unlock()
		return ackedSeq[sessionID] >= targetSeq
	})
	disp.SetAckDelay(40 * time.Millisecond)

	// Case 1: Client acks before delay expires -> NO webhook sent.
	disp.ScheduleIfUnacked("ses_1", 10, Notification{Event: "turn.completed", Title: "Done", Body: "ok"})
	ackMu.Lock()
	ackedSeq["ses_1"] = 10
	ackMu.Unlock()
	time.Sleep(80 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("expected 0 hits when acked, got %d", hits.Load())
	}

	// Case 2: Client does NOT ack seq 11 -> webhook fires after delay.
	disp.ScheduleIfUnacked("ses_1", 11, Notification{Event: "approval.requested", Title: "Approval", Body: "L2"})
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && hits.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 webhook hit for unacked approval, got %d", hits.Load())
	}
}
