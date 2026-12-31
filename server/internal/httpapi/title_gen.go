package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
	"github.com/mizaawa/mewhub/server/internal/vault"
)

const (
	titleGenSystemPrompt = "Generate a concise conversation title describing the user's topic in the same language as the user's message. Output ONLY the title itself: 3 to 10 words, max 22 CJK characters or 48 Latin characters, no quotes, no markdown, no brackets, and no trailing punctuation. For a pure greeting like 'hi' or '你好', output a natural short title such as 'Quick Greeting' or '日常问候'."
	titleGenHTTPTimeout  = 25 * time.Second
	titleGenTokenTTL     = 90 * time.Second
	titleGenMaxRunesAll  = 2000
	titleGenMaxBackfill  = 10
	titleGenStaleEmpty   = 2 * time.Minute
)

var (
	titleHTTPClient = &http.Client{
		Timeout: titleGenHTTPTimeout,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	reTitleThinkBlock   = regexp.MustCompile(`(?is)<think>.*?</think>`)
	reTitleThinkUnclose = regexp.MustCompile(`(?is)<think>.*$`)
	reTitleXMLBlock     = regexp.MustCompile(`(?s)<([a-zA-Z_][\w:-]*)(?:\s[^>]*)?>.*?</[a-zA-Z_][\w:-]*>`)
	reTitleXMLTag       = regexp.MustCompile(`<[^>]+>`)
	reTitleNumberedList = regexp.MustCompile(`^\d+[.)]\s+`)
	reTitleLabelPrefix  = regexp.MustCompile(`(?i)^(?:title|session title|标题)\s*[:：]\s*`)
)

var trivialGreetingSet = map[string]bool{
	"hi":            true,
	"hello":         true,
	"hey":           true,
	"yo":            true,
	"sup":           true,
	"ping":          true,
	"test":          true,
	"testing":       true,
	"hola":          true,
	"gm":            true,
	"gn":            true,
	"ok":            true,
	"okay":          true,
	"hi there":      true,
	"hello there":   true,
	"hey there":     true,
	"good morning":  true,
	"good evening":  true,
	"good night":    true,
	"你好":            true,
	"您好":            true,
	"嗨":             true,
	"在吗":            true,
	"在不在":           true,
	"测试":            true,
	"测试一下":          true,
	"哈喽":            true,
	"嗨喽":            true,
	"早":             true,
	"早安":            true,
	"晚上好":           true,
	"晚安":            true,
	"喂":             true,
	"你好呀":           true,
	"你好啊":           true,
}

func isTrivialGreetingText(s string) bool {
	trimmed := strings.TrimFunc(strings.TrimSpace(s), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
	if len([]rune(lower)) > 12 {
		return false
	}
	return trivialGreetingSet[lower]
}

func stripMarkdownLinePrefix(line string) string {
	s := strings.TrimSpace(line)
	for s != "" {
		switch {
		case strings.HasPrefix(s, "#"):
			s = strings.TrimSpace(strings.TrimLeft(s, "#"))
		case strings.HasPrefix(s, ">"):
			s = strings.TrimSpace(strings.TrimPrefix(s, ">"))
		case strings.HasPrefix(s, "- [ ] "):
			s = strings.TrimSpace(strings.TrimPrefix(s, "- [ ] "))
		case strings.HasPrefix(s, "- [x] "), strings.HasPrefix(s, "- [X] "):
			s = strings.TrimSpace(s[6:])
		case strings.HasPrefix(s, "- "), strings.HasPrefix(s, "* "), strings.HasPrefix(s, "+ "):
			s = strings.TrimSpace(s[2:])
		default:
			if loc := reTitleNumberedList.FindStringIndex(s); loc != nil {
				s = strings.TrimSpace(s[loc[1]:])
				continue
			}
			return s
		}
	}
	return ""
}

func autoTitleFromPrompt(prompt string) string {
	raw := strings.TrimSpace(prompt)
	if raw == "" {
		return ""
	}
	cleaned := reTitleXMLBlock.ReplaceAllString(raw, " ")
	if strings.TrimSpace(cleaned) == "" {
		cleaned = reTitleXMLTag.ReplaceAllString(raw, " ")
	} else {
		cleaned = reTitleXMLTag.ReplaceAllString(cleaned, " ")
	}

	var parts []string
	for _, line := range strings.Split(cleaned, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		t = stripMarkdownLinePrefix(t)
		if t == "" {
			continue
		}
		parts = append(parts, t)
	}
	collapsed := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	if collapsed == "" {
		return ""
	}
	runes := []rune(collapsed)
	if len(runes) > 48 {
		return string(runes[:48]) + "…"
	}
	return collapsed
}

func sanitizeTokenSID(sessionID string) string {
	var b strings.Builder
	for _, r := range sessionID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			if b.Len() >= 64 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "session"
	}
	return b.String()
}

func hasCJKRunes(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}

func sanitizeGeneratedTitle(raw string) string {
	s := reTitleThinkBlock.ReplaceAllString(raw, "")
	s = reTitleThinkUnclose.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	firstLine := ""
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		firstLine = t
		break
	}
	s = stripMarkdownLinePrefix(firstLine)
	s = reTitleLabelPrefix.ReplaceAllString(s, "")
	s = strings.Trim(s, "*_` \t\r\n")
	s = strings.Trim(s, "\"'“”‘’「」『』《》【】[]()（）")
	s = strings.TrimRight(s, ".。!！?？;；:：,，")
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	maxRunes := 48
	if hasCJKRunes(s) {
		maxRunes = 22
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		truncated := string(runes[:maxRunes])
		if maxRunes == 48 {
			if idx := strings.LastIndexByte(truncated, ' '); idx >= 16 {
				truncated = truncated[:idx]
			}
		}
		s = strings.TrimSpace(truncated)
	}
	if s == "" || engine.IsGenericEngineTitle(s) || protocol.IsPlaceholderSessionTitle(s) {
		return ""
	}
	return s
}

