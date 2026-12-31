package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	wsPingInterval = 25 * time.Second
	sseKeepAlive   = 20 * time.Second
)

// RPCDispatcher executes client uplink methods (turn.start, approval.respond, etc.) for WS and HTTP /rpc.
type RPCDispatcher func(ctx context.Context, deviceID string, frame ClientFrame) (any, error)

// Transport exposes WSS multiplexing, SSE fallback, and HTTP RPC fallback endpoints.
type Transport struct {
	hub        *Hub
	dispatch   RPCDispatcher
	pingPeriod time.Duration
}

// NewTransport creates a protocol Transport bound to Hub and RPCDispatcher.
func NewTransport(hub *Hub, dispatch RPCDispatcher) *Transport {
	return &Transport{
		hub:        hub,
		dispatch:   dispatch,
		pingPeriod: wsPingInterval,
	}
}

// ServeWS upgrades an authenticated HTTP request to a multiplexed WebSocket connection (25s ping).
func (t *Transport) ServeWS(w http.ResponseWriter, r *http.Request, deviceID string) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Mobile clients do not send browser Origin headers; auth is via Bearer + DPoP.
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4 * 1024 * 1024)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	outCh := make(chan any, 512)
	var writeWg sync.WaitGroup
	writeWg.Add(1)
	go func() {
		defer writeWg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-outCh:
				if !ok {
					return
				}
				wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
				err := wsjson.Write(wctx, conn, msg)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// 25s ping loop to survive Cloudflare / carrier NAT / iOS network transitions.
	go func() {
		ticker := time.NewTicker(t.pingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	var subMu sync.Mutex
	activeSubs := map[string]func(){}
	cleanupAllSubs := func() {
		subMu.Lock()
		for k, fn := range activeSubs {
			fn()
			delete(activeSubs, k)
		}
		subMu.Unlock()
	}
	defer cleanupAllSubs()

	var fwdWg sync.WaitGroup

	// Always subscribe to node-level broadcasts (_node).
	if nodeSub, err := t.hub.Subscribe(NodeSessionID, 0); err == nil {
		subMu.Lock()
		activeSubs[NodeSessionID] = nodeSub.Cancel
		subMu.Unlock()
		fwdWg.Add(1)
		go func() {
			defer fwdWg.Done()
			forwardLive(ctx, nodeSub.Live, 0, outCh)
		}()
	}

	sendMsg := func(v any) {
		select {
		case outCh <- v:
		case <-ctx.Done():
		}
	}

	for {
		var frame ClientFrame
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			break
		}

		switch frame.Method {
		case "ping":
			sendMsg(RPCResponse{Type: "pong", ID: frame.ID, OK: true, Result: map[string]any{"ts_ms": time.Now().UnixMilli()}})

		case "stream.ack", "ack":
			var p struct {
				SessionID string `json:"session_id"`
				Seq       int64  `json:"seq"`
			}
			if err := json.Unmarshal(frame.Params, &p); err == nil && p.SessionID != "" {
				t.hub.RecordAck(p.SessionID, p.Seq)
			}
			if frame.ID != "" {
				sendMsg(RPCResponse{Type: "rpc.result", ID: frame.ID, OK: true})
			}

		case "session.subscribe":
			var p struct {
				SessionID string `json:"session_id"`
				LastSeq   int64  `json:"last_seq"`
			}
			if err := json.Unmarshal(frame.Params, &p); err != nil || p.SessionID == "" {
				sendMsg(RPCResponse{Type: "rpc.result", ID: frame.ID, OK: false, Error: "session_id is required"})
				continue
			}

			subMu.Lock()
			if prev, exists := activeSubs[p.SessionID]; exists {
				prev()
				delete(activeSubs, p.SessionID)
			}
			subMu.Unlock()

			subRes, err := t.hub.Subscribe(p.SessionID, p.LastSeq)
			if err != nil {
				sendMsg(RPCResponse{Type: "rpc.result", ID: frame.ID, OK: false, Error: err.Error()})
				continue
			}

			subMu.Lock()
			activeSubs[p.SessionID] = subRes.Cancel
			subMu.Unlock()

			sendMsg(RPCResponse{
				Type: "rpc.result",
				ID:   frame.ID,
				OK:   true,
				Result: map[string]any{
					"session_id":     p.SessionID,
					"head_seq":       subRes.HeadSeq,
					"snapshot_reset": subRes.SnapshotReset != nil,
				},
			})

			if subRes.SnapshotReset != nil {
				sendMsg(*subRes.SnapshotReset)
			} else {
				for _, ev := range subRes.Replay {
					sendMsg(ev)
				}
			}
			fwdWg.Add(1)
			go func() {
				defer fwdWg.Done()
				forwardLive(ctx, subRes.Live, subRes.HeadSeq, outCh)
			}()

		case "session.unsubscribe":
			var p struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(frame.Params, &p); err == nil && p.SessionID != "" {
				subMu.Lock()
				if prev, exists := activeSubs[p.SessionID]; exists {
					prev()
					delete(activeSubs, p.SessionID)
				}
				subMu.Unlock()
			}
			if frame.ID != "" {
				sendMsg(RPCResponse{Type: "rpc.result", ID: frame.ID, OK: true})
			}

		default:
			res, err := t.executeWithDedup(ctx, deviceID, frame)
			if err != nil {
				sendMsg(RPCResponse{Type: "rpc.result", ID: frame.ID, OK: false, Error: err.Error()})
			} else {
				sendMsg(RPCResponse{Type: "rpc.result", ID: frame.ID, OK: true, Result: res})
			}
		}
	}

	cancel()
	cleanupAllSubs()
	fwdWg.Wait()
	close(outCh)
	writeWg.Wait()
}

func forwardLive(ctx context.Context, live <-chan EventEnvelope, minExclusiveSeq int64, out chan<- any) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-live:
			if !ok {
				return
			}
			if ev.SessionID != NodeSessionID && ev.Seq <= minExclusiveSeq {
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

// ServeSSE streams events over Server-Sent Events (fallback when WebSocket Upgrade is blocked).
// Supports ?sessions=s1:10,s2:0 or ?session_id=s1&last_seq=10 and Last-Event-ID header.
func (t *Transport) ServeSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	targets := parseSSESubscriptions(r)
	if _, hasAll := targets["*"]; !hasAll {
		if _, hasNode := targets[NodeSessionID]; !hasNode {
			targets[NodeSessionID] = 0
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ctx := r.Context()
	merged := make(chan EventEnvelope, 256)
	var cancels []func()
	defer func() {
		for _, fn := range cancels {
			fn()
		}
	}()

	writeEvent := func(ev EventEnvelope) bool {
		raw, err := json.Marshal(ev)
		if err != nil {
			return true
		}
		_, err = fmt.Fprintf(w, "id: %s:%d\nevent: %s\ndata: %s\n\n", ev.SessionID, ev.Seq, ev.Type, raw)
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for sid, lastSeq := range targets {
		subRes, err := t.hub.Subscribe(sid, lastSeq)
		if err != nil {
			continue
		}
		cancels = append(cancels, subRes.Cancel)

		if subRes.SnapshotReset != nil {
			if !writeEvent(*subRes.SnapshotReset) {
				return
			}
		} else {
			for _, ev := range subRes.Replay {
				if !writeEvent(ev) {
					return
				}
			}
		}

		head := subRes.HeadSeq
		live := subRes.Live
		go func(ch <-chan EventEnvelope, minSeq int64) {
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					if ev.SessionID != NodeSessionID && ev.Seq <= minSeq {
						continue
					}
					select {
					case merged <- ev:
					case <-ctx.Done():
						return
					}
				}
			}
		}(live, head)
	}

	ticker := time.NewTicker(sseKeepAlive)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-merged:
			if !writeEvent(ev) {
				return
			}
		}
	}
}

