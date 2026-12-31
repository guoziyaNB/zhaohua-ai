package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mizaawa/mewhub/server/internal/vault"
)

// sanitizeGeminiSchema recursively strips JSON Schema keywords rejected by
// Google Gemini / Vertex function declarations ($schema, additionalProperties,
// strict, const, etc.), resolves local $ref definitions when possible, and
// normalizes nullable type unions.
func sanitizeGeminiSchema(v any) any {
	var defs map[string]any
	if root, ok := v.(map[string]any); ok {
		defs = make(map[string]any)
		for _, dk := range []string{"$defs", "definitions"} {
			if dm, ok := root[dk].(map[string]any); ok {
				for k, dv := range dm {
					defs[dk+"/"+k] = dv
				}
			}
		}
	}
	return sanitizeGeminiSchemaNode(v, defs, map[string]bool{}, 0)
}

func sanitizeGeminiSchemaNode(v any, defs map[string]any, seen map[string]bool, depth int) any {
	if depth > 24 {
		return map[string]any{"type": "object"}
	}
	switch cur := v.(type) {
	case map[string]any:
		if ref := asString(cur["$ref"]); ref != "" && strings.HasPrefix(ref, "#/") && len(defs) > 0 {
			key := strings.TrimPrefix(ref, "#/")
			if target, ok := defs[key]; ok && !seen[key] {
				seen[key] = true
				resolved := sanitizeGeminiSchemaNode(target, defs, seen, depth+1)
				delete(seen, key)
				return resolved
			}
		}
		out := make(map[string]any, len(cur))
		hadRef := false
		for k, val := range cur {
			switch k {
			case "$ref":
				hadRef = true
				continue
			case "$schema", "$id", "$defs", "definitions", "$comment",
				"additionalProperties", "strict", "default", "examples",
				"exclusiveMinimum", "exclusiveMaximum", "propertyNames",
				"patternProperties", "minProperties", "maxProperties":
				continue
			case "const":
				out["enum"] = []any{val}
			case "type":
				if arr, ok := val.([]any); ok {
					var primary string
					nullable := false
					for _, elem := range arr {
						s := asString(elem)
						if s == "null" {
							nullable = true
						} else if primary == "" && s != "" {
							primary = s
						}
					}
					if primary != "" {
						out["type"] = primary
					} else {
						out["type"] = "string"
					}
					if nullable {
						out["nullable"] = true
					}
				} else {
					out["type"] = val
				}
			case "properties":
				if props, ok := val.(map[string]any); ok {
					cleanProps := make(map[string]any, len(props))
					for pk, pv := range props {
						cleanProps[pk] = sanitizeGeminiSchemaNode(pv, defs, seen, depth+1)
					}
					out["properties"] = cleanProps
				}
			case "items":
				out["items"] = sanitizeGeminiSchemaNode(val, defs, seen, depth+1)
			case "anyOf", "oneOf", "allOf":
				if list, ok := val.([]any); ok {
					cleaned := make([]any, 0, len(list))
					for _, item := range list {
						cleaned = append(cleaned, sanitizeGeminiSchemaNode(item, defs, seen, depth+1))
					}
					out[k] = cleaned
				}
			default:
				out[k] = sanitizeGeminiSchemaNode(val, defs, seen, depth+1)
			}
		}
		if hadRef && len(out) == 0 {
			out["type"] = "object"
		}
		return out
	case []any:
		out := make([]any, len(cur))
		for i, elem := range cur {
			out[i] = sanitizeGeminiSchemaNode(elem, defs, seen, depth+1)
		}
		return out
	default:
		return v
	}
}

