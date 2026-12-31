package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mizaawa/mewhub/server/internal/vault"
)

// normalizeReasoningEffort normalizes known reasoning effort levels (including
// max and persistent aliases) to lowercase and returns "" for empty or unrecognized values.
func normalizeReasoningEffort(effort string) string {
	switch v := strings.ToLower(strings.TrimSpace(effort)); v {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "persistent":
		return v
	case "persist":
		return "persistent"
	default:
		return ""
	}
}

func anthropicBudgetToEffort(budget int64) string {
	switch {
	case budget <= 0:
		return "none"
	case budget <= 1024:
		return "minimal"
	case budget <= 2048:
		return "low"
	case budget <= 6144:
		return "medium"
	case budget <= 16384:
		return "high"
	case budget <= 28672:
		return "xhigh"
	default:
		return "max"
	}
}

func effortToGeminiThinkingLevel(effort string) string {
	switch normalizeReasoningEffort(effort) {
	case "minimal":
		return "MINIMAL"
	case "low":
		return "LOW"
	case "medium":
		return "MEDIUM"
	case "high", "xhigh", "max", "persistent":
		return "HIGH"
	default:
		return ""
	}
}

func (p *Proxy) authorizeProviderRequest(
	w http.ResponseWriter,
	r *http.Request,
	scrubber *vault.Scrubber,
) (scope vault.TokenScope, providerID string, provider vault.ProviderEntry, ok bool) {
	scope, authed := p.authenticateRequest(r)
	if !authed {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired MewHub session token", scrubber)
		return scope, "", provider, false
	}

	providerID = r.PathValue("provider_id")
	if len(scope.AllowedProviders) > 0 {
		allowed := slices.Contains(scope.AllowedProviders, providerID)
		if !allowed && p.store != nil {
			canonicalID := p.store.ResolveProviderID(providerID)
			allowed = slices.Contains(scope.AllowedProviders, canonicalID)
			if !allowed && canonicalID != "" {
				for _, ap := range scope.AllowedProviders {
					if p.store.ResolveProviderID(ap) == canonicalID {
						allowed = true
						break
					}
				}
			}
		}
		if !allowed {
			writeBridgeError(w, http.StatusForbidden, "provider_not_allowed", "provider not allowed for this session token", scrubber)
			return scope, "", provider, false
		}
	}

	if err := p.tokens.CheckBudget(scope.SessionID); err != nil {
		writeBridgeError(w, http.StatusPaymentRequired, "mewhub_budget_exceeded", err.Error(), scrubber)
		return scope, "", provider, false
	}

	if p.store == nil {
		writeBridgeError(w, http.StatusServiceUnavailable, "vault_unavailable", "vault store is not initialized", scrubber)
		return scope, "", provider, false
	}
	provider, found := p.store.GetProvider(providerID)
	if !found {
		writeBridgeError(w, http.StatusNotFound, "provider_not_found", fmt.Sprintf("provider %q not found in vault", providerID), scrubber)
		return scope, "", provider, false
	}
	return scope, providerID, provider, true
}

func resolveModelConfig(provider vault.ProviderEntry, req map[string]any) (string, *vault.ModelEntry) {
	rawModel := asString(req["model"])
	modelID := strings.TrimSpace(rawModel)
	if modelID != rawModel {
		req["model"] = modelID
	}
	var modelCfg *vault.ModelEntry
	for i := range provider.Models {
		if provider.Models[i].ID == modelID || (provider.Models[i].LocalID != "" && provider.Models[i].LocalID == modelID) || slices.Contains(provider.Models[i].AliasLocalIDs, modelID) {
			m := provider.Models[i]
			modelCfg = &m
			if m.ID != "" && m.ID != modelID {
				modelID = m.ID
				req["model"] = modelID
			}
			break
		}
	}
	return modelID, modelCfg
}

func (p *Proxy) dispatchUpstream(
	w http.ResponseWriter,
	r *http.Request,
	scope vault.TokenScope,
	providerID string,
	provider vault.ProviderEntry,
	modelCfg *vault.ModelEntry,
	req map[string]any,
	stream bool,
	scrubber *vault.Scrubber,
) (upstreamResp *http.Response, kind string, keyDomain string, toolMap *outboundToolMap, ok bool) {
	return p.dispatchUpstreamForProtocol(w, r, scope, providerID, provider, modelCfg, req, stream, "responses", scrubber)
}

func reqReasoningEffort(req map[string]any) string {
	if rm, ok := req["reasoning"].(map[string]any); ok {
		if e := normalizeOutboundReasoningEffort(asString(rm["effort"])); e != "" {
			return e
		}
	}
	return normalizeOutboundReasoningEffort(asString(req["reasoning_effort"]))
}

func rewriteCodexTurnMetadataEffort(req, cp map[string]any, newEffort string) {
	cm, ok := req["client_metadata"].(map[string]any)
	if !ok || cm == nil {
		return
	}
	rawMeta := strings.TrimSpace(asString(cm["x-codex-turn-metadata"]))
	if rawMeta == "" {
		return
	}
	dec := json.NewDecoder(strings.NewReader(rawMeta))
	dec.UseNumber()
	var meta map[string]any
	if err := dec.Decode(&meta); err != nil || meta == nil {
		return
	}
	if _, hasEffort := meta["reasoning_effort"]; !hasEffort {
		return
	}
	meta["reasoning_effort"] = newEffort
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(meta); err != nil {
		return
	}
	cmCopy := shallowCloneMap(cm)
	cmCopy["x-codex-turn-metadata"] = strings.TrimSuffix(buf.String(), "\n")
	cp["client_metadata"] = cmCopy
}

func cloneReqWithEffort(req map[string]any, newEffort string) map[string]any {
	cp := shallowCloneMap(req)
	if rm, ok := req["reasoning"].(map[string]any); ok {
		rmCopy := shallowCloneMap(rm)
		rmCopy["effort"] = newEffort
		cp["reasoning"] = rmCopy
	} else {
		cp["reasoning"] = map[string]any{"effort": newEffort, "summary": "auto"}
		delete(cp, "reasoning_effort")
	}
	rewriteCodexTurnMetadataEffort(req, cp, newEffort)
	return cp
}

func cloneReqWithReplacementEffort(req map[string]any, newEffort string) map[string]any {
	cp := shallowCloneMap(req)
	cp["reasoning"] = map[string]any{"effort": newEffort, "summary": "auto"}
	delete(cp, "reasoning_effort")
	rewriteCodexTurnMetadataEffort(req, cp, newEffort)
	return cp
}

func cloneReqWithoutClockTool(req map[string]any) map[string]any {
	rawTools, ok := req["tools"].([]any)
	if !ok || len(rawTools) == 0 {
		return req
	}
	cp := shallowCloneMap(req)
	filtered := make([]any, 0, len(rawTools))
	for _, rt := range rawTools {
		if m, ok := rt.(map[string]any); ok && strings.EqualFold(strings.TrimSpace(asString(m["type"])), "clock") {
			continue
		}
		filtered = append(filtered, rt)
	}
	if len(filtered) == 0 {
		delete(cp, "tools")
	} else {
		cp["tools"] = filtered
	}
	return cp
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func containsWordToken(s, word string) bool {
	if word == "" {
		return false
	}
	for off := 0; off < len(s); {
		idx := strings.Index(s[off:], word)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(word)
		leftOK := start == 0 || !isWordChar(s[start-1])
		rightOK := end == len(s) || !isWordChar(s[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

func isUnsupportedClockToolError(status int, rawErr []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(string(rawErr))
	return strings.Contains(lower, "clock") || strings.Contains(lower, "unsupported_tool_type")
}

func isUnsupportedPersistentReasoningError(status int, rawErr []byte, hasClock bool) bool {
	if status != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(string(rawErr))
	if strings.Contains(lower, "persistent") || strings.Contains(lower, "experimental") || strings.Contains(lower, "reasoning") {
		return true
	}
	// Some gateways return unsupported_tool_type or mention clock for experimental
	// persistent reasoning even when no clock tool is attached (model-level rejection).
	return !hasClock && (strings.Contains(lower, "unsupported_tool_type") || strings.Contains(lower, "clock"))
}

func isUnsupportedEffortValueError(status int, rawErr []byte, value string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(string(rawErr))
	if !containsWordToken(lower, strings.ToLower(value)) {
		return false
	}
	return strings.Contains(lower, "effort") ||
		strings.Contains(lower, "reasoning") ||
		strings.Contains(lower, "thinking") ||
		strings.Contains(lower, "not support") ||
		strings.Contains(lower, "unsupported") ||
		strings.Contains(lower, "invalid")
}

func isUnsupportedMinimalEffortError(status int, rawErr []byte) bool {
	return isUnsupportedEffortValueError(status, rawErr, "minimal")
}

func isModelNotFoundError(status int, rawErr []byte) bool {
	if status != http.StatusNotFound {
		return false
	}
	lower := strings.ToLower(string(rawErr))
	return strings.Contains(lower, "model_not_found") ||
		strings.Contains(lower, "not supported by any configured account") ||
		(strings.Contains(lower, "model") && strings.Contains(lower, "not found"))
}

func fallbackConfiguredModel(provider vault.ProviderEntry, requested string) (string, *vault.ModelEntry, bool) {
	if len(provider.Models) == 0 {
		return "", nil, false
	}
	reqTrim := strings.TrimSpace(requested)
	for i := range provider.Models {
		m := provider.Models[i]
		if m.ID == reqTrim || (m.LocalID != "" && m.LocalID == reqTrim) || slices.Contains(m.AliasLocalIDs, reqTrim) {
			return "", nil, false // Explicitly configured; never rewrite to a different model.
		}
	}
	for i := range provider.Models {
		m := provider.Models[i]
		id := strings.TrimSpace(m.ID)
		if id == "" {
			id = strings.TrimSpace(m.LocalID)
		}
		if id != "" {
			mCopy := m
			return id, &mCopy, true
		}
	}
	return "", nil, false
}

func isTransientStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable
}

func waitTransientBackoff(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func extractUpstreamErrorInfo(status int, ct string, body []byte) (msg, errType, errCode string) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		// Use json.Decoder so hybrid JSON+SSE error bodies (e.g. `{...}event: response.failed\n...`)
		// parse the leading JSON object cleanly.
		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(&doc); err == nil {
			if eObj, ok := doc["error"].(map[string]any); ok {
				msg = strings.TrimSpace(asString(eObj["message"]))
				errType = strings.TrimSpace(asString(eObj["type"]))
				errCode = strings.TrimSpace(asString(eObj["code"]))
			} else if eStr := strings.TrimSpace(asString(doc["error"])); eStr != "" {
				msg = eStr
			} else {
				msg = strings.TrimSpace(asString(doc["message"]))
				errType = strings.TrimSpace(asString(doc["type"]))
			}
		}
	}
	if msg == "" {
		rawText := string(trimmed)
		lowerCT := strings.ToLower(ct)
		if strings.Contains(lowerCT, "html") || looksLikeHTML(trimmed) {
			if title := extractHTMLTitle(rawText); title != "" {
				msg = title
			} else {
				msg = stripHTMLToText(rawText)
			}
		} else {
			msg = rawText
		}
		msg = strings.TrimSpace(truncateRunes(msg, 400))
	}
	if msg == "" {
		msg = fmt.Sprintf("upstream returned HTTP %d", status)
	}
	if errType == "" {
		switch status {
		case http.StatusBadRequest:
			errType = "invalid_request_error"
		case http.StatusUnauthorized:
			errType = "authentication_error"
		case http.StatusForbidden:
			errType = "permission_error"
		case http.StatusNotFound:
			errType = "not_found_error"
		case http.StatusTooManyRequests:
			errType = "rate_limit_error"
		default:
			if status >= 500 {
				errType = "upstream_error"
			} else {
				errType = "api_error"
			}
		}
	}
	if errCode == "" {
		errCode = errType
	}
	return msg, errType, errCode
}

func geminiStatusFromHTTP(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		if status >= 500 {
			return "UNAVAILABLE"
		}
		return "INTERNAL"
	}
}

func writeNormalizedUpstreamError(
	w http.ResponseWriter,
	protocol string,
	status int,
	ct string,
	scrubbedBody []byte,
	scrubber *vault.Scrubber,
) {
	msg, errType, errCode := extractUpstreamErrorInfo(status, ct, scrubbedBody)
	switch protocol {
	case "anthropic":
		writeScrubbedJSON(w, status, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    errType,
				"message": msg,
			},
		}, scrubber)
	case "gemini":
		writeScrubbedJSON(w, status, map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": msg,
				"status":  geminiStatusFromHTTP(status),
			},
		}, scrubber)
	default:
		writeScrubbedJSON(w, status, map[string]any{
			"error": map[string]any{
				"code":    errCode,
				"type":    errType,
				"message": msg,
			},
		}, scrubber)
	}
}

