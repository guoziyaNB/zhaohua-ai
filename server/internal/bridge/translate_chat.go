package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mizaawa/mewhub/server/internal/vault"
)

type toolIdentity struct {
	namespace string
	localName string
	freeform  bool
}

type flattenedTool struct {
	flatName    string
	namespace   string
	localName   string
	toolType    string // "function" or "custom"
	description string
	parameters  any
	strict      any
	hasStrict   bool
}

type outboundToolMap struct {
	freeform    map[string]bool
	byFlatName  map[string]toolIdentity
	flatByOrig  map[string]string
	declaredArr []flattenedTool
}

func newOutboundToolMap() *outboundToolMap {
	return &outboundToolMap{
		freeform:   make(map[string]bool),
		byFlatName: make(map[string]toolIdentity),
		flatByOrig: make(map[string]string),
	}
}

func (m *outboundToolMap) restore(modelToolName string) (localName, namespace string, freeform bool) {
	if m == nil {
		return modelToolName, "", false
	}
	if id, ok := m.byFlatName[modelToolName]; ok {
		return id.localName, id.namespace, id.freeform
	}
	return modelToolName, "", m.freeform[modelToolName]
}

func (m *outboundToolMap) lookupFlat(namespace, localName string) string {
	if m == nil {
		return localName
	}
	if flat, ok := m.flatByOrig[namespace+"\x00"+localName]; ok {
		return flat
	}
	if namespace == "" {
		if flat, ok := m.flatByOrig["functions\x00"+localName]; ok {
			return flat
		}
	}
	return localName
}

var nonToolNameCharRe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

func sanitizeToolFlatName(ns, local string, used map[string]bool) string {
	if ns == "" || ns == "functions" {
		if !used[local] {
			return local
		}
	}
	cleanNS := strings.TrimRight(ns, "_")
	base := local
	if cleanNS != "" {
		base = cleanNS + "__" + local
	}
	base = nonToolNameCharRe.ReplaceAllString(base, "_")
	if len(base) > 64 {
		sum := sha256.Sum256([]byte(ns + "\x00" + local))
		base = base[:55] + "_" + hex.EncodeToString(sum[:4])
	}
	if !used[base] {
		return base
	}
	for i := 2; i < 1000; i++ {
		suffix := fmt.Sprintf("_%d", i)
		cand := base
		if len(cand)+len(suffix) > 64 {
			cand = cand[:64-len(suffix)]
		}
		cand += suffix
		if !used[cand] {
			return cand
		}
	}
	sum := sha256.Sum256([]byte(ns + "\x00" + local))
	return "tool_" + hex.EncodeToString(sum[:6])
}

func collectResponsesTools(req map[string]any) *outboundToolMap {
	tm := newOutboundToolMap()
	usedFlat := make(map[string]bool)
	seenOrig := make(map[string]bool)

	var walk func(rawList []any, ns string, depth int)
	walk = func(rawList []any, ns string, depth int) {
		if depth > 8 {
			return
		}
		for _, rt := range rawList {
			entry, ok := rt.(map[string]any)
			if !ok {
				continue
			}
			tType := asString(entry["type"])
			if isHostedOpenAITool(tType) {
				continue
			}
			if tType == "namespace" {
				subNS := strings.TrimSpace(asString(entry["name"]))
				joinedNS := subNS
				if ns != "" && subNS != "" {
					joinedNS = strings.TrimRight(ns, "_") + "__" + subNS
				} else if ns != "" {
					joinedNS = ns
				}
				if subTools, ok := entry["tools"].([]any); ok {
					walk(subTools, joinedNS, depth+1)
				}
				continue
			}
			if tType != "function" && tType != "custom" {
				continue
			}
			localName := strings.TrimSpace(asString(entry["name"]))
			if localName == "" {
				continue
			}
			origKey := ns + "\x00" + localName
			if seenOrig[origKey] {
				continue
			}
			seenOrig[origKey] = true

			flat := sanitizeToolFlatName(ns, localName, usedFlat)
			usedFlat[flat] = true
			isFF := tType == "custom"
			if isFF {
				tm.freeform[flat] = true
			}
			tm.byFlatName[flat] = toolIdentity{
				namespace: ns,
				localName: localName,
				freeform:  isFF,
			}
			tm.flatByOrig[origKey] = flat
			strictVal, hasStrict := entry["strict"]
			tm.declaredArr = append(tm.declaredArr, flattenedTool{
				flatName:    flat,
				namespace:   ns,
				localName:   localName,
				toolType:    tType,
				description: asString(entry["description"]),
				parameters:  entry["parameters"],
				strict:      strictVal,
				hasStrict:   hasStrict,
			})
		}
	}

	if rawTools, ok := req["tools"].([]any); ok && len(rawTools) > 0 {
		walk(rawTools, "", 0)
	}
	for _, item := range normalizeInputItems(req["input"]) {
		if asString(item["type"]) == "additional_tools" {
			if subTools, ok := item["tools"].([]any); ok && len(subTools) > 0 {
				walk(subTools, "", 0)
			}
		}
	}
	return tm
}

