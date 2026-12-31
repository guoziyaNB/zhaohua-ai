package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mizaawa/mewhub/server/internal/config"
)

const (
	DefaultAckDelay = 5 * time.Second
	maxSummaryLen   = 180
)

// Notification is a sanitized push payload sent when a mobile client is offline or backgrounded.
type Notification struct {
	Event     string `json:"event"` // approval.requested | turn.completed | turn.failed | test
	NodeName  string `json:"node_name"`
	SessionID string `json:"session_id,omitempty"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Timestamp int64  `json:"ts"`
}

// DeliveryResult describes the outcome of sending to one webhook target.
type DeliveryResult struct {
	WebhookID  string `json:"webhook_id"`
	Provider   string `json:"provider"`
	StatusCode int    `json:"status_code,omitempty"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

// AckChecker reports whether any connected client has acknowledged at least targetSeq for sessionID.
type AckChecker func(sessionID string, targetSeq int64) bool

// Dispatcher manages webhook configurations and 5-second unacked asynchronous notifications.
type Dispatcher struct {
	mu       sync.RWMutex
	nodeName string
	webhooks []config.WebhookConfig
	client   *http.Client
	ackDelay time.Duration
	isAcked  AckChecker
}

// NewDispatcher creates a notification dispatcher.
func NewDispatcher(nodeName string, webhooks []config.WebhookConfig, isAcked AckChecker) *Dispatcher {
	cp := make([]config.WebhookConfig, len(webhooks))
	copy(cp, webhooks)
	return &Dispatcher{
		nodeName: nodeName,
		webhooks: cp,
		client:   &http.Client{Timeout: 10 * time.Second},
		ackDelay: DefaultAckDelay,
		isAcked:  isAcked,
	}
}

// SetHTTPClient overrides the HTTP client (used in unit tests).
func (d *Dispatcher) SetHTTPClient(c *http.Client) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c != nil {
		d.client = c
	}
}

// SetAckDelay overrides the delay before dispatching unacked notifications (default 5s).
func (d *Dispatcher) SetAckDelay(delay time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ackDelay = delay
}

// Webhooks returns a snapshot of configured webhooks.
func (d *Dispatcher) Webhooks() []config.WebhookConfig {
	d.mu.RLock()
	defer d.mu.RUnlock()
	cp := make([]config.WebhookConfig, len(d.webhooks))
	copy(cp, d.webhooks)
	return cp
}

// SetWebhooks replaces the active webhook configuration list.
func (d *Dispatcher) SetWebhooks(webhooks []config.WebhookConfig) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cp := make([]config.WebhookConfig, len(webhooks))
	copy(cp, webhooks)
	d.webhooks = cp
}

// ScheduleIfUnacked waits ackDelay (default 5s) and sends msg asynchronously if no client acked targetSeq.
func (d *Dispatcher) ScheduleIfUnacked(sessionID string, targetSeq int64, msg Notification) {
	d.mu.RLock()
	delay := d.ackDelay
	hasEnabled := false
	for _, wh := range d.webhooks {
		if wh.Enabled {
			hasEnabled = true
			break
		}
	}
	d.mu.RUnlock()

	if !hasEnabled {
		return
	}

	sanitized := d.sanitize(msg)
	sanitized.SessionID = sessionID

	time.AfterFunc(delay, func() {
		d.mu.RLock()
		checker := d.isAcked
		d.mu.RUnlock()
		if checker != nil && checker(sessionID, targetSeq) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = d.SendAll(ctx, sanitized)
	})
}

// SendAll dispatches msg to every enabled configured webhook matching the event filter.
func (d *Dispatcher) SendAll(ctx context.Context, msg Notification) []DeliveryResult {
	d.mu.RLock()
	hooks := make([]config.WebhookConfig, len(d.webhooks))
	copy(hooks, d.webhooks)
	d.mu.RUnlock()

	sanitized := d.sanitize(msg)
	var results []DeliveryResult
	for _, wh := range hooks {
		if !wh.Enabled {
			continue
		}
		if !eventMatches(wh.Events, sanitized.Event) {
			continue
		}
		results = append(results, d.SendOne(ctx, wh, sanitized))
	}
	return results
}