func (p *Proxy) dispatchUpstreamForProtocol(
	w http.ResponseWriter,
	r *http.Request,
	scope vault.TokenScope,
	providerID string,
	provider vault.ProviderEntry,
	modelCfg *vault.ModelEntry,
	req map[string]any,
	stream bool,
	inboundProtocol string,
	scrubber *vault.Scrubber,
) (upstreamResp *http.Response, kind string, keyDomain string, toolMap *outboundToolMap, ok bool) {
	kind = normalizeProviderKind(provider)
	keys := provider.Keys
	if len(keys) == 0 {
		keys = []string{""}
	}
	client, clientErr := p.clientForProvider(provider)
	if clientErr != nil {
		writeBridgeError(w, http.StatusBadGateway, "invalid_upstream_proxy", clientErr.Error(), scrubber)
		return nil, "", "", nil, false
	}

	curReq := req
	curModelCfg := modelCfg
	stripClock := false
	retriedClock := false
	retriedPersistent := false
	retriedMax := false
	retriedXHigh := false
	retriedMinimal := false
	retriedModelFallback := false
	retriedTransient := false

	for {
		startIdx := p.stickyKeyIndex(scope.SessionID, providerID, len(keys))
		var (
			usedKey        string
			usedKeyIdx     int
			sentClock      bool
			sentPersistent bool
		)
		upstreamResp = nil

		for attempt := 0; attempt < len(keys); attempt++ {
			idx := (startIdx + attempt) % len(keys)
			apiKey := keys[idx]
			kd := keyDomainHash(providerID, apiKey)

			upReq, tm, reqHasClock, reqHasPersistent, buildErr := p.buildUpstreamRequestWithOpts(r.Context(), kind, provider, curModelCfg, curReq, apiKey, kd, stream, stripClock)
			if buildErr != nil {
				writeBridgeError(w, http.StatusBadRequest, "build_request_failed", buildErr.Error(), scrubber)
				return nil, "", "", nil, false
			}
			toolMap = tm
			sentClock = reqHasClock
			sentPersistent = reqHasPersistent

			resp, doErr := client.Do(upReq)
			if doErr != nil {
				if attempt+1 < len(keys) {
					continue
				}
				writeBridgeError(w, http.StatusBadGateway, "upstream_unreachable", doErr.Error(), scrubber)
				return nil, "", "", nil, false
			}

			if shouldFailoverStatus(resp.StatusCode) && attempt+1 < len(keys) {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				continue
			}

			upstreamResp = resp
			usedKey = apiKey
			usedKeyIdx = idx
			break
		}

		if upstreamResp == nil {
			writeBridgeError(w, http.StatusBadGateway, "upstream_failed", "no upstream response available", scrubber)
			return nil, "", "", nil, false
		}

		if upstreamResp.StatusCode < 400 {
			// Only update sticky key index when the key returned a healthy response.
			p.setStickyKeyIndex(scope.SessionID, providerID, usedKeyIdx)
			return upstreamResp, kind, keyDomainHash(providerID, usedKey), toolMap, true
		}

		// Retry once on transient 502/503 with bounded backoff.
		if isTransientStatus(upstreamResp.StatusCode) && !retriedTransient {
			_, _ = io.Copy(io.Discard, io.LimitReader(upstreamResp.Body, 4096))
			_ = upstreamResp.Body.Close()
			retriedTransient = true
			if waitTransientBackoff(r.Context(), 150*time.Millisecond) {
				continue
			}
			writeBridgeError(w, http.StatusBadGateway, "upstream_canceled", "request canceled while retrying transient upstream error", scrubber)
			return nil, "", "", nil, false
		}

		rawErr, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 1<<20))
		ct := upstreamResp.Header.Get("Content-Type")
		status := upstreamResp.StatusCode
		_ = upstreamResp.Body.Close()

		// Retry once immediately without the hosted clock tool if upstream rejects it.
		if !retriedClock && sentClock && isUnsupportedClockToolError(status, rawErr) {
			retriedClock = true
			stripClock = true
			curReq = cloneReqWithoutClockTool(curReq)
			continue
		}

		// Retry stepping down experimental persistent reasoning to standard effort "max"
		// (which chains cleanly into max -> xhigh -> high below).
		if !retriedPersistent && sentPersistent && isUnsupportedPersistentReasoningError(status, rawErr, sentClock) {
			retriedPersistent = true
			curReq = cloneReqWithReplacementEffort(curReq, "max")
			continue
		}

		eff := reqReasoningEffort(curReq)
		if eff == "persistent" && kind == "openai_chat" {
			eff = "max"
		}
		if !retriedMax && eff == "max" && isUnsupportedEffortValueError(status, rawErr, "max") {
			retriedMax = true
			curReq = cloneReqWithEffort(curReq, "xhigh")
			continue
		}
		if !retriedXHigh && eff == "xhigh" && isUnsupportedEffortValueError(status, rawErr, "xhigh") {
			retriedXHigh = true
			curReq = cloneReqWithEffort(curReq, "high")
			continue
		}

		// Retry once mapping reasoning effort "minimal" -> "low" when upstream rejects "minimal".
		if !retriedMinimal && eff == "minimal" && isUnsupportedMinimalEffortError(status, rawErr) {
			retriedMinimal = true
			curReq = cloneReqWithEffort(curReq, "low")
			continue
		}

		// Retry once using the first configured model if upstream reports 404 model_not_found
		// for an unconfigured helper model alias.
		if !retriedModelFallback && isModelNotFoundError(status, rawErr) {
			if fbID, fbCfg, found := fallbackConfiguredModel(provider, asString(curReq["model"])); found {
				retriedModelFallback = true
				cp := shallowCloneMap(curReq)
				cp["model"] = fbID
				curReq = cp
				curModelCfg = fbCfg
				continue
			}
		}

		scrubbedErr := scrubber.ScrubBytes(rawErr)
		writeNormalizedUpstreamError(w, inboundProtocol, status, ct, scrubbedErr, scrubber)
		return nil, "", "", nil, false
	}
}

func (p *Proxy) recordUsage(scope vault.TokenScope, providerID, modelID string, usage UsageEvent) {
	usage.SessionID = scope.SessionID
	usage.ProviderID = providerID
	usage.ModelID = modelID
	usage.EstimatedUSD = p.pricing.EstimateUSD(modelID, usage.InputTokens, usage.CachedTokens, usage.OutputTokens, usage.ReasoningTokens)
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.ReasoningTokens > 0 {
		_ = p.tokens.RecordUsage(scope.SessionID, usage.InputTokens, usage.CachedTokens, usage.OutputTokens, usage.EstimatedUSD)
		if p.onUsage != nil {
			p.onUsage(usage)
		}
	}
}

func (p *Proxy) runCanonicalTranslator(
	dst http.ResponseWriter,
	kind string,
	upstreamBody io.Reader,
	modelID string,
	keyDomain string,
	toolMap *outboundToolMap,
	stream bool,
	scrubber *vault.Scrubber,
) (respID string, outputItems []any, usage UsageEvent, transErr error) {
	switch kind {
	case "openai_responses":
		if stream {
			return p.passthroughResponsesStream(dst, upstreamBody, scrubber)
		}
		raw, readErr := readBoundedUpstreamBody(upstreamBody, maxUpstreamJSONBodyBytes)
		if readErr != nil {
			return "", nil, usage, readErr
		}
		return p.passthroughResponsesJSON(dst, raw, scrubber)
	case "openai_chat":
		if stream {
			return p.streamChatToResponses(dst, upstreamBody, modelID, toolMap, scrubber)
		}
		raw, readErr := readBoundedUpstreamBody(upstreamBody, maxUpstreamJSONBodyBytes)
		if readErr != nil {
			return "", nil, usage, readErr
		}
		return p.nonStreamChatToResponses(dst, raw, modelID, toolMap, scrubber)
	case "anthropic":
		if stream {
			return p.streamAnthropicToResponses(dst, upstreamBody, modelID, keyDomain, toolMap, scrubber)
		}
		raw, readErr := readBoundedUpstreamBody(upstreamBody, maxUpstreamJSONBodyBytes)
		if readErr != nil {
			return "", nil, usage, readErr
		}
		return p.nonStreamAnthropicToResponses(dst, raw, modelID, keyDomain, toolMap, scrubber)
	case "google":
		if stream {
			return p.streamGeminiToResponses(dst, upstreamBody, modelID, keyDomain, toolMap, scrubber)
		}
		raw, readErr := readBoundedUpstreamBody(upstreamBody, maxUpstreamJSONBodyBytes)
		if readErr != nil {
			return "", nil, usage, readErr
		}
		return p.nonStreamGeminiToResponses(dst, raw, modelID, keyDomain, toolMap, scrubber)
	default:
		return "", nil, usage, fmt.Errorf("unsupported provider kind %q", kind)
	}
}

// canonicalResponseCapture captures a non-stream JSON response written by the
// existing Responses translators so inbound adapters can reshape it cleanly.
type canonicalResponseCapture struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func newCanonicalResponseCapture() *canonicalResponseCapture {
	return &canonicalResponseCapture{header: make(http.Header)}
}

func (c *canonicalResponseCapture) Header() http.Header         { return c.header }
func (c *canonicalResponseCapture) WriteHeader(code int)        { c.status = code }
func (c *canonicalResponseCapture) Write(p []byte) (int, error) { return c.buf.Write(p) }

// callbackSSEWriter implements http.ResponseWriter + http.Flusher and parses
// SSE frames emitted by stream*ToResponses in real time without buffering the
// whole response body.
type callbackSSEWriter struct {
	header    http.Header
	status    int
	pending   string
	curEvent  string
	dataLines []string
	onEvent   func(eventType string, ev map[string]any)
}

func newCallbackSSEWriter(onEvent func(eventType string, ev map[string]any)) *callbackSSEWriter {
	return &callbackSSEWriter{
		header:  make(http.Header),
		onEvent: onEvent,
	}
}

func (c *callbackSSEWriter) Header() http.Header  { return c.header }
func (c *callbackSSEWriter) WriteHeader(code int) { c.status = code }
func (c *callbackSSEWriter) Flush()               {}

func (c *callbackSSEWriter) Write(p []byte) (int, error) {
	c.pending += string(p)
	for {
		idx := strings.IndexByte(c.pending, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(c.pending[:idx], "\r")
		c.pending = c.pending[idx+1:]
		c.processLine(line)
	}
	return len(p), nil
}

func (c *callbackSSEWriter) FlushPending() {
	if c.pending != "" {
		line := strings.TrimRight(c.pending, "\r")
		c.pending = ""
		c.processLine(line)
	}
	c.dispatchFrame()
}

func (c *callbackSSEWriter) processLine(line string) {
	if line == "" {
		c.dispatchFrame()
		return
	}
	if strings.HasPrefix(line, ":") {
		return
	}
	if strings.HasPrefix(line, "event:") {
		c.curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		return
	}
	if strings.HasPrefix(line, "data:") {
		val := strings.TrimPrefix(line, "data:")
		if strings.HasPrefix(val, " ") {
			val = val[1:]
		}
		c.dataLines = append(c.dataLines, val)
	}
}

func (c *callbackSSEWriter) dispatchFrame() {
	if c.curEvent == "" && len(c.dataLines) == 0 {
		return
	}
	evName := c.curEvent
	raw := strings.TrimSpace(strings.Join(c.dataLines, "\n"))
	c.curEvent = ""
	c.dataLines = nil
	if raw == "" || raw == "[DONE]" {
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return
	}
	if evName == "" {
		evName = asString(obj["type"])
	}
	if c.onEvent != nil {
		c.onEvent(evName, obj)
	}
}

func initSSEHeaders(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	return flusher
}

func writeScrubbedSSEData(w http.ResponseWriter, flusher http.Flusher, eventName string, payload any, scrubber *vault.Scrubber) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if scrubber != nil {
		raw = scrubber.ScrubBytes(raw)
	}
	if eventName != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", eventName)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	if flusher != nil {
		flusher.Flush()
	}
}

// handleModels implements GET /p/{provider_id}/v1/models returning an
// OpenAI-compatible list of the vaulted provider's models. When provider.Models
// is unpopulated, it attempts a best-effort GET /models proxy against the
// upstream provider and falls back to an empty list if unreachable.
func (p *Proxy) handleModels(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	_, providerID, provider, ok := p.authorizeProviderRequest(w, r, scrubber)
	if !ok {
		return
	}
	created := time.Now().Unix()
	data := make([]map[string]any, 0, len(provider.Models))
	for _, m := range provider.Models {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			id = strings.TrimSpace(m.LocalID)
		}
		if id == "" {
			continue
		}
		data = append(data, map[string]any{
			"id":       id,
			"object":   "model",
			"created":  created,
			"owned_by": providerID,
		})
	}
	if len(data) == 0 && strings.TrimSpace(provider.BaseURL) != "" {
		if fetched := p.fetchUpstreamModelsFallback(r.Context(), provider); len(fetched) > 0 {
			data = fetched
		}
	}
	writeScrubbedJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	}, scrubber)
}