func parseSSESubscriptions(r *http.Request) map[string]int64 {
	out := map[string]int64{}

	if list := strings.TrimSpace(r.URL.Query().Get("sessions")); list != "" {
		for _, item := range strings.Split(list, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			parts := strings.SplitN(item, ":", 2)
			sid := strings.TrimSpace(parts[0])
			var seq int64
			if len(parts) == 2 {
				seq, _ = strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			}
			if sid != "" {
				out[sid] = seq
			}
		}
	}

	if sid := strings.TrimSpace(r.URL.Query().Get("session_id")); sid != "" {
		rawSeq := strings.TrimSpace(r.URL.Query().Get("last_seq"))
		if rawSeq == "" {
			rawSeq = strings.TrimSpace(r.URL.Query().Get("after_seq"))
		}
		seq, _ := strconv.ParseInt(rawSeq, 10, 64)
		out[sid] = seq
	}

	if lastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastID != "" {
		if idx := strings.LastIndexByte(lastID, ':'); idx > 0 {
			sid := lastID[:idx]
			if seq, err := strconv.ParseInt(lastID[idx+1:], 10, 64); err == nil {
				if seq > out[sid] {
					out[sid] = seq
				}
			}
		} else if seq, err := strconv.ParseInt(lastID, 10, 64); err == nil && len(out) == 1 {
			for sid := range out {
				if seq > out[sid] {
					out[sid] = seq
				}
			}
		}
	}
	return out
}

