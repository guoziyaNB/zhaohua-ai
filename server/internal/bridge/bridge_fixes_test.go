package bridge

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mizaawa/mewhub/server/internal/vault"
)

func TestCodexAdditionalToolsNamespaceRoundTripAndStrictHygiene(t *testing.T) {
	var capturedChat, capturedAnth, capturedGem, capturedResp map[string]any

	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedChat)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_exec\",\"type\":\"function\",\"function\":{\"name\":\"exec\",\"arguments\":\"{\\\"input\\\":\\\"ls\\\"}\"}},{\"index\":1,\"id\":\"call_sleep\",\"type\":\"function\",\"function\":{\"name\":\"clock__sleep\",\"arguments\":\"{\\\"ms\\\":50}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer chatSrv.Close()

	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedAnth)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"clock__sleep","input":{"ms":20}},{"type":"tool_use","id":"tu_2","name":"exec","input":{"input":"pwd"}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	defer anthSrv.Close()

	gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedGem)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"g_1","name":"clock__sleep","args":{"ms":10}}},{"functionCall":{"id":"g_2","name":"exec","args":{"input":"echo ok"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`)
	}))
	defer gemSrv.Close()

	respSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedResp)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"resp_ok","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer respSrv.Close()

	store := seedVault(t, []vault.ProviderEntry{
		{ID: "chat", Kind: "openai_chat", BaseURL: chatSrv.URL + "/v1", Keys: []string{"sk-chat"}},
		{ID: "anth", Kind: "anthropic", BaseURL: anthSrv.URL + "/v1", Keys: []string{"sk-anth"}},
		{ID: "gem", Kind: "google", BaseURL: gemSrv.URL + "/v1beta", Keys: []string{"AIza-gem"}},
		{ID: "resp", Kind: "openai_responses", BaseURL: respSrv.URL + "/v1", Keys: []string{"sk-resp"}},
	}, nil)
	tokens := vault.NewTokenManager()
	tok, _ := tokens.Mint(vault.TokenScope{SessionID: "s-codex-ns"})
	proxy := NewProxy(store, tokens, "", nil)

	// Wire shape matching Codex 0.180.0: NO top-level "tools", tools inside input[0].type="additional_tools".
	makeReq := func(stream bool) string {
		b, _ := json.Marshal(map[string]any{
			"model":  "gpt-5.6-sol",
			"stream": stream,
			"input": []any{
				map[string]any{
					"type": "additional_tools",
					"id":   "at_1",
					"role": "developer",
					"tools": []any{
						map[string]any{
							"type": "namespace",
							"name": "functions",
							"tools": []any{
								map[string]any{"type": "custom", "name": "exec", "description": "Run shell"},
								map[string]any{
									"type":        "function",
									"name":        "bad_strict",
									"strict":      true,
									"parameters":  map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}},
									"description": "Missing additionalProperties:false",
								},
								map[string]any{
									"type":       "function",
									"name":       "good_strict",
									"strict":     true,
									"parameters": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"a": map[string]any{"type": "string"}}},
								},
							},
						},
						map[string]any{
							"type": "namespace",
							"name": "clock",
							"tools": []any{
								map[string]any{
									"type":       "function",
									"name":       "sleep",
									"parameters": map[string]any{"type": "object", "properties": map[string]any{"ms": map[string]any{"type": "integer"}}},
								},
							},
						},
					},
				},
				map[string]any{"type": "message", "role": "user", "content": "run"},
				map[string]any{"type": "function_call", "call_id": "prev_1", "namespace": "clock", "name": "sleep", "arguments": `{"ms":1}`},
				map[string]any{"type": "function_call_output", "call_id": "prev_1", "output": "done"},
			},
		})
		return string(b)
	}

	send := func(path string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		proxy.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Chat streaming.
	recChat := send("/p/chat/v1/responses", makeReq(true))
	if recChat.Code != http.StatusOK {
		t.Fatalf("chat expected 200, got %d: %s", recChat.Code, recChat.Body.String())
	}
	chatMsgsJSON, _ := json.Marshal(capturedChat["messages"])
	if strings.Contains(string(chatMsgsJSON), `"content":null,"role":"system"`) || strings.Contains(string(chatMsgsJSON), `"additional_tools"`) {
		t.Fatalf("additional_tools should not emit empty system stub: %s", chatMsgsJSON)
	}
	if !strings.Contains(string(chatMsgsJSON), `"name":"clock__sleep"`) {
		t.Fatalf("replayed namespaced call should flatten to clock__sleep: %s", chatMsgsJSON)
	}
	chatTools, _ := capturedChat["tools"].([]any)
	if len(chatTools) != 4 {
		t.Fatalf("expected 4 flattened tools in chat outbound, got %d: %v", len(chatTools), chatTools)
	}
	for _, rt := range chatTools {
		fn := rt.(map[string]any)["function"].(map[string]any)
		if fn["name"] == "bad_strict" && fn["strict"] != nil {
			t.Fatalf("expected strict dropped on bad_strict: %+v", fn)
		}
		if fn["name"] == "good_strict" && fn["strict"] != true {
			t.Fatalf("expected strict preserved on good_strict: %+v", fn)
		}
	}
	sse := recChat.Body.String()
	for _, want := range []string{
		`"type":"custom_tool_call"`,
		`"name":"exec"`,
		`"namespace":"functions"`,
		`"name":"sleep"`,
		`"namespace":"clock"`,
	} {
		if !strings.Contains(sse, want) {
			t.Fatalf("chat SSE missing restored namespace field %q:\n%s", want, sse)
		}
	}

	// 2. Anthropic non-streaming.
	recAnth := send("/p/anth/v1/responses", makeReq(false))
	if recAnth.Code != http.StatusOK {
		t.Fatalf("anthropic expected 200, got %d: %s", recAnth.Code, recAnth.Body.String())
	}
	anthJSON, _ := json.Marshal(capturedAnth["tools"])
	if !strings.Contains(string(anthJSON), `"clock__sleep"`) || !strings.Contains(string(anthJSON), `"exec"`) {
		t.Fatalf("anthropic outbound missing flattened tools: %s", anthJSON)
	}
	if !strings.Contains(recAnth.Body.String(), `"namespace":"clock"`) || !strings.Contains(recAnth.Body.String(), `"namespace":"functions"`) {
		t.Fatalf("anthropic non-stream response missing restored namespaces: %s", recAnth.Body.String())
	}

	// 3. Gemini non-streaming (also verifies $ref local resolution).
	recGem := send("/p/gem/v1/responses", makeReq(false))
	if recGem.Code != http.StatusOK {
		t.Fatalf("gemini expected 200, got %d: %s", recGem.Code, recGem.Body.String())
	}
	gemJSON, _ := json.Marshal(capturedGem["tools"])
	if !strings.Contains(string(gemJSON), `"clock__sleep"`) || !strings.Contains(string(gemJSON), `"exec"`) {
		t.Fatalf("gemini outbound missing flattened tools: %s", gemJSON)
	}
	if !strings.Contains(recGem.Body.String(), `"namespace":"clock"`) || !strings.Contains(recGem.Body.String(), `"namespace":"functions"`) {
		t.Fatalf("gemini non-stream response missing restored namespaces: %s", recGem.Body.String())
	}

	// 4. OpenAI Responses passthrough drops strict on invalid nested additional_tools schema.
	recResp := send("/p/resp/v1/responses", makeReq(false))
	if recResp.Code != http.StatusOK {
		t.Fatalf("responses expected 200, got %d: %s", recResp.Code, recResp.Body.String())
	}
	respIn := capturedResp["input"].([]any)
	atTools := respIn[0].(map[string]any)["tools"].([]any)[0].(map[string]any)["tools"].([]any)
	for _, rt := range atTools {
		tm := rt.(map[string]any)
		if tm["name"] == "bad_strict" && tm["strict"] != nil {
			t.Fatalf("expected strict dropped on nested bad_strict in responses passthrough: %+v", tm)
		}
		if tm["name"] == "good_strict" && tm["strict"] != true {
			t.Fatalf("expected strict kept on nested good_strict in responses passthrough: %+v", tm)
		}
	}
}

func TestStreamChatAndGeminiInterleavedReasoningMsgAndToolFixes(t *testing.T) {
	// Case-insensitive <THINK> splitter check.
	var ts thinkSplitter
	r1, t1 := ts.Feed("Hi <TH")
	r2, t2 := ts.Feed("INK>Plan</Th")
	r3, t3 := ts.Feed("ink>Bye")
	r4, t4 := ts.Flush()
	if r1+r2+r3+r4 != "Plan" || t1+t2+t3+t4 != "Hi Bye" {
		t.Fatalf("case-insensitive thinkSplitter mismatch: r=%q t=%q", r1+r2+r3+r4, t1+t2+t3+t4)
	}

	// Interleaved msg -> reasoning -> msg, fragmented freeform tool name, missing index tool_calls, finish_reason=length.
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"choices":[{"delta":{"content":"first msg"}}]}`,
			`{"choices":[{"delta":{"reasoning_content":"interleaved thought"}}]}`,
			`{"choices":[{"delta":{"content":"second msg"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_a","type":"function","function":{"name":"apply_"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_a","type":"function","function":{"name":"patch","arguments":"{\"input\":\"diff1\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_b","type":"function","function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}]},"finish_reason":"length"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":15,"completion_tokens":20}}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer chatSrv.Close()

	store := seedVault(t, []vault.ProviderEntry{{
		ID: "chat", Kind: "openai_chat", BaseURL: chatSrv.URL + "/v1", Keys: []string{"sk-c"},
	}}, nil)
	tokens := vault.NewTokenManager()
	tok, _ := tokens.Mint(vault.TokenScope{SessionID: "s-interleaved"})
	proxy := NewProxy(store, tokens, "", nil)

	body := `{"model":"gpt-6.3-astra","stream":true,"max_output_tokens":128,"input":"go","tools":[{"type":"custom","name":"apply_patch"},{"type":"function","name":"grep"}]}`
	req := httptest.NewRequest(http.MethodPost, "/p/chat/v1/responses", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(rec, req)
	sse := rec.Body.String()
	for _, want := range []string{
		`"text":"first msg"`,
		`"text":"interleaved thought"`,
		`"text":"second msg"`,
		`"type":"custom_tool_call"`,
		`"call_id":"call_a"`,
		`"input":"diff1"`,
		`"call_id":"call_b"`,
		`"name":"grep"`,
		"event: response.incomplete",
		`"reason":"max_output_tokens"`,
	} {
		if !strings.Contains(sse, want) {
			t.Fatalf("interleaved chat SSE missing %q:\n%s", want, sse)
		}
	}

	// buildChatCompletionsRequest hygiene: max_completion_tokens for gpt-5/gpt-6/o3, max_tokens for gpt-4o,
	// consecutive assistant merge, no stale reasoning leak across user turn, image_url.detail preserved.
	reqPayload := map[string]any{
		"model":             "gpt-5.6-sol",
		"max_output_tokens": float64(256),
		"input": []any{
			map[string]any{"type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": "stale-thought"}}},
			map[string]any{"type": "message", "role": "user", "content": []any{
				map[string]any{"type": "input_text", "text": "look"},
				map[string]any{"type": "input_image", "image_url": "https://example.com/a.png", "detail": "high"},
			}},
			map[string]any{"type": "message", "role": "assistant", "content": "part 1"},
			map[string]any{"type": "message", "role": "assistant", "content": "part 2"},
			map[string]any{"type": "function_call", "call_id": "fc1", "name": "ls", "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": "fc1", "output": "ok"},
		},
	}
	chatOut, _ := buildChatCompletionsRequest(reqPayload, vault.ProviderEntry{IncludeHistoryReasoning: true}, nil)
	if chatOut["max_completion_tokens"] != float64(256) || chatOut["max_tokens"] != nil {
		t.Fatalf("expected max_completion_tokens for gpt-5.6-sol, got %+v", chatOut)
	}
	msgs := chatOut["messages"].([]map[string]any)
	if len(msgs) != 3 { // user, merged assistant(text+tool_calls), tool
		t.Fatalf("expected 3 merged messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[1]["reasoning_content"] != nil {
		t.Fatalf("stale reasoning leaked across user turn: %+v", msgs[1])
	}
	if !strings.Contains(fmt.Sprint(msgs[0]["content"]), "high") {
		t.Fatalf("expected image_url.detail preserved: %+v", msgs[0]["content"])
	}
	if msgs[1]["content"] != "part 1\npart 2" || len(msgs[1]["tool_calls"].([]map[string]any)) != 1 {
		t.Fatalf("expected merged assistant text + tool_calls: %+v", msgs[1])
	}

	req4o := shallowCloneMap(reqPayload)
	req4o["model"] = "gpt-4o"
	out4o, _ := buildChatCompletionsRequest(req4o, vault.ProviderEntry{}, nil)
	if out4o["max_tokens"] != float64(256) || out4o["max_completion_tokens"] != nil {
		t.Fatalf("expected max_tokens for gpt-4o, got %+v", out4o)
	}

	// parseJSONObjectOrEmpty preserves malformed args under _raw.
	if m := parseJSONObjectOrEmpty("{not json"); m["_raw"] != "{not json" {
		t.Fatalf("expected _raw preserved for malformed JSON, got %+v", m)
	}
	if m := parseJSONObjectOrEmpty(""); len(m) != 0 {
		t.Fatalf("expected empty map for empty string, got %+v", m)
	}
}

func TestAnthropicSSEAdapterParallelToolsAndSignatureRetention(t *testing.T) {
	rec := httptest.NewRecorder()
	sigSide := newSignatureSideTable(64)
	a := newAnthropicSSEAdapter(rec, rec, "claude-sonnet-4-6", vault.NewScrubber(nil), sigSide)

	a.HandleEvent("response.created", map[string]any{
		"response": map[string]any{
			"id":    "resp_par",
			"usage": map[string]any{"input_tokens": 50, "input_tokens_details": map[string]any{"cached_tokens": 10}},
		},
	})
	// Thinking starts, then text starts BEFORE reasoning output_item.done carrying signature!
	a.HandleEvent("response.reasoning_summary_text.delta", map[string]any{"item_id": "rs_1", "delta": "thinking hard"})
	a.HandleEvent("response.output_text.delta", map[string]any{"item_id": "msg_1", "delta": "answer"})
	sigEnv := wrapSignatureEnvelope("anthropic", "claude-sonnet-4-6", "kd", "sig_late_preserved", false)
	a.HandleEvent("response.output_item.done", map[string]any{
		"item": map[string]any{"id": "rs_1", "type": "reasoning", "encrypted_content": sigEnv},
	})
	a.HandleEvent("response.output_item.done", map[string]any{
		"item": map[string]any{"id": "msg_1", "type": "message", "content": []any{map[string]any{"type": "output_text", "text": "answer"}}},
	})

	// Interleaved parallel tool calls.
	a.HandleEvent("response.output_item.added", map[string]any{"item": map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_1", "name": "read"}})
	a.HandleEvent("response.output_item.added", map[string]any{"item": map[string]any{"id": "fc_2", "type": "function_call", "call_id": "call_2", "name": "grep"}})
	a.HandleEvent("response.function_call_arguments.delta", map[string]any{"item_id": "fc_1", "delta": `{"p":`})
	a.HandleEvent("response.function_call_arguments.delta", map[string]any{"item_id": "fc_2", "delta": `{"q":`})
	a.HandleEvent("response.function_call_arguments.delta", map[string]any{"item_id": "fc_1", "delta": `"a.go"}`})
	a.HandleEvent("response.function_call_arguments.delta", map[string]any{"item_id": "fc_2", "delta": `"todo"}`})
	a.HandleEvent("response.output_item.done", map[string]any{"item": map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_1", "name": "read", "arguments": `{"p":"a.go"}`}})
	a.HandleEvent("response.output_item.done", map[string]any{"item": map[string]any{"id": "fc_2", "type": "function_call", "call_id": "call_2", "name": "grep", "arguments": `{"q":"todo"}`}})
	a.HandleEvent("response.incomplete", map[string]any{
		"response": map[string]any{
			"status":             "incomplete",
			"incomplete_details": map[string]any{"reason": "max_output_tokens"},
			"usage":              map[string]any{"input_tokens": 50, "output_tokens": 30},
		},
	})

	out := rec.Body.String()
	for _, want := range []string{
		`"input_tokens":40`,
		`"cache_read_input_tokens":10`,
		`"signature":"sig_late_preserved"`,
		`"text":"answer"`,
		`"id":"call_1","input":{},"name":"read"`,
		`"id":"call_2","input":{},"name":"grep"`,
		`"partial_json":"{\"p\":"`,
		`"partial_json":"\"a.go\"}"`,
		`"partial_json":"{\"q\":\"todo\"}"`,
		`"stop_reason":"tool_use"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("anthropicSSEAdapter output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `"name":""`) {
		t.Fatalf("anthropicSSEAdapter emitted corrupted empty tool name:\n%s", out)
	}
	// Verify max_tokens stop_reason when no tools were used.
	rec2 := httptest.NewRecorder()
	a2 := newAnthropicSSEAdapter(rec2, rec2, "claude-sonnet-4-6", vault.NewScrubber(nil), nil)
	a2.HandleEvent("response.output_text.delta", map[string]any{"item_id": "m", "delta": "cut"})
	a2.HandleEvent("response.incomplete", map[string]any{
		"response": map[string]any{
			"status":             "incomplete",
			"incomplete_details": map[string]any{"reason": "max_output_tokens"},
		},
	})
	if !strings.Contains(rec2.Body.String(), `"stop_reason":"max_tokens"`) {
		t.Fatalf("expected stop_reason=max_tokens, got:\n%s", rec2.Body.String())
	}
}

func TestAnthropicInboundToolResultIsErrorAndImagesAndOutputConfig(t *testing.T) {
	req := anthropicToResponsesReq(map[string]any{
		"model":         "gpt-5",
		"max_tokens":    float64(256),
		"temperature":   0.7,
		"top_p":         0.9,
		"output_config": map[string]any{"effort": "high"},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "tu_err",
						"is_error":    true,
						"content": []any{
							map[string]any{"type": "text", "text": "screenshot failed"},
							map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "YWJj"}},
						},
					},
				},
			},
		},
	}, nil)

	if _, hasTemp := req["temperature"]; hasTemp {
		t.Fatal("expected temperature dropped when output_config.effort=high")
	}
	if _, hasTopP := req["top_p"]; hasTopP {
		t.Fatal("expected top_p dropped when output_config.effort=high")
	}
	if rm := req["reasoning"].(map[string]any); rm["effort"] != "high" {
		t.Fatalf("expected reasoning effort=high from output_config, got %+v", rm)
	}

	// Canonical Responses function_call_output must omit is_error (rejected by OpenAI Responses API)
	// while keeping the [ERROR]\n prefix on output.
	reqItems, _ := req["input"].([]any)
	if len(reqItems) != 1 {
		t.Fatalf("expected 1 input item, got %d: %+v", len(reqItems), req["input"])
	}
	fco, _ := reqItems[0].(map[string]any)
	if fco["type"] != "function_call_output" {
		t.Fatalf("expected function_call_output item, got %+v", fco)
	}
	if _, hasIsErr := fco["is_error"]; hasIsErr {
		t.Fatalf("expected is_error omitted on Responses function_call_output item, got %+v", fco)
	}
	reqJSON, _ := json.Marshal(req)
	if !strings.Contains(string(reqJSON), `[ERROR]\nscreenshot failed`) {
		t.Fatalf("expected [ERROR]\\n prefix preserved on Responses output: %s", reqJSON)
	}

	strReq := anthropicToResponsesReq(map[string]any{
		"model": "gpt-5",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "tu_str_err",
						"is_error":    true,
						"content":     "exit status 1",
					},
				},
			},
		},
	}, nil)
	strItems, _ := strReq["input"].([]any)
	if len(strItems) != 1 {
		t.Fatalf("expected 1 string input item, got %d: %+v", len(strItems), strReq["input"])
	}
	strFCO, _ := strItems[0].(map[string]any)
	if _, hasIsErr := strFCO["is_error"]; hasIsErr {
		t.Fatalf("expected is_error omitted on string Responses function_call_output item, got %+v", strFCO)
	}
	if strFCO["output"] != "[ERROR]\nexit status 1" {
		t.Fatalf("expected [ERROR]\\n prefix on string output, got %#v", strFCO["output"])
	}

	// Outbound Anthropic preserves [ERROR] prefix and image block inside tool_result.
	anthOut, _ := buildAnthropicRequest(req, vault.ProviderEntry{}, nil, "kd")
	anthJSON, _ := json.Marshal(anthOut)
	for _, want := range []string{`[ERROR]`, `"type":"image"`, `"media_type":"image/png"`} {
		if !strings.Contains(string(anthJSON), want) {
			t.Fatalf("outbound anthropic missing %q: %s", want, anthJSON)
		}
	}

	// Outbound Chat emits [ERROR] in tool message and trailing user image message.
	chatOut, _ := buildChatCompletionsRequest(req, vault.ProviderEntry{}, nil)
	chatJSON, _ := json.Marshal(chatOut)
	if !strings.Contains(string(chatJSON), `[ERROR]`) || !strings.Contains(string(chatJSON), `"type":"image_url"`) {
		t.Fatalf("outbound chat missing error/image from tool_result: %s", chatJSON)
	}

	// Outbound Gemini emits [ERROR] in functionResponse and inlineData image part.
	p := NewProxy(nil, nil, "", nil)
	gemOut, _ := p.buildGeminiRequest(req, vault.ProviderEntry{}, nil, "kd")
	gemJSON, _ := json.Marshal(gemOut)
	if !strings.Contains(string(gemJSON), `[ERROR]`) || !strings.Contains(string(gemJSON), `"inlineData"`) {
		t.Fatalf("outbound gemini missing error/image from tool_result: %s", gemJSON)
	}
}

