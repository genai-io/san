package setting

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFastSlotAndVoiceSettings(t *testing.T) {
	t.Run("fast slot resolves and merges cleanly", func(t *testing.T) {
		base := NewData()
		base.Models = map[ModelSlot]ModelConfig{
			SlotFast: {Model: "anthropic/claude-haiku-4-5", Effort: "low"},
		}
		if got := base.ResolveModelConfig(SlotFast); got.Model != "anthropic/claude-haiku-4-5" || got.Effort != "low" {
			t.Fatalf("SlotFast = %+v, want haiku low", got)
		}

		ov := NewData()
		ov.Models = map[ModelSlot]ModelConfig{
			SlotFast: {Model: "google/gemini-2.5-flash", Effort: "minimal"},
		}
		merged := mergeSettings(base, ov)
		if got := merged.ResolveModelConfig(SlotFast); got.Model != "google/gemini-2.5-flash" || got.Effort != "minimal" {
			t.Fatalf("merged SlotFast = %+v, want flash minimal", got)
		}
	})

	t.Run("voice enabled and speak clone and merge", func(t *testing.T) {
		if New(NewData()).VoiceEnabled() {
			t.Fatal("Settings.VoiceEnabled() should default to false")
		}
		if New(NewData()).VoiceSpeak() {
			t.Fatal("Settings.VoiceSpeak() should default to false")
		}
		on := true
		speakOn := true
		base := NewData()
		base.Voice.Enabled = &on
		base.Voice.Speak = &speakOn
		cloned := base.Clone()
		*base.Voice.Enabled = false
		*base.Voice.Speak = false
		if !cloned.Voice.IsEnabled() || !cloned.Voice.SpeakEnabled() {
			t.Fatal("Clone shared Voice pointer")
		}
		if !New(cloned).VoiceEnabled() || !New(cloned).VoiceSpeak() {
			t.Fatal("Settings.VoiceEnabled()/VoiceSpeak() should be true")
		}

		off := false
		speakOff := false
		ov := NewData()
		ov.Voice.Enabled = &off
		ov.Voice.Speak = &speakOff
		merged := mergeSettings(cloned, ov)
		if merged.Voice.IsEnabled() || merged.Voice.SpeakEnabled() {
			t.Fatal("overlay false should override base true")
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