func (p *Proxy) buildGeminiRequest(
	req map[string]any,
	provider vault.ProviderEntry,
	modelCfg *vault.ModelEntry,
	keyDomain string,
) (map[string]any, *outboundToolMap) {
	model := asString(req["model"])
	out := map[string]any{}

	genCfg := map[string]any{}
	if v, ok := req["temperature"]; ok {
		genCfg["temperature"] = v
	}
	if v, ok := req["top_p"]; ok {
		genCfg["topP"] = v
	}
	if v := asInt64(req["max_output_tokens"]); v > 0 {
		genCfg["maxOutputTokens"] = v
	}
	if stops, ok := req["stop"].([]any); ok && len(stops) > 0 {
		genCfg["stopSequences"] = stops
	} else if stops, ok := req["stop"].([]string); ok && len(stops) > 0 {
		genCfg["stopSequences"] = stops
	}
	var effort string
	if reasoning, ok := req["reasoning"].(map[string]any); ok {
		effort = normalizeOutboundReasoningEffort(asString(reasoning["effort"]))
		if effort == "" && hasPersistentReasoningConfig(reasoning) {
			effort = "persistent"
		}
	} else {
		effort = normalizeOutboundReasoningEffort(asString(req["reasoning_effort"]))
	}
	if effort != "" && effort != "none" {
		if strings.Contains(strings.ToLower(model), "gemini-3") {
			if level := effortToGeminiThinkingLevel(effort); level != "" {
				genCfg["thinkingConfig"] = map[string]any{
					"includeThoughts": true,
					"thinkingLevel":   level,
				}
			}
		} else if budget := effortToAnthropicBudget(effort); budget > 0 {
			genCfg["thinkingConfig"] = map[string]any{
				"includeThoughts": true,
				"thinkingBudget":  budget,
			}
		}
	}
	if len(genCfg) > 0 {
		out["generationConfig"] = genCfg
	}

	toolMap := collectResponsesTools(req)

	var sysParts []map[string]any
	if inst := strings.TrimSpace(asString(req["instructions"])); inst != "" {
		sysParts = append(sysParts, map[string]any{"text": inst})
	}

	contents := make([]map[string]any, 0, 8)
	appendPart := func(role string, part map[string]any) {
		if len(contents) > 0 && asString(contents[len(contents)-1]["role"]) == role {
			parts := contents[len(contents)-1]["parts"].([]map[string]any)
			contents[len(contents)-1]["parts"] = append(parts, part)
			return
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": []map[string]any{part},
		})
	}

	// Track call_id -> function name so functionResponse carries the exact name.
	callNames := make(map[string]string)

	items := normalizeInputItems(req["input"])
	for _, item := range items {
		itemType := asString(item["type"])
		role := asString(item["role"])

		switch itemType {
		case "additional_tools":
			// Hoisted into out["tools"] by collectResponsesTools.
			continue

		case "reasoning":
			enc := asString(item["encrypted_content"])
			if sig, _, ok := unwrapSignatureEnvelope(enc, "google", model, keyDomain); ok {
				part := map[string]any{
					"thought":          true,
					"text":             extractReasoningText(item),
					"thoughtSignature": sig,
				}
				appendPart("model", part)
			}

		case "function_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			flatName := toolMap.lookupFlat(asString(item["namespace"]), asString(item["name"]))
			callNames[callID] = flatName
			part := map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": flatName,
					"args": parseJSONObjectOrEmpty(asString(item["arguments"])),
				},
			}
			if sig := p.lookupGeminiSignature(item, callID, model, keyDomain); sig != "" {
				part["thoughtSignature"] = sig
			}
			appendPart("model", part)

		case "custom_tool_call":
			callID := asString(item["call_id"])
			if callID == "" {
				callID = asString(item["id"])
			}
			flatName := toolMap.lookupFlat(asString(item["namespace"]), asString(item["name"]))
			callNames[callID] = flatName
			part := map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": flatName,
					"args": map[string]any{"input": asString(item["input"])},
				},
			}
			if sig := p.lookupGeminiSignature(item, callID, model, keyDomain); sig != "" {
				part["thoughtSignature"] = sig
			}
			appendPart("model", part)

		case "function_call_output", "custom_tool_call_output":
			callID := asString(item["call_id"])
			name := callNames[callID]
			if name == "" {
				name = toolMap.lookupFlat(asString(item["namespace"]), asString(item["name"]))
			}
			if name == "" {
				name = "tool"
			}
			outText, images := splitToolOutputContent(item)
			appendPart("user", map[string]any{
				"functionResponse": map[string]any{
					"id":   callID,
					"name": name,
					"response": map[string]any{
						"output": outText,
					},
				},
			})
			for _, img := range images {
				imgURL, _ := extractImageURLAndDetail(img)
				if mt, b64, ok := parseDataURI(imgURL); ok {
					appendPart("user", map[string]any{
						"inlineData": map[string]any{
							"mimeType": mt,
							"data":     b64,
						},
					})
				}
			}

		default:
			if role == "system" || role == "developer" {
				if txt := extractPlainText(item["content"]); txt != "" {
					sysParts = append(sysParts, map[string]any{"text": txt})
				}
				continue
			}
			gemRole := "user"
			if role == "assistant" {
				gemRole = "model"
			}
			for _, part := range convertContentToGemini(item["content"]) {
				appendPart(gemRole, part)
			}
		}
	}

	if len(sysParts) > 0 {
		out["systemInstruction"] = map[string]any{"parts": sysParts}
	}
	out["contents"] = contents

	if len(toolMap.declaredArr) > 0 {
		decls := make([]map[string]any, 0, len(toolMap.declaredArr))
		for _, t := range toolMap.declaredArr {
			switch t.toolType {
			case "function":
				decl := map[string]any{
					"name": t.flatName,
				}
				if t.description != "" {
					decl["description"] = t.description
				}
				if t.parameters != nil {
					decl["parameters"] = sanitizeGeminiSchema(t.parameters)
				}
				decls = append(decls, decl)
			case "custom":
				desc := t.description
				if desc == "" {
					desc = "Freeform tool downgraded to JSON schema function by MewHub bridge"
				}
				decls = append(decls, map[string]any{
					"name":        t.flatName,
					"description": desc,
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"input": map[string]any{"type": "string"},
						},
						"required": []string{"input"},
					},
				})
			}
		}
		if len(decls) > 0 {
			out["tools"] = []map[string]any{{"functionDeclarations": decls}}
		}
	}

	if tc, ok := req["tool_choice"]; ok && tc != nil {
		switch v := tc.(type) {
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "auto":
				out["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}}
			case "none":
				out["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": "NONE"}}
			case "required":
				out["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}
			}
		case map[string]any:
			if t := strings.ToLower(strings.TrimSpace(asString(v["type"]))); t == "function" || t == "custom" {
				if name := asString(v["name"]); name != "" {
					flat := toolMap.lookupFlat(asString(v["namespace"]), name)
					out["toolConfig"] = map[string]any{
						"functionCallingConfig": map[string]any{
							"mode":                 "ANY",
							"allowedFunctionNames": []string{flat},
						},
					}
				}
			}
		}
	}

	mergeCustomBodies(out, provider.CustomBodies)
	if modelCfg != nil {
		mergeCustomBodies(out, modelCfg.CustomBodies)
	}
	return out, toolMap
}