func (s *Server) maybeApplyFallbackPromptTitle(sess *protocol.Session, prompt string) {
	if sess == nil || s.store == nil {
		return
	}
	meta := parseSessionMeta(sess.MetaJSON)
	if !shouldSetFallbackPromptTitle(sess.Title, meta.TitleSource, prompt) {
		return
	}
	autoTitle := autoTitleFromPrompt(prompt)
	if autoTitle == "" || autoTitle == sess.Title {
		return
	}
	meta.TitleSource = "prompt"
	upd := protocol.SessionUpdate{Title: &autoTitle}
	if encoded, err := json.Marshal(meta); err == nil {
		str := string(encoded)
		upd.MetaJSON = &str
	}
	if updated, err := s.store.UpdateSessionFields(sess.SessionID, upd); err == nil && updated != nil && s.hub != nil {
		_, _ = s.hub.Publish(protocol.NodeSessionID, "", "", protocol.EventSessionUpdated, map[string]any{
			"session": updated,
		})
	}
}

func shouldSetFallbackPromptTitle(currentTitle, titleSource, prompt string) bool {
	if protocol.IsPlaceholderSessionTitle(currentTitle) {
		return true
	}
	return titleSource != "user" && isTrivialGreetingText(currentTitle) && !isTrivialGreetingText(prompt)
}

func (s *Server) applyEngineTitleUpdate(sessionID, rawTitle string) {
	if s.store == nil || sessionID == "" {
		return
	}
	title := sanitizeGeneratedTitle(rawTitle)
	if title == "" {
		return
	}
	sess, err := s.store.GetSession(sessionID)
	if err != nil || sess == nil || sess.Archived {
		return
	}
	meta := parseSessionMeta(sess.MetaJSON)
	if meta.TitleSource == "user" {
		return
	}
	if sess.Title == title && meta.TitleSource == "ai" {
		return
	}
	s.workMu.Lock()
	lastPrompt := s.lastTurnPrompt[sessionID]
	s.workMu.Unlock()
	if isTrivialGreetingText(title) || (lastPrompt != "" && isTrivialGreetingText(lastPrompt)) {
		if meta.TitleTurnCount < 1 {
			meta.TitleTurnCount = 1
		}
	} else if meta.TitleTurnCount < 2 {
		meta.TitleTurnCount = 2
	}
	meta.TitleSource = "ai"
	upd := protocol.SessionUpdate{Title: &title}
	if encoded, err := json.Marshal(meta); err == nil {
		str := string(encoded)
		upd.MetaJSON = &str
	}
	if _, err := s.store.UpdateSessionFields(sessionID, upd); err == nil {
		s.publishSessionUpdated(sessionID)
	}
}