func (p *Proxy) fetchUpstreamModelsFallback(ctx context.Context, provider vault.ProviderEntry) []map[string]any {
	client, err := p.clientForProvider(provider)
	if err != nil {
		return nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	modelsURL := joinBaseAndPath(provider.BaseURL, "/models")
	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil
	}
	kind := normalizeProviderKind(provider)
	var apiKey string
	if len(provider.Keys) > 0 {
		apiKey = provider.Keys[0]
	}
	for k, v := range provider.Headers {
		upReq.Header.Set(k, v)
	}
	for k, v := range provider.SecretHeaders {
		upReq.Header.Set(k, v)
	}
	if apiKey != "" {
		switch kind {
		case "anthropic":
			upReq.Header.Set("anthropic-version", anthropicAPIVersion)
			upReq.Header.Set("x-api-key", apiKey)
		case "google":
			if provider.Vertex {
				upReq.Header.Set("Authorization", "Bearer "+apiKey)
			} else {
				upReq.Header.Set("x-goog-api-key", apiKey)
			}
		default:
			upReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	resp, err := client.Do(upReq)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc.Data
}

// handleChatCompletions implements POST /p/{provider_id}/v1/chat/completions
// translating inbound OpenAI Chat Completions requests to canonical Responses
// format, dispatching to any configured upstream provider, and translating the
// response (streaming or non-streaming) back to Chat Completions format.
func (p *Proxy) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	scope, providerID, provider, ok := p.authorizeProviderRequest(w, r, scrubber)
	if !ok {
		return
	}

	bodyBytes, ok := readBoundedRequestBody(w, r, maxBridgeRequestBodyBytes, scrubber)
	if !ok {
		return
	}
	var chatReq map[string]any
	if err := json.Unmarshal(bodyBytes, &chatReq); err != nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", err.Error(), scrubber)
		return
	}

	req := chatCompletionsToResponsesReq(chatReq)
	modelID, modelCfg := resolveModelConfig(provider, req)
	stream := asBool(req["stream"], false)

	upstreamResp, kind, kd, toolMap, ok := p.dispatchUpstreamForProtocol(w, r, scope, providerID, provider, modelCfg, req, stream, "chat", scrubber)
	if !ok {
		return
	}
	defer upstreamResp.Body.Close()

	if !stream {
		capW := newCanonicalResponseCapture()
		respID, outputItems, usage, transErr := p.runCanonicalTranslator(capW, kind, upstreamResp.Body, modelID, kd, toolMap, false, scrubber)
		if transErr != nil {
			writeBridgeError(w, http.StatusBadGateway, "translate_failed", transErr.Error(), scrubber)
			return
		}
		var canonical map[string]any
		if len(capW.buf.Bytes()) > 0 {
			_ = json.Unmarshal(capW.buf.Bytes(), &canonical)
		}
		if len(outputItems) == 0 && canonical != nil {
			if out, ok := canonical["output"].([]any); ok {
				outputItems = out
			}
		}
		if respID == "" && canonical != nil {
			respID = asString(canonical["id"])
		}
		var status string
		var incompleteDetails map[string]any
		if canonical != nil {
			status = asString(canonical["status"])
			incompleteDetails, _ = canonical["incomplete_details"].(map[string]any)
		}
		chatResp := responsesObjToChatJSON(respID, modelID, outputItems, usage, status, incompleteDetails)
		writeScrubbedJSON(w, http.StatusOK, chatResp, scrubber)
		p.recordUsage(scope, providerID, modelID, usage)
		return
	}

	flusher := initSSEHeaders(w)
	adapter := newChatSSEAdapter(w, flusher, modelID, scrubber)
	cbWriter := newCallbackSSEWriter(adapter.HandleEvent)
	_, _, usage, transErr := p.runCanonicalTranslator(cbWriter, kind, upstreamResp.Body, modelID, kd, toolMap, true, scrubber)
	cbWriter.FlushPending()
	if transErr != nil && !adapter.failed {
		writeScrubbedSSEData(w, flusher, "", map[string]any{
			"error": map[string]any{
				"code":    "stream_error",
				"type":    "upstream_stream_error",
				"message": transErr.Error(),
			},
		}, scrubber)
	} else if !adapter.failed {
		adapter.Finish(usage)
	}
	p.recordUsage(scope, providerID, modelID, usage)
}

func chatCompletionsToResponsesReq(chatReq map[string]any) map[string]any {
	out := map[string]any{
		"model":  asString(chatReq["model"]),
		"stream": asBool(chatReq["stream"], false),
	}
	if v, ok := chatReq["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := chatReq["top_p"]; ok {
		out["top_p"] = v
	}
	if v := asInt64(chatReq["max_completion_tokens"]); v > 0 {
		out["max_output_tokens"] = v
	} else if v := asInt64(chatReq["max_tokens"]); v > 0 {
		out["max_output_tokens"] = v
	}
	if v, ok := chatReq["parallel_tool_calls"]; ok {
		out["parallel_tool_calls"] = v
	}
	if v, ok := chatReq["stop"]; ok && v != nil {
		out["stop"] = v
	}

	if re := normalizeOutboundReasoningEffort(asString(chatReq["reasoning_effort"])); re != "" {
		if re == "none" {
			out["reasoning"] = map[string]any{"effort": "none"}
		} else {
			out["reasoning"] = map[string]any{"effort": re, "summary": "auto"}
		}
	} else if rm, ok := chatReq["reasoning"].(map[string]any); ok {
		if re := normalizeOutboundReasoningEffort(asString(rm["effort"])); re != "" {
			if re == "none" {
				out["reasoning"] = map[string]any{"effort": "none"}
			} else {
				rc := shallowCloneMap(rm)
				rc["effort"] = re
				if asString(rc["summary"]) == "" {
					rc["summary"] = "auto"
				}
				out["reasoning"] = rc
			}
		}
	}

	var sysParts []string
	var items []any
	if msgs, ok := chatReq["messages"].([]any); ok {
		for _, rawMsg := range msgs {
			msg, ok := rawMsg.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(asString(msg["role"])))
			switch role {
			case "system", "developer":
				if txt := extractPlainText(msg["content"]); txt != "" {
					sysParts = append(sysParts, txt)
				}
			case "user":
				items = append(items, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": convertInboundContentToResponses(msg["content"], "input_text"),
				})
			case "assistant":
				if rc := asString(msg["reasoning_content"]); rc != "" {
					items = append(items, map[string]any{
						"type":    "reasoning",
						"summary": []any{map[string]any{"type": "summary_text", "text": rc}},
					})
				} else if rc := asString(msg["reasoning"]); rc != "" {
					items = append(items, map[string]any{
						"type":    "reasoning",
						"summary": []any{map[string]any{"type": "summary_text", "text": rc}},
					})
				}
				if c := msg["content"]; c != nil {
					converted := convertInboundContentToResponses(c, "output_text")
					if !isEmptyConvertedContent(converted) {
						items = append(items, map[string]any{
							"type":    "message",
							"role":    "assistant",
							"content": converted,
						})
					}
				}
				if tcs, ok := msg["tool_calls"].([]any); ok {
					for _, rawTC := range tcs {
						tcm, ok := rawTC.(map[string]any)
						if !ok {
							continue
						}
						fn, _ := tcm["function"].(map[string]any)
						callID := asString(tcm["id"])
						if callID == "" {
							callID = newID("call")
						}
						args := asString(fn["arguments"])
						if args == "" {
							args = "{}"
						}
						items = append(items, map[string]any{
							"type":      "function_call",
							"call_id":   callID,
							"name":      asString(fn["name"]),
							"arguments": args,
						})
					}
				}
			case "tool":
				items = append(items, map[string]any{
					"type":    "function_call_output",
					"call_id": asString(msg["tool_call_id"]),
					"output":  stringifyOutput(msg["content"]),
				})
			}
		}
	}
	if len(sysParts) > 0 {
		out["instructions"] = strings.Join(sysParts, "\n\n")
	}
	out["input"] = items

	if rawTools, ok := chatReq["tools"].([]any); ok && len(rawTools) > 0 {
		respTools := make([]any, 0, len(rawTools))
		for _, rt := range rawTools {
			tm, ok := rt.(map[string]any)
			if !ok {
				continue
			}
			if fn, ok := tm["function"].(map[string]any); ok {
				tool := map[string]any{
					"type": "function",
					"name": asString(fn["name"]),
				}
				if desc := asString(fn["description"]); desc != "" {
					tool["description"] = desc
				}
				if params, ok := fn["parameters"]; ok && params != nil {
					tool["parameters"] = params
				}
				if strict, ok := fn["strict"]; ok {
					tool["strict"] = strict
				}
				respTools = append(respTools, tool)
			} else if asString(tm["type"]) == "function" && asString(tm["name"]) != "" {
				respTools = append(respTools, tm)
			}
		}
		if len(respTools) > 0 {
			out["tools"] = respTools
		}
	}

	if tc, ok := chatReq["tool_choice"]; ok && tc != nil {
		out["tool_choice"] = translateInboundChatToolChoice(tc)
	}
	return out
}

func translateInboundChatToolChoice(tc any) any {
	switch v := tc.(type) {
	case string:
		return v
	case map[string]any:
		if fn, ok := v["function"].(map[string]any); ok {
			if name := asString(fn["name"]); name != "" {
				return map[string]any{
					"type": "function",
					"name": name,
				}
			}
		}
		return v
	default:
		return tc
	}
}

func convertInboundContentToResponses(content any, textType string) any {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		parts := make([]any, 0, len(c))
		for _, raw := range c {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch asString(m["type"]) {
			case "text", "input_text", "output_text":
				if txt := asString(m["text"]); txt != "" {
					parts = append(parts, map[string]any{
						"type": textType,
						"text": txt,
					})
				}
			case "image_url", "input_image":
				imgURL, detail := extractImageURLAndDetail(m)
				if imgURL != "" {
					part := map[string]any{
						"type":      "input_image",
						"image_url": imgURL,
					}
					if detail != "" {
						part["detail"] = detail
					}
					parts = append(parts, part)
				}
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return parts
	default:
		return ""
	}
}

func isEmptyConvertedContent(c any) bool {
	switch v := c.(type) {
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	default:
		return true
	}
}

func chatFinishReasonFromCanonical(status string, incompleteDetails map[string]any, hasToolCalls bool) string {
	if hasToolCalls {
		return "tool_calls"
	}
	if strings.EqualFold(status, "incomplete") {
		reason := strings.ToLower(strings.TrimSpace(asString(incompleteDetails["reason"])))
		switch reason {
		case "max_output_tokens":
			return "length"
		case "content_filter":
			return "content_filter"
		}
	}
	return "stop"
}

func anthropicStopReasonFromCanonical(status string, incompleteDetails map[string]any, hasToolUse bool) string {
	if hasToolUse {
		return "tool_use"
	}
	if strings.EqualFold(status, "incomplete") {
		reason := strings.ToLower(strings.TrimSpace(asString(incompleteDetails["reason"])))
		switch reason {
		case "max_output_tokens":
			return "max_tokens"
		case "content_filter":
			return "refusal"
		}
	}
	return "end_turn"
}

func geminiFinishReasonFromCanonical(status string, incompleteDetails map[string]any) string {
	if strings.EqualFold(status, "incomplete") {
		reason := strings.ToLower(strings.TrimSpace(asString(incompleteDetails["reason"])))
		switch reason {
		case "max_output_tokens":
			return "MAX_TOKENS"
		case "content_filter":
			return "SAFETY"
		}
	}
	return "STOP"
}

func responsesObjToChatJSON(respID, model string, outputItems []any, usage UsageEvent, status string, incompleteDetails map[string]any) map[string]any {
	id := respID
	if id == "" {
		id = newID("chatcmpl")
	} else if strings.HasPrefix(id, "resp_") {
		id = "chatcmpl_" + strings.TrimPrefix(id, "resp_")
	}

	var reasoningBuf, textBuf strings.Builder
	var toolCalls []map[string]any

	for _, rawItem := range outputItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		switch asString(item["type"]) {
		case "reasoning":
			if txt := extractReasoningText(item); txt != "" {
				if reasoningBuf.Len() > 0 {
					reasoningBuf.WriteByte('\n')
				}
				reasoningBuf.WriteString(txt)
			}
		case "message":
			if txt := extractPlainText(item["content"]); txt != "" {
				textBuf.WriteString(txt)
			}
		case "function_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			if callID == "" {
				callID = newID("call")
			}
			args := asString(item["arguments"])
			if args == "" {
				args = "{}"
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   callID,
				"type": "function",
				"function": map[string]any{
					"name":      asString(item["name"]),
					"arguments": args,
				},
			})
		case "custom_tool_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			if callID == "" {
				callID = newID("call")
			}
			argsBytes, _ := json.Marshal(map[string]string{"input": asString(item["input"])})
			toolCalls = append(toolCalls, map[string]any{
				"id":   callID,
				"type": "function",
				"function": map[string]any{
					"name":      asString(item["name"]),
					"arguments": string(argsBytes),
				},
			})
		}
	}

	msg := map[string]any{
		"role": "assistant",
	}
	if textBuf.Len() > 0 {
		msg["content"] = textBuf.String()
	} else if len(toolCalls) > 0 {
		msg["content"] = nil
	} else {
		msg["content"] = ""
	}
	if reasoningBuf.Len() > 0 {
		msg["reasoning_content"] = reasoningBuf.String()
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	finishReason := chatFinishReasonFromCanonical(status, incompleteDetails, len(toolCalls) > 0)

	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       msg,
				"finish_reason": finishReason,
			},
		},
		"usage": formatChatUsage(usage),
	}
}

func formatChatUsage(u UsageEvent) map[string]any {
	return map[string]any{
		"prompt_tokens":     u.InputTokens,
		"completion_tokens": u.OutputTokens,
		"total_tokens":      u.InputTokens + u.OutputTokens,
		"prompt_tokens_details": map[string]any{
			"cached_tokens": u.CachedTokens,
		},
		"completion_tokens_details": map[string]any{
			"reasoning_tokens": u.ReasoningTokens,
		},
	}
}

type chatStreamToolState struct {
	index      int
	callID     string
	name       string
	isFreeform bool
	sentHeader bool
	sentArgs   bool
}

type chatSSEAdapter struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	scrubber *vault.Scrubber
	id       string
	model    string
	created  int64

	sentRole          bool
	finished          bool
	failed            bool
	termStatus        string
	incompleteDetails map[string]any
	sawReason         map[string]bool
	sawText           map[string]bool
	toolCount         int
	toolsByKey        map[string]*chatStreamToolState
	callIDToKey       map[string]string
	usage             UsageEvent
}

func newChatSSEAdapter(w http.ResponseWriter, flusher http.Flusher, model string, scrubber *vault.Scrubber) *chatSSEAdapter {
	return &chatSSEAdapter{
		w:           w,
		flusher:     flusher,
		scrubber:    scrubber,
		id:          newID("chatcmpl"),
		model:       model,
		created:     time.Now().Unix(),
		sawReason:   make(map[string]bool),
		sawText:     make(map[string]bool),
		toolsByKey:  make(map[string]*chatStreamToolState),
		callIDToKey: make(map[string]string),
	}
}

