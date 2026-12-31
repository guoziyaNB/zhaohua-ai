package httpapi

import (
	"testing"

	"github.com/mizaawa/mewhub/server/internal/engine"
	"github.com/mizaawa/mewhub/server/internal/protocol"
)

func TestEffortAndTierOrthogonality(t *testing.T) {
	if !isStandardEffortLevel("persistent") {
		t.Fatalf("expected persistent to be a standard effort level")
	}

	env := newQueueTestEnv(
		t,
		&wave2Adapter{id: engine.EngineClaudeCode},
		&wave2Adapter{id: engine.EngineOpenCode},
		&wave2Adapter{id: engine.EngineCodexAppServer},
	)
	defer env.cleanup()

	// Orthogonal engines: claude-code & opencode preserve execution_tier=ultra when effort changes.
	for _, eng := range []string{engine.EngineClaudeCode, engine.EngineOpenCode} {
		sess, err := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", eng, "", "ask", "high", "ultra", false)
		if err != nil {
			t.Fatalf("%s create: %v", eng, err)
		}
		if sess.ReasoningEffort != "high" || sess.ExecutionTier != "ultra" {
			t.Fatalf("%s create got %q/%q, want high/ultra", eng, sess.ReasoningEffort, sess.ExecutionTier)
		}

		eff := "persistent"
		upd, err := env.srv.updateSessionFields(sess.SessionID, protocol.SessionUpdate{ReasoningEffort: &eff})
		if err != nil {
			t.Fatalf("%s patch persistent: %v", eng, err)
		}
		if upd.ReasoningEffort != "persistent" || upd.ExecutionTier != "ultra" {
			t.Fatalf("%s patch persistent got %q/%q, want persistent/ultra", eng, upd.ReasoningEffort, upd.ExecutionTier)
		}

		effLow := "low"
		upd2, err := env.srv.updateSessionFields(sess.SessionID, protocol.SessionUpdate{ReasoningEffort: &effLow})
		if err != nil {
			t.Fatalf("%s patch low: %v", eng, err)
		}
		if upd2.ReasoningEffort != "low" || upd2.ExecutionTier != "ultra" {
			t.Fatalf("%s patch low wiped ultra tier: got %q/%q", eng, upd2.ReasoningEffort, upd2.ExecutionTier)
		}

		// Legacy effort="ultra" promotes tier=ultra and normalizes effort=high.
		legacyTier := "standard"
		legacyEff := "ultra"
		upd3, err := env.srv.updateSessionFields(sess.SessionID, protocol.SessionUpdate{
			ReasoningEffort: &legacyEff,
			ExecutionTier:   &legacyTier,
		})
		if err != nil {
			t.Fatalf("%s patch legacy ultra: %v", eng, err)
		}
		if upd3.ReasoningEffort != "high" || upd3.ExecutionTier != "ultra" {
			t.Fatalf("%s patch legacy ultra got %q/%q, want high/ultra", eng, upd3.ReasoningEffort, upd3.ExecutionTier)
		}

		if _, err := env.srv.startTurnReserved(t.Context(), "", sess.SessionID, "run check", nil, "", "persistent", "", "", ""); err != nil {
			t.Fatalf("%s startTurnReserved persistent: %v", eng, err)
		}
		afterTurn, err := env.store.GetSession(sess.SessionID)
		if err != nil {
			t.Fatalf("%s GetSession: %v", eng, err)
		}
		if afterTurn.ReasoningEffort != "persistent" || afterTurn.ExecutionTier != "ultra" {
			t.Fatalf("%s turn persistent got %q/%q, want persistent/ultra", eng, afterTurn.ReasoningEffort, afterTurn.ExecutionTier)
		}
	}

	// Coupled engine: Codex exits ultra when patched to standard effort ("persistent") without explicit ultra tier.
	codexSess, err := env.srv.createSessionWithOpts(NoProjectWorkspaceID, "", engine.EngineCodexAppServer, "", "ask", "ultra", "ultra", false)
	if err != nil {
		t.Fatalf("codex create: %v", err)
	}
	effPersist := "persistent"
	codexUpd, err := env.srv.updateSessionFields(codexSess.SessionID, protocol.SessionUpdate{ReasoningEffort: &effPersist})
	if err != nil {
		t.Fatalf("codex patch persistent: %v", err)
	}
	if codexUpd.ReasoningEffort != "persistent" || codexUpd.ExecutionTier != "standard" {
		t.Fatalf("codex patch persistent got %q/%q, want persistent/standard", codexUpd.ReasoningEffort, codexUpd.ExecutionTier)
	}
}
