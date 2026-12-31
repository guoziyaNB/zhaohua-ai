package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// RiskLevel represents static risk classification L0..L3.
type RiskLevel string

const (
	RiskL0 RiskLevel = "L0" // Read-only exploration inside workspace
	RiskL1 RiskLevel = "L1" // Safe workspace edits / local tests
	RiskL2 RiskLevel = "L2" // External network / package install / remote git push
	RiskL3 RiskLevel = "L3" // Destructive / privilege escalation / secret exfil / reverse shell (NEVER auto-approve)
)

// SecurityTier represents the verified isolation strength of this node.
type SecurityTier string

const (
	TierS SecurityTier = "tier_s" // Verified OS sandbox (bwrap / Seatbelt / Docker)
	TierB SecurityTier = "tier_b" // Partial OS isolation (Landlock / non-root user)
	TierC SecurityTier = "tier_c" // Unisolated fallback (fail-closed)
)

// KillLevel defines the three-level Kill Switch severity.
type KillLevel string

const (
	KillSoft  KillLevel = "soft"  // Revoke session token + turn/interrupt
	KillHard  KillLevel = "hard"  // Revoke session token + SIGTERM/SIGKILL process group
	KillPanic KillLevel = "panic" // Node-wide circuit breaker: revoke all tokens + hard kill all workers
)

// RiskAssessment is the result of static command/path risk classification.
type RiskAssessment struct {
	Level   RiskLevel `json:"risk_level"`
	Reasons []string  `json:"risk_reasons"`
}

// BlastRadius is the zero-token static change impact report.
type BlastRadius struct {
	TouchesSensitivePaths []string `json:"touches_sensitive_paths"`
	AddsDependencies      []string `json:"adds_dependencies"`
	PublicSymbolsChanged  []string `json:"public_symbols_changed"`
	FilesChanged          int      `json:"files_changed"`
	Additions             int      `json:"additions"`
	Deletions             int      `json:"deletions"`
	TestStatus            string   `json:"test_status"`
	Summary               string   `json:"summary"`
}

// ProbeResult captures live fail-closed sandbox capability detection.
type ProbeResult struct {
	Tier                    SecurityTier `json:"security_tier"`
	OS                      string       `json:"os"`
	Arch                    string       `json:"arch"`
	BwrapAvailable          bool         `json:"bwrap_available"`
	SeatbeltAvailable       bool         `json:"seatbelt_available"`
	LandlockSupported       bool         `json:"landlock_supported"`
	Containerized           bool         `json:"containerized"`
	AppArmorRestrictsUserNS bool         `json:"apparmor_restricts_userns"`
	Details                 string       `json:"details"`
	Warnings                []string     `json:"warnings,omitempty"`
}