// isStrictSchemaValid reports whether schema satisfies OpenAI strict mode's
// requirement that every object schema node sets additionalProperties: false.
func isStrictSchemaValid(schema any) bool {
	return checkStrictSchemaNode(schema, 0)
}

func checkStrictSchemaNode(v any, depth int) bool {
	if depth > 32 {
		return false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return true
	}
	isObj := false
	switch t := m["type"].(type) {
	case string:
		isObj = t == "object"
	case []any:
		for _, elem := range t {
			if asString(elem) == "object" {
				isObj = true
				break
			}
		}
	}
	if props, hasProps := m["properties"].(map[string]any); hasProps {
		isObj = true
		for _, pv := range props {
			if !checkStrictSchemaNode(pv, depth+1) {
				return false
			}
		}
	}
	if isObj {
		ap, hasAP := m["additionalProperties"]
		if !hasAP {
			return false
		}
		apBool, ok := ap.(bool)
		if !ok || apBool {
			return false
		}
	}
	if items, hasItems := m["items"]; hasItems {
		if !checkStrictSchemaNode(items, depth+1) {
			return false
		}
	}
	for _, comb := range []string{"anyOf", "oneOf", "allOf"} {
		if arr, ok := m[comb].([]any); ok {
			for _, elem := range arr {
				if !checkStrictSchemaNode(elem, depth+1) {
					return false
				}
			}
		}
	}
	if defs, ok := m["$defs"].(map[string]any); ok {
		for _, dv := range defs {
			if !checkStrictSchemaNode(dv, depth+1) {
				return false
			}
		}
	}
	if defs, ok := m["definitions"].(map[string]any); ok {
		for _, dv := range defs {
			if !checkStrictSchemaNode(dv, depth+1) {
				return false
			}
		}
	}
	return true
}

func sanitizeStrictToolsList(rawTools []any) ([]any, bool) {
	changed := false
	out := make([]any, len(rawTools))
	for i, rt := range rawTools {
		tm, ok := rt.(map[string]any)
		if !ok {
			out[i] = rt
			continue
		}
		tType := asString(tm["type"])
		if tType == "namespace" {
			if sub, ok := tm["tools"].([]any); ok {
				if subOut, subChanged := sanitizeStrictToolsList(sub); subChanged {
					clone := shallowCloneMap(tm)
					clone["tools"] = subOut
					out[i] = clone
					changed = true
					continue
				}
			}
			out[i] = rt
			continue
		}
		if tType == "function" && asBool(tm["strict"], false) {
			if !isStrictSchemaValid(tm["parameters"]) {
				clone := shallowCloneMap(tm)
				delete(clone, "strict")
				out[i] = clone
				changed = true
				continue
			}
		}
		out[i] = rt
	}
	return out, changed
}

func sanitizeResponsesPayloadStrictTools(payload map[string]any) {
	if rawTools, ok := payload["tools"].([]any); ok {
		if cleaned, changed := sanitizeStrictToolsList(rawTools); changed {
			payload["tools"] = cleaned
		}
	}
	if rawInput, ok := payload["input"].([]any); ok {
		var outInput []any
		for i, ri := range rawInput {
			item, ok := ri.(map[string]any)
			if ok && asString(item["type"]) == "additional_tools" {
				if sub, ok := item["tools"].([]any); ok {
					if cleaned, changed := sanitizeStrictToolsList(sub); changed {
						if outInput == nil {
							outInput = make([]any, len(rawInput))
							copy(outInput, rawInput)
						}
						clone := shallowCloneMap(item)
						clone["tools"] = cleaned
						outInput[i] = clone
					}
				}
			}
		}
		if outInput != nil {
			payload["input"] = outInput
		}
	}
}

func shouldUseMaxCompletionTokens(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
		m = m[idx+1:]
	}
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5", "gpt-6"} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

func extractImageURLAndDetail(m map[string]any) (string, string) {
	imgURL := asString(m["image_url"])
	detail := asString(m["detail"])
	if nested, ok := m["image_url"].(map[string]any); ok {
		if imgURL == "" {
			imgURL = asString(nested["url"])
		}
		if detail == "" {
			detail = asString(nested["detail"])
		}
	}
	return imgURL, detail
}

func splitToolOutputContent(item map[string]any) (text string, images []map[string]any) {
	isErr := asBool(item["is_error"], false)
	raw := item["output"]
	switch v := raw.(type) {
	case string:
		text = v
	case []any:
		var tParts []string
		hasKnownBlock := false
		for _, elem := range v {
			m, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			switch asString(m["type"]) {
			case "input_text", "output_text", "text":
				hasKnownBlock = true
				if txt := asString(m["text"]); txt != "" {
					tParts = append(tParts, txt)
				}
			case "input_image", "image_url":
				hasKnownBlock = true
				imgURL, detail := extractImageURLAndDetail(m)
				if imgURL != "" {
					part := map[string]any{"type": "input_image", "image_url": imgURL}
					if detail != "" {
						part["detail"] = detail
					}
					images = append(images, part)
				}
			}
		}
		if hasKnownBlock {
			text = strings.Join(tParts, "\n")
		} else {
			text = stringifyOutput(raw)
		}
	default:
		text = stringifyOutput(raw)
	}
	if isErr && !strings.HasPrefix(text, "[ERROR]") {
		if text == "" {
			text = "[ERROR]"
		} else {
			text = "[ERROR]\n" + text
		}
	}
	return text, images
}