func (p *Proxy) lookupGeminiSignature(item map[string]any, callID, model, keyDomain string) string {
	if enc := asString(item["encrypted_content"]); enc != "" {
		if sig, _, ok := unwrapSignatureEnvelope(enc, "google", model, keyDomain); ok {
			return sig
		}
	}
	if p.gemSigSide != nil {
		if wrapped, ok := p.gemSigSide.Get(callID); ok {
			if sig, _, ok := unwrapSignatureEnvelope(wrapped, "google", model, keyDomain); ok {
				return sig
			}
		}
	}
	return ""
}

func convertContentToGemini(content any) []map[string]any {
	switch c := content.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []map[string]any{{"text": c}}
	case []any:
		parts := make([]map[string]any, 0, len(c))
		for _, raw := range c {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch asString(m["type"]) {
			case "input_text", "output_text", "text":
				if txt := asString(m["text"]); txt != "" {
					parts = append(parts, map[string]any{"text": txt})
				}
			case "input_image":
				imgURL, _ := extractImageURLAndDetail(m)
				if mt, b64, ok := parseDataURI(imgURL); ok {
					parts = append(parts, map[string]any{
						"inlineData": map[string]any{
							"mimeType": mt,
							"data":     b64,
						},
					})
				}
			}
		}
		return parts
	default:
		return nil
	}
}