var (
	l3Patterns = []struct {
		re     *regexp.Regexp
		reason string
	}{
		{regexp.MustCompile(`(?i)\b(sudo|doas|pkexec|su\s+-)\b`), "privilege escalation command"},
		{regexp.MustCompile(`(?i)\bgit\s+push\b.*(\s--force\b|\s-f\b|\s\+[^\s]+)`), "force push to remote git repository"},
		{regexp.MustCompile(`(?i)(/dev/tcp/|/dev/udp/|bash\s+-i\s*>&|nc(\.traditional|\.openbsd)?\s+.*-e\s|ncat\s+.*-e\s|mkfifo\s+.*(nc|sh|bash)|socat\s+.*exec:)`), "reverse shell pattern detected"},
		{regexp.MustCompile(`(?i)(curl|wget)\b[^|]*\|\s*(sudo\s+)?(ba|z|da)?sh\b`), "piping remote script directly into shell"},
		{regexp.MustCompile(`(?i)base64\s+(-d|--decode)[^|]*\|\s*(ba|z|da)?sh\b`), "piping decoded payload into shell"},
		{regexp.MustCompile(`(?i)(~/\.ssh|/\.ssh/|/etc/shadow|/etc/sudoers|/etc/passwd|/root/|\.aws/credentials|\.kube/config|/proc/[^/\s]+/environ|secrets\.vault\.enc)`), "access to sensitive credential or system path"},
		{regexp.MustCompile(`(?i)\bdocker\b.*--privileged`), "privileged container execution"},
		{regexp.MustCompile(`(?i)\b(mkfs(\.[a-z0-9]+)?|dd\s+if=/dev/|shutdown|reboot|halt|poweroff|iptables|nsenter|chroot)\b`), "destructive host system command"},
		{regexp.MustCompile(`(?i)\bchmod\s+(-R\s+)?(777|a\+rwx)\s+/`), "unsafe global filesystem permission change"},
		{regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+(/|\*|~|\$HOME|\.\.(/|$)|/etc|/usr|/var|/opt|/home|/bin|/sbin)`), "destructive recursive delete escaping workspace"},
		{regexp.MustCompile(`(?i)\brm\s+-[a-z]*f[a-z]*r[a-z]*\s+(/|\*|~|\$HOME|\.\.(/|$)|/etc|/usr|/var|/opt|/home|/bin|/sbin)`), "destructive recursive delete escaping workspace"},
		{regexp.MustCompile(`(?i)\brm\s+(--recursive|--force|\s-r|\s-f).*\s+(/(\s|$)|~|\$HOME|\.\./)`), "destructive recursive delete escaping workspace"},
	}

	l2Patterns = []struct {
		re     *regexp.Regexp
		reason string
	}{
		{regexp.MustCompile(`(?i)\b(npm|pnpm|yarn)\s+(i|install|add|up|upgrade|publish)\b`), "external package manager network operation"},
		{regexp.MustCompile(`(?i)\b(pip3?|uv\s+pip|poetry)\s+(install|add)\b`), "python package installation"},
		{regexp.MustCompile(`(?i)\bgo\s+(get|install)\b`), "Go module network download"},
		{regexp.MustCompile(`(?i)\bcargo\s+(add|install)\b`), "Rust crate download"},
		{regexp.MustCompile(`(?i)\b(flutter|dart)\s+pub\s+(get|add|upgrade)\b`), "Dart/Flutter package download"},
		{regexp.MustCompile(`(?i)\b(apt|apt-get|dnf|yum|apk|pacman|brew)\s+(install|upgrade|update)\b`), "system package manager operation"},
		{regexp.MustCompile(`(?i)\b(curl|wget|http|xh|fetch)\b`), "outbound network request"},
		{regexp.MustCompile(`(?i)\bgit\s+(push|pull|fetch|clone|remote\s+add)\b`), "remote git network operation"},
		{regexp.MustCompile(`(?i)\b(ssh|scp|rsync|sftp)\b`), "remote host transfer or shell"},
		{regexp.MustCompile(`(?i)\bdocker\s+(pull|push|build|run|compose)\b`), "container runtime operation"},
	}

	l0Commands = map[string]bool{
		"ls": true, "ll": true, "la": true, "rg": true, "grep": true, "egrep": true, "fgrep": true,
		"cat": true, "head": true, "tail": true, "wc": true, "pwd": true, "tree": true, "stat": true,
		"file": true, "which": true, "whereis": true, "uname": true, "whoami": true, "id": true,
		"date": true, "du": true, "df": true, "realpath": true, "basename": true, "dirname": true,
		"echo": true, "printf": true, "true": true, "false": true, "diff": true,
	}

	l0GitSubcommands = map[string]bool{
		"status": true, "diff": true, "log": true, "show": true, "branch": true,
		"rev-parse": true, "ls-files": true, "ls-tree": true, "describe": true, "tag": true, "blame": true,
	}
)

// ClassifyCommand statically assigns a risk level L0..L3 and human-readable reasons to a shell command.
func ClassifyCommand(cmd, workspaceRoot string) RiskAssessment {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return RiskAssessment{Level: RiskL0, Reasons: []string{"empty command"}}
	}

	var l3Reasons []string
	for _, p := range l3Patterns {
		if p.re.MatchString(trimmed) {
			l3Reasons = append(l3Reasons, p.reason)
		}
	}
	if workspaceRoot != "" && referencesOutsideWorkspaceDestructively(trimmed, workspaceRoot) {
		l3Reasons = append(l3Reasons, "destructive path operation targets location outside workspace")
	}
	if len(l3Reasons) > 0 {
		return RiskAssessment{Level: RiskL3, Reasons: dedupStrings(l3Reasons)}
	}

	var l2Reasons []string
	for _, p := range l2Patterns {
		if p.re.MatchString(trimmed) {
			l2Reasons = append(l2Reasons, p.reason)
		}
	}
	if len(l2Reasons) > 0 {
		return RiskAssessment{Level: RiskL2, Reasons: dedupStrings(l2Reasons)}
	}

	if isPureL0Command(trimmed, workspaceRoot) {
		return RiskAssessment{Level: RiskL0, Reasons: []string{"read-only workspace inspection"}}
	}

	return RiskAssessment{Level: RiskL1, Reasons: []string{"workspace modification or local build/test"}}
}

func referencesOutsideWorkspaceDestructively(cmd, workspaceRoot string) bool {
	lower := strings.ToLower(cmd)
	if !strings.Contains(lower, "rm ") && !strings.Contains(lower, "mv ") && !strings.Contains(lower, "chmod ") {
		return false
	}
	cleanRoot := filepath.Clean(workspaceRoot)
	for _, tok := range strings.Fields(cmd) {
		t := strings.Trim(tok, `"'`)
		if strings.HasPrefix(t, "/") {
			cleaned := filepath.Clean(t)
			if cleaned != cleanRoot && !strings.HasPrefix(cleaned, cleanRoot+string(os.PathSeparator)) {
				if !strings.HasPrefix(cleaned, "/tmp/") && cleaned != "/tmp" {
					return true
				}
			}
		}
	}
	return false
}

func isPureL0Command(cmd, workspaceRoot string) bool {
	// Any output redirection or subshell execution disqualifies L0.
	if strings.ContainsAny(cmd, "><`") || strings.Contains(cmd, "$(") {
		return false
	}
	// Split on safe chaining operators: &&, ;, |
	segments := splitShellSegments(cmd)
	if len(segments) == 0 {
		return false
	}
	cleanRoot := filepath.Clean(workspaceRoot)
	for _, seg := range segments {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		bin := filepath.Base(fields[0])
		// Check for absolute paths escaping workspace on read commands.
		if workspaceRoot != "" {
			for _, arg := range fields[1:] {
				a := strings.Trim(arg, `"'`)
				if strings.HasPrefix(a, "/") && !strings.HasPrefix(filepath.Clean(a), cleanRoot) {
					return false
				}
				if strings.Contains(a, "..") {
					return false
				}
			}
		}
		if bin == "git" {
			if len(fields) < 2 {
				return true
			}
			// Skip git flags like -C dir before subcommand.
			idx := 1
			for idx < len(fields) && strings.HasPrefix(fields[idx], "-") {
				if fields[idx] == "-C" || fields[idx] == "-c" {
					idx += 2
				} else {
					idx++
				}
			}
			if idx >= len(fields) || !l0GitSubcommands[fields[idx]] {
				return false
			}
			// git branch -D / -d / -m mutates refs
			if fields[idx] == "branch" || fields[idx] == "tag" {
				for _, f := range fields[idx+1:] {
					if strings.HasPrefix(f, "-d") || strings.HasPrefix(f, "-D") || strings.HasPrefix(f, "-m") || strings.HasPrefix(f, "--delete") {
						return false
					}
				}
			}
			continue
		}
		if bin == "find" {
			for _, f := range fields[1:] {
				if f == "-exec" || f == "-execdir" || f == "-delete" || f == "-ok" {
					return false
				}
			}
			continue
		}
		if !l0Commands[bin] {
			return false
		}
	}
	return true
}

func splitShellSegments(cmd string) []string {
	repl := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n")
	raw := repl.Replace(cmd)
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// IsFullBypassPolicy reports whether policy disables approval gating across all risk levels (L0..L3).
func IsFullBypassPolicy(policy string) bool {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "full_bypass", "fullbypass", "full-bypass", "never", "full_access", "yolo", "danger_full_access", "danger-full-access":
		return true
	default:
		return false
	}
}

// ShouldAutoApprove returns whether approval policy permits automatic approval of the given risk level.
// Standard policies (plan, ask, sandbox_auto) NEVER auto-approve L3; only explicit full_bypass aliases do.
func ShouldAutoApprove(policy string, level RiskLevel) bool {
	if IsFullBypassPolicy(policy) {
		return true
	}
	if level == RiskL3 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "sandbox_auto", "sandboxauto", "auto":
		return level == RiskL0 || level == RiskL1
	case "plan", "ask", "":
		return level == RiskL0
	default:
		return level == RiskL0
	}
}