func (a *chatSSEAdapter) emitChunk(delta map[string]any, finishReason any, usage map[string]any) {
	if !a.sentRole && delta != nil {
		if _, hasRole := delta["role"]; !hasRole {
			delta["role"] = "assistant"
		}
		a.sentRole = true
	}
	chunk := map[string]any{
		"id":      a.id,
		"object":  "chat.completion.chunk",
		"created": a.created,
		"model":   a.model,
		"choices": []map[string]any{
			{
				"index":         0,
				"delta":         delta,
				"finish_reason": finishReason,
			},
		},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	writeScrubbedSSEData(a.w, a.flusher, "", chunk, a.scrubber)
}

func (a *chatSSEAdapter) emitUsageOnlyChunk(usage map[string]any) {
	chunk := map[string]any{
		"id":      a.id,
		"object":  "chat.completion.chunk",
		"created": a.created,
		"model":   a.model,
		"choices": []any{},
		"usage":   usage,
	}
	writeScrubbedSSEData(a.w, a.flusher, "", chunk, a.scrubber)
}

func (a *chatSSEAdapter) getOrCreateTool(itemID, callID, name string, outputIdx int, hasOutputIdx, isFreeform bool) *chatStreamToolState {
	key := itemID
	if key == "" && callID != "" {
		if mapped, ok := a.callIDToKey[callID]; ok {
			key = mapped
		} else {
			key = "call:" + callID
		}
	}
	if key == "" && hasOutputIdx {
		key = fmt.Sprintf("out:%d", outputIdx)
	}
	if key == "" {
		key = newID("anon_tc")
	}
	st, ok := a.toolsByKey[key]
	if !ok && callID != "" {
		if mapped, exists := a.callIDToKey[callID]; exists {
			key = mapped
			st, ok = a.toolsByKey[key]
		}
	}
	if ok {
		if callID != "" && st.callID == "" {
			st.callID = callID
		}
		if callID != "" {
			a.callIDToKey[callID] = key
		}
		if name != "" && st.name == "" {
			st.name = name
		}
		if isFreeform {
			st.isFreeform = true
		}
		return st
	}
	if callID == "" {
		callID = newID("call")
	}
	st = &chatStreamToolState{
		index:      a.toolCount,
		callID:     callID,
		name:       name,
		isFreeform: isFreeform,
	}
	a.toolCount++
	a.toolsByKey[key] = st
	a.callIDToKey[callID] = key
	return st
}

func (a *chatSSEAdapter) ensureToolHeader(st *chatStreamToolState) {
	if st.sentHeader {
		return
	}
	st.sentHeader = true
	a.emitChunk(map[string]any{
		"tool_calls": []map[string]any{
			{
				"index": st.index,
				"id":    st.callID,
				"type":  "function",
				"function": map[string]any{
					"name":      st.name,
					"arguments": "",
				},
			},
		},
	}, nil, nil)
}

func (a *chatSSEAdapter) captureTerminalMeta(ev map[string]any) {
	if resp, ok := ev["response"].(map[string]any); ok {
		if st := asString(resp["status"]); st != "" {
			a.termStatus = st
		}
		if inc, ok := resp["incomplete_details"].(map[string]any); ok {
			a.incompleteDetails = inc
		}
		if u, ok := resp["usage"].(map[string]any); ok {
			extractResponsesUsage(u, &a.usage)
		}
	}
}

func (a *chatSSEAdapter) HandleEvent(eventType string, ev map[string]any) {
	switch eventType {
	case "response.created":
		if resp, ok := ev["response"].(map[string]any); ok {
			if id := asString(resp["id"]); id != "" {
				if strings.HasPrefix(id, "resp_") {
					a.id = "chatcmpl_" + strings.TrimPrefix(id, "resp_")
				} else {
					a.id = id
				}
			}
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if delta := asString(ev["delta"]); delta != "" {
			a.sawReason[asString(ev["item_id"])] = true
			a.emitChunk(map[string]any{"reasoning_content": delta}, nil, nil)
		}
	case "response.output_text.delta":
		if delta := asString(ev["delta"]); delta != "" {
			a.sawText[asString(ev["item_id"])] = true
			a.emitChunk(map[string]any{"content": delta}, nil, nil)
		}
	case "response.output_item.added":
		item, ok := ev["item"].(map[string]any)
		if !ok {
			return
		}
		t := asString(item["type"])
		if t == "function_call" || t == "custom_tool_call" {
			_, hasOut := ev["output_index"]
			st := a.getOrCreateTool(asString(item["id"]), asString(item["call_id"]), asString(item["name"]), int(asInt64(ev["output_index"])), hasOut, t == "custom_tool_call")
			a.ensureToolHeader(st)
		}
	case "response.function_call_arguments.delta":
		itemID := asString(ev["item_id"])
		if delta := asString(ev["delta"]); delta != "" {
			_, hasOut := ev["output_index"]
			st := a.getOrCreateTool(itemID, "", "", int(asInt64(ev["output_index"])), hasOut, false)
			a.ensureToolHeader(st)
			st.sentArgs = true
			a.emitChunk(map[string]any{
				"tool_calls": []map[string]any{
					{
						"index":    st.index,
						"function": map[string]any{"arguments": delta},
					},
				},
			}, nil, nil)
		}
	case "response.custom_tool_call_input.done":
		itemID := asString(ev["item_id"])
		_, hasOut := ev["output_index"]
		st := a.getOrCreateTool(itemID, "", "", int(asInt64(ev["output_index"])), hasOut, true)
		a.ensureToolHeader(st)
		if !st.sentArgs {
			st.sentArgs = true
			argsBytes, _ := json.Marshal(map[string]string{"input": asString(ev["input"])})
			a.emitChunk(map[string]any{
				"tool_calls": []map[string]any{
					{
						"index":    st.index,
						"function": map[string]any{"arguments": string(argsBytes)},
					},
				},
			}, nil, nil)
		}
	case "response.output_item.done":
		item, ok := ev["item"].(map[string]any)
		if !ok {
			return
		}
		itemID := asString(item["id"])
		_, hasOut := ev["output_index"]
		outIdx := int(asInt64(ev["output_index"]))
		switch asString(item["type"]) {
		case "reasoning":
			if !a.sawReason[itemID] && !a.sawReason[""] {
				if txt := extractReasoningText(item); txt != "" {
					a.sawReason[itemID] = true
					a.emitChunk(map[string]any{"reasoning_content": txt}, nil, nil)
				}
			}
		case "message":
			if !a.sawText[itemID] && !a.sawText[""] {
				if txt := extractPlainText(item["content"]); txt != "" {
					a.sawText[itemID] = true
					a.emitChunk(map[string]any{"content": txt}, nil, nil)
				}
			}
		case "function_call":
			st := a.getOrCreateTool(asString(item["id"]), asString(item["call_id"]), asString(item["name"]), outIdx, hasOut, false)
			a.ensureToolHeader(st)
			if !st.sentArgs {
				st.sentArgs = true
				args := asString(item["arguments"])
				if args == "" {
					args = "{}"
				}
				a.emitChunk(map[string]any{
					"tool_calls": []map[string]any{
						{
							"index":    st.index,
							"function": map[string]any{"arguments": args},
						},
					},
				}, nil, nil)
			}
		case "custom_tool_call":
			st := a.getOrCreateTool(asString(item["id"]), asString(item["call_id"]), asString(item["name"]), outIdx, hasOut, true)
			a.ensureToolHeader(st)
			if !st.sentArgs {
				st.sentArgs = true
				argsBytes, _ := json.Marshal(map[string]string{"input": asString(item["input"])})
				a.emitChunk(map[string]any{
					"tool_calls": []map[string]any{
						{
							"index":    st.index,
							"function": map[string]any{"arguments": string(argsBytes)},
						},
					},
				}, nil, nil)
			}
		}
	case "response.completed", "response.incomplete":
		a.captureTerminalMeta(ev)
		a.Finish(a.usage)
	case "response.failed", "error":
		if a.failed || a.finished {
			return
		}
		a.failed = true
		msg := extractErrorObjMessage(ev["error"], ev)
		if resp, ok := ev["response"].(map[string]any); ok {
			msg = extractErrorObjMessage(resp["error"], resp)
		}
		writeScrubbedSSEData(a.w, a.flusher, "", map[string]any{
			"error": map[string]any{
				"code":    "stream_error",
				"type":    "upstream_stream_error",
				"message": msg,
			},
		}, a.scrubber)
	}
}

func (a *chatSSEAdapter) Finish(usage UsageEvent) {
	if a.finished || a.failed {
		return
	}
	a.finished = true
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.ReasoningTokens > 0 {
		a.usage = usage
	}
	finishReason := chatFinishReasonFromCanonical(a.termStatus, a.incompleteDetails, a.toolCount > 0)
	a.emitChunk(map[string]any{}, finishReason, nil)
	a.emitUsageOnlyChunk(formatChatUsage(a.usage))
	_, _ = fmt.Fprint(a.w, "data: [DONE]\n\n")
	if a.flusher != nil {
		a.flusher.Flush()
	}
}

// handleAnthropicCountTokens implements POST /p/{provider_id}/v1/messages/count_tokens.
// It authenticates the MewHub session token, parses the request safely, and
// returns a local UTF-8 heuristic token estimate without making upstream calls.
func (p *Proxy) handleAnthropicCountTokens(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	if _, ok := p.authenticateRequest(r); !ok {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired MewHub session token", scrubber)
		return
	}

	if r.Body == nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", "request body is empty", scrubber)
		return
	}
	const maxCountTokensBody = 32 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxCountTokensBody)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeBridgeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds maximum allowed size", scrubber)
			return
		}
		writeBridgeError(w, http.StatusBadRequest, "read_body_failed", err.Error(), scrubber)
		return
	}
	if len(bytes.TrimSpace(bodyBytes)) == 0 {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", "request body is empty", scrubber)
		return
	}
	var req map[string]any
	if err := json.Unmarshal(bodyBytes, &req); err != nil || req == nil {
		msg := "invalid JSON object"
		if err != nil {
			msg = err.Error()
		}
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", msg, scrubber)
		return
	}

	inputTokens := estimateAnthropicInputTokens(req)
	writeScrubbedJSON(w, http.StatusOK, map[string]any{
		"input_tokens": inputTokens,
	}, scrubber)
}

func estimateAnthropicInputTokens(req map[string]any) int64 {
	var total int64

	if sys, ok := req["system"]; ok && sys != nil {
		total += estimateAnthropicContentTokens(sys)
	}

	if msgs, ok := req["messages"].([]any); ok {
		for _, rawMsg := range msgs {
			msg, ok := rawMsg.(map[string]any)
			if !ok {
				continue
			}
			total += 4 // role/turn framing overhead
			total += estimateAnthropicContentTokens(msg["content"])
		}
	}

	if tools, ok := req["tools"].([]any); ok {
		for _, rawTool := range tools {
			tm, ok := rawTool.(map[string]any)
			if !ok {
				continue
			}
			total += 8 // tool definition framing overhead
			total += estimateTextTokens(asString(tm["name"]))
			total += estimateTextTokens(asString(tm["description"]))
			if schema, ok := tm["input_schema"]; ok && schema != nil {
				total += estimateJSONTokens(schema)
			} else if len(tm) > 0 {
				total += estimateJSONTokens(tm)
			}
		}
	}

	if total < 1 {
		return 1
	}
	return total
}

func estimateAnthropicContentTokens(content any) int64 {
	switch c := content.(type) {
	case string:
		return estimateTextTokens(c)
	case []any:
		var total int64
		for _, rawBlk := range c {
			blk, ok := rawBlk.(map[string]any)
			if !ok {
				total += estimateJSONTokens(rawBlk)
				continue
			}
			switch asString(blk["type"]) {
			case "text":
				total += estimateTextTokens(asString(blk["text"]))
			case "thinking":
				total += estimateTextTokens(asString(blk["thinking"]))
			case "redacted_thinking":
				total += 16
			case "image":
				// Use a realistic image token budget instead of counting raw base64 chars.
				total += 1000
			case "document":
				if src, ok := blk["source"].(map[string]any); ok && asString(src["type"]) == "text" {
					total += estimateTextTokens(asString(src["data"]))
				} else {
					total += 1000
				}
			case "tool_use":
				total += 8
				total += estimateTextTokens(asString(blk["name"]))
				if in, ok := blk["input"]; ok && in != nil {
					total += estimateJSONTokens(in)
				}
			case "tool_result":
				total += 4
				total += estimateAnthropicContentTokens(blk["content"])
			default:
				total += estimateJSONTokens(blk)
			}
		}
		return total
	case nil:
		return 0
	default:
		return estimateJSONTokens(c)
	}
}

func estimateJSONTokens(v any) int64 {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return estimateTextTokens(string(raw))
}

// estimateTextTokens estimates token count for UTF-8 text using ~4 bytes/token
// for ASCII and ~1 token/rune for non-ASCII characters (CJK, Kana, Hangul, etc.).
func estimateTextTokens(s string) int64 {
	if s == "" {
		return 0
	}
	var asciiBytes int64
	var nonASCIIRunes int64
	for _, r := range s {
		if r < 128 {
			asciiBytes++
		} else {
			nonASCIIRunes++
		}
	}
	return (asciiBytes+3)/4 + nonASCIIRunes
}

