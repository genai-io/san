package setting

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlinkSlotLegacyRouterAliasAndMerge(t *testing.T) {
	t.Run("router falls back to blink and vice versa", func(t *testing.T) {
		d1 := NewData()
		d1.Models = map[ModelSlot]ModelConfig{
			SlotRouter: {Model: "anthropic/claude-haiku-4-5", Effort: "low"},
		}
		if got := d1.ResolveModelConfig(SlotBlink); got.Model != "anthropic/claude-haiku-4-5" || got.Effort != "low" {
			t.Fatalf("SlotBlink = %+v, want haiku low", got)
		}

		d2 := NewData()
		d2.Models = map[ModelSlot]ModelConfig{
			SlotBlink: {Model: "google/gemini-2.5-flash", Effort: "minimal"},
		}
		if got := d2.ResolveModelConfig(SlotRouter); got.Model != "google/gemini-2.5-flash" || got.Effort != "minimal" {
			t.Fatalf("SlotRouter = %+v, want flash minimal", got)
		}
	})

	t.Run("overlay blink supersedes base router", func(t *testing.T) {
		base := NewData()
		base.Models = map[ModelSlot]ModelConfig{
			SlotRouter: {Model: "anthropic/claude-haiku-4-5"},
		}
		ov := NewData()
		ov.Models = map[ModelSlot]ModelConfig{
			SlotBlink: {Model: "google/gemini-2.5-flash"},
		}
		merged := mergeSettings(base, ov)
		if got := merged.ResolveModelConfig(SlotBlink).Model; got != "google/gemini-2.5-flash" {
			t.Fatalf("merged SlotBlink = %q, want flash", got)
		}
		if got := merged.ResolveModelConfig(SlotRouter).Model; got != "google/gemini-2.5-flash" {
			t.Fatalf("merged SlotRouter = %q, want flash", got)
		}
	})

	t.Run("blink enabled clone and merge", func(t *testing.T) {
		tr, fl := true, false
		base := NewData()
		base.Blink.Enabled = &tr
		ov := NewData()
		ov.Blink.Enabled = &fl

		cloned := base.Clone()
		*base.Blink.Enabled = false
		if !cloned.Blink.IsEnabled() {
			t.Fatal("Clone shared Blink.Enabled pointer")
		}

		merged := mergeSettings(cloned, ov)
		if merged.Blink.IsEnabled() {
			t.Fatal("overlay false should override base true")
		}
		if New(cloned).BlinkEnabled() != true {
			t.Fatal("Settings.BlinkEnabled() should be true")
		}
	})

	t.Run("desk slot stays independent of main slot", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := UpdateModelSlotAt(SlotMain, ModelConfig{Model: "anthropic/claude-opus-5"}, ScopeUser); err != nil {
			t.Fatalf("save main: %v", err)
		}
		if err := UpdateModelSlotAt(SlotDesk, ModelConfig{Model: "anthropic/claude-haiku-4-5", Effort: "low"}, ScopeUser); err != nil {
			t.Fatalf("save desk: %v", err)
		}
		if got := UserModelSlot(SlotMain); got.Model != "anthropic/claude-opus-5" {
			t.Fatalf("SlotMain = %+v, want opus", got)
		}
		if got := UserModelSlot(SlotDesk); got.Model != "anthropic/claude-haiku-4-5" || got.Effort != "low" {
			t.Fatalf("SlotDesk = %+v, want haiku low", got)
		}
	})

	t.Run("branch summary inherits compaction by default", func(t *testing.T) {
		d := NewData()
		d.Models = map[ModelSlot]ModelConfig{
			SlotCompaction: {Model: "anthropic/claude-haiku-4-5", Effort: "low"},
		}
		if got := d.ResolveModelConfig(SlotBranchSummary); got.Model != "anthropic/claude-haiku-4-5" || got.Effort != "low" {
			t.Fatalf("SlotBranchSummary = %+v, want inherited compaction model", got)
		}
		d.Models[SlotBranchSummary] = ModelConfig{Model: "google/gemini-2.5-flash"}
		if got := d.ResolveModelConfig(SlotBranchSummary); got.Model != "google/gemini-2.5-flash" {
			t.Fatalf("explicit SlotBranchSummary = %+v, want flash", got)
		}
	})

	t.Run("user model slot ignores project settings", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := UpdateModelSlotAt(SlotDesk, ModelConfig{Model: "anthropic/claude-haiku-4-5"}, ScopeUser); err != nil {
			t.Fatalf("save user desk: %v", err)
		}
		projDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(projDir, ".san"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(projDir, ".san", "settings.json"), []byte(`{"models":{"desk":{"model":"openai/gpt-5"}}}`), 0o644); err != nil {
			t.Fatalf("write project settings: %v", err)
		}
		t.Chdir(projDir)
		if got := UserModelSlot(SlotDesk); got.Model != "anthropic/claude-haiku-4-5" {
			t.Fatalf("UserModelSlot(SlotDesk) = %+v, want user haiku", got)
		}
	})

	t.Run("overlay with both blink and router deterministically prefers blink", func(t *testing.T) {
		for i := 0; i < 20; i++ {
			base := NewData()
			ov := NewData()
			ov.Models = map[ModelSlot]ModelConfig{
				SlotRouter: {Model: "anthropic/claude-haiku-4-5"},
				SlotBlink:  {Model: "google/gemini-2.5-flash"},
			}
			merged := mergeSettings(base, ov)
			if got := merged.ResolveModelConfig(SlotBlink).Model; got != "google/gemini-2.5-flash" {
				t.Fatalf("iter %d: merged SlotBlink = %q, want flash", i, got)
			}
		}
	})

	t.Run("updating legacy router slot canonicalizes to blink on disk", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		if err := UpdateModelSlotAt(SlotRouter, ModelConfig{Model: "google/gemini-2.5-flash", Effort: "low"}, ScopeUser); err != nil {
			t.Fatalf("UpdateModelSlotAt SlotRouter: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(home, ".san", "settings.json"))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		text := string(raw)
		if !strings.Contains(text, `"blink"`) || strings.Contains(text, `"router"`) {
			t.Fatalf("expected canonical models.blink without legacy models.router, got:\n%s", text)
		}
	})
}