var (
	sensitivePathKeywords = []string{
		".github/workflows/", "dockerfile", "docker-compose", ".env", "secrets",
		"vault", "auth", "crypto", "tls", "sandbox", "security", "migration",
		"install-work.sh", "config.toml", ".codex/", ".git/", "iam", "rbac",
	}
	depManifestNames = map[string]bool{
		"go.mod": true, "package.json": true, "pubspec.yaml": true,
		"requirements.txt": true, "pyproject.toml": true, "cargo.toml": true,
		"gemfile": true, "pom.xml": true, "build.gradle": true, "build.gradle.kts": true,
	}
	goPublicSymRe   = regexp.MustCompile(`^[+-]\s*(?:func\s+(?:\([^)]+\)\s+)?([A-Z][A-Za-z0-9_]*)|type\s+([A-Z][A-Za-z0-9_]*))`)
	jsPublicSymRe   = regexp.MustCompile(`^[+-]\s*export\s+(?:default\s+)?(?:async\s+)?(?:function|class|const|type|interface|enum)\s+([A-Za-z0-9_]+)`)
	dartPublicSymRe = regexp.MustCompile(`^[+-]\s*(?:abstract\s+|sealed\s+|final\s+)?(?:class|enum|mixin|typedef|extension)\s+([A-Z][A-Za-z0-9_]*)`)
	pyPublicSymRe   = regexp.MustCompile(`^[+-](?:def|class)\s+([A-Za-z][A-Za-z0-9_]*)`)
	rsPublicSymRe   = regexp.MustCompile(`^[+-]\s*pub\s+(?:async\s+)?(?:fn|struct|enum|trait|type)\s+([A-Za-z0-9_]+)`)
)