// handleEventLoggingBatch implements POST /p/{provider_id}/api/event_logging/batch
// as a silent no-op sink so Claude Code CLI telemetry does not trigger noisy 404s
// or outbound calls through the loopback bridge.
func (p *Proxy) handleEventLoggingBatch(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4<<20))
	}
	writeScrubbedJSON(w, http.StatusOK, map[string]any{}, nil)
}

func anthropicSigSideKey(rawSig string) string {
	sum := sha256.Sum256([]byte(rawSig))
	return "anth_sig:" + hex.EncodeToString(sum[:16])
}

// handleAnthropicMessages implements POST /p/{provider_id}/v1/messages.
func (p *Proxy) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	scope, providerID, provider, ok := p.authorizeProviderRequest(w, r, scrubber)
	if !ok {
		return
	}

	bodyBytes, ok := readBoundedRequestBody(w, r, maxBridgeRequestBodyBytes, scrubber)
	if !ok {
		return
	}
	var anthReq map[string]any
	if err := json.Unmarshal(bodyBytes, &anthReq); err != nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", err.Error(), scrubber)
		return
	}

	req := anthropicToResponsesReq(anthReq, p.anthSigSide)
	modelID, modelCfg := resolveModelConfig(provider, req)
	stream := asBool(req["stream"], false)

	upstreamResp, kind, kd, toolMap, ok := p.dispatchUpstreamForProtocol(w, r, scope, providerID, provider, modelCfg, req, stream, "anthropic", scrubber)
	if !ok {
		return
	}
	defer upstreamResp.Body.Close()

	if !stream {
		capW := newCanonicalResponseCapture()
		respID, outputItems, usage, transErr := p.runCanonicalTranslator(capW, kind, upstreamResp.Body, modelID, kd, toolMap, false, scrubber)
		if transErr != nil {
			writeBridgeError(w, http.StatusBadGateway, "translate_failed", transErr.Error(), scrubber)
			return
		}
		var canonical map[string]any
		if len(capW.buf.Bytes()) > 0 {
			_ = json.Unmarshal(capW.buf.Bytes(), &canonical)
		}
		if len(outputItems) == 0 && canonical != nil {
			if out, ok := canonical["output"].([]any); ok {
				outputItems = out
			}
		}
		if respID == "" && canonical != nil {
			respID = asString(canonical["id"])
		}
		var status string
		var incompleteDetails map[string]any
		if canonical != nil {
			status = asString(canonical["status"])
			incompleteDetails, _ = canonical["incomplete_details"].(map[string]any)
		}
		anthResp := responsesObjToAnthropicJSON(respID, modelID, outputItems, usage, status, incompleteDetails, p.anthSigSide)
		writeScrubbedJSON(w, http.StatusOK, anthResp, scrubber)
		p.recordUsage(scope, providerID, modelID, usage)
		return
	}

	flusher := initSSEHeaders(w)
	adapter := newAnthropicSSEAdapter(w, flusher, modelID, scrubber, p.anthSigSide)
	cbWriter := newCallbackSSEWriter(adapter.HandleEvent)
	_, _, usage, transErr := p.runCanonicalTranslator(cbWriter, kind, upstreamResp.Body, modelID, kd, toolMap, true, scrubber)
	cbWriter.FlushPending()
	if transErr != nil && !adapter.failed {
		writeScrubbedSSEData(w, flusher, "error", map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "api_error",
				"message": transErr.Error(),
			},
		}, scrubber)
	} else if !adapter.failed {
		adapter.Finish(usage)
	}
	p.recordUsage(scope, providerID, modelID, usage)
}

func anthropicToResponsesReq(anthReq map[string]any, sigSide *signatureSideTable) map[string]any {
	out := map[string]any{
		"model":  asString(anthReq["model"]),
		"stream": asBool(anthReq["stream"], false),
	}
	if v := asInt64(anthReq["max_tokens"]); v > 0 {
		out["max_output_tokens"] = v
	}
	if v, ok := anthReq["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := anthReq["top_p"]; ok {
		out["top_p"] = v
	}
	if stops, ok := anthReq["stop_sequences"].([]any); ok && len(stops) > 0 {
		out["stop"] = stops
	}

	thinkingDisabled := false
	if thinking, ok := anthReq["thinking"].(map[string]any); ok {
		switch strings.ToLower(strings.TrimSpace(asString(thinking["type"]))) {
		case "enabled":
			budget := asInt64(thinking["budget_tokens"])
			effort := anthropicBudgetToEffort(budget)
			if effort == "none" {
				out["reasoning"] = map[string]any{"effort": "none"}
				thinkingDisabled = true
			} else {
				out["reasoning"] = map[string]any{"effort": effort, "summary": "auto"}
			}
		case "disabled":
			out["reasoning"] = map[string]any{"effort": "none"}
			thinkingDisabled = true
		case "adaptive":
			effort := "high"
			if oc, ok := anthReq["output_config"].(map[string]any); ok {
				if e := normalizeOutboundReasoningEffort(asString(oc["effort"])); e != "" {
					effort = e
				}
			}
			if effort == "none" {
				out["reasoning"] = map[string]any{"effort": "none"}
				thinkingDisabled = true
			} else {
				out["reasoning"] = map[string]any{"effort": effort, "summary": "auto"}
			}
		}
	} else if oc, ok := anthReq["output_config"].(map[string]any); ok {
		if e := normalizeOutboundReasoningEffort(asString(oc["effort"])); e != "" {
			if e == "none" {
				out["reasoning"] = map[string]any{"effort": "none"}
				thinkingDisabled = true
			} else {
				out["reasoning"] = map[string]any{"effort": e, "summary": "auto"}
			}
		}
	}
	if !thinkingDisabled {
		if rm, ok := out["reasoning"].(map[string]any); ok && asString(rm["effort"]) != "" && asString(rm["effort"]) != "none" {
			delete(out, "temperature")
			delete(out, "top_p")
		}
	}

	if sys := extractPlainText(anthReq["system"]); strings.TrimSpace(sys) != "" {
		out["instructions"] = sys
	}

	var items []any
	if msgs, ok := anthReq["messages"].([]any); ok {
		for _, rawMsg := range msgs {
			msg, ok := rawMsg.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(asString(msg["role"])))
			if role != "user" && role != "assistant" {
				continue
			}
			textType := "input_text"
			if role == "assistant" {
				textType = "output_text"
			}
			switch content := msg["content"].(type) {
			case string:
				if content != "" {
					items = append(items, map[string]any{
						"type":    "message",
						"role":    role,
						"content": content,
					})
				}
			case []any:
				var msgParts []any
				flushParts := func() {
					if len(msgParts) == 0 {
						return
					}
					items = append(items, map[string]any{
						"type":    "message",
						"role":    role,
						"content": msgParts,
					})
					msgParts = nil
				}
				for _, rawBlk := range content {
					blk, ok := rawBlk.(map[string]any)
					if !ok {
						continue
					}
					switch asString(blk["type"]) {
					case "text":
						if txt := asString(blk["text"]); txt != "" {
							msgParts = append(msgParts, map[string]any{"type": textType, "text": txt})
						}
					case "document":
						if src, ok := blk["source"].(map[string]any); ok && asString(src["type"]) == "text" {
							if data := asString(src["data"]); data != "" {
								msgParts = append(msgParts, map[string]any{"type": textType, "text": data})
							}
						} else if title := asString(blk["title"]); title != "" {
							msgParts = append(msgParts, map[string]any{"type": textType, "text": "[Document: " + title + "]"})
						}
					case "image":
						if imgPart := anthropicImageBlockToInputImage(blk); imgPart != nil {
							msgParts = append(msgParts, imgPart)
						}
					case "thinking":
						flushParts()
						item := map[string]any{
							"type":    "reasoning",
							"summary": []any{map[string]any{"type": "summary_text", "text": asString(blk["thinking"])}},
						}
						if sig := asString(blk["signature"]); sig != "" {
							if strings.HasPrefix(sig, sigEnvelopePrefix) {
								item["encrypted_content"] = sig
							} else if sigSide != nil {
								if wrapped, ok := sigSide.Get(anthropicSigSideKey(sig)); ok {
									item["encrypted_content"] = wrapped
								}
							}
						}
						items = append(items, item)
					case "redacted_thinking":
						if data := asString(blk["data"]); data != "" {
							wrapped := ""
							if strings.HasPrefix(data, sigEnvelopePrefix) {
								wrapped = data
							} else if sigSide != nil {
								if found, ok := sigSide.Get(anthropicSigSideKey(data)); ok {
									wrapped = found
								}
							}
							if wrapped != "" {
								flushParts()
								items = append(items, map[string]any{
									"type":              "reasoning",
									"summary":           []any{},
									"encrypted_content": wrapped,
								})
							}
						}
					case "tool_use":
						flushParts()
						callID := asString(blk["id"])
						if callID == "" {
							callID = newID("call")
						}
						argsBytes, _ := json.Marshal(blk["input"])
						argsStr := string(argsBytes)
						if argsStr == "" || argsStr == "null" {
							argsStr = "{}"
						}
						items = append(items, map[string]any{
							"type":      "function_call",
							"call_id":   callID,
							"name":      asString(blk["name"]),
							"arguments": argsStr,
						})
					case "tool_result":
						flushParts()
						callID := asString(blk["tool_use_id"])
						isErr := asBool(blk["is_error"], false)
						outItem := map[string]any{
							"type":    "function_call_output",
							"call_id": callID,
						}
						switch c := blk["content"].(type) {
						case string:
							txt := c
							if isErr && !strings.HasPrefix(txt, "[ERROR]") {
								if txt == "" {
									txt = "[ERROR]"
								} else {
									txt = "[ERROR]\n" + txt
								}
							}
							outItem["output"] = txt
						case []any:
							var textParts []string
							var imgParts []any
							hasUnknown := false
							for _, sub := range c {
								sm, ok := sub.(map[string]any)
								if !ok {
									hasUnknown = true
									continue
								}
								switch asString(sm["type"]) {
								case "text":
									if txt := asString(sm["text"]); txt != "" {
										textParts = append(textParts, txt)
									}
								case "image":
									if imgPart := anthropicImageBlockToInputImage(sm); imgPart != nil {
										imgParts = append(imgParts, imgPart)
									}
								default:
									hasUnknown = true
								}
							}
							if len(imgParts) > 0 {
								mm := make([]any, 0, len(imgParts)+1)
								joined := strings.Join(textParts, "\n")
								if isErr && !strings.HasPrefix(joined, "[ERROR]") {
									if joined == "" {
										joined = "[ERROR]"
									} else {
										joined = "[ERROR]\n" + joined
									}
								}
								if joined != "" {
									mm = append(mm, map[string]any{"type": "input_text", "text": joined})
								}
								mm = append(mm, imgParts...)
								outItem["output"] = mm
							} else if len(textParts) > 0 && !hasUnknown {
								joined := strings.Join(textParts, "\n")
								if isErr && !strings.HasPrefix(joined, "[ERROR]") {
									joined = "[ERROR]\n" + joined
								}
								outItem["output"] = joined
							} else {
								txt := stringifyOutput(c)
								if isErr && !strings.HasPrefix(txt, "[ERROR]") {
									txt = "[ERROR]\n" + txt
								}
								outItem["output"] = txt
							}
						default:
							txt := stringifyOutput(c)
							if isErr && !strings.HasPrefix(txt, "[ERROR]") {
								if txt == "" {
									txt = "[ERROR]"
								} else {
									txt = "[ERROR]\n" + txt
								}
							}
							outItem["output"] = txt
						}
						items = append(items, outItem)
					}
				}
				flushParts()
			}
		}
	}
	out["input"] = items

	if rawTools, ok := anthReq["tools"].([]any); ok && len(rawTools) > 0 {
		respTools := make([]any, 0, len(rawTools))
		for _, rt := range rawTools {
			tm, ok := rt.(map[string]any)
			if !ok {
				continue
			}
			name := asString(tm["name"])
			if name == "" {
				continue
			}
			tool := map[string]any{
				"type": "function",
				"name": name,
			}
			if desc := asString(tm["description"]); desc != "" {
				tool["description"] = desc
			}
			if schema, ok := tm["input_schema"]; ok && schema != nil {
				tool["parameters"] = schema
			}
			respTools = append(respTools, tool)
		}
		if len(respTools) > 0 {
			out["tools"] = respTools
		}
	}

	if tc, ok := anthReq["tool_choice"].(map[string]any); ok {
		switch strings.ToLower(strings.TrimSpace(asString(tc["type"]))) {
		case "auto":
			out["tool_choice"] = "auto"
		case "any":
			out["tool_choice"] = "required"
		case "none":
			out["tool_choice"] = "none"
		case "tool":
			if name := asString(tc["name"]); name != "" {
				out["tool_choice"] = map[string]any{"type": "function", "name": name}
			}
		}
	}
	return out
}

func anthropicImageBlockToInputImage(blk map[string]any) map[string]any {
	src, ok := blk["source"].(map[string]any)
	if !ok {
		return nil
	}
	switch asString(src["type"]) {
	case "base64":
		mt := asString(src["media_type"])
		data := asString(src["data"])
		if mt != "" && data != "" {
			return map[string]any{
				"type":      "input_image",
				"image_url": "data:" + mt + ";base64," + data,
			}
		}
	case "url":
		if u := asString(src["url"]); u != "" {
			return map[string]any{
				"type":      "input_image",
				"image_url": u,
			}
		}
	}
	return nil
}