func (s *Server) resolveTitleProviderAndModel(ref string) (providerID, modelID string) {
	if s.vault == nil {
		return "", ""
	}
	pID, mID := s.resolveProviderAndModel(ref)
	if pID != "" && mID != "" {
		if p, ok := s.vault.GetProvider(pID); ok && len(p.Keys) > 0 {
			return p.ID, mID
		}
	}
	for _, p := range s.vault.ListProviders() {
		if len(p.Keys) > 0 && len(p.Models) > 0 {
			return p.ID, p.Models[0].ID
		}
	}
	return "", ""
}

func (s *Server) pruneStaleEmptySessions(olderThan time.Duration) {
	if s.store == nil {
		return
	}
	s.workMu.Lock()
	exclude := make(map[string]bool, len(s.workers)+len(s.activeTurns))
	for sid := range s.workers {
		exclude[sid] = true
	}
	for sid, tid := range s.activeTurns {
		if tid != "" {
			exclude[sid] = true
		}
	}
	s.workMu.Unlock()

	deleted, err := s.store.PruneStaleEmptySessions(olderThan, exclude)
	if err != nil || len(deleted) == 0 || s.hub == nil {
		return
	}
	for _, sid := range deleted {
		_, _ = s.hub.Publish(protocol.NodeSessionID, "", "", protocol.EventSessionArchived, map[string]any{
			"session_id": sid,
		})
	}
}

func (s *Server) maybeScheduleAutoTitle(sessionID, promptHint, replyHint string) {
	if sessionID == "" || s.store == nil || s.vault == nil || s.tokens == nil || s.proxyAddr == "" {
		return
	}
	sess, err := s.store.GetSession(sessionID)
	if err != nil || sess == nil || sess.Archived {
		return
	}
	meta := parseSessionMeta(sess.MetaJSON)
	if meta.TitleSource == "user" {
		return
	}
	shouldRun := meta.TitleSource != "ai" ||
		isTrivialGreetingText(sess.Title) ||
		(meta.TitleTurnCount <= 1 && (promptHint == "" || !isTrivialGreetingText(promptHint)))
	if !shouldRun {
		return
	}
	if pID, mID := s.resolveTitleProviderAndModel(sess.ModelRef); pID == "" || mID == "" {
		return
	}

	s.workMu.Lock()
	if s.shuttingDown || s.titleCtx == nil {
		s.workMu.Unlock()
		return
	}
	if s.titleInFlight == nil {
		s.titleInFlight = make(map[string]bool)
	}
	if s.titleInFlight[sessionID] {
		s.workMu.Unlock()
		return
	}
	s.titleInFlight[sessionID] = true
	s.titleWg.Add(1)
	s.workMu.Unlock()

	go func() {
		defer s.titleWg.Done()
		defer func() {
			s.workMu.Lock()
			delete(s.titleInFlight, sessionID)
			s.workMu.Unlock()
		}()
		s.runAutoTitleForSession(sessionID, promptHint, replyHint)
	}()
}