func (p *Proxy) streamGeminiToResponses(
	w http.ResponseWriter,
	upstreamBody io.Reader,
	model string,
	keyDomain string,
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
		nextOutputIdx   int
		reasoningOpen   bool
		reasoningItemID string
		reasoningOutIdx int
		reasoningBuf    strings.Builder
		reasoningSig    string

		msgOpen   bool
		msgItemID string
		msgOutIdx int
		msgBuf    strings.Builder

		lastFinishReason string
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
			"id":      reasoningItemID,
			"type":    "reasoning",
			"status":  "completed",
			"summary": []map[string]any{{"type": "summary_text", "text": full}},
		}
		if reasoningSig != "" {
			item["encrypted_content"] = wrapSignatureEnvelope("google", model, keyDomain, reasoningSig, false)
			reasoningSig = ""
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
		full := msgBuf.String()
		msgBuf.Reset()
		part := map[string]any{"type": "output_text", "text": full, "annotations": []any{}}
		_ = sw.Emit("response.output_text.done", map[string]any{
			"item_id": msgItemID, "output_index": msgOutIdx, "content_index": 0, "text": full,
		})
		_ = sw.Emit("response.content_part.done", map[string]any{
			"item_id": msgItemID, "output_index": msgOutIdx, "content_index": 0, "part": part,
		})
		item := map[string]any{
			"id": msgItemID, "type": "message", "status": "completed", "role": "assistant", "content": []any{part},
		}
		_ = sw.Emit("response.output_item.done", map[string]any{
			"output_index": msgOutIdx, "item": item,
		})
		outputItems = append(outputItems, item)
		msgItemID = ""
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
		if um, ok := chunk["usageMetadata"].(map[string]any); ok {
			extractGeminiUsage(um, &usage)
		}

		cands, _ := chunk["candidates"].([]any)
		if len(cands) == 0 {
			return nil
		}
		cand, _ := cands[0].(map[string]any)
		if fr := asString(cand["finishReason"]); fr != "" {
			lastFinishReason = fr
		}
		content, _ := cand["content"].(map[string]any)
		parts, _ := content["parts"].([]any)

		for _, rawPart := range parts {
			pm, ok := rawPart.(map[string]any)
			if !ok {
				continue
			}
			sig := asString(pm["thoughtSignature"])
			if sig == "" {
				sig = asString(pm["thought_signature"])
			}

			if asBool(pm["thought"], false) {
				if msgOpen {
					closeMsg()
				}
				if sig != "" {
					reasoningSig = sig
				}
				if txt := asString(pm["text"]); txt != "" {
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
					reasoningBuf.WriteString(txt)
					_ = sw.Emit("response.reasoning_summary_text.delta", map[string]any{
						"item_id":       reasoningItemID,
						"output_index":  reasoningOutIdx,
						"summary_index": 0,
						"delta":         txt,
					})
				}
				continue
			}

			if fc, ok := pm["functionCall"].(map[string]any); ok {
				closeReasoning()
				closeMsg()
				rawName := asString(fc["name"])
				localName, ns, isFF := toolMap.restore(rawName)
				callID := asString(fc["id"])
				if callID == "" {
					callID = newID("call")
				}
				itemID := newID("fc")
				outIdx := nextOutputIdx
				nextOutputIdx++

				argsBytes, _ := json.Marshal(fc["args"])
				argsStr := string(argsBytes)
				if argsStr == "" || argsStr == "null" {
					argsStr = "{}"
				}

				wrappedSig := ""
				if sig != "" {
					wrappedSig = wrapSignatureEnvelope("google", model, keyDomain, sig, false)
					if p.gemSigSide != nil {
						p.gemSigSide.Put(callID, wrappedSig)
					}
				}

				if isFF {
					unwrapped := unwrapFreeformInput(argsStr)
					item := map[string]any{
						"id":      itemID,
						"type":    "custom_tool_call",
						"status":  "completed",
						"call_id": callID,
						"name":    localName,
						"input":   unwrapped,
					}
					if ns != "" {
						item["namespace"] = ns
					}
					if wrappedSig != "" {
						item["encrypted_content"] = wrappedSig
					}
					addedItem := map[string]any{
						"id": itemID, "type": "custom_tool_call", "status": "in_progress",
						"call_id": callID, "name": localName, "input": "",
					}
					if ns != "" {
						addedItem["namespace"] = ns
					}
					_ = sw.Emit("response.output_item.added", map[string]any{
						"output_index": outIdx,
						"item":         addedItem,
					})
					_ = sw.Emit("response.custom_tool_call_input.delta", map[string]any{
						"item_id": itemID, "output_index": outIdx, "delta": unwrapped,
					})
					_ = sw.Emit("response.custom_tool_call_input.done", map[string]any{
						"item_id": itemID, "output_index": outIdx, "input": unwrapped,
					})
					_ = sw.Emit("response.output_item.done", map[string]any{
						"output_index": outIdx, "item": item,
					})
					outputItems = append(outputItems, item)
				} else {
					item := map[string]any{
						"id":        itemID,
						"type":      "function_call",
						"status":    "completed",
						"call_id":   callID,
						"name":      localName,
						"arguments": argsStr,
					}
					if ns != "" {
						item["namespace"] = ns
					}
					if wrappedSig != "" {
						item["encrypted_content"] = wrappedSig
					}
					addedItem := map[string]any{
						"id": itemID, "type": "function_call", "status": "in_progress",
						"call_id": callID, "name": localName, "arguments": "",
					}
					if ns != "" {
						addedItem["namespace"] = ns
					}
					_ = sw.Emit("response.output_item.added", map[string]any{
						"output_index": outIdx,
						"item":         addedItem,
					})
					_ = sw.Emit("response.function_call_arguments.delta", map[string]any{
						"item_id": itemID, "output_index": outIdx, "delta": argsStr,
					})
					_ = sw.Emit("response.function_call_arguments.done", map[string]any{
						"item_id": itemID, "output_index": outIdx, "arguments": argsStr,
					})
					_ = sw.Emit("response.output_item.done", map[string]any{
						"output_index": outIdx, "item": item,
					})
					outputItems = append(outputItems, item)
				}
				continue
			}

			if txt := asString(pm["text"]); txt != "" {
				closeReasoning()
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
				msgBuf.WriteString(txt)
				_ = sw.Emit("response.output_text.delta", map[string]any{
					"item_id":       msgItemID,
					"output_index":  msgOutIdx,
					"content_index": 0,
					"delta":         txt,
				})
			}
		}
		return nil
	})
	if err != nil {
		return respID, outputItems, usage, err
	}

	closeReasoning()
	closeMsg()

	status, incompleteDetails := canonicalStatusFromFinish(lastFinishReason)
	termEvent := "response.completed"
	if status == "incomplete" {
		termEvent = "response.incomplete"
	}
	_ = sw.Emit(termEvent, map[string]any{
		"response": baseResp(status, outputItems, formatResponsesUsage(usage), incompleteDetails),
	})
	return respID, outputItems, usage, nil
}

