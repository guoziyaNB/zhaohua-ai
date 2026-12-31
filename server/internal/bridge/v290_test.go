package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/vault"
)

func TestPersistentReasoningTranslationsAndClockTool(t *testing.T) {
	if !isHostedOpenAITool("clock") {
		t.Fatalf("expected clock to be recognized as hosted OpenAI tool")
	}
	if got := normalizeReasoningEffort("persist"); got != "persistent" {
		t.Fatalf("normalizeReasoningEffort(persist) = %q, want persistent", got)
	}
	if got := normalizeOutboundReasoningEffort("persistent"); got != "persistent" {
		t.Fatalf("normalizeOutboundReasoningEffort(persistent) = %q, want persistent", got)
	}
	if got := effortToGeminiThinkingLevel("persistent"); got != "HIGH" {
		t.Fatalf("effortToGeminiThinkingLevel(persistent) = %q, want HIGH", got)
	}
	if got := effortToAnthropicBudget("persistent"); got != 31999 {
		t.Fatalf("effortToAnthropicBudget(persistent) = %d, want 31999", got)
	}

	proxy := NewProxy(nil, nil, "", nil)
	baseReq := map[string]any{
		"model":     "gpt-5.3-codex",
		"input":     "think deeply",
		"reasoning": map[string]any{"effort": "persistent"},
	}

	// Third-party gateway: emit experimental.persistent, omit effort, DO NOT append clock.
	gwReq, _, sentClock, sentPersistent, err := proxy.buildUpstreamRequestWithOpts(
		context.Background(),
		"openai_responses",
		vault.ProviderEntry{BaseURL: "https://gateway.example.test/v1"},
		nil,
		baseReq,
		"sk-test",
		"kd",
		false,
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if sentClock || !sentPersistent {
		t.Fatalf("gateway flags sentClock=%v sentPersistent=%v, want false/true", sentClock, sentPersistent)
	}
	var gwBody map[string]any
	_ = json.NewDecoder(gwReq.Body).Decode(&gwBody)
	rm := gwBody["reasoning"].(map[string]any)
	if _, hasEffort := rm["effort"]; hasEffort {
		t.Fatalf("persistent reasoning must omit effort: %+v", rm)
	}
	if _, hasClock := gwBody["tools"]; hasClock {
		t.Fatalf("must not append clock tool for non-openai host: %+v", gwBody)
	}
	exp := rm["experimental"].(map[string]any)["persistent"].(map[string]any)
	if exp["deadline"] != "24h" || rm["summary"] != "auto" {
		t.Fatalf("unexpected persistent reasoning body: %+v", rm)
	}

	// Official api.openai.com: append clock tool once.
	oaiReq, _, sentClock, sentPersistent, err := proxy.buildUpstreamRequestWithOpts(
		context.Background(),
		"openai_responses",
		vault.ProviderEntry{BaseURL: "https://api.openai.com/v1"},
		nil,
		baseReq,
		"sk-test",
		"kd",
		false,
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !sentClock || !sentPersistent {
		t.Fatalf("openai flags sentClock=%v sentPersistent=%v, want true/true", sentClock, sentPersistent)
	}
	var oaiBody map[string]any
	_ = json.NewDecoder(oaiReq.Body).Decode(&oaiBody)
	tools := oaiBody["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["type"] != "clock" {
		t.Fatalf("expected single clock tool on api.openai.com, got %+v", tools)
	}

	// Chat / Anthropic / Gemini translations.
	chatBody, _ := buildChatCompletionsRequest(baseReq, vault.ProviderEntry{}, nil)
	if chatBody["reasoning_effort"] != "max" {
		t.Fatalf("chat reasoning_effort = %v, want max", chatBody["reasoning_effort"])
	}
	anthBody, _ := buildAnthropicRequest(baseReq, vault.ProviderEntry{}, nil, "kd")
	if anthBody["thinking"].(map[string]any)["budget_tokens"] != int64(31999) {
		t.Fatalf("anthropic thinking = %+v, want budget_tokens=31999", anthBody["thinking"])
	}
	gem3Req := shallowCloneMap(baseReq)
	gem3Req["model"] = "gemini-3-pro"
	gem3Body, _ := proxy.buildGeminiRequest(gem3Req, vault.ProviderEntry{}, nil, "kd")
	if gem3Body["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)["thinkingLevel"] != "HIGH" {
		t.Fatalf("gemini-3 thinkingConfig = %+v, want HIGH", gem3Body["generationConfig"])
	}
	gem2Req := shallowCloneMap(baseReq)
	gem2Req["model"] = "gemini-2.5-pro"
	gem2Body, _ := proxy.buildGeminiRequest(gem2Req, vault.ProviderEntry{}, nil, "kd")
	if gem2Body["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)["thinkingBudget"] != int64(31999) {
		t.Fatalf("gemini-2.5 thinkingConfig = %+v, want 31999", gem2Body["generationConfig"])
	}
}

func TestDispatchClockStripAndPersistentStepDownChain(t *testing.T) {
	if isUnsupportedEffortValueError(http.StatusBadRequest, []byte(`{"error":"max_tokens exceeded"}`), "max") {
		t.Fatalf("max_tokens error must not trigger max effort step-down")
	}

	store, err := vault.NewStore("", vault.ModeRAMOnly)
	if err != nil {
		t.Fatal(err)
	}
	tokens := vault.NewTokenManager()
	var (
		mu       sync.Mutex
		attempts []map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		n := len(attempts)
		attempts = append(attempts, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 0:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"unsupported_tool_type","message":"Tool type clock is not supported"}}`)
		case 1:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"Unknown parameter reasoning.experimental.persistent"}}`)
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"Unsupported reasoning effort: max"}}`)
		case 3:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"Unsupported reasoning effort: xhigh"}}`)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"resp_ok","object":"response","status":"completed","output":[]}`)
		}
	}))
	defer upstream.Close()

	pRaw, _ := json.Marshal(vault.ProviderEntry{
		ID:      "p_gw",
		Kind:    "openai_responses",
		Name:    "GW",
		BaseURL: upstream.URL + "/v1",
		Keys:    []string{"sk-gw-123456"},
	})
	if _, _, err := store.ApplySnapshotWithReport([]vault.SyncEntity{
		{EntityID: "provider:p_gw", Kind: "provider", Payload: pRaw},
	}, "dev1"); err != nil {
		t.Fatal(err)
	}
	tok, err := tokens.Mint(vault.TokenScope{
		SessionID:        "ses_test",
		AllowedProviders: []string{"p_gw"},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy := NewProxy(store, tokens, "", nil)
	reqBody := []byte(`{"model":"gpt-5.3-codex","input":"hi","reasoning":{"effort":"persistent"},"tools":[{"type":"clock"}]}`)
	httpReq := httptest.NewRequest(http.MethodPost, "/p/p_gw/v1/responses", bytes.NewReader(reqBody))
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 after fallback chain, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(attempts) != 5 {
		t.Fatalf("expected 5 attempts (clock strip -> persistent -> max -> xhigh -> high), got %d", len(attempts))
	}
	// Attempt 1 must have clock stripped while keeping persistent.
	if _, hasTools := attempts[1]["tools"]; hasTools {
		t.Fatalf("attempt 1 should strip clock tool: %+v", attempts[1])
	}
	if _, ok := attempts[1]["reasoning"].(map[string]any)["experimental"]; !ok {
		t.Fatalf("attempt 1 should still carry experimental.persistent: %+v", attempts[1]["reasoning"])
	}
	// Attempts 2, 3, 4 must step max -> xhigh -> high.
	wantEfforts := []string{"max", "xhigh", "high"}
	for i, want := range wantEfforts {
		rm := attempts[i+2]["reasoning"].(map[string]any)
		if rm["effort"] != want {
			t.Fatalf("attempt %d effort = %v, want %q", i+2, rm["effort"], want)
		}
		if _, hasExp := rm["experimental"]; hasExp {
			t.Fatalf("attempt %d must drop experimental after fallback: %+v", i+2, rm)
		}
	}
}

func TestDispatchPersistentUnsupportedToolTypeWithoutClock(t *testing.T) {
	store, err := vault.NewStore("", vault.ModeRAMOnly)
	if err != nil {
		t.Fatal(err)
	}
	tokens := vault.NewTokenManager()
	var (
		mu       sync.Mutex
		attempts []map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		n := len(attempts)
		attempts = append(attempts, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if n == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"unsupported_tool_type","message":"The selected model or endpoint does not support this tool type. Check the tool definitions and endpoint capabilities.","type":"invalid_request_error"}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_ok","object":"response","status":"completed","output":[]}`)
	}))
	defer upstream.Close()

	pRaw, _ := json.Marshal(vault.ProviderEntry{
		ID:      "p_gw",
		Kind:    "openai_responses",
		Name:    "GW",
		BaseURL: upstream.URL + "/v1",
		Keys:    []string{"sk-gw-123456"},
	})
	if _, _, err := store.ApplySnapshotWithReport([]vault.SyncEntity{
		{EntityID: "provider:p_gw", Kind: "provider", Payload: pRaw},
	}, "dev1"); err != nil {
		t.Fatal(err)
	}
	tok, err := tokens.Mint(vault.TokenScope{
		SessionID:        "ses_test_noclk",
		AllowedProviders: []string{"p_gw"},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy := NewProxy(store, tokens, "", nil)
	reqBody := []byte(`{"model":"gpt-6.3-astra","input":"hi","reasoning":{"effort":"persistent"}}`)
	httpReq := httptest.NewRequest(http.MethodPost, "/p/p_gw/v1/responses", bytes.NewReader(reqBody))
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 after persistent->max fallback, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts (persistent -> max), got %d", len(attempts))
	}
	if _, ok := attempts[0]["reasoning"].(map[string]any)["experimental"]; !ok {
		t.Fatalf("attempt 0 should send experimental.persistent: %+v", attempts[0]["reasoning"])
	}
	rm1 := attempts[1]["reasoning"].(map[string]any)
	if rm1["effort"] != "max" {
		t.Fatalf("attempt 1 effort = %v, want max", rm1["effort"])
	}
	if _, hasExp := rm1["experimental"]; hasExp {
		t.Fatalf("attempt 1 must omit experimental: %+v", rm1)
	}
}