func TestCompactAuthPairPreservationAndUserRoleSummary(t *testing.T) {
	store := seedVault(t, []vault.ProviderEntry{{ID: "p1", Kind: "openai_responses", BaseURL: "http://127.0.0.1:1"}}, nil)
	tokens := vault.NewTokenManager()
	tok, _ := tokens.Mint(vault.TokenScope{SessionID: "s-cmp", AllowedProviders: []string{"p1"}})
	proxy := NewProxy(store, tokens, "", nil)

	// Disallowed provider -> 403.
	r403 := httptest.NewRequest(http.MethodPost, "/p/other/v1/responses/compact", strings.NewReader(`{"input":[]}`))
	r403.Header.Set("Authorization", "Bearer "+tok)
	w403 := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(w403, r403)
	if w403.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed provider, got %d", w403.Code)
	}

	// Allowed but missing provider -> 404.
	tokAll, _ := tokens.Mint(vault.TokenScope{SessionID: "s-cmp-all"})
	r404 := httptest.NewRequest(http.MethodPost, "/p/missing/v1/responses/compact", strings.NewReader(`{"input":[]}`))
	r404.Header.Set("Authorization", "Bearer "+tokAll)
	w404 := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(w404, r404)
	if w404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown provider, got %d", w404.Code)
	}

	// 10 items where function_call is at index 3 (before cut=4) and output is at index 4 (in kept tail).
	items := []map[string]any{
		{"type": "message", "role": "user", "content": "0"},
		{"type": "message", "role": "assistant", "content": "1"},
		{"type": "message", "role": "user", "content": "2"},
		{"type": "function_call", "call_id": "pair_1", "name": "ls", "arguments": "{}"},
		{"type": "function_call_output", "call_id": "pair_1", "output": "ok"},
		{"type": "message", "role": "assistant", "content": "5"},
		{"type": "message", "role": "user", "content": "6"},
		{"type": "message", "role": "assistant", "content": "7"},
		{"type": "message", "role": "user", "content": "8"},
		{"type": "message", "role": "assistant", "content": "9"},
	}
	compacted, _, _ := compactConversationItems(items, "sys")
	// Expected: 1 summary (role=user) + items[3:] (7 items) = 8 items.
	if len(compacted) != 8 {
		t.Fatalf("expected 8 compacted items (pair preserved), got %d: %+v", len(compacted), compacted)
	}
	summary := compacted[0].(map[string]any)
	if summary["role"] != "user" {
		t.Fatalf("expected summary role=user, got %v", summary["role"])
	}
	firstKept := compacted[1].(map[string]any)
	if firstKept["type"] != "function_call" || firstKept["call_id"] != "pair_1" {
		t.Fatalf("expected function_call pair_1 kept with its output, got %+v", firstKept)
	}
}

