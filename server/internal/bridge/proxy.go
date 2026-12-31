package bridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mizaawa/mewhub/server/internal/vault"
	xproxy "golang.org/x/net/proxy"
)

// UsageEvent reports normalized token and USD consumption for a single upstream
// model request handled by Proxy.
type UsageEvent struct {
	SessionID       string  `json:"session_id"`
	ProviderID      string  `json:"provider_id"`
	ModelID         string  `json:"model_id"`
	InputTokens     int64   `json:"input_tokens"`
	CachedTokens    int64   `json:"cached_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	ReasoningTokens int64   `json:"reasoning_tokens"`
	EstimatedUSD    float64 `json:"estimated_usd"`
}

// Proxy is the loopback zero-leak Vault & Protocol Bridge serving OpenAI
// Responses, Chat Completions, Anthropic Messages, Gemini generateContent,
// a built-in /responses/compact fallback, and an MCP proxy.
type Proxy struct {
	store   *vault.Store
	tokens  *vault.TokenManager
	pricing *PricingTable
	onUsage func(UsageEvent)

	baseClient *http.Client
	respCache  *boundedResponseCache
	anthSigSide *signatureSideTable
	gemSigSide  *signatureSideTable

	proxyMu              sync.RWMutex
	defaultUpstreamProxy string
	proxyClients         map[string]*http.Client
	proxyClientOrder     []string
	webMCPOpts           WebMCPOptions

	stickyMu  sync.Mutex
	stickyIdx map[string]int

	mcpRateMu        sync.Mutex
	mcpRateWin       map[string][]time.Time
	mcpRateLastSweep time.Time

	mux *http.ServeMux
}

// NewProxy creates a loopback bridge proxy backed by store and tokens.
func NewProxy(
	store *vault.Store,
	tokens *vault.TokenManager,
	pricingPath string,
	onUsage func(UsageEvent),
) *Proxy {
	baseTr := http.DefaultTransport.(*http.Transport).Clone()
	baseTr.ResponseHeaderTimeout = 10 * time.Minute
	p := &Proxy{
		store:   store,
		tokens:  tokens,
		pricing: loadPricingTable(pricingPath),
		onUsage: onUsage,
		baseClient: &http.Client{
			Transport: baseTr,
		},
		respCache:    newBoundedResponseCache(512),
		anthSigSide:  newSignatureSideTable(2048),
		gemSigSide:   newSignatureSideTable(2048),
		proxyClients: make(map[string]*http.Client),
		stickyIdx:    make(map[string]int),
		mcpRateWin:   make(map[string][]time.Time),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", p.handleHealthz)
	mux.HandleFunc("GET /p/{provider_id}/v1/models", p.handleModels)
	mux.HandleFunc("POST /p/{provider_id}/v1/responses", p.handleResponses)
	mux.HandleFunc("POST /p/{provider_id}/v1/responses/compact", p.handleCompact)
	mux.HandleFunc("POST /p/{provider_id}/v1/chat/completions", p.handleChatCompletions)
	mux.HandleFunc("POST /p/{provider_id}/v1/messages", p.handleAnthropicMessages)
	mux.HandleFunc("POST /p/{provider_id}/v1/messages/count_tokens", p.handleAnthropicCountTokens)
	mux.HandleFunc("POST /p/{provider_id}/api/event_logging/batch", p.handleEventLoggingBatch)
	mux.HandleFunc("POST /p/{provider_id}/v1beta/models/{model_action}", p.handleGeminiGenerateContent)
	mux.HandleFunc("/mcp/mewhub_web", p.handleBuiltinWebMCP)
	mux.HandleFunc("/mcp/{mcp_id}", p.handleMCP)
	mux.HandleFunc("/mcp/{mcp_id}/{rest...}", p.handleMCP)
	p.mux = mux
	return p
}

// SetDefaultUpstreamProxy configures the fallback outbound proxy URL
// (supporting http://, https://, socks5://, and socks5h:// with optional
// user:pass authentication) used when a provider has no per-provider
// UpstreamProxy set.
func (p *Proxy) SetDefaultUpstreamProxy(proxyURL string) {
	p.proxyMu.Lock()
	defer p.proxyMu.Unlock()
	p.defaultUpstreamProxy = strings.TrimSpace(proxyURL)
}

// Handler returns the HTTP handler for direct use in unit tests.
// It normalizes duplicate and trailing slashes on /p/ provider routes and
// /mcp/mewhub_web/ so clients configured with a trailing-slash base URL do not
// receive 301 redirects or 404s on POST requests.
func (p *Proxy) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL != nil && (strings.HasPrefix(r.URL.Path, "/p/") || strings.HasPrefix(r.URL.Path, "/mcp/mewhub_web")) {
			cleaned := normalizeProviderPath(r.URL.Path)
			if cleaned != r.URL.Path {
				u := *r.URL
				u.Path = cleaned
				u.RawPath = ""
				r2 := new(http.Request)
				*r2 = *r
				r2.URL = &u
				p.mux.ServeHTTP(w, r2)
				return
			}
		}
		p.mux.ServeHTTP(w, r)
	})
}

func normalizeProviderPath(p string) string {
	if !strings.Contains(p, "//") && !strings.HasSuffix(p, "/") {
		return p
	}
	var b strings.Builder
	b.Grow(len(p))
	prevSlash := false
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch == '/' {
			if prevSlash {
				continue
			}
			prevSlash = true
		} else {
			prevSlash = false
		}
		b.WriteByte(ch)
	}
	s := b.String()
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

// Start binds an ephemeral loopback listener (127.0.0.1:0) and serves until ctx
// is canceled, returning the bound address (e.g. "127.0.0.1:41234").
func (p *Proxy) Start(ctx context.Context) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("bridge: listen loopback: %w", err)
	}
	srv := &http.Server{
		Handler:           p.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	go func() {
		_ = srv.Serve(ln)
	}()
	return ln.Addr().String(), nil
}

func (p *Proxy) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeScrubbedJSON(w, http.StatusOK, map[string]any{"status": "ok"}, nil)
}

func (p *Proxy) authenticateRequest(r *http.Request) (vault.TokenScope, bool) {
	if p.tokens == nil {
		return vault.TokenScope{}, false
	}
	for _, tok := range extractAuthCandidates(r) {
		if scope, ok := p.tokens.Validate(tok); ok {
			return scope, true
		}
	}
	return vault.TokenScope{}, false
}

func extractAuthCandidates(r *http.Request) []string {
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		for _, existing := range out {
			if existing == v {
				return
			}
		}
		out = append(out, v)
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		add(auth[7:])
	}
	add(r.Header.Get("x-api-key"))
	add(r.Header.Get("x-goog-api-key"))
	return out
}

func extractBearerToken(r *http.Request) string {
	cands := extractAuthCandidates(r)
	if len(cands) == 0 {
		return ""
	}
	return cands[0]
}

func (p *Proxy) newScrubber() *vault.Scrubber {
	if p.store == nil {
		return vault.NewScrubber(nil)
	}
	return vault.NewScrubber(p.store.AllActiveSecrets())
}

const (
	maxBridgeRequestBodyBytes = 32 << 20
	maxUpstreamJSONBodyBytes  = 64 << 20
)

func readBoundedRequestBody(w http.ResponseWriter, r *http.Request, limit int64, scrubber *vault.Scrubber) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeBridgeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds maximum allowed size", scrubber)
			return nil, false
		}
		writeBridgeError(w, http.StatusBadRequest, "read_body_failed", err.Error(), scrubber)
		return nil, false
	}
	return bodyBytes, true
}

func readBoundedUpstreamBody(r io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("upstream response exceeds maximum allowed size (%d bytes)", limit)
	}
	return raw, nil
}

var errStreamErrorForwarded = errors.New("upstream stream error already forwarded")

func (p *Proxy) handleResponses(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	scope, providerID, provider, ok := p.authorizeProviderRequest(w, r, scrubber)
	if !ok {
		return
	}

	bodyBytes, ok := readBoundedRequestBody(w, r, maxBridgeRequestBodyBytes, scrubber)
	if !ok {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", err.Error(), scrubber)
		return
	}

	// Expand previous_response_id from local session-scoped history cache into
	// stateless input[] so store:false and non-OpenAI upstreams never break chains.
	if prevID := asString(req["previous_response_id"]); prevID != "" {
		if prevItems, found := p.respCache.GetForSession(scope.SessionID, prevID); found {
			curItems := normalizeInputItems(req["input"])
			merged := make([]any, 0, len(prevItems)+len(curItems))
			merged = append(merged, prevItems...)
			for _, ci := range curItems {
				merged = append(merged, ci)
			}
			req["input"] = merged
		}
		delete(req, "previous_response_id")
	}

	modelID, modelCfg := resolveModelConfig(provider, req)
	stream := asBool(req["stream"], false)

	upstreamResp, kind, kd, toolMap, ok := p.dispatchUpstreamForProtocol(w, r, scope, providerID, provider, modelCfg, req, stream, "responses", scrubber)
	if !ok {
		return
	}
	defer upstreamResp.Body.Close()

	respID, outputItems, usage, transErr := p.runCanonicalTranslator(w, kind, upstreamResp.Body, modelID, kd, toolMap, stream, scrubber)
	if transErr != nil {
		if !stream {
			writeBridgeError(w, http.StatusBadGateway, "translate_failed", transErr.Error(), scrubber)
			return
		}
		if !errors.Is(transErr, errStreamErrorForwarded) {
			flusher, _ := w.(http.Flusher)
			writeScrubbedSSEData(w, flusher, "response.failed", map[string]any{
				"type": "response.failed",
				"response": map[string]any{
					"id":     respID,
					"object": "response",
					"model":  modelID,
					"status": "failed",
					"error": map[string]any{
						"code":    "upstream_stream_error",
						"message": transErr.Error(),
					},
				},
			}, scrubber)
		}
		p.recordUsage(scope, providerID, modelID, usage)
		return
	}

	// Cache full turn items scoped by session for future previous_response_id expansion.
	if respID != "" {
		inItems := normalizeInputItems(req["input"])
		full := make([]any, 0, len(inItems)+len(outputItems))
		for _, it := range inItems {
			full = append(full, it)
		}
		full = append(full, outputItems...)
		p.respCache.PutForSession(scope.SessionID, respID, full)
	}

	// Record usage & notify callback.
	p.recordUsage(scope, providerID, modelID, usage)
}

func (p *Proxy) buildUpstreamRequest(
	ctx context.Context,
	kind string,
	provider vault.ProviderEntry,
	modelCfg *vault.ModelEntry,
	req map[string]any,
	apiKey string,
	keyDomain string,
	stream bool,
) (*http.Request, *outboundToolMap, error) {
	upReq, tm, _, _, err := p.buildUpstreamRequestWithOpts(ctx, kind, provider, modelCfg, req, apiKey, keyDomain, stream, false)
	return upReq, tm, err
}

func (p *Proxy) buildUpstreamRequestWithOpts(
	ctx context.Context,
	kind string,
	provider vault.ProviderEntry,
	modelCfg *vault.ModelEntry,
	req map[string]any,
	apiKey string,
	keyDomain string,
	stream bool,
	suppressClock bool,
) (*http.Request, *outboundToolMap, bool, bool, error) {
	modelID := asString(req["model"])
	var (
		targetURL      string
		payload        map[string]any
		toolMap        *outboundToolMap
		sentClock      bool
		sentPersistent bool
	)

	switch kind {
	case "openai_responses":
		path := provider.ResponsesPath
		if strings.TrimSpace(path) == "" {
			path = "/responses"
		}
		targetURL = joinBaseAndPath(provider.BaseURL, path)
		payload = shallowCloneMap(req)
		payload["store"] = false
		if sanitized := sanitizeResponsesInputForUpstream(payload["input"]); sanitized != nil {
			payload["input"] = sanitized
		}
		sanitizeResponsesPayloadStrictTools(payload)
		reasoningActive := false
		if reasoning, ok := payload["reasoning"].(map[string]any); ok {
			effort := normalizeOutboundReasoningEffort(asString(reasoning["effort"]))
			if effort == "none" {
				delete(payload, "reasoning")
			} else if effort == "persistent" {
				payload["reasoning"] = buildPersistentReasoningConfig()
				reasoningActive = true
				sentPersistent = true
			} else if effort != "" {
				rClone := shallowCloneMap(reasoning)
				rClone["effort"] = effort
				if asString(rClone["summary"]) == "" {
					rClone["summary"] = "auto"
				}
				payload["reasoning"] = rClone
				reasoningActive = true
			} else if hasPersistentReasoningConfig(reasoning) {
				reasoningActive = true
				sentPersistent = true
			}
		} else if effort := normalizeOutboundReasoningEffort(asString(payload["reasoning_effort"])); effort != "" {
			delete(payload, "reasoning_effort")
			if effort == "none" {
				delete(payload, "reasoning")
			} else if effort == "persistent" {
				payload["reasoning"] = buildPersistentReasoningConfig()
				reasoningActive = true
				sentPersistent = true
			} else {
				payload["reasoning"] = map[string]any{
					"effort":  effort,
					"summary": "auto",
				}
				reasoningActive = true
			}
		}
		if reasoningActive {
			delete(payload, "temperature")
			delete(payload, "top_p")
		}
		if sentPersistent && !suppressClock && isOpenAIOfficialHost(targetURL) {
			ensureClockTool(payload)
		}
		mergeCustomBodies(payload, provider.CustomBodies)
		if modelCfg != nil {
			mergeCustomBodies(payload, modelCfg.CustomBodies)
		}
		sentClock = hasClockTool(payload)
		if rm, ok := payload["reasoning"].(map[string]any); ok {
			sentPersistent = hasPersistentReasoningConfig(rm)
		} else {
			sentPersistent = false
		}
		if !sentPersistent && codexTurnMetadataHasPersistent(payload) {
			sentPersistent = true
		}

	case "openai_chat":
		path := provider.ChatPath
		if strings.TrimSpace(path) == "" {
			path = "/chat/completions"
		}
		targetURL = joinBaseAndPath(provider.BaseURL, path)
		payload, toolMap = buildChatCompletionsRequest(req, provider, modelCfg)

	case "anthropic":
		targetURL = joinBaseAndPath(provider.BaseURL, "/messages")
		payload, toolMap = buildAnthropicRequest(req, provider, modelCfg, keyDomain)

	case "google":
		action := ":generateContent"
		if stream {
			action = ":streamGenerateContent?alt=sse"
		}
		targetURL = joinBaseAndPath(provider.BaseURL, "/models/"+url.PathEscape(modelID)+action)
		payload, toolMap = p.buildGeminiRequest(req, provider, modelCfg, keyDomain)

	default:
		return nil, nil, false, false, fmt.Errorf("unsupported kind %q", kind)
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, false, false, err
	}
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, false, false, err
	}
	upReq.Header.Set("Content-Type", "application/json")
	if stream {
		upReq.Header.Set("Accept", "text/event-stream")
	}

	// Inject custom non-secret headers, model headers, secret headers, then vendor auth.
	for k, v := range provider.Headers {
		upReq.Header.Set(k, v)
	}
	if modelCfg != nil {
		for k, v := range modelCfg.Headers {
			upReq.Header.Set(k, v)
		}
	}
	for k, v := range provider.SecretHeaders {
		upReq.Header.Set(k, v)
	}

	switch kind {
	case "openai_responses", "openai_chat":
		if apiKey != "" {
			upReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	case "anthropic":
		upReq.Header.Set("anthropic-version", anthropicAPIVersion)
		if apiKey != "" {
			upReq.Header.Set("x-api-key", apiKey)
		}
	case "google":
		if apiKey != "" {
			if provider.Vertex {
				upReq.Header.Set("Authorization", "Bearer "+apiKey)
			} else {
				upReq.Header.Set("x-goog-api-key", apiKey)
			}
		}
	}

	return upReq, toolMap, sentClock, sentPersistent, nil
}

func (p *Proxy) passthroughResponsesStream(
	w http.ResponseWriter,
	upstreamBody io.Reader,
	scrubber *vault.Scrubber,
) (respID string, outputItems []any, usage UsageEvent, err error) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	sawFailed := false
	err = readSSEStream(upstreamBody, func(frame sseFrame) error {
		scrubbedData := scrubber.ScrubBytes([]byte(frame.Data))
		_ = writeSSEDataLines(w, frame.Event, scrubbedData)
		if flusher != nil {
			flusher.Flush()
		}

		trimmed := strings.TrimSpace(frame.Data)
		if trimmed == "" || trimmed == "[DONE]" {
			if frame.Event == "error" || frame.Event == "response.failed" {
				sawFailed = true
			}
			return nil
		}
		var ev map[string]any
		if json.Unmarshal([]byte(trimmed), &ev) == nil {
			evType := asString(ev["type"])
			if evType == "" {
				evType = frame.Event
			}
			switch evType {
			case "response.completed":
				if resp, ok := ev["response"].(map[string]any); ok {
					respID = asString(resp["id"])
					if out, ok := resp["output"].([]any); ok {
						outputItems = out
					}
					if u, ok := resp["usage"].(map[string]any); ok {
						extractResponsesUsage(u, &usage)
					}
				}
			case "response.failed", "error":
				sawFailed = true
			}
		} else if frame.Event == "error" || frame.Event == "response.failed" {
			sawFailed = true
		}
		return nil
	})
	if err == nil && sawFailed {
		return respID, outputItems, usage, errStreamErrorForwarded
	}
	return respID, outputItems, usage, err
}

func (p *Proxy) passthroughResponsesJSON(
	w http.ResponseWriter,
	raw []byte,
	scrubber *vault.Scrubber,
) (respID string, outputItems []any, usage UsageEvent, err error) {
	var resp map[string]any
	if json.Unmarshal(raw, &resp) == nil {
		respID = asString(resp["id"])
		if out, ok := resp["output"].([]any); ok {
			outputItems = out
		}
		if u, ok := resp["usage"].(map[string]any); ok {
			extractResponsesUsage(u, &usage)
		}
	}
	cleaned := scrubber.ScrubBytes(raw)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cleaned)
	return respID, outputItems, usage, nil
}

// handleCompact implements POST /p/{provider_id}/v1/responses/compact as a
// built-in fallback compactor (preventing openai/codex#62809 infinite loops on
// third-party providers that lack remote compaction).
func (p *Proxy) handleCompact(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	scope, _, _, ok := p.authorizeProviderRequest(w, r, scrubber)
	if !ok {
		return
	}
	_ = scope

	bodyBytes, ok := readBoundedRequestBody(w, r, maxBridgeRequestBodyBytes, scrubber)
	if !ok {
		return
	}
	var req map[string]any
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", err.Error(), scrubber)
		return
	}

	items := normalizeInputItems(req["input"])
	compacted, estIn, estOut := compactConversationItems(items, asString(req["instructions"]))

	respObj := map[string]any{
		"id":         newID("resp_cmp"),
		"object":     "response.compaction",
		"created_at": time.Now().Unix(),
		"model":      asString(req["model"]),
		"output":     compacted,
		"usage": map[string]any{
			"input_tokens":  estIn,
			"output_tokens": estOut,
			"total_tokens":  estIn + estOut,
		},
	}
	writeScrubbedJSON(w, http.StatusOK, respObj, scrubber)
}

func compactConversationItems(items []map[string]any, instructions string) ([]any, int64, int64) {
	const keepTail = 6
	var totalChars int
	for _, it := range items {
		b, _ := json.Marshal(it)
		totalChars += len(b)
	}
	estIn := int64(totalChars/4 + 1)

	if len(items) <= keepTail {
		out := make([]any, 0, len(items))
		for _, it := range items {
			out = append(out, it)
		}
		return out, estIn, estIn
	}

	// Walk cut backward so function_call / custom_tool_call items are never
	// orphaned from their corresponding outputs in the kept tail.
	callIdxByID := make(map[string]int, len(items))
	for i, it := range items {
		switch asString(it["type"]) {
		case "function_call", "custom_tool_call":
			cid := asString(it["call_id"])
			if cid == "" {
				cid = asString(it["id"])
			}
			if cid != "" {
				callIdxByID[cid] = i
			}
		}
	}
	cut := len(items) - keepTail
	for {
		newCut := cut
		for i := cut; i < len(items); i++ {
			switch asString(items[i]["type"]) {
			case "function_call_output", "custom_tool_call_output":
				cid := asString(items[i]["call_id"])
				if callPos, ok := callIdxByID[cid]; ok && callPos < newCut {
					newCut = callPos
				}
			}
		}
		if newCut == cut || newCut <= 0 {
			cut = newCut
			break
		}
		cut = newCut
	}
	if cut <= 0 {
		out := make([]any, 0, len(items))
		for _, it := range items {
			out = append(out, it)
		}
		return out, estIn, estIn
	}

	older := items[:cut]
	recent := items[cut:]

	var summary strings.Builder
	summary.WriteString("[MewHub Context Compaction Summary]\n")
	if strings.TrimSpace(instructions) != "" {
		summary.WriteString("Active goal context preserved.\n")
	}
	summary.WriteString(fmt.Sprintf("Compacted %d earlier turn items:\n", len(older)))
	for i, it := range older {
		if summary.Len() > 3200 {
			summary.WriteString(fmt.Sprintf("... (%d additional older items omitted)\n", len(older)-i))
			break
		}
		role := asString(it["role"])
		t := asString(it["type"])
		snippet := ""
		switch t {
		case "function_call", "custom_tool_call":
			snippet = fmt.Sprintf("called tool %s", asString(it["name"]))
		case "function_call_output", "custom_tool_call_output":
			snippet = truncateRunes(stringifyOutput(it["output"]), 140)
		case "reasoning":
			snippet = truncateRunes(extractReasoningText(it), 120)
		default:
			snippet = truncateRunes(extractPlainText(it["content"]), 180)
		}
		if snippet == "" {
			continue
		}
		label := role
		if label == "" {
			label = t
		}
		summary.WriteString(fmt.Sprintf("- [%s] %s\n", label, strings.ReplaceAll(snippet, "\n", " ")))
	}

	summaryText := summary.String()
	out := make([]any, 0, len(recent)+1)
	out = append(out, map[string]any{
		"id":     newID("msg_cmp"),
		"type":   "message",
		"role":   "user",
		"status": "completed",
		"content": []map[string]any{
			{
				"type": "input_text",
				"text": summaryText,
			},
		},
	})
	for _, it := range recent {
		out = append(out, it)
	}
	outBytes, _ := json.Marshal(out)
	estOut := int64(len(outBytes)/4 + 1)
	return out, estIn, estOut
}

func hopByHopHeaderSet(h http.Header) map[string]bool {
	s := map[string]bool{
		"connection":          true,
		"keep-alive":          true,
		"proxy-authenticate":  true,
		"proxy-authorization": true,
		"proxy-connection":    true,
		"te":                  true,
		"trailer":             true,
		"transfer-encoding":   true,
		"upgrade":             true,
	}
	for _, connVal := range h.Values("Connection") {
		for _, tok := range strings.Split(connVal, ",") {
			if t := strings.ToLower(strings.TrimSpace(tok)); t != "" {
				s[t] = true
			}
		}
	}
	return s
}

func shouldStripMCPRequestHeader(name string, hop map[string]bool) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if hop[lower] || strings.HasPrefix(lower, "proxy-") {
		return true
	}
	switch lower {
	case "authorization", "x-api-key", "x-goog-api-key", "host", "content-length", "accept-encoding":
		return true
	default:
		return false
	}
}

func shouldStripMCPResponseHeader(name string, hop map[string]bool) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if hop[lower] || strings.HasPrefix(lower, "proxy-") {
		return true
	}
	switch lower {
	case "content-length", "content-encoding", "transfer-encoding", "set-cookie":
		return true
	default:
		return false
	}
}

func canonicalRPCIDKey(raw any) string {
	if raw == nil {
		return ""
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return fmt.Sprint(raw)
	}
	return string(b)
}

// handleMCP proxies ANY /mcp/{mcp_id} requests outside the sandbox, injecting
// real MCPEntry.Headers and enforcing MCPEntry.DisabledTools on tools/list and
// tools/call (including JSON-RPC batch arrays).
func (p *Proxy) handleMCP(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	scope, ok := p.authenticateRequest(r)
	if !ok {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired MewHub session token", scrubber)
		return
	}
	if !p.allowMCPRate(scope.SessionID) {
		writeBridgeError(w, http.StatusTooManyRequests, "mcp_rate_limited", "session MCP request rate limit exceeded", scrubber)
		return
	}

	mcpID := r.PathValue("mcp_id")
	if p.store == nil {
		writeBridgeError(w, http.StatusServiceUnavailable, "vault_unavailable", "vault store is not initialized", scrubber)
		return
	}
	mcp, ok := p.store.GetMCP(mcpID)
	if !ok {
		writeBridgeError(w, http.StatusNotFound, "mcp_not_found", fmt.Sprintf("mcp %q not found", mcpID), scrubber)
		return
	}
	if !mcp.Enabled {
		writeBridgeError(w, http.StatusForbidden, "mcp_disabled", fmt.Sprintf("mcp %q is disabled", mcpID), scrubber)
		return
	}

	disabledSet := make(map[string]bool, len(mcp.DisabledTools))
	for _, dt := range mcp.DisabledTools {
		if t := strings.TrimSpace(dt); t != "" {
			disabledSet[t] = true
		}
	}

	var (
		reqBody          []byte
		rpcMethod        string
		isBatch          bool
		toolsListBatchID = make(map[string]bool)
		blockedBatchErrs []map[string]any
	)
	if r.Body != nil {
		var err error
		reqBody, err = io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if err != nil {
			writeBridgeError(w, http.StatusBadRequest, "read_body_failed", err.Error(), scrubber)
			return
		}
		trimmed := bytes.TrimSpace(reqBody)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			var batch []json.RawMessage
			if json.Unmarshal(trimmed, &batch) == nil {
				isBatch = true
				kept := make([]json.RawMessage, 0, len(batch))
				for _, elem := range batch {
					var rpc map[string]any
					if json.Unmarshal(elem, &rpc) != nil {
						kept = append(kept, elem)
						continue
					}
					method := asString(rpc["method"])
					if method == "tools/list" {
						if idKey := canonicalRPCIDKey(rpc["id"]); idKey != "" && idKey != "null" {
							toolsListBatchID[idKey] = true
						}
					}
					if method == "tools/call" && len(disabledSet) > 0 {
						if params, ok := rpc["params"].(map[string]any); ok {
							toolName := asString(params["name"])
							if disabledSet[toolName] {
								if rpc["id"] != nil {
									blockedBatchErrs = append(blockedBatchErrs, map[string]any{
										"jsonrpc": "2.0",
										"id":      rpc["id"],
										"error": map[string]any{
											"code":    -32601,
											"message": fmt.Sprintf("tool %q is disabled by MewHub MCP policy", toolName),
										},
									})
								}
								continue
							}
						}
					}
					kept = append(kept, elem)
				}
				if len(kept) == 0 {
					if len(blockedBatchErrs) == 0 {
						w.WriteHeader(http.StatusAccepted)
						return
					}
					writeScrubbedJSON(w, http.StatusOK, blockedBatchErrs, scrubber)
					return
				}
				if len(kept) != len(batch) {
					if rebuilt, err := json.Marshal(kept); err == nil {
						reqBody = rebuilt
					}
				}
			}
		} else if len(trimmed) > 0 {
			var rpc map[string]any
			if json.Unmarshal(trimmed, &rpc) == nil {
				rpcMethod = asString(rpc["method"])
				if rpcMethod == "tools/call" && len(disabledSet) > 0 {
					if params, ok := rpc["params"].(map[string]any); ok {
						toolName := asString(params["name"])
						if disabledSet[toolName] {
							writeScrubbedJSON(w, http.StatusOK, map[string]any{
								"jsonrpc": "2.0",
								"id":      rpc["id"],
								"error": map[string]any{
									"code":    -32601,
									"message": fmt.Sprintf("tool %q is disabled by MewHub MCP policy", toolName),
								},
							}, scrubber)
							return
						}
					}
				}
			}
		}
	}

	targetURL := mcp.URL
	if rest := r.PathValue("rest"); rest != "" {
		targetURL = joinBaseAndPath(mcp.URL, "/"+rest)
	}
	if r.URL.RawQuery != "" {
		if strings.Contains(targetURL, "?") {
			targetURL += "&" + r.URL.RawQuery
		} else {
			targetURL += "?" + r.URL.RawQuery
		}
	}

	client, err := p.clientForProvider(vault.ProviderEntry{})
	if err != nil {
		writeBridgeError(w, http.StatusBadGateway, "invalid_upstream_proxy", err.Error(), scrubber)
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(reqBody))
	if err != nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_mcp_url", err.Error(), scrubber)
		return
	}
	// Strip MewHub credentials (Authorization, x-api-key, x-goog-api-key),
	// Accept-Encoding (so Go transparently decompresses gzip before filtering
	// and scrubbing), and hop-by-hop headers before forwarding externally.
	reqHop := hopByHopHeaderSet(r.Header)
	for k, vals := range r.Header {
		if shouldStripMCPRequestHeader(k, reqHop) {
			continue
		}
		for _, v := range vals {
			upReq.Header.Add(k, v)
		}
	}
	// Inject real MCP credentials outside sandbox.
	for k, v := range mcp.Headers {
		upReq.Header.Set(k, v)
	}

	resp, err := client.Do(upReq)
	if err != nil {
		writeBridgeError(w, http.StatusBadGateway, "mcp_upstream_error", err.Error(), scrubber)
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	isSSE := strings.Contains(strings.ToLower(ct), "text/event-stream")

	respHop := hopByHopHeaderSet(resp.Header)
	for k, vals := range resp.Header {
		if shouldStripMCPResponseHeader(k, respHop) {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}

	filterPayload := func(raw []byte) []byte {
		if len(disabledSet) == 0 && len(blockedBatchErrs) == 0 {
			return raw
		}
		if isBatch {
			if filtered, ok := filterMCPBatchResponseJSON(raw, toolsListBatchID, disabledSet, blockedBatchErrs); ok {
				return filtered
			}
			return raw
		}
		if rpcMethod == "tools/list" && len(disabledSet) > 0 {
			if filtered, ok := filterMCPToolsListJSON(raw, disabledSet); ok {
				return filtered
			}
		}
		return raw
	}

	if isSSE {
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		_ = readSSEStream(resp.Body, func(frame sseFrame) error {
			data := filterPayload([]byte(frame.Data))
			scrubbed := scrubber.ScrubBytes(data)
			_ = writeSSEDataLines(w, frame.Event, scrubbed)
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		})
		return
	}

	rawResp, err := readBoundedUpstreamBody(resp.Body, maxBridgeRequestBodyBytes)
	if err != nil {
		writeBridgeError(w, http.StatusBadGateway, "mcp_read_error", err.Error(), scrubber)
		return
	}
	rawResp = filterPayload(rawResp)
	cleaned := scrubber.ScrubBytes(rawResp)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(cleaned)
}

func filterMCPBatchResponseJSON(raw []byte, toolsListIDs map[string]bool, disabled map[string]bool, blockedErrs []map[string]any) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var arr []any
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, false
	}
	changed := false
	for i, elem := range arr {
		doc, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		idKey := canonicalRPCIDKey(doc["id"])
		if len(disabled) > 0 && (toolsListIDs[idKey] || len(toolsListIDs) == 0) {
			if filterMCPToolsListDoc(doc, disabled) {
				arr[i] = doc
				changed = true
			}
		}
	}
	for _, be := range blockedErrs {
		arr = append(arr, be)
		changed = true
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(arr)
	if err != nil {
		return nil, false
	}
	return out, true
}

func filterMCPToolsListDoc(doc map[string]any, disabled map[string]bool) bool {
	result, ok := doc["result"].(map[string]any)
	if !ok {
		return false
	}
	tools, ok := result["tools"].([]any)
	if !ok {
		return false
	}
	kept := make([]any, 0, len(tools))
	for _, rt := range tools {
		tm, ok := rt.(map[string]any)
		if !ok {
			kept = append(kept, rt)
			continue
		}
		if disabled[asString(tm["name"])] {
			continue
		}
		kept = append(kept, rt)
	}
	result["tools"] = kept
	return true
}

func filterMCPToolsListJSON(raw []byte, disabled map[string]bool) ([]byte, bool) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, false
	}
	if !filterMCPToolsListDoc(doc, disabled) {
		return nil, false
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return out, true
}

func (p *Proxy) allowMCPRate(sessionID string) bool {
	const (
		maxReqPerMinute = 120
		window          = time.Minute
	)
	now := time.Now()
	cutoff := now.Add(-window)

	p.mcpRateMu.Lock()
	defer p.mcpRateMu.Unlock()

	if now.Sub(p.mcpRateLastSweep) >= window || len(p.mcpRateWin) > 128 {
		p.mcpRateLastSweep = now
		for sid, hits := range p.mcpRateWin {
			kept := hits[:0]
			for _, t := range hits {
				if t.After(cutoff) {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(p.mcpRateWin, sid)
			} else {
				p.mcpRateWin[sid] = kept
			}
		}
	}

	ts := p.mcpRateWin[sessionID]
	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxReqPerMinute {
		p.mcpRateWin[sessionID] = kept
		return false
	}
	p.mcpRateWin[sessionID] = append(kept, now)
	return true
}

func (p *Proxy) stickyKeyIndex(sessionID, providerID string, keyCount int) int {
	if keyCount <= 1 {
		return 0
	}
	p.stickyMu.Lock()
	defer p.stickyMu.Unlock()
	idx := p.stickyIdx[sessionID+":"+providerID]
	if idx < 0 || idx >= keyCount {
		idx = 0
	}
	return idx
}

func (p *Proxy) setStickyKeyIndex(sessionID, providerID string, idx int) {
	p.stickyMu.Lock()
	defer p.stickyMu.Unlock()
	p.stickyIdx[sessionID+":"+providerID] = idx
}

func (p *Proxy) effectiveProxyURL(provider vault.ProviderEntry) string {
	rawProxy := strings.TrimSpace(provider.UpstreamProxy)
	if rawProxy != "" {
		return rawProxy
	}
	p.proxyMu.RLock()
	defer p.proxyMu.RUnlock()
	return p.defaultUpstreamProxy
}

const maxCachedProxyClients = 64

func (p *Proxy) clientForProvider(provider vault.ProviderEntry) (*http.Client, error) {
	rawProxy := strings.TrimSpace(provider.UpstreamProxy)
	p.proxyMu.RLock()
	if rawProxy == "" {
		rawProxy = p.defaultUpstreamProxy
	}
	if rawProxy == "" {
		p.proxyMu.RUnlock()
		return p.baseClient, nil
	}
	if cached, ok := p.proxyClients[rawProxy]; ok {
		p.proxyMu.RUnlock()
		return cached, nil
	}
	p.proxyMu.RUnlock()

	client, err := buildProxyClient(rawProxy)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream proxy configuration: %w", err)
	}

	p.proxyMu.Lock()
	defer p.proxyMu.Unlock()
	if existing, ok := p.proxyClients[rawProxy]; ok {
		client.CloseIdleConnections()
		return existing, nil
	}
	if p.proxyClients == nil {
		p.proxyClients = make(map[string]*http.Client)
	}
	p.proxyClients[rawProxy] = client
	p.proxyClientOrder = append(p.proxyClientOrder, rawProxy)
	for len(p.proxyClientOrder) > maxCachedProxyClients {
		evict := p.proxyClientOrder[0]
		p.proxyClientOrder = p.proxyClientOrder[1:]
		if old, ok := p.proxyClients[evict]; ok {
			old.CloseIdleConnections()
			delete(p.proxyClients, evict)
		}
	}
	return client, nil
}

func buildProxyClient(rawURL string) (*http.Client, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("bridge: parse proxy url: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme == "" || strings.TrimSpace(u.Host) == "" {
		return nil, fmt.Errorf("bridge: proxy url missing scheme or host")
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 10 * time.Minute
	switch scheme {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
	case "socks5", "socks5h":
		var auth *xproxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &xproxy.Auth{
				User:     u.User.Username(),
				Password: pw,
			}
		}
		addr := u.Host
		if u.Port() == "" {
			addr = net.JoinHostPort(u.Hostname(), "1080")
		}
		baseDialer := &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		dialer, err := xproxy.SOCKS5("tcp", addr, auth, baseDialer)
		if err != nil {
			return nil, fmt.Errorf("bridge: create socks5 dialer: %w", err)
		}
		// Never let ambient HTTP_PROXY env vars override an explicit SOCKS5 proxy.
		tr.Proxy = nil
		if ctxDialer, ok := dialer.(xproxy.ContextDialer); ok {
			tr.DialContext = ctxDialer.DialContext
		} else {
			tr.DialContext = func(_ context.Context, network, address string) (net.Conn, error) {
				return dialer.Dial(network, address)
			}
		}
	default:
		return nil, fmt.Errorf("bridge: unsupported proxy scheme %q", scheme)
	}

	return &http.Client{
		Transport: tr,
	}, nil
}

func normalizeProviderKind(provider vault.ProviderEntry) string {
	k := strings.ToLower(strings.TrimSpace(provider.Kind))
	if provider.Vertex {
		return "google"
	}
	switch k {
	case "google", "gemini", "vertex":
		return "google"
	case "anthropic", "claude":
		return "anthropic"
	case "openai_responses", "responses":
		return "openai_responses"
	case "openai_chat", "chat":
		return "openai_chat"
	case "openai", "openrouter", "deepseek", "zhipu", "moonshot", "dashscope", "volc", "siliconflow", "xai", "azure", "custom":
		if provider.UseResponsesAPI {
			return "openai_responses"
		}
		return "openai_chat"
	default:
		if provider.UseResponsesAPI {
			return "openai_responses"
		}
		return "openai_chat"
	}
}

func shouldFailoverStatus(code int) bool {
	return code == http.StatusUnauthorized ||
		code == http.StatusPaymentRequired ||
		code == http.StatusForbidden ||
		code == http.StatusTooManyRequests ||
		code >= 500
}

func extractResponsesUsage(u map[string]any, dst *UsageEvent) {
	if v := asInt64(u["input_tokens"]); v > 0 {
		dst.InputTokens = v
	}
	if v := asInt64(u["output_tokens"]); v > 0 {
		dst.OutputTokens = v
	}
	if d, ok := u["input_tokens_details"].(map[string]any); ok {
		if v := asInt64(d["cached_tokens"]); v > 0 {
			dst.CachedTokens = v
		}
	}
	if d, ok := u["output_tokens_details"].(map[string]any); ok {
		if v := asInt64(d["reasoning_tokens"]); v > 0 {
			dst.ReasoningTokens = v
		}
	}
}

func writeBridgeError(w http.ResponseWriter, status int, code, msg string, scrubber *vault.Scrubber) {
	writeScrubbedJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":    code,
			"type":    code,
			"message": msg,
		},
	}, scrubber)
}

func normalizeInputItems(raw any) []map[string]any {
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil
		}
		return []map[string]any{{"type": "message", "role": "user", "content": v}}
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, elem := range v {
			if m, ok := elem.(map[string]any); ok {
				out = append(out, m)
			} else if s, ok := elem.(string); ok {
				out = append(out, map[string]any{"type": "message", "role": "user", "content": s})
			}
		}
		return out
	default:
		return nil
	}
}

// sanitizeResponsesInputForUpstream drops reasoning items carrying foreign
// MewHub signature envelopes (Anthropic/Gemini), synthetic rs_* IDs without
// encrypted_content, or lacking both id and encrypted_content, which OpenAI
// Responses rejects with 400 when store=false.
func sanitizeResponsesInputForUpstream(raw any) any {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []any
	for i, elem := range items {
		m, isMap := elem.(map[string]any)
		drop := false
		if isMap && asString(m["type"]) == "reasoning" {
			enc := asString(m["encrypted_content"])
			id := asString(m["id"])
			if strings.HasPrefix(enc, sigEnvelopePrefix) || (enc == "" && (id == "" || strings.HasPrefix(id, "rs_"))) {
				drop = true
			}
		}
		if drop {
			if out == nil {
				out = make([]any, 0, len(items)-1)
				out = append(out, items[:i]...)
			}
			continue
		}
		if out != nil {
			out = append(out, elem)
		}
	}
	if out == nil {
		return nil
	}
	return out
}

func extractReasoningText(item map[string]any) string {
	if s := asString(item["text"]); s != "" {
		return s
	}
	switch summary := item["summary"].(type) {
	case []any:
		var b strings.Builder
		for _, elem := range summary {
			if m, ok := elem.(map[string]any); ok {
				if txt := asString(m["text"]); txt != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(txt)
				}
			}
		}
		return b.String()
	case []map[string]any:
		var b strings.Builder
		for _, m := range summary {
			if txt := asString(m["text"]); txt != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(txt)
			}
		}
		return b.String()
	}
	return ""
}

func extractPlainText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, raw := range c {
			if m, ok := raw.(map[string]any); ok {
				if txt := asString(m["text"]); txt != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(txt)
				}
			}
		}
		return b.String()
	case []map[string]any:
		var b strings.Builder
		for _, m := range c {
			if txt := asString(m["text"]); txt != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(txt)
			}
		}
		return b.String()
	default:
		return ""
	}
}

func stringifyOutput(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case nil:
		return ""
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val)
		}
		return string(b)
	}
}

func parseJSONObjectOrEmpty(s string) map[string]any {
	s = strings.TrimSpace(s)
	if s == "" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil || m == nil {
		return map[string]any{"_raw": s}
	}
	return m
}

func parseDataURI(uri string) (mediaType, b64 string, ok bool) {
	if !strings.HasPrefix(uri, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(uri, "data:")
	meta, data, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}
	if !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	return strings.TrimSuffix(meta, ";base64"), data, true
}

func isHostedOpenAITool(toolType string) bool {
	switch strings.ToLower(strings.TrimSpace(toolType)) {
	case "web_search", "web_search_preview", "web_search_preview_2025_03_11", "image_generation", "code_interpreter", "file_search", "clock":
		return true
	default:
		return false
	}
}

func buildPersistentReasoningConfig() map[string]any {
	return map[string]any{
		"experimental": map[string]any{
			"persistent": map[string]any{
				"deadline": "24h",
			},
		},
		"summary": "auto",
	}
}

func hasPersistentReasoningConfig(reasoning map[string]any) bool {
	if reasoning == nil {
		return false
	}
	exp, ok := reasoning["experimental"].(map[string]any)
	if !ok || exp == nil {
		return false
	}
	_, hasPersistent := exp["persistent"]
	return hasPersistent
}

func codexTurnMetadataHasPersistent(payload map[string]any) bool {
	cm, ok := payload["client_metadata"].(map[string]any)
	if !ok || cm == nil {
		return false
	}
	rawMeta := strings.TrimSpace(asString(cm["x-codex-turn-metadata"]))
	if rawMeta == "" {
		return false
	}
	var meta map[string]any
	if json.Unmarshal([]byte(rawMeta), &meta) != nil || meta == nil {
		return false
	}
	return normalizeOutboundReasoningEffort(asString(meta["reasoning_effort"])) == "persistent"
}

func isOpenAIOfficialHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "api.openai.com")
}

func hasClockTool(payload map[string]any) bool {
	tools, ok := payload["tools"].([]any)
	if !ok {
		return false
	}
	for _, rt := range tools {
		if m, ok := rt.(map[string]any); ok && strings.EqualFold(strings.TrimSpace(asString(m["type"])), "clock") {
			return true
		}
	}
	return false
}

func ensureClockTool(payload map[string]any) {
	if hasClockTool(payload) {
		return
	}
	clockTool := map[string]any{"type": "clock"}
	if rawTools, ok := payload["tools"].([]any); ok {
		next := make([]any, len(rawTools), len(rawTools)+1)
		copy(next, rawTools)
		next = append(next, clockTool)
		payload["tools"] = next
		return
	}
	payload["tools"] = []any{clockTool}
}

func mergeCustomBodies(dst map[string]any, custom map[string]any) {
	for k, v := range custom {
		if v == nil {
			delete(dst, k)
		} else {
			dst[k] = v
		}
	}
}

func shallowCloneMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func joinBaseAndPath(base, suffix string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if suffix == "" {
		return base
	}
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	return base + suffix
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asBool(v any, fallback bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	default:
		return 0
	}
}

func normalizeOutboundReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "ultra":
		return "xhigh"
	case "persist", "persistent":
		return "persistent"
	case "middle", "moddle":
		return "medium"
	default:
		return normalizeReasoningEffort(effort)
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