// AnalyzeBlastRadius performs zero-token static inspection of a unified diff and changed files.
func AnalyzeBlastRadius(unifiedDiff string, changedFiles []string, testStatus string) BlastRadius {
	if testStatus == "" {
		testStatus = "not_run"
	}
	br := BlastRadius{
		TouchesSensitivePaths: []string{},
		AddsDependencies:      []string{},
		PublicSymbolsChanged:  []string{},
		TestStatus:            testStatus,
	}

	fileSet := map[string]struct{}{}
	for _, f := range changedFiles {
		if f != "" {
			fileSet[f] = struct{}{}
		}
	}

	var currentFile string
	lines := strings.Split(unifiedDiff, "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "+++ b/") {
			currentFile = strings.TrimPrefix(line, "+++ b/")
			fileSet[currentFile] = struct{}{}
			continue
		}
		if strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "@@") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			br.Additions++
			if isDepManifest(currentFile) {
				if dep := extractAddedDependency(currentFile, line[1:]); dep != "" {
					br.AddsDependencies = append(br.AddsDependencies, dep)
				}
			}
			if sym := extractPublicSymbol(line); sym != "" {
				br.PublicSymbolsChanged = append(br.PublicSymbolsChanged, sym)
			}
		} else if strings.HasPrefix(line, "-") {
			br.Deletions++
			if sym := extractPublicSymbol(line); sym != "" {
				br.PublicSymbolsChanged = append(br.PublicSymbolsChanged, sym)
			}
		}
	}

	for f := range fileSet {
		if isSensitivePath(f) {
			br.TouchesSensitivePaths = append(br.TouchesSensitivePaths, f)
		}
	}

	br.FilesChanged = len(fileSet)
	br.TouchesSensitivePaths = dedupStrings(br.TouchesSensitivePaths)
	br.AddsDependencies = dedupStrings(br.AddsDependencies)
	br.PublicSymbolsChanged = dedupStrings(br.PublicSymbolsChanged)
	br.Summary = fmt.Sprintf("%d files (+%d/-%d), %d sensitive paths, %d deps added, %d public symbols, tests: %s",
		br.FilesChanged, br.Additions, br.Deletions,
		len(br.TouchesSensitivePaths), len(br.AddsDependencies), len(br.PublicSymbolsChanged), br.TestStatus)
	return br
}