func decodeEnvelopeByKind(encoded, wantKind string) (sigBlob string, redacted bool, ok bool) {
	if !strings.HasPrefix(encoded, sigEnvelopePrefix) {
		return "", false, false
	}
	parts := strings.TrimPrefix(encoded, sigEnvelopePrefix)
	raw, err := base64.RawURLEncoding.DecodeString(parts)
	if err != nil {
		return "", false, false
	}
	var ws wrappedSignature
	if err := json.Unmarshal(raw, &ws); err != nil || ws.V != 1 {
		return "", false, false
	}
	if ws.OriginKind != wantKind || ws.SigBlob == "" {
		return "", false, false
	}
	return ws.SigBlob, ws.Redacted, true
}

func responsesObjToAnthropicJSON(respID, model string, outputItems []any, usage UsageEvent, status string, incompleteDetails map[string]any, sigSide *signatureSideTable) map[string]any {
	id := respID
	if id == "" {
		id = newID("msg")
	} else if strings.HasPrefix(id, "resp_") {
		id = "msg_" + strings.TrimPrefix(id, "resp_")
	}

	content := make([]map[string]any, 0, len(outputItems))
	hasToolUse := false

	for _, rawItem := range outputItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		switch asString(item["type"]) {
		case "reasoning":
			enc := asString(item["encrypted_content"])
			if sig, redacted, ok := decodeEnvelopeByKind(enc, "anthropic"); ok {
				if sigSide != nil && sig != "" {
					sigSide.Put(anthropicSigSideKey(sig), enc)
				}
				if redacted {
					content = append(content, map[string]any{"type": "redacted_thinking", "data": sig})
				} else {
					content = append(content, map[string]any{
						"type":      "thinking",
						"thinking":  extractReasoningText(item),
						"signature": sig,
					})
				}
			} else if txt := extractReasoningText(item); txt != "" {
				content = append(content, map[string]any{
					"type":     "thinking",
					"thinking": txt,
				})
			}
		case "message":
			if txt := extractPlainText(item["content"]); txt != "" {
				content = append(content, map[string]any{"type": "text", "text": txt})
			}
		case "function_call":
			hasToolUse = true
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			if callID == "" {
				callID = newID("toolu")
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    callID,
				"name":  asString(item["name"]),
				"input": parseJSONObjectOrEmpty(asString(item["arguments"])),
			})
		case "custom_tool_call":
			hasToolUse = true
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			if callID == "" {
				callID = newID("toolu")
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    callID,
				"name":  asString(item["name"]),
				"input": map[string]any{"input": asString(item["input"])},
			})
		}
	}

	stopReason := anthropicStopReasonFromCanonical(status, incompleteDetails, hasToolUse)
	nonCachedIn := usage.InputTokens - usage.CachedTokens
	if nonCachedIn < 0 {
		nonCachedIn = 0
	}

	u := map[string]any{
		"input_tokens":  nonCachedIn,
		"output_tokens": usage.OutputTokens,
	}
	if usage.CachedTokens > 0 {
		u["cache_read_input_tokens"] = usage.CachedTokens
	}

	return map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         u,
	}
}

type anthStreamItem struct {
	itemID     string
	kind       string // "thinking", "redacted_thinking", "text", "tool_use"
	callID     string
	name       string
	isFreeform bool
	buf        strings.Builder
	sig        string
	sigEnv     string
	redacted   string
	hasDeltas  bool
	done       bool
	flushed    bool
}

type anthropicSSEAdapter struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	scrubber *vault.Scrubber
	sigSide  *signatureSideTable
	id       string
	model    string

	started           bool
	finished          bool
	failed            bool
	termStatus        string
	incompleteDetails map[string]any
	nextIdx           int
	activeOpen        bool
	activeIdx         int
	activeType        string // "thinking", "redacted_thinking", "text", "tool_use"
	activeItemID      string
	hasToolUse        bool
	items             map[string]*anthStreamItem
	order             []string
	usage             UsageEvent
}

func newAnthropicSSEAdapter(w http.ResponseWriter, flusher http.Flusher, model string, scrubber *vault.Scrubber, sigSide *signatureSideTable) *anthropicSSEAdapter {
	return &anthropicSSEAdapter{
		w:        w,
		flusher:  flusher,
		scrubber: scrubber,
		sigSide:  sigSide,
		id:       newID("msg"),
		model:    model,
		items:    make(map[string]*anthStreamItem),
	}
}

func (a *anthropicSSEAdapter) getOrCreateItem(itemID, kind string) *anthStreamItem {
	if it, ok := a.items[itemID]; ok {
		if it.kind == "" && kind != "" {
			it.kind = kind
		}
		return it
	}
	it := &anthStreamItem{itemID: itemID, kind: kind}
	a.items[itemID] = it
	a.order = append(a.order, itemID)
	return it
}

func (a *anthropicSSEAdapter) recordAnthSig(rawSig, wrappedEnvelope string) {
	if a.sigSide != nil && rawSig != "" && wrappedEnvelope != "" {
		a.sigSide.Put(anthropicSigSideKey(rawSig), wrappedEnvelope)
	}
}

func (a *anthropicSSEAdapter) emitEvent(eventType string, payload map[string]any) {
	payload["type"] = eventType
	writeScrubbedSSEData(a.w, a.flusher, eventType, payload, a.scrubber)
}

func (a *anthropicSSEAdapter) ensureMessageStart() {
	if a.started {
		return
	}
	a.started = true
	nonCachedIn := a.usage.InputTokens - a.usage.CachedTokens
	if nonCachedIn < 0 {
		nonCachedIn = 0
	}
	startUsage := map[string]any{
		"input_tokens":  nonCachedIn,
		"output_tokens": 0,
	}
	if a.usage.CachedTokens > 0 {
		startUsage["cache_read_input_tokens"] = a.usage.CachedTokens
	}
	a.emitEvent("message_start", map[string]any{
		"message": map[string]any{
			"id":            a.id,
			"type":          "message",
			"role":          "assistant",
			"content":       []any{},
			"model":         a.model,
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         startUsage,
		},
	})
}

func (a *anthropicSSEAdapter) closeActiveBlock() {
	if !a.activeOpen {
		return
	}
	a.emitEvent("content_block_stop", map[string]any{
		"index": a.activeIdx,
	})
	if it, ok := a.items[a.activeItemID]; ok {
		it.flushed = true
	}
	a.activeOpen = false
	a.activeType = ""
	a.activeItemID = ""
}

func (a *anthropicSSEAdapter) startBlock(blockType, itemID string, contentBlock map[string]any) {
	a.ensureMessageStart()
	a.closeActiveBlock()
	a.activeIdx = a.nextIdx
	a.nextIdx++
	a.activeOpen = true
	a.activeType = blockType
	a.activeItemID = itemID
	a.emitEvent("content_block_start", map[string]any{
		"index":         a.activeIdx,
		"content_block": contentBlock,
	})
}

func (a *anthropicSSEAdapter) emitBufferedItem(it *anthStreamItem, keepOpenIfInProgress bool) {
	if it.flushed {
		return
	}
	switch it.kind {
	case "redacted_thinking":
		if it.redacted == "" {
			it.flushed = true
			return
		}
		a.recordAnthSig(it.redacted, it.sigEnv)
		a.startBlock("redacted_thinking", it.itemID, map[string]any{
			"type": "redacted_thinking",
			"data": it.redacted,
		})
		a.closeActiveBlock()
	case "thinking":
		if it.buf.Len() == 0 && !it.done {
			return
		}
		a.startBlock("thinking", it.itemID, map[string]any{"type": "thinking", "thinking": ""})
		if it.buf.Len() > 0 {
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "thinking_delta", "thinking": it.buf.String()},
			})
			it.buf.Reset()
			it.hasDeltas = true
		}
		if it.done {
			if it.sig != "" {
				a.recordAnthSig(it.sig, it.sigEnv)
				a.emitEvent("content_block_delta", map[string]any{
					"index": a.activeIdx,
					"delta": map[string]any{"type": "signature_delta", "signature": it.sig},
				})
			}
			a.closeActiveBlock()
		} else if !keepOpenIfInProgress {
			a.closeActiveBlock()
		}
	case "text":
		if it.buf.Len() == 0 && !it.done {
			return
		}
		a.startBlock("text", it.itemID, map[string]any{"type": "text", "text": ""})
		if it.buf.Len() > 0 {
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "text_delta", "text": it.buf.String()},
			})
			it.buf.Reset()
			it.hasDeltas = true
		}
		if it.done || !keepOpenIfInProgress {
			a.closeActiveBlock()
		}
	case "tool_use":
		a.hasToolUse = true
		callID := it.callID
		if callID == "" {
			callID = newID("toolu")
			it.callID = callID
		}
		a.startBlock("tool_use", it.itemID, map[string]any{
			"type":  "tool_use",
			"id":    callID,
			"name":  it.name,
			"input": map[string]any{},
		})
		if it.buf.Len() > 0 {
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": it.buf.String()},
			})
			it.buf.Reset()
			it.hasDeltas = true
		} else if it.done || !keepOpenIfInProgress {
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"},
			})
			it.hasDeltas = true
		}
		if it.done || !keepOpenIfInProgress {
			a.closeActiveBlock()
		}
	}
}

func (a *anthropicSSEAdapter) drainQueuedItems(keepOpenLast bool) {
	if a.activeOpen {
		return
	}
	for _, id := range a.order {
		it := a.items[id]
		if it == nil || it.flushed {
			continue
		}
		if it.done {
			a.emitBufferedItem(it, false)
			continue
		}
		if keepOpenLast {
			a.emitBufferedItem(it, true)
			if a.activeOpen {
				return
			}
		} else {
			a.emitBufferedItem(it, false)
		}
	}
}

func (a *anthropicSSEAdapter) captureTerminalMeta(ev map[string]any) {
	if resp, ok := ev["response"].(map[string]any); ok {
		if st := asString(resp["status"]); st != "" {
			a.termStatus = st
		}
		if inc, ok := resp["incomplete_details"].(map[string]any); ok {
			a.incompleteDetails = inc
		}
		if u, ok := resp["usage"].(map[string]any); ok {
			extractResponsesUsage(u, &a.usage)
		}
	}
}

