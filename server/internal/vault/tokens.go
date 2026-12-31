package vault

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	tokenPrefix        = "mht_v1."
	defaultTokenTTL    = 2 * time.Hour
	tokenRandomByteLen = 24
)

// ErrBudgetExceeded is returned when a session exceeds its configured token,
// turn USD, or daily USD ceiling.
var ErrBudgetExceeded = errors.New("vault: mewhub budget exceeded")

type sessionUsageState struct {
	inputTokens  int64
	cachedTokens int64
	outputTokens int64
	turnUSD      float64
	extraTurnUSD float64
	loopFailures int
	updatedAt    int64
}

// TokenManager mints, validates, and revokes short-lived session capability
// pseudo-tokens (mht_v1.<sid>.<hex>) and enforces per-turn / daily budgets.
type TokenManager struct {
	mu            sync.RWMutex
	tokens        map[string]TokenScope
	sessionTokens map[string]map[string]struct{}
	sessionPolicy map[string]BudgetPolicy
	usage         map[string]*sessionUsageState

	dailyDay string
	dailyUSD float64
}

// NewTokenManager constructs an empty TokenManager.
func NewTokenManager() *TokenManager {
	return &TokenManager{
		tokens:        make(map[string]TokenScope),
		sessionTokens: make(map[string]map[string]struct{}),
		sessionPolicy: make(map[string]BudgetPolicy),
		usage:         make(map[string]*sessionUsageState),
		dailyDay:      time.Now().UTC().Format("2006-01-02"),
	}
}

// Mint issues a new capability pseudo-token formatted as mht_v1.<sid>.<hex>.
func (tm *TokenManager) Mint(scope TokenScope) (string, error) {
	sid := strings.TrimSpace(scope.SessionID)
	if sid == "" {
		return "", errors.New("vault: token scope requires non-empty session_id")
	}
	if strings.ContainsAny(sid, ". \t\r\n") {
		return "", errors.New("vault: session_id cannot contain dots or whitespace")
	}

	if scope.ExpiresAt.IsZero() {
		scope.ExpiresAt = time.Now().Add(defaultTokenTTL)
	}
	cloned := cloneTokenScope(scope)
	cloned.SessionID = sid

	randBytes := make([]byte, tokenRandomByteLen)
	if _, err := rand.Read(randBytes); err != nil {
		return "", fmt.Errorf("vault: generate token entropy: %w", err)
	}
	tok := tokenPrefix + sid + "." + hex.EncodeToString(randBytes)

	tm.mu.Lock()
	defer tm.mu.Unlock()

	tm.tokens[tok] = cloned
	if tm.sessionTokens[sid] == nil {
		tm.sessionTokens[sid] = make(map[string]struct{})
	}
	tm.sessionTokens[sid][tok] = struct{}{}
	tm.sessionPolicy[sid] = cloned.Budget
	if tm.usage[sid] == nil {
		tm.usage[sid] = &sessionUsageState{}
	}
	return tok, nil
}

// Validate checks whether token is active and unexpired, returning a defensive
// copy of its TokenScope.
func (tm *TokenManager) Validate(token string) (TokenScope, bool) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, tokenPrefix) {
		return TokenScope{}, false
	}

	tm.mu.RLock()
	scope, ok := tm.tokens[token]
	tm.mu.RUnlock()
	if !ok {
		return TokenScope{}, false
	}
	if time.Now().After(scope.ExpiresAt) {
		tm.mu.Lock()
		delete(tm.tokens, token)
		if set := tm.sessionTokens[scope.SessionID]; set != nil {
			delete(set, token)
		}
		tm.mu.Unlock()
		return TokenScope{}, false
	}
	return cloneTokenScope(scope), true
}

// RevokeSession immediately invalidates all tokens minted for sessionID and
// prunes its per-session budget policy and usage state.
func (tm *TokenManager) RevokeSession(sessionID string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if set := tm.sessionTokens[sessionID]; set != nil {
		for tok := range set {
			delete(tm.tokens, tok)
		}
		delete(tm.sessionTokens, sessionID)
	}
	delete(tm.sessionPolicy, sessionID)
	delete(tm.usage, sessionID)
}

// RevokeAll immediately invalidates every active pseudo-token (panic kill switch).
func (tm *TokenManager) RevokeAll() {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.tokens = make(map[string]TokenScope)
	tm.sessionTokens = make(map[string]map[string]struct{})
}

// CheckBudget performs a pre-flight budget check for sessionID and returns
// ErrBudgetExceeded if the session has already reached or exceeded any limit.
func (tm *TokenManager) CheckBudget(sessionID string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.rolloverDailyLocked(time.Now().UTC())
	return tm.checkBudgetLocked(sessionID)
}

