package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mizaawa/mewhub/server/internal/auth"
)

var validSkillSlugRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// SkillItem represents a discovered SKILL.md skill across custom, vault, workspace, and codex directories.
type SkillItem struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Source      string `json:"source"` // custom | vault | workspace | codex
	Enabled     bool   `json:"enabled"`
	Path        string `json:"path"`
	Editable    bool   `json:"editable"`
}

func (s *Server) disabledSkillsFile() string {
	return filepath.Join(s.paths.SkillsDir, ".disabled.json")
}

func (s *Server) loadDisabledSkillsLocked() map[string]bool {
	out := make(map[string]bool)
	if s.paths.SkillsDir == "" {
		return out
	}
	raw, err := os.ReadFile(s.disabledSkillsFile())
	if err != nil {
		return out
	}
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		for _, slug := range arr {
			if slug != "" {
				out[slug] = true
			}
		}
		return out
	}
	var wrapped struct {
		Disabled []string `json:"disabled"`
	}
	if json.Unmarshal(raw, &wrapped) == nil {
		for _, slug := range wrapped.Disabled {
			if slug != "" {
				out[slug] = true
			}
		}
	}
	return out
}

func (s *Server) saveDisabledSkillsLocked(disabled map[string]bool) error {
	if s.paths.SkillsDir == "" {
		return errors.New("skills directory unavailable")
	}
	if err := os.MkdirAll(s.paths.SkillsDir, 0o755); err != nil {
		return err
	}
	arr := make([]string, 0, len(disabled))
	for slug, off := range disabled {
		if off {
			arr = append(arr, slug)
		}
	}
	sort.Strings(arr)
	data, err := json.MarshalIndent(arr, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.disabledSkillsFile(), append(data, '\n'), 0o644)
}

func (s *Server) discoverSkills(workspaceID string) []SkillItem {
	s.skillsMu.Lock()
	defer s.skillsMu.Unlock()
	return s.discoverSkillsLocked(workspaceID)
}

func (s *Server) discoverSkillsLocked(workspaceID string) []SkillItem {
	if s.paths.SkillsDir != "" {
		_ = os.MkdirAll(s.paths.SkillsDir, 0o755)
	}
	disabled := s.loadDisabledSkillsLocked()

	bySlug := make(map[string]SkillItem)
	scanDir := func(baseDir, source string) {
		if baseDir == "" {
			return
		}
		entries, err := os.ReadDir(baseDir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			slug := e.Name()
			skillDir := filepath.Join(baseDir, slug)
			skillPath := filepath.Join(skillDir, "SKILL.md")
			raw, err := os.ReadFile(skillPath)
			if err != nil {
				continue
			}
			itemSource := source
			editable := source == "custom"
			if source == "custom" && strings.HasPrefix(slug, "mewhub-") {
				itemSource = "vault"
				editable = false
			}
			if _, exists := bySlug[slug]; exists {
				continue
			}
			name, desc, body := parseSkillMarkdown(string(raw), slug)
			bySlug[slug] = SkillItem{
				Slug:        slug,
				Name:        name,
				Description: desc,
				Content:     body,
				Source:      itemSource,
				Enabled:     !disabled[slug],
				Path:        skillPath,
				Editable:    editable,
			}
		}
	}

	// Priority: custom/vault > workspace > ~/.codex/skills
	scanDir(s.paths.SkillsDir, "custom")

	wsID := strings.TrimSpace(workspaceID)
	if wsID == NoProjectWorkspaceID || wsID == "." {
		wsID = ""
	}
	if wsID != "" {
		if ws, err := s.resolveWorkspace(wsID); err == nil {
			scanDir(filepath.Join(ws.Path, ".agents", "skills"), "workspace")
			scanDir(filepath.Join(ws.Path, ".codex", "skills"), "workspace")
			scanDir(filepath.Join(ws.Path, "skills"), "workspace")
		}
	} else {
		s.cfgMu.Lock()
		wsList := append([]string(nil), workspacePathsLocked(s)...)
		s.cfgMu.Unlock()
		for _, wp := range wsList {
			scanDir(filepath.Join(wp, ".agents", "skills"), "workspace")
			scanDir(filepath.Join(wp, ".codex", "skills"), "workspace")
			scanDir(filepath.Join(wp, "skills"), "workspace")
		}
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		scanDir(filepath.Join(home, ".codex", "skills"), "codex")
	}

	out := make([]SkillItem, 0, len(bySlug))
	for _, sk := range bySlug {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

func workspacePathsLocked(s *Server) []string {
	out := make([]string, 0, len(s.cfg.Workspaces))
	for _, ws := range s.cfg.Workspaces {
		if ws.Path != "" {
			out = append(out, ws.Path)
		}
	}
	return out
}

func unquoteYAMLScalar(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		if unq, err := strconv.Unquote(val); err == nil {
			return unq
		}
		return strings.Trim(val, `"`)
	}
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return strings.ReplaceAll(val[1:len(val)-1], "''", "'")
	}
	return val
}

func parseSkillMarkdown(raw, fallbackSlug string) (name, description, body string) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(text, "---\n") {
		if end := strings.Index(text[4:], "\n---"); end >= 0 {
			fm := text[4 : 4+end]
			rest := text[4+end+4:]
			rest = strings.TrimPrefix(rest, "\n")
			body = strings.TrimSpace(rest)
			for _, line := range strings.Split(fm, "\n") {
				k, v, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				key := strings.ToLower(strings.TrimSpace(k))
				val := unquoteYAMLScalar(v)
				switch key {
				case "name":
					name = val
				case "description":
					description = val
				}
			}
		}
	}
	if body == "" {
		body = strings.TrimSpace(text)
	}
	if name == "" {
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "# ") {
				name = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
				break
			}
		}
	}
	if name == "" {
		name = fallbackSlug
	}
	return name, description, body
}