func (a *anthropicSSEAdapter) HandleEvent(eventType string, ev map[string]any) {
	switch eventType {
	case "response.created", "response.in_progress":
		if resp, ok := ev["response"].(map[string]any); ok {
			if id := asString(resp["id"]); id != "" && !a.started {
				if strings.HasPrefix(id, "resp_") {
					a.id = "msg_" + strings.TrimPrefix(id, "resp_")
				} else {
					a.id = id
				}
			}
			if u, ok := resp["usage"].(map[string]any); ok {
				extractResponsesUsage(u, &a.usage)
			}
		}
		if eventType == "response.created" {
			a.ensureMessageStart()
		}

	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		delta := asString(ev["delta"])
		if delta == "" {
			return
		}
		itemID := asString(ev["item_id"])
		if itemID == "" {
			itemID = "_anon_reason"
		}
		it := a.getOrCreateItem(itemID, "thinking")
		if a.activeOpen && a.activeItemID == itemID && a.activeType == "thinking" {
			it.hasDeltas = true
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "thinking_delta", "thinking": delta},
			})
			return
		}
		if !a.activeOpen {
			it.hasDeltas = true
			a.startBlock("thinking", itemID, map[string]any{"type": "thinking", "thinking": ""})
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "thinking_delta", "thinking": delta},
			})
			return
		}
		it.buf.WriteString(delta)

	case "response.output_text.delta":
		delta := asString(ev["delta"])
		if delta == "" {
			return
		}
		itemID := asString(ev["item_id"])
		if itemID == "" {
			itemID = "_anon_text"
		}
		it := a.getOrCreateItem(itemID, "text")
		if a.activeOpen && a.activeItemID == itemID && a.activeType == "text" {
			it.hasDeltas = true
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "text_delta", "text": delta},
			})
			return
		}
		if !a.activeOpen {
			it.hasDeltas = true
			a.startBlock("text", itemID, map[string]any{"type": "text", "text": ""})
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "text_delta", "text": delta},
			})
			return
		}
		// Buffer text while another block (e.g. thinking awaiting signature_delta
		// or an active tool_use) is still open.
		it.buf.WriteString(delta)

	case "response.output_item.added":
		item, ok := ev["item"].(map[string]any)
		if !ok {
			return
		}
		t := asString(item["type"])
		if t == "function_call" || t == "custom_tool_call" {
			a.hasToolUse = true
			itemID := asString(item["id"])
			if itemID == "" {
				itemID = asString(item["call_id"])
			}
			if itemID == "" {
				itemID = newID("anon_fc")
			}
			callID := asString(item["call_id"])
			if callID == "" {
				callID = newID("toolu")
			}
			it := a.getOrCreateItem(itemID, "tool_use")
			it.callID = callID
			it.name = asString(item["name"])
			it.isFreeform = t == "custom_tool_call"
			if !a.activeOpen {
				a.startBlock("tool_use", itemID, map[string]any{
					"type":  "tool_use",
					"id":    it.callID,
					"name":  it.name,
					"input": map[string]any{},
				})
			}
		}

	case "response.function_call_arguments.delta":
		delta := asString(ev["delta"])
		if delta == "" {
			return
		}
		itemID := asString(ev["item_id"])
		if itemID == "" {
			if a.activeOpen && a.activeType == "tool_use" {
				itemID = a.activeItemID
			} else {
				itemID = "_anon_tool"
			}
		}
		it := a.getOrCreateItem(itemID, "tool_use")
		a.hasToolUse = true
		if a.activeOpen && a.activeItemID == itemID && a.activeType == "tool_use" {
			it.hasDeltas = true
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": delta},
			})
			return
		}
		// Never close an active parallel tool_use block; buffer per itemID cleanly.
		it.buf.WriteString(delta)

	case "response.custom_tool_call_input.done":
		itemID := asString(ev["item_id"])
		if itemID == "" {
			return
		}
		it := a.getOrCreateItem(itemID, "tool_use")
		if it.hasDeltas {
			return
		}
		argsBytes, _ := json.Marshal(map[string]string{"input": asString(ev["input"])})
		if a.activeOpen && a.activeItemID == itemID && a.activeType == "tool_use" {
			it.hasDeltas = true
			a.emitEvent("content_block_delta", map[string]any{
				"index": a.activeIdx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": string(argsBytes)},
			})
		} else {
			it.buf.Reset()
			it.buf.Write(argsBytes)
		}

	case "response.output_item.done":
		item, ok := ev["item"].(map[string]any)
		if !ok {
			return
		}
		itemID := asString(item["id"])
		switch asString(item["type"]) {
		case "reasoning":
			if itemID == "" {
				itemID = "_anon_reason"
			}
			enc := asString(item["encrypted_content"])
			sig, redacted, hasAnthSig := decodeEnvelopeByKind(enc, "anthropic")
			if hasAnthSig && redacted {
				it := a.getOrCreateItem(itemID, "redacted_thinking")
				it.redacted = sig
				it.sigEnv = enc
				it.done = true
				if !a.activeOpen {
					a.emitBufferedItem(it, false)
					a.drainQueuedItems(true)
				}
				return
			}
			it := a.getOrCreateItem(itemID, "thinking")
			it.done = true
			if hasAnthSig && !redacted && sig != "" {
				it.sig = sig
				it.sigEnv = enc
			}
			if !it.hasDeltas && it.buf.Len() == 0 {
				if txt := extractReasoningText(item); txt != "" {
					it.buf.WriteString(txt)
				}
			}
			if a.activeOpen && a.activeItemID == itemID && a.activeType == "thinking" {
				if it.buf.Len() > 0 {
					a.emitEvent("content_block_delta", map[string]any{
						"index": a.activeIdx,
						"delta": map[string]any{"type": "thinking_delta", "thinking": it.buf.String()},
					})
					it.buf.Reset()
					it.hasDeltas = true
				}
				if it.sig != "" {
					a.recordAnthSig(it.sig, it.sigEnv)
					a.emitEvent("content_block_delta", map[string]any{
						"index": a.activeIdx,
						"delta": map[string]any{"type": "signature_delta", "signature": it.sig},
					})
				}
				a.closeActiveBlock()
				a.drainQueuedItems(true)
			} else if !a.activeOpen {
				a.emitBufferedItem(it, false)
				a.drainQueuedItems(true)
			}

		case "message":
			if itemID == "" {
				itemID = "_anon_text"
			}
			it := a.getOrCreateItem(itemID, "text")
			it.done = true
			if !it.hasDeltas && it.buf.Len() == 0 {
				if txt := extractPlainText(item["content"]); txt != "" {
					it.buf.WriteString(txt)
				}
			}
			if a.activeOpen && a.activeItemID == itemID && a.activeType == "text" {
				if it.buf.Len() > 0 {
					a.emitEvent("content_block_delta", map[string]any{
						"index": a.activeIdx,
						"delta": map[string]any{"type": "text_delta", "text": it.buf.String()},
					})
					it.buf.Reset()
					it.hasDeltas = true
				}
				a.closeActiveBlock()
				a.drainQueuedItems(true)
			} else if !a.activeOpen {
				a.emitBufferedItem(it, false)
				a.drainQueuedItems(true)
			}

		case "function_call":
			a.hasToolUse = true
			if itemID == "" {
				itemID = asString(item["call_id"])
			}
			if itemID == "" {
				itemID = newID("anon_fc")
			}
			it := a.getOrCreateItem(itemID, "tool_use")
			it.done = true
			if it.callID == "" {
				if cid := asString(item["call_id"]); cid != "" {
					it.callID = cid
				} else {
					it.callID = newID("toolu")
				}
			}
			if it.name == "" {
				it.name = asString(item["name"])
			}
			if !it.hasDeltas && it.buf.Len() == 0 {
				args := asString(item["arguments"])
				if args == "" {
					args = "{}"
				}
				it.buf.WriteString(args)
			}
			if a.activeOpen && a.activeItemID == itemID && a.activeType == "tool_use" {
				if it.buf.Len() > 0 {
					a.emitEvent("content_block_delta", map[string]any{
						"index": a.activeIdx,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": it.buf.String()},
					})
					it.buf.Reset()
					it.hasDeltas = true
				} else if !it.hasDeltas {
					a.emitEvent("content_block_delta", map[string]any{
						"index": a.activeIdx,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"},
					})
					it.hasDeltas = true
				}
				a.closeActiveBlock()
				a.drainQueuedItems(true)
			} else if !a.activeOpen {
				a.emitBufferedItem(it, false)
				a.drainQueuedItems(true)
			}

		case "custom_tool_call":
			a.hasToolUse = true
			if itemID == "" {
				itemID = asString(item["call_id"])
			}
			if itemID == "" {
				itemID = newID("anon_fc")
			}
			it := a.getOrCreateItem(itemID, "tool_use")
			it.isFreeform = true
			it.done = true
			if it.callID == "" {
				if cid := asString(item["call_id"]); cid != "" {
					it.callID = cid
				} else {
					it.callID = newID("toolu")
				}
			}
			if it.name == "" {
				it.name = asString(item["name"])
			}
			if !it.hasDeltas && it.buf.Len() == 0 {
				argsBytes, _ := json.Marshal(map[string]string{"input": asString(item["input"])})
				it.buf.Write(argsBytes)
			}
			if a.activeOpen && a.activeItemID == itemID && a.activeType == "tool_use" {
				if it.buf.Len() > 0 {
					a.emitEvent("content_block_delta", map[string]any{
						"index": a.activeIdx,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": it.buf.String()},
					})
					it.buf.Reset()
					it.hasDeltas = true
				}
				a.closeActiveBlock()
				a.drainQueuedItems(true)
			} else if !a.activeOpen {
				a.emitBufferedItem(it, false)
				a.drainQueuedItems(true)
			}
		}

	case "response.completed", "response.incomplete":
		a.captureTerminalMeta(ev)
		a.Finish(a.usage)

	case "response.failed", "error":
		if a.failed || a.finished {
			return
		}
		a.failed = true
		msg := extractErrorObjMessage(ev["error"], ev)
		if resp, ok := ev["response"].(map[string]any); ok {
			msg = extractErrorObjMessage(resp["error"], resp)
		}
		a.emitEvent("error", map[string]any{
			"error": map[string]any{
				"type":    "api_error",
				"message": msg,
			},
		})
	}
}

func (a *anthropicSSEAdapter) Finish(usage UsageEvent) {
	if a.finished || a.failed {
		return
	}
	a.finished = true
	a.ensureMessageStart()
	if a.activeOpen {
		if it, ok := a.items[a.activeItemID]; ok {
			if it.kind == "thinking" && it.sig != "" {
				a.recordAnthSig(it.sig, it.sigEnv)
				a.emitEvent("content_block_delta", map[string]any{
					"index": a.activeIdx,
					"delta": map[string]any{"type": "signature_delta", "signature": it.sig},
				})
			} else if it.kind == "tool_use" && !it.hasDeltas && it.buf.Len() > 0 {
				a.emitEvent("content_block_delta", map[string]any{
					"index": a.activeIdx,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": it.buf.String()},
				})
				it.buf.Reset()
				it.hasDeltas = true
			}
		}
		a.closeActiveBlock()
	}
	a.drainQueuedItems(false)
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.ReasoningTokens > 0 {
		a.usage = usage
	}
	stopReason := anthropicStopReasonFromCanonical(a.termStatus, a.incompleteDetails, a.hasToolUse)
	deltaUsage := map[string]any{
		"output_tokens": a.usage.OutputTokens,
	}
	if a.usage.InputTokens > 0 || a.usage.CachedTokens > 0 {
		nonCachedIn := a.usage.InputTokens - a.usage.CachedTokens
		if nonCachedIn < 0 {
			nonCachedIn = 0
		}
		deltaUsage["input_tokens"] = nonCachedIn
		if a.usage.CachedTokens > 0 {
			deltaUsage["cache_read_input_tokens"] = a.usage.CachedTokens
		}
	}
	a.emitEvent("message_delta", map[string]any{
		"delta": map[string]any{
			"stop_reason":   stopReason,
			"stop_sequence": nil,
		},
		"usage": deltaUsage,
	})
	a.emitEvent("message_stop", map[string]any{})
}

// handleGeminiGenerateContent implements
// POST /p/{provider_id}/v1beta/models/{model_action} supporting
// {model}:generateContent and {model}:streamGenerateContent.
func (p *Proxy) handleGeminiGenerateContent(w http.ResponseWriter, r *http.Request) {
	scrubber := p.newScrubber()
	scope, providerID, provider, ok := p.authorizeProviderRequest(w, r, scrubber)
	if !ok {
		return
	}

	modelAction := r.PathValue("model_action")
	colonIdx := strings.LastIndex(modelAction, ":")
	if colonIdx <= 0 || colonIdx+1 >= len(modelAction) {
		writeBridgeError(w, http.StatusBadRequest, "invalid_gemini_path", "expected /v1beta/models/{model}:generateContent or :streamGenerateContent", scrubber)
		return
	}
	modelFromPath := modelAction[:colonIdx]
	action := modelAction[colonIdx+1:]
	var stream bool
	switch action {
	case "generateContent":
		stream = false
	case "streamGenerateContent":
		stream = true
	default:
		writeBridgeError(w, http.StatusBadRequest, "unsupported_gemini_action", fmt.Sprintf("unsupported Gemini action %q", action), scrubber)
		return
	}

	bodyBytes, ok := readBoundedRequestBody(w, r, maxBridgeRequestBodyBytes, scrubber)
	if !ok {
		return
	}
	var gemReq map[string]any
	if err := json.Unmarshal(bodyBytes, &gemReq); err != nil {
		writeBridgeError(w, http.StatusBadRequest, "invalid_json", err.Error(), scrubber)
		return
	}

	req := geminiToResponsesReq(modelFromPath, stream, gemReq)
	modelID, modelCfg := resolveModelConfig(provider, req)

	upstreamResp, kind, kd, toolMap, ok := p.dispatchUpstreamForProtocol(w, r, scope, providerID, provider, modelCfg, req, stream, "gemini", scrubber)
	if !ok {
		return
	}
	defer upstreamResp.Body.Close()

	if !stream {
		capW := newCanonicalResponseCapture()
		_, outputItems, usage, transErr := p.runCanonicalTranslator(capW, kind, upstreamResp.Body, modelID, kd, toolMap, false, scrubber)
		if transErr != nil {
			writeBridgeError(w, http.StatusBadGateway, "translate_failed", transErr.Error(), scrubber)
			return
		}
		var canonical map[string]any
		if len(capW.buf.Bytes()) > 0 {
			_ = json.Unmarshal(capW.buf.Bytes(), &canonical)
		}
		if len(outputItems) == 0 && canonical != nil {
			if out, ok := canonical["output"].([]any); ok {
				outputItems = out
			}
		}
		var status string
		var incompleteDetails map[string]any
		if canonical != nil {
			status = asString(canonical["status"])
			incompleteDetails, _ = canonical["incomplete_details"].(map[string]any)
		}
		gemResp := responsesObjToGeminiJSON(modelID, outputItems, usage, status, incompleteDetails)
		writeScrubbedJSON(w, http.StatusOK, gemResp, scrubber)
		p.recordUsage(scope, providerID, modelID, usage)
		return
	}

	flusher := initSSEHeaders(w)
	adapter := newGeminiSSEAdapter(w, flusher, modelID, scrubber)
	cbWriter := newCallbackSSEWriter(adapter.HandleEvent)
	_, _, usage, transErr := p.runCanonicalTranslator(cbWriter, kind, upstreamResp.Body, modelID, kd, toolMap, true, scrubber)
	cbWriter.FlushPending()
	if transErr != nil && !adapter.failed {
		writeScrubbedSSEData(w, flusher, "", map[string]any{
			"error": map[string]any{
				"code":    http.StatusBadGateway,
				"status":  "UNAVAILABLE",
				"message": transErr.Error(),
			},
		}, scrubber)
	} else if !adapter.failed {
		adapter.Finish(usage)
	}
	p.recordUsage(scope, providerID, modelID, usage)
}