// SendOne sends a single notification to a specific WebhookConfig (also used by POST /api/v1/notify/test).
func (d *Dispatcher) SendOne(ctx context.Context, wh config.WebhookConfig, msg Notification) DeliveryResult {
	res := DeliveryResult{
		WebhookID: wh.ID,
		Provider:  strings.ToLower(strings.TrimSpace(wh.Provider)),
	}
	sanitized := d.sanitize(msg)

	req, err := buildRequest(ctx, wh, sanitized)
	if err != nil {
		res.Error = err.Error()
		return res
	}

	d.mu.RLock()
	client := d.client
	d.mu.RUnlock()

	resp, err := client.Do(req)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	res.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		res.OK = true
	} else {
		res.Error = fmt.Sprintf("webhook HTTP %d", resp.StatusCode)
	}
	return res
}

func (d *Dispatcher) sanitize(msg Notification) Notification {
	out := msg
	if out.NodeName == "" {
		d.mu.RLock()
		out.NodeName = d.nodeName
		d.mu.RUnlock()
	}
	if out.Timestamp == 0 {
		out.Timestamp = time.Now().Unix()
	}
	out.Title = truncateClean(out.Title, 80)
	out.Body = truncateClean(out.Body, maxSummaryLen)
	if out.Title == "" {
		out.Title = "MewHub Work"
	}
	return out
}

func truncateClean(s string, maxLen int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

func eventMatches(filter []string, event string) bool {
	if len(filter) == 0 || event == "test" {
		return true
	}
	for _, f := range filter {
		if f == "*" || strings.EqualFold(strings.TrimSpace(f), event) {
			return true
		}
	}
	return false
}

func buildRequest(ctx context.Context, wh config.WebhookConfig, msg Notification) (*http.Request, error) {
	provider := strings.ToLower(strings.TrimSpace(wh.Provider))
	targetURL := strings.TrimSpace(wh.URL)

	switch provider {
	case "bark":
		if targetURL == "" {
			return nil, errors.New("bark webhook requires url")
		}
		if wh.Token != "" && !strings.Contains(targetURL, wh.Token) {
			targetURL = strings.TrimRight(targetURL, "/") + "/" + wh.Token
		}
		payload := map[string]any{
			"title": msg.Title,
			"body":  msg.Body,
			"group": "MewHub",
		}
		return jsonPostRequest(ctx, targetURL, payload, nil)

	case "ntfy":
		if targetURL == "" {
			return nil, errors.New("ntfy webhook requires url")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(msg.Body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Title", msg.Title)
		req.Header.Set("Tags", "robot")
		if wh.Token != "" {
			req.Header.Set("Authorization", "Bearer "+wh.Token)
		}
		return req, nil

	case "gotify":
		if targetURL == "" {
			return nil, errors.New("gotify webhook requires url")
		}
		if !strings.Contains(targetURL, "/message") {
			targetURL = strings.TrimRight(targetURL, "/") + "/message"
		}
		payload := map[string]any{
			"title":    msg.Title,
			"message":  msg.Body,
			"priority": 5,
		}
		headers := map[string]string{}
		if wh.Token != "" {
			headers["X-Gotify-Key"] = wh.Token
		}
		return jsonPostRequest(ctx, targetURL, payload, headers)

	case "telegram":
		if wh.ChatID == "" {
			return nil, errors.New("telegram webhook requires chat_id")
		}
		if targetURL == "" {
			if wh.Token == "" {
				return nil, errors.New("telegram webhook requires token or url")
			}
			targetURL = fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", wh.Token)
		}
		payload := map[string]any{
			"chat_id": wh.ChatID,
			"text":    fmt.Sprintf("%s\n%s", msg.Title, msg.Body),
		}
		return jsonPostRequest(ctx, targetURL, payload, nil)

	case "pushdeer":
		if targetURL == "" {
			targetURL = "https://api2.pushdeer.com/message/push"
		}
		if wh.Token == "" {
			return nil, errors.New("pushdeer webhook requires token (pushkey)")
		}
		payload := map[string]any{
			"pushkey": wh.Token,
			"text":    msg.Title,
			"desp":    msg.Body,
			"type":    "markdown",
		}
		return jsonPostRequest(ctx, targetURL, payload, nil)

	case "custom", "generic", "webhook", "":
		if targetURL == "" {
			return nil, errors.New("generic webhook requires url")
		}
		headers := map[string]string{}
		if wh.Token != "" {
			headers["Authorization"] = "Bearer " + wh.Token
		}
		return jsonPostRequest(ctx, targetURL, msg, headers)

	default:
		return nil, fmt.Errorf("unsupported webhook provider: %q", wh.Provider)
	}
}

func jsonPostRequest(ctx context.Context, targetURL string, payload any, headers map[string]string) (*http.Request, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "MewHub-WorkDaemon/2.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}
