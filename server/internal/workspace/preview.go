package workspace

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DefaultPreviewTTL = 2 * time.Hour
	PreviewPathPrefix = "/p/"
)

var (
	ErrPortForbidden   = errors.New("preview port is forbidden or reserved")
	ErrPreviewNotFound = errors.New("preview route not found or expired")
)

// PreviewEntry describes an active single-port loopback preview route.
type PreviewEntry struct {
	ID            string `json:"preview_id"`
	Token         string `json:"-"`
	WorkspaceID   string `json:"workspace_id"`
	Port          int    `json:"port"`
	FrameworkHint string `json:"framework_hint,omitempty"`
	PreviewPath   string `json:"preview_url"`
	CreatedAt     int64  `json:"created_at"`
	ExpiresAt     int64  `json:"expires_at"`
}

// PreviewManager manages ephemeral /p/{token}/ reverse proxy routes strictly to explicitly registered
// loopback workspace ports, preventing SSRF and stripping all Daemon auth headers.
type PreviewManager struct {
	mu           sync.RWMutex
	byToken      map[string]*PreviewEntry
	byID         map[string]*PreviewEntry
	blockedPorts map[int]bool
	now          func() time.Time
}

// NewPreviewManager creates a preview proxy manager with reserved ports blocked (e.g. daemon & vault proxy ports).
func NewPreviewManager(blockedPorts ...int) *PreviewManager {
	blocked := make(map[int]bool, len(blockedPorts))
	for _, p := range blockedPorts {
		if p > 0 {
			blocked[p] = true
		}
	}
	return &PreviewManager{
		byToken:      make(map[string]*PreviewEntry),
		byID:         make(map[string]*PreviewEntry),
		blockedPorts: blocked,
		now:          time.Now,
	}
}

// BlockPort dynamically adds a port (such as the ephemeral localhost Vault proxy port) to the deny list.
func (pm *PreviewManager) BlockPort(port int) {
	if port <= 0 {
		return
	}
	pm.mu.Lock()
	pm.blockedPorts[port] = true
	pm.mu.Unlock()
}

// Register creates an ephemeral /p/{token}/ tunnel strictly targeting 127.0.0.1:<port>.
func (pm *PreviewManager) Register(workspaceID string, port int, frameworkHint string, ttl time.Duration) (*PreviewEntry, error) {
	if port < 1024 || port > 65535 {
		return nil, fmt.Errorf("%w: port %d outside unprivileged range 1024-65535", ErrPortForbidden, port)
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()

	if pm.blockedPorts[port] {
		return nil, fmt.Errorf("%w: port %d is reserved for daemon/vault services", ErrPortForbidden, port)
	}
	if ttl <= 0 {
		ttl = DefaultPreviewTTL
	}

	rawTok := make([]byte, 24)
	if _, err := rand.Read(rawTok); err != nil {
		return nil, err
	}
	tok := base64.RawURLEncoding.EncodeToString(rawTok)
	idBuf := make([]byte, 8)
	_, _ = rand.Read(idBuf)
	id := "prv_" + base64.RawURLEncoding.EncodeToString(idBuf)

	now := pm.now()
	entry := &PreviewEntry{
		ID:            id,
		Token:         tok,
		WorkspaceID:   workspaceID,
		Port:          port,
		FrameworkHint: frameworkHint,
		PreviewPath:   PreviewPathPrefix + tok + "/",
		CreatedAt:     now.Unix(),
		ExpiresAt:     now.Add(ttl).Unix(),
	}
	pm.byToken[tok] = entry
	pm.byID[id] = entry
	cp := *entry
	return &cp, nil
}

// Unregister removes a preview route by preview_id.
func (pm *PreviewManager) Unregister(previewID string) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	e, ok := pm.byID[previewID]
	if !ok {
		return false
	}
	delete(pm.byID, previewID)
	delete(pm.byToken, e.Token)
	return true
}

// List returns active non-expired previews (optionally filtered by workspaceID).
func (pm *PreviewManager) List(workspaceID string) []PreviewEntry {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	now := pm.now().Unix()
	var out []PreviewEntry
	for id, e := range pm.byID {
		if e.ExpiresAt <= now {
			delete(pm.byID, id)
			delete(pm.byToken, e.Token)
			continue
		}
		if workspaceID != "" && e.WorkspaceID != workspaceID {
			continue
		}
		out = append(out, *e)
	}
	return out
}

// ServeHTTP handles /p/{ephemeral_token}/... requests, supporting both HTTP and WebSocket Upgrade (HMR).
func (pm *PreviewManager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, PreviewPathPrefix) {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, PreviewPathPrefix)
	slashIdx := strings.IndexByte(rest, '/')
	var token, subPath string
	if slashIdx < 0 {
		token = rest
		subPath = "/"
	} else {
		token = rest[:slashIdx]
		subPath = rest[slashIdx:]
	}
	if token == "" {
		http.NotFound(w, r)
		return
	}

	pm.mu.RLock()
	entry, ok := pm.byToken[token]
	blocked := false
	if ok {
		blocked = pm.blockedPorts[entry.Port]
	}
	now := pm.now().Unix()
	pm.mu.RUnlock()

	if !ok || blocked || entry.ExpiresAt <= now {
		http.Error(w, "preview route expired or invalid", http.StatusNotFound)
		return
	}

	// Strictly pin target host to loopback 127.0.0.1 — impossible to SSRF 169.254.169.254 or LAN hosts.
	target := &url.URL{
		Scheme: "http",
		Host:   fmt.Sprintf("127.0.0.1:%d", entry.Port),
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = subPath
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host

			// Strip ALL Daemon authentication headers & cookies so preview apps cannot steal credentials.
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-MewHub-DPoP")
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("X-Forwarded-For")
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("Referrer-Policy", "no-referrer")
			resp.Header.Set("X-Content-Type-Options", "nosniff")
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			http.Error(rw, fmt.Sprintf("preview upstream unavailable: %v", err), http.StatusBadGateway)
		},
	}

	proxy.ServeHTTP(w, r)
}