func geminiToResponsesReq(model string, stream bool, gemReq map[string]any) map[string]any {
	out := map[string]any{
		"model":  model,
		"stream": stream,
	}

	if genCfg, ok := gemReq["generationConfig"].(map[string]any); ok {
		if v, ok := genCfg["temperature"]; ok {
			out["temperature"] = v
		}
		if v, ok := genCfg["topP"]; ok {
			out["top_p"] = v
		}
		if v := asInt64(genCfg["maxOutputTokens"]); v > 0 {
			out["max_output_tokens"] = v
		}
		if stops, ok := genCfg["stopSequences"].([]any); ok && len(stops) > 0 {
			out["stop"] = stops
		}
		if tc, ok := genCfg["thinkingConfig"].(map[string]any); ok {
			if lvl := normalizeOutboundReasoningEffort(asString(tc["thinkingLevel"])); lvl != "" {
				if lvl == "none" {
					out["reasoning"] = map[string]any{"effort": "none"}
				} else {
					out["reasoning"] = map[string]any{"effort": lvl, "summary": "auto"}
				}
			} else if rawBudget, hasBudget := tc["thinkingBudget"]; hasBudget {
				budget := asInt64(rawBudget)
				if budget == 0 {
					out["reasoning"] = map[string]any{"effort": "none"}
				} else if budget < 0 {
					out["reasoning"] = map[string]any{"effort": "medium", "summary": "auto"}
				} else {
					out["reasoning"] = map[string]any{"effort": anthropicBudgetToEffort(budget), "summary": "auto"}
				}
			}
		}
	}

	if sysInst, ok := gemReq["systemInstruction"].(map[string]any); ok {
		if parts, ok := sysInst["parts"].([]any); ok {
			var sysTexts []string
			for _, rp := range parts {
				if pm, ok := rp.(map[string]any); ok {
					if txt := asString(pm["text"]); txt != "" {
						sysTexts = append(sysTexts, txt)
					}
				}
			}
			if len(sysTexts) > 0 {
				out["instructions"] = strings.Join(sysTexts, "\n\n")
			}
		}
	}

	var items []any
	lastCallIDByName := make(map[string]string)
	if contents, ok := gemReq["contents"].([]any); ok {
		for _, rc := range contents {
			cm, ok := rc.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(asString(cm["role"])))
			mappedRole := "user"
			textType := "input_text"
			if role == "model" || role == "assistant" {
				mappedRole = "assistant"
				textType = "output_text"
			}
			parts, _ := cm["parts"].([]any)
			var msgParts []any
			flushParts := func() {
				if len(msgParts) == 0 {
					return
				}
				items = append(items, map[string]any{
					"type":    "message",
					"role":    mappedRole,
					"content": msgParts,
				})
				msgParts = nil
			}
			for _, rp := range parts {
				pm, ok := rp.(map[string]any)
				if !ok {
					continue
				}
				sig := asString(pm["thoughtSignature"])
				if sig == "" {
					sig = asString(pm["thought_signature"])
				}
				if asBool(pm["thought"], false) {
					flushParts()
					item := map[string]any{
						"type":    "reasoning",
						"summary": []any{map[string]any{"type": "summary_text", "text": asString(pm["text"])}},
					}
					if strings.HasPrefix(sig, sigEnvelopePrefix) {
						item["encrypted_content"] = sig
					}
					items = append(items, item)
					continue
				}
				if fc, ok := pm["functionCall"].(map[string]any); ok {
					flushParts()
					name := asString(fc["name"])
					callID := asString(fc["id"])
					if callID == "" {
						callID = newID("call")
					}
					lastCallIDByName[name] = callID
					argsBytes, _ := json.Marshal(fc["args"])
					argsStr := string(argsBytes)
					if argsStr == "" || argsStr == "null" {
						argsStr = "{}"
					}
					fcItem := map[string]any{
						"type":      "function_call",
						"call_id":   callID,
						"name":      name,
						"arguments": argsStr,
					}
					if strings.HasPrefix(sig, sigEnvelopePrefix) {
						fcItem["encrypted_content"] = sig
					}
					items = append(items, fcItem)
					continue
				}
				if fr, ok := pm["functionResponse"].(map[string]any); ok {
					flushParts()
					name := asString(fr["name"])
					callID := asString(fr["id"])
					if callID == "" {
						callID = lastCallIDByName[name]
					}
					if callID == "" {
						callID = newID("call")
					}
					items = append(items, map[string]any{
						"type":    "function_call_output",
						"call_id": callID,
						"name":    name,
						"output":  stringifyOutput(fr["response"]),
					})
					continue
				}
				if idata, ok := pm["inlineData"].(map[string]any); ok {
					mt := asString(idata["mimeType"])
					data := asString(idata["data"])
					if mt != "" && data != "" {
						msgParts = append(msgParts, map[string]any{
							"type":      "input_image",
							"image_url": "data:" + mt + ";base64," + data,
						})
					}
					continue
				}
				if idata, ok := pm["inline_data"].(map[string]any); ok {
					mt := asString(idata["mime_type"])
					data := asString(idata["data"])
					if mt != "" && data != "" {
						msgParts = append(msgParts, map[string]any{
							"type":      "input_image",
							"image_url": "data:" + mt + ";base64," + data,
						})
					}
					continue
				}
				if txt := asString(pm["text"]); txt != "" {
					msgParts = append(msgParts, map[string]any{"type": textType, "text": txt})
				}
			}
			flushParts()
		}
	}
	out["input"] = items

	if rawTools, ok := gemReq["tools"].([]any); ok && len(rawTools) > 0 {
		var respTools []any
		for _, rt := range rawTools {
			tm, ok := rt.(map[string]any)
			if !ok {
				continue
			}
			decls, _ := tm["functionDeclarations"].([]any)
			for _, rd := range decls {
				dm, ok := rd.(map[string]any)
				if !ok {
					continue
				}
				name := asString(dm["name"])
				if name == "" {
					continue
				}
				tool := map[string]any{
					"type": "function",
					"name": name,
				}
				if desc := asString(dm["description"]); desc != "" {
					tool["description"] = desc
				}
				if params, ok := dm["parameters"]; ok && params != nil {
					tool["parameters"] = params
				}
				respTools = append(respTools, tool)
			}
		}
		if len(respTools) > 0 {
			out["tools"] = respTools
		}
	}

	if tc, ok := gemReq["toolConfig"].(map[string]any); ok {
		if fcc, ok := tc["functionCallingConfig"].(map[string]any); ok {
			switch strings.ToUpper(strings.TrimSpace(asString(fcc["mode"]))) {
			case "AUTO":
				out["tool_choice"] = "auto"
			case "NONE":
				out["tool_choice"] = "none"
			case "ANY":
				if allowed, ok := fcc["allowedFunctionNames"].([]any); ok && len(allowed) == 1 {
					if name := asString(allowed[0]); name != "" {
						out["tool_choice"] = map[string]any{"type": "function", "name": name}
						break
					}
				}
				out["tool_choice"] = "required"
			}
		}
	}
	return out
}

func formatGeminiUsage(u UsageEvent) map[string]any {
	totalOut := u.OutputTokens
	candOut := u.OutputTokens
	if totalOut == 0 && u.ReasoningTokens > 0 {
		totalOut = u.ReasoningTokens
		candOut = 0
	} else if u.ReasoningTokens > 0 && candOut >= u.ReasoningTokens {
		candOut -= u.ReasoningTokens
	}
	um := map[string]any{
		"promptTokenCount":     u.InputTokens,
		"candidatesTokenCount": candOut,
		"totalTokenCount":      u.InputTokens + totalOut,
	}
	if u.CachedTokens > 0 {
		um["cachedContentTokenCount"] = u.CachedTokens
	}
	if u.ReasoningTokens > 0 {
		um["thoughtsTokenCount"] = u.ReasoningTokens
	}
	return um
}

func responsesObjToGeminiJSON(model string, outputItems []any, usage UsageEvent, status string, incompleteDetails map[string]any) map[string]any {
	parts := make([]map[string]any, 0, len(outputItems))
	for _, rawItem := range outputItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		switch asString(item["type"]) {
		case "reasoning":
			part := map[string]any{
				"thought": true,
				"text":    extractReasoningText(item),
			}
			if sig, _, ok := decodeEnvelopeByKind(asString(item["encrypted_content"]), "google"); ok {
				part["thoughtSignature"] = sig
			}
			parts = append(parts, part)
		case "message":
			if txt := extractPlainText(item["content"]); txt != "" {
				parts = append(parts, map[string]any{"text": txt})
			}
		case "function_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			part := map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": asString(item["name"]),
					"args": parseJSONObjectOrEmpty(asString(item["arguments"])),
				},
			}
			if sig, _, ok := decodeEnvelopeByKind(asString(item["encrypted_content"]), "google"); ok {
				part["thoughtSignature"] = sig
			}
			parts = append(parts, part)
		case "custom_tool_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			part := map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": asString(item["name"]),
					"args": map[string]any{"input": asString(item["input"])},
				},
			}
			if sig, _, ok := decodeEnvelopeByKind(asString(item["encrypted_content"]), "google"); ok {
				part["thoughtSignature"] = sig
			}
			parts = append(parts, part)
		}
	}

	return map[string]any{
		"candidates": []map[string]any{
			{
				"content": map[string]any{
					"role":  "model",
					"parts": parts,
				},
				"finishReason": geminiFinishReasonFromCanonical(status, incompleteDetails),
				"index":        0,
			},
		},
		"usageMetadata": formatGeminiUsage(usage),
		"modelVersion":  model,
	}
}

type geminiSSEAdapter struct {
	w                 http.ResponseWriter
	flusher           http.Flusher
	scrubber          *vault.Scrubber
	model             string
	finished          bool
	failed            bool
	termStatus        string
	incompleteDetails map[string]any
	sawReason         map[string]bool
	sawText           map[string]bool
	emittedFCs        map[string]bool
	usage             UsageEvent
}

func newGeminiSSEAdapter(w http.ResponseWriter, flusher http.Flusher, model string, scrubber *vault.Scrubber) *geminiSSEAdapter {
	return &geminiSSEAdapter{
		w:          w,
		flusher:    flusher,
		scrubber:   scrubber,
		model:      model,
		sawReason:  make(map[string]bool),
		sawText:    make(map[string]bool),
		emittedFCs: make(map[string]bool),
	}
}

func (a *geminiSSEAdapter) emitChunk(parts []map[string]any, finishReason string, usage map[string]any) {
	cand := map[string]any{
		"index": 0,
	}
	if len(parts) > 0 {
		cand["content"] = map[string]any{
			"role":  "model",
			"parts": parts,
		}
	}
	if finishReason != "" {
		cand["finishReason"] = finishReason
	}
	payload := map[string]any{
		"candidates":   []map[string]any{cand},
		"modelVersion": a.model,
	}
	if usage != nil {
		payload["usageMetadata"] = usage
	}
	writeScrubbedSSEData(a.w, a.flusher, "", payload, a.scrubber)
}

func (a *geminiSSEAdapter) HandleEvent(eventType string, ev map[string]any) {
	switch eventType {
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if delta := asString(ev["delta"]); delta != "" {
			a.sawReason[asString(ev["item_id"])] = true
			a.emitChunk([]map[string]any{{"thought": true, "text": delta}}, "", nil)
		}
	case "response.output_text.delta":
		if delta := asString(ev["delta"]); delta != "" {
			a.sawText[asString(ev["item_id"])] = true
			a.emitChunk([]map[string]any{{"text": delta}}, "", nil)
		}
	case "response.output_item.done":
		item, ok := ev["item"].(map[string]any)
		if !ok {
			return
		}
		itemID := asString(item["id"])
		switch asString(item["type"]) {
		case "reasoning":
			if !a.sawReason[itemID] && !a.sawReason[""] {
				if txt := extractReasoningText(item); txt != "" {
					a.sawReason[itemID] = true
					part := map[string]any{"thought": true, "text": txt}
					if sig, _, ok := decodeEnvelopeByKind(asString(item["encrypted_content"]), "google"); ok {
						part["thoughtSignature"] = sig
					}
					a.emitChunk([]map[string]any{part}, "", nil)
				}
			}
		case "message":
			if !a.sawText[itemID] && !a.sawText[""] {
				if txt := extractPlainText(item["content"]); txt != "" {
					a.sawText[itemID] = true
					a.emitChunk([]map[string]any{{"text": txt}}, "", nil)
				}
			}
		case "function_call":
			if itemID != "" && a.emittedFCs[itemID] {
				return
			}
			a.emittedFCs[itemID] = true
			callID := asString(item["call_id"])
			if callID == "" {
				callID = itemID
			}
			part := map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": asString(item["name"]),
					"args": parseJSONObjectOrEmpty(asString(item["arguments"])),
				},
			}
			if sig, _, ok := decodeEnvelopeByKind(asString(item["encrypted_content"]), "google"); ok {
				part["thoughtSignature"] = sig
			}
			a.emitChunk([]map[string]any{part}, "", nil)
		case "custom_tool_call":
			if itemID != "" && a.emittedFCs[itemID] {
				return
			}
			a.emittedFCs[itemID] = true
			callID := asString(item["call_id"])
			if callID == "" {
				callID = itemID
			}
			part := map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": asString(item["name"]),
					"args": map[string]any{"input": asString(item["input"])},
				},
			}
			if sig, _, ok := decodeEnvelopeByKind(asString(item["encrypted_content"]), "google"); ok {
				part["thoughtSignature"] = sig
			}
			a.emitChunk([]map[string]any{part}, "", nil)
		}
	case "response.completed", "response.incomplete":
		if resp, ok := ev["response"].(map[string]any); ok {
			if st := asString(resp["status"]); st != "" {
				a.termStatus = st
			}
			if inc, ok := resp["incomplete_details"].(map[string]any); ok {
				a.incompleteDetails = inc
			}
			if u, ok := resp["usage"].(map[string]any); ok {
				extractResponsesUsage(u, &a.usage)
			}
		}
		a.Finish(a.usage)
	case "response.failed", "error":
		if a.failed || a.finished {
			return
		}
		a.failed = true
		msg := extractErrorObjMessage(ev["error"], ev)
		if resp, ok := ev["response"].(map[string]any); ok {
			msg = extractErrorObjMessage(resp["error"], resp)
		}
		writeScrubbedSSEData(a.w, a.flusher, "", map[string]any{
			"error": map[string]any{
				"code":    http.StatusBadGateway,
				"status":  "UNAVAILABLE",
				"message": msg,
			},
		}, a.scrubber)
	}
}

func (a *geminiSSEAdapter) Finish(usage UsageEvent) {
	if a.finished || a.failed {
		return
	}
	a.finished = true
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.ReasoningTokens > 0 {
		a.usage = usage
	}
	finishReason := geminiFinishReasonFromCanonical(a.termStatus, a.incompleteDetails)
	a.emitChunk(nil, finishReason, formatGeminiUsage(a.usage))
}