func formatSkillMarkdown(name, description, content string) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %q\n", strings.TrimSpace(name))
	fmt.Fprintf(&b, "description: %q\n", strings.TrimSpace(description))
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(content))
	b.WriteByte('\n')
	return b.String()
}

func validateSkillSlug(slug string) error {
	s := strings.TrimSpace(slug)
	if s == "" || len(s) > 80 || !validSkillSlugRe.MatchString(s) {
		return errors.New("invalid skill slug (allowed: letters, digits, _, -)")
	}
	return nil
}

func (s *Server) syncSkillsToCodexHome(codexHome, workspaceID string) {
	if codexHome == "" {
		return
	}
	dstRoot := filepath.Join(codexHome, "skills")
	_ = os.RemoveAll(dstRoot)
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		return
	}
	for _, sk := range s.discoverSkills(workspaceID) {
		if !sk.Enabled || !validSkillSlugRe.MatchString(sk.Slug) {
			continue
		}
		srcDir := filepath.Dir(sk.Path)
		dstDir := filepath.Join(dstRoot, sk.Slug)
		if err := os.Symlink(srcDir, dstDir); err != nil {
			// Fallback to copying SKILL.md if filesystem forbids symlinks.
			if mkErr := os.MkdirAll(dstDir, 0o755); mkErr == nil {
				if srcFile, openErr := os.Open(sk.Path); openErr == nil {
					if data, readErr := io.ReadAll(io.LimitReader(srcFile, 2<<20)); readErr == nil {
						_ = os.WriteFile(filepath.Join(dstDir, "SKILL.md"), data, 0o644)
					}
					_ = srcFile.Close()
				}
			}
		}
	}
}

func (s *Server) handleListSkills(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	wsID := r.URL.Query().Get("workspace_id")
	skills := s.discoverSkills(wsID)
	writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
}

func (s *Server) handleCreateSkill(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	var req struct {
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Content     string `json:"content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if err := validateSkillSlug(slug); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.HasPrefix(slug, "mewhub-") {
		writeError(w, http.StatusBadRequest, "slug prefix mewhub- is reserved for vault skills")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = slug
	}

	s.skillsMu.Lock()
	defer s.skillsMu.Unlock()

	dir := filepath.Join(s.paths.SkillsDir, slug)
	if _, err := os.Stat(dir); err == nil {
		writeError(w, http.StatusConflict, "skill already exists")
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	skillPath := filepath.Join(dir, "SKILL.md")
	md := formatSkillMarkdown(req.Name, req.Description, req.Content)
	if err := os.WriteFile(skillPath, []byte(md), 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	disabled := s.loadDisabledSkillsLocked()
	item := SkillItem{
		Slug:        slug,
		Name:        req.Name,
		Description: req.Description,
		Content:     strings.TrimSpace(req.Content),
		Source:      "custom",
		Enabled:     !disabled[slug],
		Path:        skillPath,
		Editable:    true,
	}
	writeJSON(w, http.StatusCreated, map[string]any{"skill": item})
}

func (s *Server) handleUpdateSkill(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	if err := validateSkillSlug(slug); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Content     *string `json:"content"`
		Enabled     *bool   `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	s.skillsMu.Lock()
	defer s.skillsMu.Unlock()

	var existing *SkillItem
	for _, sk := range s.discoverSkillsLocked("") {
		if sk.Slug == slug {
			cp := sk
			existing = &cp
			break
		}
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}

	if req.Name != nil || req.Description != nil || req.Content != nil {
		if !existing.Editable {
			writeError(w, http.StatusForbidden, "only custom skills can be edited")
			return
		}
		name := existing.Name
		desc := existing.Description
		content := existing.Content
		if req.Name != nil {
			name = *req.Name
		}
		if req.Description != nil {
			desc = *req.Description
		}
		if req.Content != nil {
			content = *req.Content
		}
		md := formatSkillMarkdown(name, desc, content)
		if err := os.WriteFile(existing.Path, []byte(md), 0o644); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		existing.Name = name
		existing.Description = desc
		existing.Content = strings.TrimSpace(content)
	}

	if req.Enabled != nil {
		disabled := s.loadDisabledSkillsLocked()
		if *req.Enabled {
			delete(disabled, slug)
		} else {
			disabled[slug] = true
		}
		if err := s.saveDisabledSkillsLocked(disabled); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		existing.Enabled = *req.Enabled
	}

	writeJSON(w, http.StatusOK, map[string]any{"skill": existing})
}

func (s *Server) handleDeleteSkill(w http.ResponseWriter, r *http.Request, _ *auth.Device) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	if err := validateSkillSlug(slug); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.HasPrefix(slug, "mewhub-") {
		writeError(w, http.StatusForbidden, "cannot delete vault-managed skill")
		return
	}

	s.skillsMu.Lock()
	defer s.skillsMu.Unlock()

	baseAbs, err := filepath.Abs(s.paths.SkillsDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	targetAbs, err := filepath.Abs(filepath.Join(baseAbs, slug))
	if err != nil || !strings.HasPrefix(targetAbs, baseAbs+string(os.PathSeparator)) {
		writeError(w, http.StatusForbidden, "invalid skill path")
		return
	}
	if _, err := os.Stat(targetAbs); os.IsNotExist(err) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err := os.RemoveAll(targetAbs); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	disabled := s.loadDisabledSkillsLocked()
	if disabled[slug] {
		delete(disabled, slug)
		_ = s.saveDisabledSkillsLocked(disabled)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "slug": slug})
}
