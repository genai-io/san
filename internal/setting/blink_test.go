package setting

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBlinkSlotAndSettings(t *testing.T) {
	t.Run("blink slot resolves and merges cleanly", func(t *testing.T) {
		base := NewData()
		base.Models = map[ModelSlot]ModelConfig{
			SlotBlink: {Model: "anthropic/claude-haiku-4-5", Effort: "low"},
		}
		if got := base.ResolveModelConfig(SlotBlink); got.Model != "anthropic/claude-haiku-4-5" || got.Effort != "low" {
			t.Fatalf("SlotBlink = %+v, want haiku low", got)
		}

		ov := NewData()
		ov.Models = map[ModelSlot]ModelConfig{
			SlotBlink: {Model: "google/gemini-2.5-flash", Effort: "minimal"},
		}
		merged := mergeSettings(base, ov)
		if got := merged.ResolveModelConfig(SlotBlink); got.Model != "google/gemini-2.5-flash" || got.Effort != "minimal" {
			t.Fatalf("merged SlotBlink = %+v, want flash minimal", got)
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
		if New(NewData()).BlinkSpeak() {
			t.Fatal("Settings.BlinkSpeak() should default to false")
		}
		speakOn := true
		ov.Blink.Speak = &speakOn
		if !mergeSettings(cloned, ov).Blink.SpeakEnabled() {
			t.Fatal("overlay speak=true should override default false")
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
}
