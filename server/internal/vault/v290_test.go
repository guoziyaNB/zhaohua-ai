package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestModelsFingerprintAndNormalization(t *testing.T) {
	models := []ModelEntry{
		{ID: "  "},
		{
			ID:              "gpt-5.3-codex",
			DisplayName:     "GPT 5.3 Codex",
			ContextLength:   200000,
			Reasoning:       true,
			Vision:          true,
			Tools:           true,
			ReasoningLevels: []string{"persistent", "Max", "low", "low", "invalid"},
		},
		{
			ID:            "claude-sonnet-4",
			DisplayName:   "",
			ContextLength: 0,
			Reasoning:     true,
			Vision:        false,
			Tools:         true,
			// Non-GPT model must strip "persistent".
			ReasoningLevels: []string{"persistent"},
		},
		{
			// Duplicate ID must keep first entry.
			ID:            "gpt-5.3-codex",
			DisplayName:   "DUPLICATE IGNORED",
			ContextLength: 999,
		},
		{
			ID:              "custom-model",
			DisplayName:     "Custom GPT Wrapper",
			ContextLength:   64000,
			ReasoningLevels: []string{"high", "persistent"},
		},
	}

	got := ModelsFingerprint(models)
	canonical := strings.Join([]string{
		"mewhub-models-fp-v1",
		"claude-sonnet-4\tclaude-sonnet-4\t128000\t1\t0\t1\thigh,low,medium,xhigh",
		"custom-model\tCustom GPT Wrapper\t64000\t0\t0\t0\thigh,persistent",
		"gpt-5.3-codex\tGPT 5.3 Codex\t200000\t1\t1\t1\tlow,max,persistent",
	}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	want := hex.EncodeToString(sum[:])[:16]
	if got != want {
		t.Fatalf("ModelsFingerprint = %q, want %q (canonical=%q)", got, want, canonical)
	}
	if empty := ModelsFingerprint([]ModelEntry{{ID: "  "}}); empty != "" {
		t.Fatalf("expected empty fingerprint for blank-only models, got %q", empty)
	}
}

func TestVaultModelCapabilitiesCloneMergeAndSameDeviceResync(t *testing.T) {
	store, err := NewStore("", ModeRAMOnly)
	if err != nil {
		t.Fatal(err)
	}

	// Verify cloneModel deep-copies ReasoningLevels.
	orig := ModelEntry{ID: "gpt-5", ReasoningLevels: []string{"low", "high"}}
	cloned := cloneModel(orig)
	cloned.ReasoningLevels[0] = "max"
	if orig.ReasoningLevels[0] != "low" {
		t.Fatalf("cloneModel aliased ReasoningLevels: orig=%v", orig.ReasoningLevels)
	}

	// Initial sync from dev-a.
	p1 := ProviderEntry{
		ID:      "p_main",
		Kind:    "openai_responses",
		Name:    "Main",
		BaseURL: "https://example.com/v1",
		Keys:    []string{"sk-secret-key-123456"},
		Models: []ModelEntry{
			{
				ID:              "gpt-5",
				DisplayName:     "GPT-5",
				ContextLength:   200000,
				Reasoning:       true,
				Vision:          true,
				Tools:           true,
				ReasoningLevels: []string{"low", "medium", "high", "persistent"},
				Headers:         map[string]string{"X-Secret": "supersecret"},
			},
			{
				ID:          "old-model",
				DisplayName: "Old Model",
				Tools:       true,
			},
		},
	}
	raw1, _ := json.Marshal(p1)
	if _, _, err := store.ApplySnapshotWithReport([]SyncEntity{
		{EntityID: "provider:p_main", Kind: "provider", HLC: "1:1:dev-a", WriterDevice: "dev-a", Payload: raw1},
	}, "dev-a"); err != nil {
		t.Fatalf("ApplySnapshotWithReport: %v", err)
	}
	inv1 := store.ProviderInventory()
	if len(inv1) != 1 || inv1[0].ModelsFingerprint == "" || len(inv1[0].ModelEntries) != 2 {
		t.Fatalf("unexpected initial inventory: %+v", inv1)
	}
	invJSON, _ := json.Marshal(inv1)
	if strings.Contains(string(invJSON), "supersecret") || strings.Contains(string(invJSON), "sk-secret-key-123456") {
		t.Fatalf("ProviderInventory leaked secret: %s", string(invJSON))
	}

	// Same device replaces snapshot: removes old-model, adds new-model, edits ReasoningLevels -> no conflict!
	p2 := p1
	p2.Models = []ModelEntry{
		{
			ID:              "gpt-5",
			DisplayName:     "GPT-5",
			ContextLength:   200000,
			Reasoning:       true,
			Vision:          true,
			Tools:           true,
			ReasoningLevels: []string{"high", "max"},
		},
		{
			ID:              "claude-4",
			DisplayName:     "Claude 4",
			ContextLength:   200000,
			Reasoning:       true,
			Tools:           true,
			ReasoningLevels: []string{"low", "high", "max"},
		},
	}
	raw2, _ := json.Marshal(p2)
	if _, conflicts, _, err := store.ApplyDeltaWithReport([]SyncEntity{
		{EntityID: "provider:p_main", Kind: "provider", HLC: "2:1:dev-a", WriterDevice: "dev-a", Payload: raw2},
	}, "dev-a"); err != nil || len(conflicts) != 0 {
		t.Fatalf("same-device delta failed: conflicts=%+v err=%v", conflicts, err)
	}
	inv2 := store.ProviderInventory()
	if len(inv2) != 1 || !slices.Equal(inv2[0].Models, []string{"gpt-5", "claude-4"}) {
		t.Fatalf("expected removed old-model and added claude-4, got %+v", inv2)
	}
	if inv2[0].ModelsFingerprint == inv1[0].ModelsFingerprint {
		t.Fatalf("expected ModelsFingerprint to change after same-device edit")
	}
	if got := inv2[0].ModelEntries[0].ReasoningLevels; !slices.Equal(got, []string{"high", "max"}) {
		t.Fatalf("expected updated reasoning levels [high max], got %v", got)
	}

	// Cross-device merge propagates Reasoning, Vision, Tools, and ReasoningLevels.
	dst := ProviderEntry{
		ID:     "p_main",
		Models: []ModelEntry{{ID: "gpt-5", ReasoningLevels: []string{"low", "high"}}},
	}
	src := ProviderEntry{
		ID: "p_main",
		Models: []ModelEntry{{
			ID:              "gpt-5",
			DisplayName:     "GPT-5",
			ContextLength:   200000,
			Reasoning:       true,
			Vision:          true,
			Tools:           true,
			ReasoningLevels: []string{"high", "max", "persistent"},
		}},
	}
	mergeProviderEntries(&dst, src)
	gm := dst.Models[0]
	if !gm.Reasoning || !gm.Vision || !gm.Tools || gm.DisplayName != "GPT-5" || gm.ContextLength != 200000 {
		t.Fatalf("mergeProviderEntries did not propagate fields: %+v", gm)
	}
	if want := []string{"high", "low", "max", "persistent"}; !slices.Equal(gm.ReasoningLevels, want) {
		t.Fatalf("merged ReasoningLevels = %v, want %v", gm.ReasoningLevels, want)
	}
}