func canonicalStatusFromFinish(reason string) (string, map[string]any) {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens":
		return "incomplete", map[string]any{"reason": "max_output_tokens"}
	case "content_filter", "refusal", "safety", "recitation", "blocklist", "prohibited_content":
		return "incomplete", map[string]any{"reason": "content_filter"}
	default:
		return "completed", nil
	}
}

func extractSSEErrorMessage(frame sseFrame, chunk map[string]any) string {
	evType := strings.ToLower(strings.TrimSpace(asString(chunk["type"])))
	frameEv := strings.ToLower(strings.TrimSpace(frame.Event))
	if frameEv == "error" || evType == "error" {
		return extractErrorObjMessage(chunk["error"], chunk)
	}
	if frameEv == "response.failed" || evType == "response.failed" {
		if resp, ok := chunk["response"].(map[string]any); ok {
			return extractErrorObjMessage(resp["error"], resp)
		}
		return extractErrorObjMessage(chunk["error"], chunk)
	}
	if errVal, hasErr := chunk["error"]; hasErr && errVal != nil {
		return extractErrorObjMessage(errVal, chunk)
	}
	return ""
}

func extractErrorObjMessage(errVal any, fallback map[string]any) string {
	switch e := errVal.(type) {
	case string:
		if strings.TrimSpace(e) != "" {
			return strings.TrimSpace(e)
		}
	case map[string]any:
		if msg := strings.TrimSpace(asString(e["message"])); msg != "" {
			return msg
		}
		if b, err := json.Marshal(e); err == nil {
			return string(b)
		}
	}
	if msg := strings.TrimSpace(asString(fallback["message"])); msg != "" {
		return msg
	}
	return "upstream stream error"
}