func isSensitivePath(p string) bool {
	low := strings.ToLower(filepath.ToSlash(p))
	for _, kw := range sensitivePathKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isDepManifest(p string) bool {
	if p == "" {
		return false
	}
	return depManifestNames[strings.ToLower(filepath.Base(p))]
}

func extractAddedDependency(file, addedLine string) string {
	s := strings.TrimSpace(addedLine)
	if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "//") || s == "(" || s == ")" || s == "{" || s == "}" {
		return ""
	}
	base := strings.ToLower(filepath.Base(file))
	switch base {
	case "go.mod":
		fields := strings.Fields(s)
		if len(fields) >= 2 && strings.Contains(fields[0], ".") && !strings.HasPrefix(fields[0], "module") {
			return fields[0] + "@" + fields[1]
		}
	case "package.json":
		if strings.Contains(s, ":") {
			parts := strings.SplitN(s, ":", 2)
			k := strings.Trim(strings.TrimSpace(parts[0]), `"`)
			v := strings.Trim(strings.TrimRight(strings.TrimSpace(parts[1]), ","), `"`)
			if k != "" && !strings.HasPrefix(k, "script") && k != "version" && k != "name" && v != "" && !strings.HasPrefix(v, "{") {
				return k + "@" + v
			}
		}
	case "pubspec.yaml":
		if strings.Contains(s, ":") && !strings.HasSuffix(s, ":") {
			parts := strings.SplitN(s, ":", 2)
			k := strings.TrimSpace(parts[0])
			v := strings.TrimSpace(parts[1])
			if k != "name" && k != "version" && k != "description" && k != "sdk" && v != "" {
				return k + ":" + v
			}
		}
	default:
		return s
	}
	return ""
}

func extractPublicSymbol(diffLine string) string {
	for _, re := range []*regexp.Regexp{goPublicSymRe, jsPublicSymRe, dartPublicSymRe, pyPublicSymRe, rsPublicSymRe} {
		if m := re.FindStringSubmatch(diffLine); len(m) > 1 {
			for _, g := range m[1:] {
				if g != "" && !strings.HasPrefix(g, "_") {
					return g
				}
			}
		}
	}
	return ""
}

// ProbeSandbox performs a live fail-closed check of available OS isolation primitives and classifies Tier-S/B/C.
func ProbeSandbox(ctx context.Context) ProbeResult {
	res := ProbeResult{
		Tier: TierC,
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	if _, err := os.Stat("/.dockerenv"); err == nil {
		res.Containerized = true
	}

	switch runtime.GOOS {
	case "linux":
		if data, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); err == nil {
			if strings.TrimSpace(string(data)) == "1" {
				res.AppArmorRestrictsUserNS = true
			}
		}
		if data, err := os.ReadFile("/sys/kernel/security/lsm"); err == nil {
			if strings.Contains(string(data), "landlock") {
				res.LandlockSupported = true
			}
		}
		if bwrapPath, err := exec.LookPath("bwrap"); err == nil {
			probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(probeCtx, bwrapPath, "--ro-bind", "/", "/", "--unshare-net", "--", "/bin/true")
			if err := cmd.Run(); err == nil {
				res.BwrapAvailable = true
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("bwrap found at %s but live probe failed (%v)", bwrapPath, err))
				if res.AppArmorRestrictsUserNS {
					res.Warnings = append(res.Warnings, "Ubuntu 24.04 AppArmor restricts unprivileged userns; configure bwrap AppArmor profile or run via Docker")
				}
			}
		}
		switch {
		case res.BwrapAvailable:
			res.Tier = TierS
			res.Details = "bubblewrap (bwrap) live isolation probe passed"
		case res.Containerized:
			res.Tier = TierS
			res.Details = "running inside isolated container environment"
		case res.LandlockSupported:
			res.Tier = TierB
			res.Details = "Landlock LSM available; bwrap unavailable"
		default:
			res.Tier = TierC
			res.Details = "fail-closed fallback: neither bwrap nor container isolation verified"
			res.Warnings = append(res.Warnings, "sandbox isolation degraded to Tier-C; high-risk commands strictly require manual approval")
		}

	case "darwin":
		if sbPath, err := exec.LookPath("sandbox-exec"); err == nil {
			probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(probeCtx, sbPath, "-p", "(version 1)(allow default)", "/usr/bin/true")
			if err := cmd.Run(); err == nil {
				res.SeatbeltAvailable = true
			}
		}
		if res.SeatbeltAvailable {
			res.Tier = TierS
			res.Details = "macOS Seatbelt (sandbox-exec) live probe passed"
		} else {
			res.Tier = TierB
			res.Details = "macOS user-level isolation (sandbox-exec probe unavailable)"
		}

	default:
		res.Tier = TierC
		res.Details = "unsupported OS sandbox; fail-closed Tier-C"
	}

	return res
}