// ServeRPC handles POST /api/v1/rpc fallback commands with SQLite client_msg_id deduplication.
func (t *Transport) ServeRPC(w http.ResponseWriter, r *http.Request, deviceID string) {
	var frame ClientFrame
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024*1024)).Decode(&frame); err != nil {
		writeJSONResp(w, http.StatusBadRequest, RPCResponse{Type: "rpc.result", OK: false, Error: "invalid json body"})
		return
	}
	if frame.Method == "" {
		writeJSONResp(w, http.StatusBadRequest, RPCResponse{Type: "rpc.result", ID: frame.ID, OK: false, Error: "method is required"})
		return
	}

	if frame.Method == "stream.ack" || frame.Method == "ack" {
		var p struct {
			SessionID string `json:"session_id"`
			Seq       int64  `json:"seq"`
		}
		if err := json.Unmarshal(frame.Params, &p); err == nil && p.SessionID != "" {
			t.hub.RecordAck(p.SessionID, p.Seq)
		}
		writeJSONResp(w, http.StatusOK, RPCResponse{Type: "rpc.result", ID: frame.ID, OK: true})
		return
	}

	res, err := t.executeWithDedup(r.Context(), deviceID, frame)
	if err != nil {
		writeJSONResp(w, rpcHTTPStatus(err), RPCResponse{Type: "rpc.result", ID: frame.ID, OK: false, Error: err.Error()})
		return
	}
	writeJSONResp(w, http.StatusOK, RPCResponse{Type: "rpc.result", ID: frame.ID, OK: true, Result: res})
}

func rpcHTTPStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	var coded interface{ HTTPStatus() int }
	if errors.As(err, &coded) {
		if st := coded.HTTPStatus(); st >= 400 && st <= 599 {
			return st
		}
	}
	if errors.Is(err, ErrSessionNotFound) || errors.Is(err, ErrApprovalNotFound) || errors.Is(err, ErrQueueItemNotFound) {
		return http.StatusNotFound
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "not found"):
		return http.StatusNotFound
	case strings.Contains(msg, "already running") || strings.Contains(msg, "turn is active") ||
		strings.Contains(msg, "empty idle session") || strings.Contains(msg, "conflict"):
		return http.StatusConflict
	case strings.Contains(msg, "internal") || strings.Contains(msg, "database") ||
		strings.Contains(msg, "sqlite") || strings.Contains(msg, "not configured"):
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}

func (t *Transport) executeWithDedup(ctx context.Context, deviceID string, frame ClientFrame) (any, error) {
	if frame.ClientMsgID != "" {
		if found, cached, err := t.hub.store.CheckDedup(frame.ClientMsgID); err == nil && found {
			var decoded any
			_ = json.Unmarshal(cached, &decoded)
			return decoded, nil
		}
	}
	if t.dispatch == nil {
		return nil, errors.New("rpc dispatcher not configured")
	}
	res, err := t.dispatch(ctx, deviceID, frame)
	if err != nil {
		return nil, err
	}
	if frame.ClientMsgID != "" {
		_ = t.hub.store.RecordDedup(frame.ClientMsgID, res)
	}
	return res, nil
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