func buildChatCompletionsRequest(
	req map[string]any,
	provider vault.ProviderEntry,
	modelCfg *vault.ModelEntry,
) (map[string]any, *outboundToolMap) {
	model := asString(req["model"])
	out := map[string]any{
		"model": model,
	}
	stream := asBool(req["stream"], false)
	out["stream"] = stream
	if stream {
		out["stream_options"] = map[string]any{"include_usage": true}
	}

	if v, ok := req["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := req["top_p"]; ok {
		out["top_p"] = v
	}
	if v, ok := req["max_output_tokens"]; ok {
		if shouldUseMaxCompletionTokens(model) {
			out["max_completion_tokens"] = v
		} else {
			out["max_tokens"] = v
		}
	}
	if v, ok := req["stop"]; ok && v != nil {
		out["stop"] = v
	}
	reasoningActive := false
	if reasoning, ok := req["reasoning"].(map[string]any); ok {
		effort := normalizeOutboundReasoningEffort(asString(reasoning["effort"]))
		if effort == "" && hasPersistentReasoningConfig(reasoning) {
			effort = "persistent"
		}
		if effort == "persistent" {
			effort = "max"
		}
		if effort == "none" {
			delete(out, "reasoning_effort")
		} else if effort != "" {
			out["reasoning_effort"] = effort
			reasoningActive = true
		}
	} else if effort := normalizeOutboundReasoningEffort(asString(req["reasoning_effort"])); effort != "" {
		if effort == "persistent" {
			effort = "max"
		}
		if effort == "none" {
			delete(out, "reasoning_effort")
		} else {
			out["reasoning_effort"] = effort
			reasoningActive = true
		}
	}
	if reasoningActive {
		delete(out, "temperature")
		delete(out, "top_p")
	}

	toolMap := collectResponsesTools(req)

	messages := make([]map[string]any, 0, 8)
	if inst := strings.TrimSpace(asString(req["instructions"])); inst != "" {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": inst,
		})
	}

	var pendingReasoning string
	var pendingToolCalls []map[string]any
	flushAssistantToolCalls := func() {
		if len(pendingToolCalls) == 0 {
			return
		}
		// Attach tool_calls to an immediately preceding assistant text message
		// instead of emitting two consecutive assistant messages.
		if len(messages) > 0 && asString(messages[len(messages)-1]["role"]) == "assistant" {
			prev := messages[len(messages)-1]
			if _, hasTC := prev["tool_calls"]; !hasTC {
				prev["tool_calls"] = pendingToolCalls
				if provider.IncludeHistoryReasoning && pendingReasoning != "" {
					if existing := asString(prev["reasoning_content"]); existing != "" {
						prev["reasoning_content"] = existing + "\n" + pendingReasoning
					} else {
						prev["reasoning_content"] = pendingReasoning
					}
					pendingReasoning = ""
				}
				pendingToolCalls = nil
				return
			}
		}
		msg := map[string]any{
			"role":       "assistant",
			"content":    nil,
			"tool_calls": pendingToolCalls,
		}
		if provider.IncludeHistoryReasoning && pendingReasoning != "" {
			msg["reasoning_content"] = pendingReasoning
			pendingReasoning = ""
		}
		messages = append(messages, msg)
		pendingToolCalls = nil
	}

	items := normalizeInputItems(req["input"])
	for _, item := range items {
		itemType := asString(item["type"])
		role := asString(item["role"])

		switch itemType {
		case "additional_tools":
			// Hoisted into out["tools"] by collectResponsesTools; never emit empty system stub.
			continue
		case "reasoning":
			if provider.IncludeHistoryReasoning {
				if txt := extractReasoningText(item); txt != "" {
					if pendingReasoning != "" {
						pendingReasoning += "\n"
					}
					pendingReasoning += txt
				}
			}
		case "function_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			args := asString(item["arguments"])
			if args == "" {
				args = "{}"
			}
			flatName := toolMap.lookupFlat(asString(item["namespace"]), asString(item["name"]))
			pendingToolCalls = append(pendingToolCalls, map[string]any{
				"id":   callID,
				"type": "function",
				"function": map[string]any{
					"name":      flatName,
					"arguments": args,
				},
			})
		case "custom_tool_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			argsBytes, _ := json.Marshal(map[string]string{"input": asString(item["input"])})
			flatName := toolMap.lookupFlat(asString(item["namespace"]), asString(item["name"]))
			pendingToolCalls = append(pendingToolCalls, map[string]any{
				"id":   callID,
				"type": "function",
				"function": map[string]any{
					"name":      flatName,
					"arguments": string(argsBytes),
				},
			})
		case "function_call_output", "custom_tool_call_output":
			flushAssistantToolCalls()
			pendingReasoning = ""
			callID := asString(item["call_id"])
			outText, images := splitToolOutputContent(item)
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"content":      outText,
			})
			if len(images) > 0 {
				parts := make([]map[string]any, 0, len(images)+1)
				parts = append(parts, map[string]any{"type": "text", "text": fmt.Sprintf("[Image output from tool call %s]", callID)})
				for _, img := range images {
					imgURL, detail := extractImageURLAndDetail(img)
					if imgURL != "" {
						obj := map[string]any{"url": imgURL}
						if detail != "" {
							obj["detail"] = detail
						}
						parts = append(parts, map[string]any{"type": "image_url", "image_url": obj})
					}
				}
				messages = append(messages, map[string]any{"role": "user", "content": parts})
			}
		default:
			if role == "" {
				continue
			}
			flushAssistantToolCalls()
			mappedRole := role
			if mappedRole == "developer" {
				mappedRole = "system"
			}
			if mappedRole != "assistant" {
				// Prevent reasoning from an earlier assistant turn leaking into a later one.
				pendingReasoning = ""
			}
			converted := convertContentToChat(item["content"])
			if mappedRole == "assistant" && len(messages) > 0 && asString(messages[len(messages)-1]["role"]) == "assistant" {
				prev := messages[len(messages)-1]
				if _, hasTC := prev["tool_calls"]; !hasTC {
					prev["content"] = mergeChatMessageContent(prev["content"], converted)
					if provider.IncludeHistoryReasoning && pendingReasoning != "" {
						if existing := asString(prev["reasoning_content"]); existing != "" {
							prev["reasoning_content"] = existing + "\n" + pendingReasoning
						} else {
							prev["reasoning_content"] = pendingReasoning
						}
						pendingReasoning = ""
					}
					continue
				}
			}
			msg := map[string]any{
				"role":    mappedRole,
				"content": converted,
			}
			if mappedRole == "assistant" && provider.IncludeHistoryReasoning && pendingReasoning != "" {
				msg["reasoning_content"] = pendingReasoning
				pendingReasoning = ""
			}
			messages = append(messages, msg)
		}
	}
	flushAssistantToolCalls()

	out["messages"] = messages

	if len(toolMap.declaredArr) > 0 {
		chatTools := make([]map[string]any, 0, len(toolMap.declaredArr))
		for _, t := range toolMap.declaredArr {
			switch t.toolType {
			case "function":
				fn := map[string]any{
					"name": t.flatName,
				}
				if t.description != "" {
					fn["description"] = t.description
				}
				if t.parameters != nil {
					fn["parameters"] = t.parameters
				} else {
					fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				if t.hasStrict {
					if asBool(t.strict, false) {
						if isStrictSchemaValid(fn["parameters"]) {
							fn["strict"] = true
						}
					} else {
						fn["strict"] = t.strict
					}
				}
				chatTools = append(chatTools, map[string]any{
					"type":     "function",
					"function": fn,
				})
			case "custom":
				desc := t.description
				if desc == "" {
					desc = "Freeform tool downgraded to JSON schema function by MewHub bridge"
				}
				chatTools = append(chatTools, map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        t.flatName,
						"description": desc,
						"parameters": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"input": map[string]any{
									"type":        "string",
									"description": "Freeform input payload for the tool",
								},
							},
							"required": []string{"input"},
						},
					},
				})
			}
		}
		if len(chatTools) > 0 {
			out["tools"] = chatTools
		}
	}

	if tc, ok := req["tool_choice"]; ok && tc != nil {
		out["tool_choice"] = translateToolChoiceToChat(tc, toolMap)
	}

	mergeCustomBodies(out, provider.CustomBodies)
	if modelCfg != nil {
		mergeCustomBodies(out, modelCfg.CustomBodies)
	}
	return out, toolMap
}

