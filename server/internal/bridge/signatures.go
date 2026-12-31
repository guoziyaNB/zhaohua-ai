package bridge

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
)

const sigEnvelopePrefix = "mh_sig_v1:"

// wrappedSignature encapsulates vendor-specific reasoning signatures (Anthropic
// thinking signature / redacted_thinking data or Gemini thoughtSignature) along
// with origin metadata so mid-session model or key switches never trigger 400s.
type wrappedSignature struct {
	V           int    `json:"v"`
	OriginKind  string `json:"origin_kind"`
	OriginModel string `json:"origin_model"`
	KeyDomain   string `json:"key_domain"`
	SigBlob     string `json:"sig_blob"`
	Redacted    bool   `json:"redacted,omitempty"`
}

func keyDomainHash(providerID, apiKey string) string {
	h := sha256.Sum256([]byte(providerID + ":" + apiKey))
	return hex.EncodeToString(h[:8])
}

func wrapSignatureEnvelope(originKind, originModel, keyDomain, sigBlob string, redacted bool) string {
	if sigBlob == "" {
		return ""
	}
	raw, err := json.Marshal(wrappedSignature{
		V:           1,
		OriginKind:  strings.ToLower(strings.TrimSpace(originKind)),
		OriginModel: strings.TrimSpace(originModel),
		KeyDomain:   keyDomain,
		SigBlob:     sigBlob,
		Redacted:    redacted,
	})
	if err != nil {
		return ""
	}
	return sigEnvelopePrefix + base64.RawURLEncoding.EncodeToString(raw)
}

// unwrapSignatureEnvelope returns (sigBlob, redacted, ok) ONLY when the
// envelope's origin kind, origin model, and key domain match the target call.
func unwrapSignatureEnvelope(encoded, wantKind, wantModel, wantKeyDomain string) (string, bool, bool) {
	if !strings.HasPrefix(encoded, sigEnvelopePrefix) {
		return "", false, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encoded, sigEnvelopePrefix))
	if err != nil {
		return "", false, false
	}
	var ws wrappedSignature
	if err := json.Unmarshal(raw, &ws); err != nil || ws.V != 1 {
		return "", false, false
	}
	if ws.OriginKind != strings.ToLower(strings.TrimSpace(wantKind)) {
		return "", false, false
	}
	if ws.OriginModel != strings.TrimSpace(wantModel) {
		return "", false, false
	}
	if wantKeyDomain != "" && ws.KeyDomain != "" && ws.KeyDomain != wantKeyDomain {
		return "", false, false
	}
	if ws.SigBlob == "" {
		return "", false, false
	}
	return ws.SigBlob, ws.Redacted, true
}

// boundedResponseCache stores full input+output items scoped by (sessionID,
// response_id) so previous_response_id can be expanded into stateless input[]
// without cross-session leakage or unbounded memory growth.
type boundedResponseCache struct {
	mu       sync.Mutex
	maxSize  int
	maxBytes int
	curBytes int
	order    []string
	entries  map[string]responseCacheEntry
}

type responseCacheEntry struct {
	items []any
	bytes int
}

const defaultRespCacheMaxBytes = 64 << 20 // 64 MiB

func newBoundedResponseCache(maxSize int) *boundedResponseCache {
	return newBoundedResponseCacheWithLimit(maxSize, defaultRespCacheMaxBytes)
}

func newBoundedResponseCacheWithLimit(maxSize, maxBytes int) *boundedResponseCache {
	if maxSize <= 0 {
		maxSize = 256
	}
	if maxBytes <= 0 {
		maxBytes = defaultRespCacheMaxBytes
	}
	return &boundedResponseCache{
		maxSize:  maxSize,
		maxBytes: maxBytes,
		entries:  make(map[string]responseCacheEntry),
	}
}

func respCacheKey(sessionID, responseID string) string {
	return sessionID + "\x00" + responseID
}

func (c *boundedResponseCache) Put(responseID string, items []any) {
	c.PutForSession("", responseID, items)
}

func (c *boundedResponseCache) PutForSession(sessionID, responseID string, items []any) {
	if responseID == "" || len(items) == 0 {
		return
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return
	}
	sz := len(raw)
	// Do not cache single oversized payloads that would immediately evict the cache.
	if sz > c.maxBytes/4 {
		return
	}
	key := respCacheKey(sessionID, responseID)

	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, exists := c.entries[key]; exists {
		c.curBytes -= prev.bytes
		c.removeFromOrderLocked(key)
	}
	c.order = append(c.order, key)
	copied := make([]any, len(items))
	copy(copied, items)
	c.entries[key] = responseCacheEntry{items: copied, bytes: sz}
	c.curBytes += sz
	for len(c.order) > 0 && (len(c.order) > c.maxSize || c.curBytes > c.maxBytes) {
		evict := c.order[0]
		c.order = c.order[1:]
		if ent, ok := c.entries[evict]; ok {
			c.curBytes -= ent.bytes
			delete(c.entries, evict)
		}
	}
}

func (c *boundedResponseCache) removeFromOrderLocked(key string) {
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

func (c *boundedResponseCache) Get(responseID string) ([]any, bool) {
	return c.GetForSession("", responseID)
}

func (c *boundedResponseCache) GetForSession(sessionID, responseID string) ([]any, bool) {
	if responseID == "" {
		return nil, false
	}
	key := respCacheKey(sessionID, responseID)
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	copied := make([]any, len(ent.items))
	copy(copied, ent.items)
	return copied, true
}

// signatureSideTable caches tool-call or item thought signatures keyed by
// call_id / item_id for providers like Gemini where thoughtSignature is bound
// to a functionCall part rather than a standalone reasoning item.
type signatureSideTable struct {
	mu      sync.Mutex
	maxSize int
	order   []string
	entries map[string]string
}

func newSignatureSideTable(maxSize int) *signatureSideTable {
	if maxSize <= 0 {
		maxSize = 2048
	}
	return &signatureSideTable{
		maxSize: maxSize,
		entries: make(map[string]string),
	}
}

func (t *signatureSideTable) Put(key, wrapped string) {
	if key == "" || wrapped == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.entries[key]; exists {
		for i, k := range t.order {
			if k == key {
				t.order = append(t.order[:i], t.order[i+1:]...)
				break
			}
		}
	}
	t.order = append(t.order, key)
	t.entries[key] = wrapped
	for len(t.order) > t.maxSize {
		evict := t.order[0]
		t.order = t.order[1:]
		delete(t.entries, evict)
	}
}

func (t *signatureSideTable) Get(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.entries[key]
	return v, ok
}