func (p *Proxy) nonStreamGeminiToResponses(
	w http.ResponseWriter,
	rawBody []byte,
	model string,
	keyDomain string,
	toolMap *outboundToolMap,
	scrubber *vault.Scrubber,
) (respID string, outputItems []any, usage UsageEvent, err error) {
	var parsed map[string]any
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return "", nil, usage, fmt.Errorf("decode gemini response: %w", err)
	}
	if um, ok := parsed["usageMetadata"].(map[string]any); ok {
		extractGeminiUsage(um, &usage)
	}
	respID = newID("resp")
	outputItems = []any{}
	finishReason := ""

	cands, _ := parsed["candidates"].([]any)
	if len(cands) > 0 {
		cand, _ := cands[0].(map[string]any)
		finishReason = asString(cand["finishReason"])
		content, _ := cand["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, rawPart := range parts {
			pm, ok := rawPart.(map[string]any)
			if !ok {
				continue
			}
			sig := asString(pm["thoughtSignature"])
			if sig == "" {
				sig = asString(pm["thought_signature"])
			}
			if asBool(pm["thought"], false) {
				item := map[string]any{
					"id":      newID("rs"),
					"type":    "reasoning",
					"status":  "completed",
					"summary": []map[string]any{{"type": "summary_text", "text": asString(pm["text"])}},
				}
				if sig != "" {
					item["encrypted_content"] = wrapSignatureEnvelope("google", model, keyDomain, sig, false)
				}
				outputItems = append(outputItems, item)
			} else if fc, ok := pm["functionCall"].(map[string]any); ok {
				rawName := asString(fc["name"])
				localName, ns, isFF := toolMap.restore(rawName)
				callID := asString(fc["id"])
				if callID == "" {
					callID = newID("call")
				}
				argsBytes, _ := json.Marshal(fc["args"])
				argsStr := string(argsBytes)
				if argsStr == "" || argsStr == "null" {
					argsStr = "{}"
				}
				wrappedSig := ""
				if sig != "" {
					wrappedSig = wrapSignatureEnvelope("google", model, keyDomain, sig, false)
					if p.gemSigSide != nil {
						p.gemSigSide.Put(callID, wrappedSig)
					}
				}
				if isFF {
					item := map[string]any{
						"id": newID("fc"), "type": "custom_tool_call", "status": "completed",
						"call_id": callID, "name": localName, "input": unwrapFreeformInput(argsStr),
					}
					if ns != "" {
						item["namespace"] = ns
					}
					if wrappedSig != "" {
						item["encrypted_content"] = wrappedSig
					}
					outputItems = append(outputItems, item)
				} else {
					item := map[string]any{
						"id": newID("fc"), "type": "function_call", "status": "completed",
						"call_id": callID, "name": localName, "arguments": argsStr,
					}
					if ns != "" {
						item["namespace"] = ns
					}
					if wrappedSig != "" {
						item["encrypted_content"] = wrappedSig
					}
					outputItems = append(outputItems, item)
				}
			} else if txt := asString(pm["text"]); txt != "" {
				outputItems = append(outputItems, map[string]any{
					"id": newID("msg"), "type": "message", "status": "completed", "role": "assistant",
					"content": []map[string]any{{"type": "output_text", "text": txt, "annotations": []any{}}},
				})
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

func extractGeminiUsage(um map[string]any, dst *UsageEvent) {
	prompt := asInt64(um["promptTokenCount"])
	if prompt > 0 {
		dst.InputTokens = prompt
	}
	if v := asInt64(um["cachedContentTokenCount"]); v > 0 {
		dst.CachedTokens = v
	}
	_, hasCand := um["candidatesTokenCount"]
	_, hasThoughts := um["thoughtsTokenCount"]
	cand := asInt64(um["candidatesTokenCount"])
	thoughts := asInt64(um["thoughtsTokenCount"])
	total := asInt64(um["totalTokenCount"])
	prevReasoning := dst.ReasoningTokens
	if thoughts > 0 {
		dst.ReasoningTokens = thoughts
	}
	if hasCand || hasThoughts {
		effCand := cand
		if !hasCand && dst.OutputTokens > prevReasoning {
			effCand = dst.OutputTokens - prevReasoning
		}
		// Gemini's native candidatesTokenCount excludes thoughtsTokenCount; fold
		// thoughts into canonical OutputTokens unless totalTokenCount confirms
		// the upstream proxy already included thoughts in candidatesTokenCount.
		if total > 0 && dst.InputTokens > 0 && effCand > 0 && total <= dst.InputTokens+effCand {
			dst.OutputTokens = effCand
		} else {
			dst.OutputTokens = effCand + dst.ReasoningTokens
		}
	}
}