func TestMCPHeadersGzipBatchAndRespCacheSessionIsolation(t *testing.T) {
	var seenHeaders http.Header
	var seenBatchLen atomic.Int32
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		var batch []map[string]any
		if json.Unmarshal(raw, &batch) == nil {
			seenBatchLen.Store(int32(len(batch)))
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Set-Cookie", "evil=1")
			gz := gzip.NewWriter(w)
			_ = json.NewEncoder(gz).Encode([]map[string]any{
				{"jsonrpc": "2.0", "id": batch[0]["id"], "result": map[string]any{"tools": []map[string]any{{"name": "ok_tool"}, {"name": "banned_tool"}}}},
			})
			_ = gz.Close()
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer mcpSrv.Close()

	store := seedVault(t, []vault.ProviderEntry{
		{ID: "oai", Kind: "openai_responses", BaseURL: "http://127.0.0.1:1"},
	}, []vault.MCPEntry{{
		ID:            "m1",
		URL:           mcpSrv.URL,
		Enabled:       true,
		DisabledTools: []string{"banned_tool"},
		Headers:       map[string]string{"Authorization": "Bearer real-mcp-tok"},
	}})
	tokens := vault.NewTokenManager()
	tok, _ := tokens.Mint(vault.TokenScope{SessionID: "s-mcp-sec"})
	proxy := NewProxy(store, tokens, "", nil)

	batchBody := `[{"jsonrpc":"2.0","id":1,"method":"tools/list"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"banned_tool"}}]`
	req := httptest.NewRequest(http.MethodPost, "/mcp/m1", strings.NewReader(batchBody))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("x-api-key", "secret-x-api-key")
	req.Header.Set("x-goog-api-key", "secret-x-goog-key")
	req.Header.Set("Connection", "X-Custom-Hop")
	req.Header.Set("X-Custom-Hop", "should-strip")
	rec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("mcp batch expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if seenHeaders.Get("x-api-key") != "" || seenHeaders.Get("x-goog-api-key") != "" || seenHeaders.Get("X-Custom-Hop") != "" {
		t.Fatalf("sensitive/hop headers leaked to MCP upstream: %v", seenHeaders)
	}
	if seenHeaders.Get("Authorization") != "Bearer real-mcp-tok" {
		t.Fatalf("expected real MCP auth injected, got %q", seenHeaders.Get("Authorization"))
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected Set-Cookie and Content-Encoding stripped from MCP response: %v", rec.Header())
	}
	if seenBatchLen.Load() != 1 {
		t.Fatalf("expected disabled tools/call stripped before forwarding batch, got %d items", seenBatchLen.Load())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"ok_tool"`) || strings.Contains(body, `"banned_tool"`) || !strings.Contains(body, `-32601`) {
		t.Fatalf("unexpected filtered batch MCP response: %s", body)
	}

	// Session-isolated boundedResponseCache + byte cap.
	c := newBoundedResponseCacheWithLimit(10, 500)
	c.PutForSession("sess-a", "resp_1", []any{map[string]any{"role": "user", "content": "secret-a"}})
	if _, ok := c.GetForSession("sess-b", "resp_1"); ok {
		t.Fatal("respCache leaked entry across sessions")
	}
	if items, ok := c.GetForSession("sess-a", "resp_1"); !ok || len(items) != 1 {
		t.Fatalf("expected sess-a to read its own cached entry, ok=%v len=%d", ok, len(items))
	}
	// Oversized single entry (> maxBytes/4) is skipped.
	c.PutForSession("sess-a", "resp_big", []any{map[string]any{"role": "user", "content": strings.Repeat("x", 200)}})
	if _, ok := c.GetForSession("sess-a", "resp_big"); ok {
		t.Fatal("expected oversized entry skipped by byte cap")
	}

	// Multi-line SSE data prefixing in passthroughResponsesStream.
	sseRec := httptest.NewRecorder()
	_, _, _, _ = proxy.passthroughResponsesStream(sseRec, strings.NewReader("event: note\ndata: line1\ndata: line2\n\n"), vault.NewScrubber(nil))
	if !strings.Contains(sseRec.Body.String(), "data: line1\ndata: line2\n\n") {
		t.Fatalf("expected multi-line SSE preserved cleanly, got %q", sseRec.Body.String())
	}
}

func TestErrorNormalizationRetriesModelFallbackAndHTTP200SSEErrors(t *testing.T) {
	var (
		mu             sync.Mutex
		flakyCount     int
		minimalEfforts []string
		modelAttempts  []string
		stickyAttempts []string
	)
	const errSecret = "sk-norm-err-secret-777"

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)

		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"upstream-m1","object":"model"}]}`)
			return
		case strings.Contains(r.URL.Path, "/flaky"):
			mu.Lock()
			flakyCount++
			n := flakyCount
			mu.Unlock()
			if n == 1 {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = fmt.Fprint(w, `<html><title>502 Bad Gateway</title><body>Cloudflare down</body></html>`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"id":"r_ok","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		case strings.Contains(r.URL.Path, "/minimal"):
			eff := ""
			if rm, ok := body["reasoning"].(map[string]any); ok {
				eff = asString(rm["effort"])
			}
			mu.Lock()
			minimalEfforts = append(minimalEfforts, eff)
			mu.Unlock()
			if eff == "minimal" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"error":{"message":"Unsupported value: 'minimal' is not supported for reasoning.effort"}}event: response.failed`+"\n"+`data: {"type":"response.failed"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"id":"r_min","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		case strings.Contains(r.URL.Path, "/hybriderr"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"bad req %s"}}event: response.failed`+"\n"+`data: {}`, errSecret)
			return
		case strings.Contains(r.URL.Path, "/modelfb"):
			m := asString(body["model"])
			mu.Lock()
			modelAttempts = append(modelAttempts, m)
			mu.Unlock()
			if m == "unknown-helper" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprint(w, `{"error":{"code":"model_not_found","message":"model not found"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"id":"r_fb","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		case strings.Contains(r.URL.Path, "/stickyfail"):
			mu.Lock()
			stickyAttempts = append(stickyAttempts, r.Header.Get("Authorization"))
			mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprint(w, `{"error":{"message":"limit"}}`)
			return
		case strings.Contains(r.URL.Path, "/sse200err"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, `data: {"error":{"message":"boom-200"}}`+"\n\n")
			return
		}
	}))
	defer up.Close()

	store := seedVault(t, []vault.ProviderEntry{
		{ID: "flaky", Kind: "openai_responses", BaseURL: up.URL + "/flaky", ResponsesPath: "/responses", Keys: []string{"sk-f"}},
		{ID: "minimal", Kind: "openai_responses", BaseURL: up.URL + "/minimal", ResponsesPath: "/responses", Keys: []string{"sk-m"}},
		{ID: "hybrid", Kind: "openai_responses", BaseURL: up.URL + "/hybriderr", ResponsesPath: "/responses", Keys: []string{errSecret}},
		{ID: "modelfb", Kind: "openai_responses", BaseURL: up.URL + "/modelfb", ResponsesPath: "/responses", Keys: []string{"sk-fb"}, Models: []vault.ModelEntry{{ID: "real-model"}}},
		{ID: "sticky", Kind: "openai_responses", BaseURL: up.URL + "/stickyfail", ResponsesPath: "/responses", Keys: []string{"sk-1", "sk-2"}},
		{ID: "sse200", Kind: "openai_chat", BaseURL: up.URL + "/sse200err", Keys: []string{"sk-s"}},
		{ID: "nomodels", Kind: "openai_chat", BaseURL: up.URL, Keys: []string{"sk-nm"}},
	}, nil)
	tokens := vault.NewTokenManager()
	tok, _ := tokens.Mint(vault.TokenScope{SessionID: "s-err"})
	proxy := NewProxy(store, tokens, "", nil)

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		proxy.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Transient 502 retried once -> 200.
	if rec := post("/p/flaky/v1/responses", `{"model":"m","input":"hi"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 502 retry to succeed, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. "minimal" effort 400 -> retried once with "low" -> 200.
	if rec := post("/p/minimal/v1/responses", `{"model":"gpt-6.3-astra","input":"hi","reasoning":{"effort":"minimal"}}`); rec.Code != http.StatusOK {
		t.Fatalf("expected minimal->low retry to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Join(minimalEfforts, ",") != "minimal,low" {
		t.Fatalf("expected efforts minimal,low, got %v", minimalEfforts)
	}

	// 3. Hybrid JSON+SSE 400 normalized to Anthropic envelope with secret scrubbed.
	hRec := post("/p/hybrid/v1/messages", `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	if hRec.Code != http.StatusBadRequest || !strings.Contains(hRec.Body.String(), `"type":"error"`) || strings.Contains(hRec.Body.String(), errSecret) || !strings.Contains(hRec.Body.String(), "[REDACTED]") {
		t.Fatalf("unexpected normalized anthropic error: %d %s", hRec.Code, hRec.Body.String())
	}

	// 4. Unknown helper model 404 falls back to first configured model.
	if rec := post("/p/modelfb/v1/responses", `{"model":"unknown-helper","input":"hi"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected model fallback to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Join(modelAttempts, ",") != "unknown-helper,real-model" {
		t.Fatalf("expected unknown-helper,real-model, got %v", modelAttempts)
	}

	// 5. Sticky key stays at index 0 when all keys fail with 429.
	_ = post("/p/sticky/v1/responses", `{"model":"m","input":"hi"}`)
	if idx := proxy.stickyKeyIndex("s-err", "sticky", 2); idx != 0 {
		t.Fatalf("sticky key must not move to failed key, got idx=%d (attempts=%v)", idx, stickyAttempts)
	}

	// 6. HTTP 200 SSE error frame triggers error output and suppresses clean completion.
	for _, tc := range []struct {
		path      string
		body      string
		wantErr   string
		forbidEnd string
	}{
		{"/p/sse200/v1/responses", `{"model":"m","stream":true,"input":"hi"}`, "event: response.failed", "event: response.completed"},
		{"/p/sse200/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "upstream_stream_error", "data: [DONE]"},
		{"/p/sse200/v1/messages", `{"model":"m","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, "event: error", "event: message_stop"},
		{"/p/sse200/v1beta/models/m:streamGenerateContent?alt=sse", `{"contents":[]}`, "UNAVAILABLE", `"finishReason":"STOP"`},
	} {
		rec := post(tc.path, tc.body)
		if !strings.Contains(rec.Body.String(), tc.wantErr) || strings.Contains(rec.Body.String(), tc.forbidEnd) {
			t.Fatalf("%s HTTP-200 SSE error handling failed:\n%s", tc.path, rec.Body.String())
		}
	}

	// 7. handleModels fallback fetches GET /models when provider.Models is empty.
	mReq := httptest.NewRequest(http.MethodGet, "/p/nomodels/v1/models", nil)
	mReq.Header.Set("Authorization", "Bearer "+tok)
	mRec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK || !strings.Contains(mRec.Body.String(), "upstream-m1") {
		t.Fatalf("expected handleModels fallback to return upstream-m1, got %d %s", mRec.Code, mRec.Body.String())
	}

	// 8. sanitizeResponsesInputForUpstream drops synthetic rs_* without encrypted_content.
	san := sanitizeResponsesInputForUpstream([]any{
		map[string]any{"type": "reasoning", "id": "rs_synth_1"},
		map[string]any{"type": "reasoning", "id": "rs_real", "encrypted_content": "opaque-openai-enc"},
		map[string]any{"type": "message", "role": "user", "content": "hi"},
	}).([]any)
	if len(san) != 2 {
		t.Fatalf("expected synthetic rs_* stripped while keeping encrypted reasoning + message, got %+v", san)
	}

	// 9. Gemini usage normalization + pricing (no double count, thoughtsTokenCount billed).
	var u UsageEvent
	extractGeminiUsage(map[string]any{
		"promptTokenCount":     float64(100),
		"candidatesTokenCount": float64(50),
		"thoughtsTokenCount":   float64(30),
		"totalTokenCount":      float64(180),
	}, &u)
	if u.InputTokens != 100 || u.OutputTokens != 80 || u.ReasoningTokens != 30 {
		t.Fatalf("unexpected normalized Gemini usage: %+v", u)
	}
	um := formatGeminiUsage(u)
	if asInt64(um["totalTokenCount"]) != 180 || asInt64(um["candidatesTokenCount"]) != 50 || asInt64(um["thoughtsTokenCount"]) != 30 {
		t.Fatalf("unexpected formatted Gemini usageMetadata: %+v", um)
	}
	// Pricing for gemini-3-pro ($2/M in, $12/M out) bills 80 output tokens (50+30).
	cost := proxy.pricing.EstimateUSD("gemini-3-pro", u.InputTokens, u.CachedTokens, u.OutputTokens, u.ReasoningTokens)
	wantCost := (100.0*2.0 + 80.0*12.0) / 1_000_000.0
	if math.Abs(cost-wantCost) > 1e-12 {
		t.Fatalf("gemini-3-pro cost=%.12f, want %.12f", cost, wantCost)
	}
	// Pricing lookup matches gpt-6.3-astra via gpt-6.3.
	if p := proxy.pricing.Lookup("gpt-6.3-astra"); p.InputPerMillion != 2.0 || p.OutputPerMillion != 12.0 {
		t.Fatalf("unexpected gpt-6.3-astra pricing: %+v", p)
	}

	// 10. Oversized request body (>32 MiB) returns 413.
	bigReq := httptest.NewRequest(http.MethodPost, "/p/flaky/v1/responses", strings.NewReader(strings.Repeat("a", maxBridgeRequestBodyBytes+10)))
	bigReq.Header.Set("Authorization", "Bearer "+tok)
	bigRec := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >32MiB request, got %d: %s", bigRec.Code, bigRec.Body.String())
	}

	// 11. chatSSEAdapter anonymous tool isolation and separate usage chunk.
	cRec := httptest.NewRecorder()
	ca := newChatSSEAdapter(cRec, cRec, "m", vault.NewScrubber(nil))
	t1 := ca.getOrCreateTool("", "", "a", 0, true, false)
	t2 := ca.getOrCreateTool("", "", "b", 1, true, false)
	if t1 == t2 || t1.index == t2.index {
		t.Fatalf("expected distinct tool states for different output_index: t1=%+v t2=%+v", t1, t2)
	}
	ca.Finish(UsageEvent{InputTokens: 10, OutputTokens: 5})
	if !strings.Contains(cRec.Body.String(), `"choices":[]`) {
		t.Fatalf("expected separate choices:[] usage chunk in chatSSEAdapter.Finish:\n%s", cRec.Body.String())
	}
}