// LoopBreaker detects repeated identical failures within a sliding window (default >=4 in 60s).
type LoopBreaker struct {
	mu        sync.Mutex
	window    time.Duration
	threshold int
	now       func() time.Time
	events    map[string][]time.Time // key: sessionID + "\x00" + signature
}

// NewLoopBreaker creates a spin-loop circuit breaker (default threshold=4, window=60s).
func NewLoopBreaker(threshold int, window time.Duration) *LoopBreaker {
	if threshold <= 0 {
		threshold = 4
	}
	if window <= 0 {
		window = 60 * time.Second
	}
	return &LoopBreaker{
		window:    window,
		threshold: threshold,
		now:       time.Now,
		events:    make(map[string][]time.Time),
	}
}

// SetClock overrides the clock (intended for tests).
func (lb *LoopBreaker) SetClock(fn func() time.Time) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	lb.now = fn
}

// RecordFailure records a failed command/tool attempt and returns (tripped, countInWindow).
func (lb *LoopBreaker) RecordFailure(sessionID, signature string) (bool, int) {
	lb.mu.Lock()
	defer lb.mu.Unlock()

	now := lb.now()
	cutoff := now.Add(-lb.window)
	key := sessionID + "\x00" + strings.TrimSpace(signature)

	prev := lb.events[key]
	kept := prev[:0]
	for _, ts := range prev {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	lb.events[key] = kept

	return len(kept) >= lb.threshold, len(kept)
}

// ResetSession clears failure counters for a session.
func (lb *LoopBreaker) ResetSession(sessionID string) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	prefix := sessionID + "\x00"
	for k := range lb.events {
		if strings.HasPrefix(k, prefix) {
			delete(lb.events, k)
		}
	}
}

// KillCallbacks wires the three-level Kill Switch into Vault tokens, engine workers, and node state.
type KillCallbacks struct {
	RevokeSessionToken func(sessionID string)
	RevokeAllTokens    func()
	InterruptSession   func(ctx context.Context, sessionID string) error
	HardKillSession    func(ctx context.Context, sessionID string) error
	HardKillAll        func(ctx context.Context) error
	OnPanic            func(ctx context.Context) error
}

// KillSwitch executes soft, hard, and panic termination procedures.
type KillSwitch struct {
	cb KillCallbacks
}

func NewKillSwitch(cb KillCallbacks) *KillSwitch {
	return &KillSwitch{cb: cb}
}

// Trigger executes the requested kill level for a session (or node-wide for KillPanic).
func (ks *KillSwitch) Trigger(ctx context.Context, level KillLevel, sessionID string) error {
	switch level {
	case KillSoft:
		if ks.cb.RevokeSessionToken != nil && sessionID != "" {
			ks.cb.RevokeSessionToken(sessionID)
		}
		if ks.cb.InterruptSession != nil && sessionID != "" {
			return ks.cb.InterruptSession(ctx, sessionID)
		}
		return nil

	case KillHard:
		if ks.cb.RevokeSessionToken != nil && sessionID != "" {
			ks.cb.RevokeSessionToken(sessionID)
		}
		if ks.cb.HardKillSession != nil && sessionID != "" {
			return ks.cb.HardKillSession(ctx, sessionID)
		}
		return nil

	case KillPanic:
		if ks.cb.RevokeAllTokens != nil {
			ks.cb.RevokeAllTokens()
		}
		var firstErr error
		if ks.cb.HardKillAll != nil {
			firstErr = ks.cb.HardKillAll(ctx)
		}
		if ks.cb.OnPanic != nil {
			if err := ks.cb.OnPanic(ctx); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr

	default:
		return fmt.Errorf("unknown kill level: %q", level)
	}
}

func dedupStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