func (s *Server) maybeBackfillMissingTitles() {
	if s.store == nil || s.vault == nil || s.tokens == nil || s.proxyAddr == "" {
		return
	}
	if pID, mID := s.resolveTitleProviderAndModel(""); pID == "" || mID == "" {
		return
	}

	s.workMu.Lock()
	if s.shuttingDown || s.titleCtx == nil || s.backfillInFlight {
		s.workMu.Unlock()
		return
	}
	s.backfillInFlight = true
	s.titleWg.Add(1)
	s.workMu.Unlock()

	go func() {
		defer s.titleWg.Done()
		defer func() {
			s.workMu.Lock()
			s.backfillInFlight = false
			s.workMu.Unlock()
		}()

		sessions, err := s.store.ListSessions(false)
		if err != nil {
			return
		}
		var targets []protocol.Session
		for _, sess := range sessions {
			if len(targets) >= titleGenMaxBackfill {
				break
			}
			if sess.Archived || !sess.HasHistory {
				continue
			}
			meta := parseSessionMeta(sess.MetaJSON)
			if meta.TitleSource != "" {
				continue
			}
			if protocol.IsPlaceholderSessionTitle(sess.Title) || isTrivialGreetingText(sess.Title) {
				targets = append(targets, sess)
			}
		}

		for _, sess := range targets {
			if s.titleCtx.Err() != nil {
				return
			}
			s.workMu.Lock()
			if s.shuttingDown {
				s.workMu.Unlock()
				return
			}
			if s.titleInFlight == nil {
				s.titleInFlight = make(map[string]bool)
			}
			if s.titleInFlight[sess.SessionID] {
				s.workMu.Unlock()
				continue
			}
			s.titleInFlight[sess.SessionID] = true
			s.workMu.Unlock()

			s.runAutoTitleForSession(sess.SessionID, "", sess.LastPreview)

			s.workMu.Lock()
			delete(s.titleInFlight, sess.SessionID)
			s.workMu.Unlock()
		}
	}()
}

func (s *Server) buildTitleTranscript(sess *protocol.Session, promptHint, replyHint string) (transcript string, promptForCount string) {
	promptText := strings.TrimSpace(promptHint)
	replyText := strings.TrimSpace(replyHint)
	if replyText == "" && sess != nil {
		replyText = strings.TrimSpace(sess.LastPreview)
	}
	if sess != nil && s.store != nil && (promptText == "" || replyText == "") {
		if envs, err := s.store.ListEventsAfter(sess.SessionID, 0, 50); err == nil {
			var prompts []string
			var lastReply string
			for _, env := range envs {
				if len(env.Payload) == 0 {
					continue
				}
				switch env.Type {
				case protocol.EventTurnStarted:
					var p struct {
						Prompt string `json:"prompt"`
						Text   string `json:"text"`
					}
					if json.Unmarshal(env.Payload, &p) == nil {
						txt := strings.TrimSpace(firstNonEmpty(p.Prompt, p.Text))
						if txt != "" {
							prompts = append(prompts, txt)
						}
					}
				case protocol.EventMessageCompleted:
					var p struct {
						Text string `json:"text"`
					}
					if json.Unmarshal(env.Payload, &p) == nil {
						if txt := strings.TrimSpace(p.Text); txt != "" {
							lastReply = txt
						}
					}
				}
			}
			if promptText == "" && len(prompts) > 0 {
				promptText = strings.Join(prompts, "\n")
			}
			if replyText == "" && lastReply != "" {
				replyText = lastReply
			}
		}
	}

	promptForCount = promptText
	promptText = truncateRunes(promptText, 1200)
	replyText = truncateRunes(replyText, 800)

	var b strings.Builder
	if promptText != "" {
		b.WriteString("User:\n")
		b.WriteString(promptText)
	}
	if replyText != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("Assistant:\n")
		b.WriteString(replyText)
	}
	return truncateRunes(b.String(), titleGenMaxRunesAll), promptForCount
}