// RecordUsage records token and cost metrics for sessionID and returns
// ErrBudgetExceeded if recording this usage breaches the session's budget.
func (tm *TokenManager) RecordUsage(sessionID string, inputTokens, cachedTokens, outputTokens int64, estUSD float64) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	now := time.Now().UTC()
	tm.rolloverDailyLocked(now)

	st := tm.usage[sessionID]
	if st == nil {
		st = &sessionUsageState{}
		tm.usage[sessionID] = st
	}
	if inputTokens > 0 {
		st.inputTokens += inputTokens
	}
	if cachedTokens > 0 {
		st.cachedTokens += cachedTokens
	}
	if outputTokens > 0 {
		st.outputTokens += outputTokens
	}
	if estUSD > 0 {
		st.turnUSD += estUSD
		tm.dailyUSD += estUSD
	}
	st.updatedAt = now.UnixMilli()

	return tm.checkBudgetLocked(sessionID)
}

// TopUpTurnUSD raises the per-turn USD allowance for sessionID by deltaUSD.
func (tm *TokenManager) TopUpTurnUSD(sessionID string, deltaUSD float64) {
	if deltaUSD <= 0 {
		return
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	st := tm.usage[sessionID]
	if st == nil {
		st = &sessionUsageState{}
		tm.usage[sessionID] = st
	}
	st.extraTurnUSD += deltaUSD
	st.updatedAt = time.Now().UTC().UnixMilli()
}

// ResetTurnUsage clears the per-turn token and USD counters for a new turn
// while keeping the daily node USD total intact.
func (tm *TokenManager) ResetTurnUsage(sessionID string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if st := tm.usage[sessionID]; st != nil {
		st.inputTokens = 0
		st.cachedTokens = 0
		st.outputTokens = 0
		st.turnUSD = 0
		st.extraTurnUSD = 0
		st.loopFailures = 0
		st.updatedAt = time.Now().UTC().UnixMilli()
	}
}

// UsageOf returns a point-in-time snapshot of usage metrics for sessionID.
func (tm *TokenManager) UsageOf(sessionID string) UsageSnapshot {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	tm.rolloverDailyLocked(time.Now().UTC())
	snap := UsageSnapshot{
		SessionID: sessionID,
		DailyUSD:  tm.dailyUSD,
	}
	if st := tm.usage[sessionID]; st != nil {
		snap.InputTokens = st.inputTokens
		snap.CachedTokens = st.cachedTokens
		snap.OutputTokens = st.outputTokens
		snap.TotalTokens = st.inputTokens + st.outputTokens
		snap.TurnUSD = st.turnUSD
		snap.ExtraTurnUSD = st.extraTurnUSD
		snap.LoopFailures = st.loopFailures
		snap.UpdatedAt = st.updatedAt
	}
	return snap
}

func (tm *TokenManager) rolloverDailyLocked(now time.Time) {
	day := now.Format("2006-01-02")
	if day != tm.dailyDay {
		tm.dailyDay = day
		tm.dailyUSD = 0
	}
}

func (tm *TokenManager) checkBudgetLocked(sessionID string) error {
	pol, hasPol := tm.sessionPolicy[sessionID]
	if !hasPol {
		return nil
	}
	st := tm.usage[sessionID]
	if st == nil {
		return nil
	}

	totalTokens := st.inputTokens + st.outputTokens
	if pol.MaxTurnTokens > 0 && totalTokens > pol.MaxTurnTokens {
		return fmt.Errorf("%w: turn tokens %d exceeds limit %d", ErrBudgetExceeded, totalTokens, pol.MaxTurnTokens)
	}
	turnLimit := pol.MaxTurnUSD + st.extraTurnUSD
	if pol.MaxTurnUSD > 0 && st.turnUSD > turnLimit {
		return fmt.Errorf("%w: turn cost $%.4f exceeds limit $%.4f", ErrBudgetExceeded, st.turnUSD, turnLimit)
	}
	if pol.MaxDailyUSD > 0 && tm.dailyUSD > pol.MaxDailyUSD {
		return fmt.Errorf("%w: daily cost $%.4f exceeds limit $%.4f", ErrBudgetExceeded, tm.dailyUSD, pol.MaxDailyUSD)
	}
	return nil
}

func cloneTokenScope(s TokenScope) TokenScope {
	out := s
	if s.AllowedProviders != nil {
		out.AllowedProviders = append([]string(nil), s.AllowedProviders...)
	}
	return out
}