func mergeChatMessageContent(prev, next any) any {
	ps, prevIsStr := prev.(string)
	ns, nextIsStr := next.(string)
	if prevIsStr && nextIsStr {
		if ps == "" {
			return ns
		}
		if ns == "" {
			return ps
		}
		return ps + "\n" + ns
	}
	toParts := func(v any) []map[string]any {
		switch x := v.(type) {
		case string:
			if x == "" {
				return nil
			}
			return []map[string]any{{"type": "text", "text": x}}
		case []map[string]any:
			return x
		default:
			return nil
		}
	}
	parts := append(toParts(prev), toParts(next)...)
	if len(parts) == 0 {
		return ""
	}
	return parts
}

func convertContentToChat(content any) any {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		if len(c) == 1 {
			if m, ok := c[0].(map[string]any); ok {
				t := asString(m["type"])
				if t == "input_text" || t == "output_text" || t == "text" {
					return asString(m["text"])
				}
			}
		}
		parts := make([]map[string]any, 0, len(c))
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch asString(m["type"]) {
			case "input_text", "output_text", "text":
				parts = append(parts, map[string]any{
					"type": "text",
					"text": asString(m["text"]),
				})
			case "input_image":
				imgURL, detail := extractImageURLAndDetail(m)
				if imgURL != "" {
					imgObj := map[string]any{"url": imgURL}
					if detail != "" {
						imgObj["detail"] = detail
					}
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": imgObj,
					})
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

func translateToolChoiceToChat(tc any, toolMap *outboundToolMap) any {
	switch v := tc.(type) {
	case string:
		return v
	case map[string]any:
		t := asString(v["type"])
		if t == "function" || t == "custom" {
			if name := asString(v["name"]); name != "" {
				flat := toolMap.lookupFlat(asString(v["namespace"]), name)
				return map[string]any{
					"type":     "function",
					"function": map[string]any{"name": flat},
				}
			}
		}
		return v
	default:
		return tc
	}
}

type chatToolAccum struct {
	itemID     string
	callID     string
	name       string
	localName  string
	namespace  string
	args       strings.Builder
	isFreeform bool
	added      bool
	outputIdx  int
}

func (p *Proxy) streamChatToResponses(
	w http.ResponseWriter,
	upstreamBody io.Reader,
	model string,
	toolMap *outboundToolMap,
	scrubber *vault.Scrubber,
) (respID string, outputItems []any, usage UsageEvent, err error) {
	sw := newSSEWriter(w, scrubber)
	respID = newID("resp")
	createdAt := time.Now().Unix()

	baseResp := func(status string, out []any, u map[string]any, incompleteDetails map[string]any) map[string]any {
		r := map[string]any{
			"id":         respID,
			"object":     "response",
			"created_at": createdAt,
			"model":      model,
			"status":     status,
			"output":     out,
		}
		if u != nil {
			r["usage"] = u
		}
		if incompleteDetails != nil {
			r["incomplete_details"] = incompleteDetails
		}
		return r
	}

	_ = sw.Emit("response.created", map[string]any{"response": baseResp("in_progress", []any{}, nil, nil)})
	_ = sw.Emit("response.in_progress", map[string]any{"response": baseResp("in_progress", []any{}, nil, nil)})

	var (
		nextOutputIdx int

		reasoningOpen   bool
		reasoningItemID string
		reasoningOutIdx int
		reasoningBuf    strings.Builder

		msgOpen   bool
		msgItemID string
		msgOutIdx int
		msgBuf    strings.Builder

		lastFinishReason string
		toolsByIdx       = make(map[int]*chatToolAccum)
		toolIdxByCallID  = make(map[string]int)
		toolOrder        []int
		nextMissingIdx   int
		splitter         thinkSplitter
	)

	closeReasoning := func() {
		if !reasoningOpen {
			return
		}
		reasoningOpen = false
		full := reasoningBuf.String()
		reasoningBuf.Reset()
		_ = sw.Emit("response.reasoning_summary_text.done", map[string]any{
			"item_id":       reasoningItemID,
			"output_index":  reasoningOutIdx,
			"summary_index": 0,
			"text":          full,
		})
		item := map[string]any{
			"id":     reasoningItemID,
			"type":   "reasoning",
			"status": "completed",
			"summary": []map[string]any{
				{"type": "summary_text", "text": full},
			},
		}
		_ = sw.Emit("response.output_item.done", map[string]any{
			"output_index": reasoningOutIdx,
			"item":         item,
		})
		outputItems = append(outputItems, item)
		reasoningItemID = ""
	}

	closeMsg := func() {
		if !msgOpen {
			return
		}
		msgOpen = false
		fullText := msgBuf.String()
		msgBuf.Reset()
		part := map[string]any{"type": "output_text", "text": fullText, "annotations": []any{}}
		_ = sw.Emit("response.output_text.done", map[string]any{
			"item_id":       msgItemID,
			"output_index":  msgOutIdx,
			"content_index": 0,
			"text":          fullText,
		})
		_ = sw.Emit("response.content_part.done", map[string]any{
			"item_id":       msgItemID,
			"output_index":  msgOutIdx,
			"content_index": 0,
			"part":          part,
		})
		msgItem := map[string]any{
			"id":      msgItemID,
			"type":    "message",
			"status":  "completed",
			"role":    "assistant",
			"content": []any{part},
		}
		_ = sw.Emit("response.output_item.done", map[string]any{
			"output_index": msgOutIdx,
			"item":         msgItem,
		})
		outputItems = append(outputItems, msgItem)
		msgItemID = ""
	}

	emitReasoningDelta := func(delta string) {
		if delta == "" {
			return
		}
		if msgOpen {
			closeMsg()
		}
		if !reasoningOpen {
			reasoningOpen = true
			reasoningItemID = newID("rs")
			reasoningOutIdx = nextOutputIdx
			nextOutputIdx++
			_ = sw.Emit("response.output_item.added", map[string]any{
				"output_index": reasoningOutIdx,
				"item": map[string]any{
					"id":      reasoningItemID,
					"type":    "reasoning",
					"status":  "in_progress",
					"summary": []any{},
				},
			})
		}
		reasoningBuf.WriteString(delta)
		_ = sw.Emit("response.reasoning_summary_text.delta", map[string]any{
			"item_id":       reasoningItemID,
			"output_index":  reasoningOutIdx,
			"summary_index": 0,
			"delta":         delta,
		})
	}

	emitTextDelta := func(delta string) {
		if delta == "" {
			return
		}
		if reasoningOpen {
			closeReasoning()
		}
		if !msgOpen {
			msgOpen = true
			msgItemID = newID("msg")
			msgOutIdx = nextOutputIdx
			nextOutputIdx++
			_ = sw.Emit("response.output_item.added", map[string]any{
				"output_index": msgOutIdx,
				"item": map[string]any{
					"id":      msgItemID,
					"type":    "message",
					"status":  "in_progress",
					"role":    "assistant",
					"content": []any{},
				},
			})
			_ = sw.Emit("response.content_part.added", map[string]any{
				"item_id":       msgItemID,
				"output_index":  msgOutIdx,
				"content_index": 0,
				"part":          map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			})
		}
		msgBuf.WriteString(delta)
		_ = sw.Emit("response.output_text.delta", map[string]any{
			"item_id":       msgItemID,
			"output_index":  msgOutIdx,
			"content_index": 0,
			"delta":         delta,
		})
	}

	openToolAcc := func(acc *chatToolAccum) {
		if acc.added {
			return
		}
		if reasoningOpen {
			closeReasoning()
		}
		if msgOpen {
			closeMsg()
		}
		if acc.callID == "" {
			acc.callID = newID("call")
		}
		localName, ns, isFF := toolMap.restore(acc.name)
		acc.localName = localName
		acc.namespace = ns
		acc.isFreeform = isFF
		acc.added = true
		acc.outputIdx = nextOutputIdx
		nextOutputIdx++

		itemType := "function_call"
		item := map[string]any{
			"id":      acc.itemID,
			"type":    itemType,
			"status":  "in_progress",
			"call_id": acc.callID,
			"name":    acc.localName,
		}
		if acc.namespace != "" {
			item["namespace"] = acc.namespace
		}
		if acc.isFreeform {
			item["type"] = "custom_tool_call"
			item["input"] = ""
		} else {
			item["arguments"] = ""
		}
		_ = sw.Emit("response.output_item.added", map[string]any{
			"output_index": acc.outputIdx,
			"item":         item,
		})
		if !acc.isFreeform && acc.args.Len() > 0 {
			_ = sw.Emit("response.function_call_arguments.delta", map[string]any{
				"item_id":      acc.itemID,
				"output_index": acc.outputIdx,
				"delta":        acc.args.String(),
			})
		}
	}

	err = readSSEStream(upstreamBody, func(frame sseFrame) error {
		data := strings.TrimSpace(frame.Data)
		if data == "" || data == "[DONE]" {
			return nil
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			if strings.EqualFold(frame.Event, "error") {
				return errors.New(truncateRunes(data, 512))
			}
			return nil
		}
		if msg := extractSSEErrorMessage(frame, chunk); msg != "" {
			return errors.New(msg)
		}

		if u, ok := chunk["usage"].(map[string]any); ok {
			extractChatUsage(u, &usage)
		}

		choices, _ := chunk["choices"].([]any)
		for _, ch := range choices {
			cm, ok := ch.(map[string]any)
			if !ok {
				continue
			}
			if fr := asString(cm["finish_reason"]); fr != "" {
				lastFinishReason = fr
			}
			delta, ok := cm["delta"].(map[string]any)
			if !ok {
				continue
			}
			if rc := asString(delta["reasoning_content"]); rc != "" {
				emitReasoningDelta(rc)
			} else if rc := asString(delta["reasoning"]); rc != "" {
				emitReasoningDelta(rc)
			}

			if content := asString(delta["content"]); content != "" {
				rPart, tPart := splitter.Feed(content)
				emitReasoningDelta(rPart)
				emitTextDelta(tPart)
			}

			if tcs, ok := delta["tool_calls"].([]any); ok {
				for _, rawTC := range tcs {
					tcm, ok := rawTC.(map[string]any)
					if !ok {
						continue
					}
					tcID := asString(tcm["id"])
					var idx int
					if rawIdx, hasIdx := tcm["index"]; hasIdx && rawIdx != nil {
						idx = int(asInt64(rawIdx))
						if idx >= nextMissingIdx {
							nextMissingIdx = idx + 1
						}
					} else if tcID != "" {
						if existingIdx, ok := toolIdxByCallID[tcID]; ok {
							idx = existingIdx
						} else {
							for {
								if _, taken := toolsByIdx[nextMissingIdx]; !taken {
									break
								}
								nextMissingIdx++
							}
							idx = nextMissingIdx
							nextMissingIdx++
						}
					} else {
						for {
							if _, taken := toolsByIdx[nextMissingIdx]; !taken {
								break
							}
							nextMissingIdx++
						}
						idx = nextMissingIdx
						nextMissingIdx++
					}
					acc, exists := toolsByIdx[idx]
					if !exists {
						acc = &chatToolAccum{itemID: newID("fc")}
						toolsByIdx[idx] = acc
						toolOrder = append(toolOrder, idx)
					}
					if tcID != "" {
						acc.callID = tcID
						toolIdxByCallID[tcID] = idx
					}
					if fn, ok := tcm["function"].(map[string]any); ok {
						if name := asString(fn["name"]); name != "" {
							acc.name += name
						}
						if argsDelta := asString(fn["arguments"]); argsDelta != "" {
							acc.args.WriteString(argsDelta)
							if !acc.added && acc.name != "" {
								// Wait until arguments start so fragmented fn["name"] is complete
								// before resolving isFreeform and namespace identity.
								openToolAcc(acc)
							} else if acc.added && !acc.isFreeform {
								_ = sw.Emit("response.function_call_arguments.delta", map[string]any{
									"item_id":      acc.itemID,
									"output_index": acc.outputIdx,
									"delta":        argsDelta,
								})
							}
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return respID, outputItems, usage, err
	}

	// Flush pending <think> tag buffer.
	rTail, tTail := splitter.Flush()
	emitReasoningDelta(rTail)
	emitTextDelta(tTail)
	closeReasoning()
	closeMsg()

	for _, idx := range toolOrder {
		acc := toolsByIdx[idx]
		if !acc.added {
			openToolAcc(acc)
		}
		rawArgs := acc.args.String()
		if acc.isFreeform {
			unwrapped := unwrapFreeformInput(rawArgs)
			_ = sw.Emit("response.custom_tool_call_input.delta", map[string]any{
				"item_id":      acc.itemID,
				"output_index": acc.outputIdx,
				"delta":        unwrapped,
			})
			_ = sw.Emit("response.custom_tool_call_input.done", map[string]any{
				"item_id":      acc.itemID,
				"output_index": acc.outputIdx,
				"input":        unwrapped,
			})
			item := map[string]any{
				"id":      acc.itemID,
				"type":    "custom_tool_call",
				"status":  "completed",
				"call_id": acc.callID,
				"name":    acc.localName,
				"input":   unwrapped,
			}
			if acc.namespace != "" {
				item["namespace"] = acc.namespace
			}
			_ = sw.Emit("response.output_item.done", map[string]any{
				"output_index": acc.outputIdx,
				"item":         item,
			})
			outputItems = append(outputItems, item)
		} else {
			if rawArgs == "" {
				rawArgs = "{}"
			}
			_ = sw.Emit("response.function_call_arguments.done", map[string]any{
				"item_id":      acc.itemID,
				"output_index": acc.outputIdx,
				"arguments":    rawArgs,
			})
			item := map[string]any{
				"id":        acc.itemID,
				"type":      "function_call",
				"status":    "completed",
				"call_id":   acc.callID,
				"name":      acc.localName,
				"arguments": rawArgs,
			}
			if acc.namespace != "" {
				item["namespace"] = acc.namespace
			}
			_ = sw.Emit("response.output_item.done", map[string]any{
				"output_index": acc.outputIdx,
				"item":         item,
			})
			outputItems = append(outputItems, item)
		}
	}

	usageObj := formatResponsesUsage(usage)
	status, incompleteDetails := canonicalStatusFromFinish(lastFinishReason)
	termEvent := "response.completed"
	if status == "incomplete" {
		termEvent = "response.incomplete"
	}
	_ = sw.Emit(termEvent, map[string]any{
		"response": baseResp(status, outputItems, usageObj, incompleteDetails),
	})
	return respID, outputItems, usage, nil
}

func (p *Proxy) nonStreamChatToResponses(
	w http.ResponseWriter,
	rawBody []byte,
	model string,
	toolMap *outboundToolMap,
	scrubber *vault.Scrubber,
) (respID string, outputItems []any, usage UsageEvent, err error) {
	var parsed map[string]any
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return "", nil, usage, fmt.Errorf("decode chat response: %w", err)
	}
	if u, ok := parsed["usage"].(map[string]any); ok {
		extractChatUsage(u, &usage)
	}

	respID = newID("resp")
	outputItems = []any{}
	finishReason := ""
	choices, _ := parsed["choices"].([]any)
	if len(choices) > 0 {
		if cm, ok := choices[0].(map[string]any); ok {
			finishReason = asString(cm["finish_reason"])
			if msg, ok := cm["message"].(map[string]any); ok {
				var splitter thinkSplitter
				var reasonBuf, textBuf strings.Builder
				if rc := asString(msg["reasoning_content"]); rc != "" {
					reasonBuf.WriteString(rc)
				} else if rc := asString(msg["reasoning"]); rc != "" {
					reasonBuf.WriteString(rc)
				}
				if c := asString(msg["content"]); c != "" {
					r1, t1 := splitter.Feed(c)
					r2, t2 := splitter.Flush()
					reasonBuf.WriteString(r1)
					reasonBuf.WriteString(r2)
					textBuf.WriteString(t1)
					textBuf.WriteString(t2)
				}
				if reasonBuf.Len() > 0 {
					outputItems = append(outputItems, map[string]any{
						"id":     newID("rs"),
						"type":   "reasoning",
						"status": "completed",
						"summary": []map[string]any{
							{"type": "summary_text", "text": reasonBuf.String()},
						},
					})
				}
				if textBuf.Len() > 0 {
					outputItems = append(outputItems, map[string]any{
						"id":     newID("msg"),
						"type":   "message",
						"status": "completed",
						"role":   "assistant",
						"content": []map[string]any{
							{"type": "output_text", "text": textBuf.String(), "annotations": []any{}},
						},
					})
				}
				if tcs, ok := msg["tool_calls"].([]any); ok {
					for _, rtc := range tcs {
						tcm, ok := rtc.(map[string]any)
						if !ok {
							continue
						}
						fn, _ := tcm["function"].(map[string]any)
						rawName := asString(fn["name"])
						localName, ns, isFF := toolMap.restore(rawName)
						args := asString(fn["arguments"])
						if args == "" {
							args = "{}"
						}
						callID := asString(tcm["id"])
						if callID == "" {
							callID = newID("call")
						}
						if isFF {
							item := map[string]any{
								"id":      newID("fc"),
								"type":    "custom_tool_call",
								"status":  "completed",
								"call_id": callID,
								"name":    localName,
								"input":   unwrapFreeformInput(args),
							}
							if ns != "" {
								item["namespace"] = ns
							}
							outputItems = append(outputItems, item)
						} else {
							item := map[string]any{
								"id":        newID("fc"),
								"type":      "function_call",
								"status":    "completed",
								"call_id":   callID,
								"name":      localName,
								"arguments": args,
							}
							if ns != "" {
								item["namespace"] = ns
							}
							outputItems = append(outputItems, item)
						}
					}
				}
			}
		}
	}

	status, incompleteDetails := canonicalStatusFromFinish(finishReason)
	respObj := map[string]any{
		"id":         respID,
		"object":     "response",
		"created_at": time.Now().Unix(),
		"model":      model,
		"status":     status,
		"output":     outputItems,
		"usage":      formatResponsesUsage(usage),
	}
	if incompleteDetails != nil {
		respObj["incomplete_details"] = incompleteDetails
	}
	writeScrubbedJSON(w, http.StatusOK, respObj, scrubber)
	return respID, outputItems, usage, nil
}

func extractChatUsage(u map[string]any, dst *UsageEvent) {
	if v := asInt64(u["prompt_tokens"]); v > 0 {
		dst.InputTokens = v
	}
	if v := asInt64(u["completion_tokens"]); v > 0 {
		dst.OutputTokens = v
	}
	if details, ok := u["prompt_tokens_details"].(map[string]any); ok {
		if c := asInt64(details["cached_tokens"]); c > 0 {
			dst.CachedTokens = c
		}
	}
	if details, ok := u["completion_tokens_details"].(map[string]any); ok {
		if r := asInt64(details["reasoning_tokens"]); r > 0 {
			dst.ReasoningTokens = r
		}
	}
}

func unwrapFreeformInput(rawArgs string) string {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
		if s, ok := obj["input"].(string); ok {
			return s
		}
	}
	return rawArgs
}

func formatResponsesUsage(u UsageEvent) map[string]any {
	return map[string]any{
		"input_tokens": u.InputTokens,
		"input_tokens_details": map[string]any{
			"cached_tokens": u.CachedTokens,
		},
		"output_tokens": u.OutputTokens,
		"output_tokens_details": map[string]any{
			"reasoning_tokens": u.ReasoningTokens,
		},
		"total_tokens": u.InputTokens + u.OutputTokens,
	}
}

func writeScrubbedJSON(w http.ResponseWriter, status int, payload any, scrubber *vault.Scrubber) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
	raw := buf.Bytes()
	if scrubber != nil {
		raw = scrubber.ScrubBytes(raw)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