func TestDispatchCodexTurnMetadataPersistentFallback(t *testing.T) {
	store, err := vault.NewStore("", vault.ModeRAMOnly)
	if err != nil {
		t.Fatal(err)
	}
	tokens := vault.NewTokenManager()
	var (
		mu       sync.Mutex
		attempts []map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		n := len(attempts)
		attempts = append(attempts, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if n == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"unsupported_tool_type","message":"The selected model or endpoint does not support this tool type.","type":"invalid_request_error"}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_ok","object":"response","status":"completed","output":[]}`)
	}))
	defer upstream.Close()

	pRaw, _ := json.Marshal(vault.ProviderEntry{
		ID:      "p_gw",
		Kind:    "openai_responses",
		Name:    "GW",
		BaseURL: upstream.URL + "/v1",
		Keys:    []string{"sk-gw-123456"},
	})
	if _, _, err := store.ApplySnapshotWithReport([]vault.SyncEntity{
		{EntityID: "provider:p_gw", Kind: "provider", Payload: pRaw},
	}, "dev1"); err != nil {
		t.Fatal(err)
	}
	tok, err := tokens.Mint(vault.TokenScope{
		SessionID:        "ses_test_codex_meta",
		AllowedProviders: []string{"p_gw"},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy := NewProxy(store, tokens, "", nil)
	reqBody := []byte(`{"model":"gpt-6.3-astra","input":[{"type":"message","role":"user","content":"hi"}],"reasoning":{"effort":"disabled","context":"all_turns"},"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"t1\",\"seq\":1234567890123456789,\"model\":\"gpt-6.3-astra\",\"reasoning_effort\":\"persistent\"}"}}`)
	httpReq := httptest.NewRequest(http.MethodPost, "/p/p_gw/v1/responses", bytes.NewReader(reqBody))
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 after x-codex-turn-metadata persistent->max fallback, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d", len(attempts))
	}
	rm1 := attempts[1]["reasoning"].(map[string]any)
	if rm1["effort"] != "max" || rm1["summary"] != "auto" {
		t.Fatalf("attempt 1 reasoning = %+v, want effort=max summary=auto", rm1)
	}
	rawMeta1 := attempts[1]["client_metadata"].(map[string]any)["x-codex-turn-metadata"].(string)
	dec := json.NewDecoder(bytes.NewBufferString(rawMeta1))
	dec.UseNumber()
	var meta1 map[string]any
	if err := dec.Decode(&meta1); err != nil {
		t.Fatalf("invalid rewritten x-codex-turn-metadata %q: %v", rawMeta1, err)
	}
	if meta1["reasoning_effort"] != "max" || meta1["turn_id"] != "t1" || meta1["model"] != "gpt-6.3-astra" || meta1["seq"].(json.Number).String() != "1234567890123456789" {
		t.Fatalf("unexpected rewritten x-codex-turn-metadata: %+v", meta1)
	}
}