func (s *Server) runAutoTitleForSession(sessionID, promptHint, replyHint string) {
	if s.titleCtx == nil || s.titleCtx.Err() != nil {
		return
	}
	sess, err := s.store.GetSession(sessionID)
	if err != nil || sess == nil || sess.Archived {
		return
	}
	meta := parseSessionMeta(sess.MetaJSON)
	if meta.TitleSource == "user" {
		return
	}
	transcript, promptForCount := s.buildTitleTranscript(sess, promptHint, replyHint)
	if transcript == "" {
		return
	}
	shouldRun := meta.TitleSource != "ai" ||
		isTrivialGreetingText(sess.Title) ||
		(meta.TitleTurnCount <= 1 && !isTrivialGreetingText(promptForCount))
	if !shouldRun {
		return
	}

	providerID, modelID := s.resolveTitleProviderAndModel(sess.ModelRef)
	if providerID == "" || modelID == "" {
		return
	}

	scopeSID := "_title_" + sanitizeTokenSID(sessionID)
	tok, err := s.tokens.Mint(vault.TokenScope{
		SessionID:        scopeSID,
		WorkspaceID:      sess.WorkspaceID,
		AllowedProviders: []string{providerID},
		Budget:           vault.BudgetPolicy{},
		ExpiresAt:        time.Now().Add(titleGenTokenTTL),
	})
	if err != nil {
		return
	}
	defer s.tokens.RevokeSession(scopeSID)

	generated := s.requestAITitle(s.titleCtx, providerID, modelID, tok, transcript)
	if generated == "" {
		return
	}

	// Re-fetch to avoid racing with a concurrent user rename or archive.
	latest, err := s.store.GetSession(sessionID)
	if err != nil || latest == nil || latest.Archived {
		return
	}
	latestMeta := parseSessionMeta(latest.MetaJSON)
	if latestMeta.TitleSource == "user" {
		return
	}

	nextCount := 2
	if isTrivialGreetingText(promptForCount) && latestMeta.TitleTurnCount < 2 {
		nextCount = 1
	} else if latestMeta.TitleTurnCount > nextCount {
		nextCount = latestMeta.TitleTurnCount
	}
	latestMeta.TitleSource = "ai"
	latestMeta.TitleTurnCount = nextCount

	upd := protocol.SessionUpdate{Title: &generated}
	if encoded, mErr := json.Marshal(latestMeta); mErr == nil {
		str := string(encoded)
		upd.MetaJSON = &str
	}
	if _, err := s.store.UpdateSessionFields(sessionID, upd); err == nil {
		s.publishSessionUpdated(sessionID)
	}
}

func (s *Server) requestAITitle(parentCtx context.Context, providerID, modelID, token, transcript string) string {
	ctx, cancel := context.WithTimeout(parentCtx, titleGenHTTPTimeout)
	defer cancel()

	bodyBytes, err := json.Marshal(map[string]any{
		"model":            modelID,
		"stream":           true,
		"reasoning_effort": "low",
		"messages": []map[string]string{
			{"role": "system", "content": titleGenSystemPrompt},
			{"role": "user", "content": transcript},
		},
	})
	if err != nil {
		return ""
	}
	endpoint := fmt.Sprintf("http://%s/p/%s/v1/chat/completions", s.proxyAddr, providerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")

	resp, err := titleHTTPClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return ""
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var raw string
	if strings.Contains(ct, "text/event-stream") {
		raw = parseTitleSSE(resp.Body)
	} else {
		data, rErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if rErr != nil {
			return ""
		}
		trimmed := bytes.TrimSpace(data)
		if bytes.HasPrefix(trimmed, []byte("data:")) {
			raw = parseTitleSSE(bytes.NewReader(trimmed))
		} else {
			raw = parseTitleJSON(trimmed)
		}
	}
	return sanitizeGeneratedTitle(raw)
}

func parseTitleSSE(r io.Reader) string {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	var b strings.Builder
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			if data == "[DONE]" {
				break
			}
			continue
		}
		if chunk := parseTitleJSON([]byte(data)); chunk != "" {
			b.WriteString(chunk)
		}
	}
	return b.String()
}

func parseTitleJSON(data []byte) string {
	var parsed struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || len(parsed.Choices) == 0 {
		return ""
	}
	if c := parsed.Choices[0].Delta.Content; c != "" {
		return c
	}
	return parsed.Choices[0].Message.Content
}
