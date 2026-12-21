package setting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestModelConfigJSONAndYAML(t *testing.T) {
	raw := `{
		"models": {
			"main": "google:vertex/claude-sonnet-4-6",
			"autopilot": {"model": "openai:api_key/gpt-5-mini", "effort": "low", "strict": true},
			"compaction": {"model": "ollama/qwen3:32b", "thinkingEffort": "none"},
			"reflect.memory": "inherit"
		}
	}`
	var d Data
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if got := d.Models[SlotMain]; got != (ModelConfig{Model: "google:vertex/claude-sonnet-4-6"}) {
		t.Fatalf("main = %+v", got)
	}
	if got := d.Models[SlotAutopilot]; got != (ModelConfig{Model: "openai:api_key/gpt-5-mini", Effort: "low", Strict: true}) {
		t.Fatalf("autopilot = %+v", got)
	}
	if got := d.Models[SlotCompaction]; got != (ModelConfig{Model: "ollama/qwen3:32b", Effort: "none"}) {
		t.Fatalf("compaction = %+v", got)
	}
	if !d.Models[SlotReflectMemory].IsInherit() {
		t.Fatalf("reflect.memory should be inherit: %+v", d.Models[SlotReflectMemory])
	}

	// Compact string marshaling when Effort == "" && !Strict.
	b, err := json.Marshal(d.Models[SlotMain])
	if err != nil || string(b) != `"google:vertex/claude-sonnet-4-6"` {
		t.Fatalf("MarshalJSON string form = %s, err=%v", string(b), err)
	}

	// YAML round-trip for string and object forms.
	var y struct {
		A ModelConfig `yaml:"a"`
		B ModelConfig `yaml:"b"`
	}
	if err := yaml.Unmarshal([]byte("a: google:vertex/gemini-2.5-pro\nb:\n  model: openai:api_key/gpt-5-mini\n  effort: high\n  strict: true\n"), &y); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if y.A != (ModelConfig{Model: "google:vertex/gemini-2.5-pro"}) {
		t.Fatalf("yaml A = %+v", y.A)
	}
	if y.B != (ModelConfig{Model: "openai:api_key/gpt-5-mini", Effort: "high", Strict: true}) {
		t.Fatalf("yaml B = %+v", y.B)
	}
}

func TestResolveModelConfigInheritanceAndLegacyCompat(t *testing.T) {
	base := &Data{
		Model:         "legacy-main",
		SubagentModel: "deepseek/deepseek-v4",
		AutoPilot:     AutoPilotSettings{Model: "anthropic/claude-haiku-4-5", ThinkingEffort: "low"},
		Models: map[ModelSlot]ModelConfig{
			SlotReflect:       {Model: "ollama/qwen3:32b", Strict: true},
			SlotReflectMemory: {Model: "inherit"},
			SlotReflectSkill:  {Effort: "high"},
		},
	}

	if got := base.ResolveModelConfig(SlotMain); got.Model != "legacy-main" {
		t.Fatalf("SlotMain = %+v, want legacy-main", got)
	}
	if got := base.ResolveModelConfig(SlotSubagent); got.Model != "deepseek/deepseek-v4" {
		t.Fatalf("SlotSubagent = %+v, want legacy subagentModel", got)
	}
	if got := base.ResolveModelConfig(SlotAutopilotJudge); got != (ModelConfig{Model: "anthropic/claude-haiku-4-5", Effort: "low"}) {
		t.Fatalf("SlotAutopilotJudge = %+v, want inherited legacy autoPilot", got)
	}
	if got := base.ResolveModelConfig(SlotReflectRecall); got != (ModelConfig{Model: "ollama/qwen3:32b", Strict: true}) {
		t.Fatalf("SlotReflectRecall = %+v, want inherited reflect", got)
	}
	if got := base.ResolveModelConfig(SlotReflectMemory); !got.IsInherit() {
		t.Fatalf("SlotReflectMemory = %+v, want explicit inherit reset", got)
	}
	if got := base.ResolveModelConfig(SlotReflectSkill); got != (ModelConfig{Model: "ollama/qwen3:32b", Effort: "high", Strict: true}) {
		t.Fatalf("SlotReflectSkill = %+v, want model+strict from reflect with effort=high", got)
	}

	// Overlay overrides per slot and takes precedence over legacy fields.
	overlay := &Data{
		Models: map[ModelSlot]ModelConfig{
			SlotSubagent:       {Model: "openai:api_key/gpt-5-mini"},
			SlotAutopilotJudge: {Model: "google:vertex/gemini-2.5-flash", Effort: "low"},
		},
	}
	merged := mergeSettings(base, overlay)
	if got := merged.ResolveModelConfig(SlotSubagent); got.Model != "openai:api_key/gpt-5-mini" {
		t.Fatalf("merged SlotSubagent = %+v", got)
	}
	if got := merged.ResolveModelConfig(SlotAutopilotJudge); got.Model != "google:vertex/gemini-2.5-flash" || got.Effort != "low" {
		t.Fatalf("merged SlotAutopilotJudge = %+v", got)
	}
	// Sibling autopilot.steer still inherits from autopilot.
	if got := merged.ResolveModelConfig(SlotAutopilotSteer); got.Model != "anthropic/claude-haiku-4-5" {
		t.Fatalf("merged SlotAutopilotSteer = %+v", got)
	}

	// Higher-layer legacy fields must override lower-layer models.<slot>.
	legacyOverlay := &Data{
		Model:         "claude-haiku-4-5",
		SubagentModel: "claude-sonnet-4-6",
		AutoPilot:     AutoPilotSettings{Model: "gpt-5-mini", ThinkingEffort: "low"},
	}
	baseWithModels := &Data{
		Models: map[ModelSlot]ModelConfig{
			SlotMain:      {Model: "openai:api_key/gpt-5", Effort: "high"},
			SlotSubagent:  {Model: "openai:api_key/gpt-5-mini", Effort: "medium"},
			SlotAutopilot: {Model: "anthropic/claude-opus-4-6", Effort: "high"},
		},
	}
	mergedLegacy := mergeSettings(baseWithModels, legacyOverlay)
	if got := mergedLegacy.ResolveModelConfig(SlotMain); got.Model != "claude-haiku-4-5" || got.Effort != "" {
		t.Fatalf("legacy overlay SlotMain = %+v, want claude-haiku-4-5 without base effort", got)
	}
	if got := mergedLegacy.ResolveModelConfig(SlotSubagent); got.Model != "claude-sonnet-4-6" || got.Effort != "" {
		t.Fatalf("legacy overlay SlotSubagent = %+v", got)
	}
	if got := mergedLegacy.ResolveModelConfig(SlotAutopilot); got.Model != "gpt-5-mini" || got.Effort != "low" {
		t.Fatalf("legacy overlay SlotAutopilot = %+v", got)
	}

	// Child slot specifying a different Model must NOT inherit parent category's Effort.
	catData := &Data{
		Models: map[ModelSlot]ModelConfig{
			SlotReflect:       {Model: "anthropic/claude-opus-4-6", Effort: "high"},
			SlotReflectRecall: {Model: "openai:api_key/gpt-5-mini"},
			SlotReflectSkill:  {Effort: "medium"},
		},
	}
	if got := catData.ResolveModelConfig(SlotReflectRecall); got.Model != "openai:api_key/gpt-5-mini" || got.Effort != "" {
		t.Fatalf("child with explicit model inherited parent effort: %+v", got)
	}
	if got := catData.ResolveModelConfig(SlotReflectSkill); got.Model != "anthropic/claude-opus-4-6" || got.Effort != "medium" {
		t.Fatalf("effort-only child = %+v", got)
	}

	// Single file with legacy model + effort-only models.main merges both.
	sameFile := &Data{
		Model:  "claude-sonnet-4-6",
		Models: map[ModelSlot]ModelConfig{SlotMain: {Effort: "high"}},
	}
	if got := sameFile.ResolveModelConfig(SlotMain); got.Model != "claude-sonnet-4-6" || got.Effort != "high" {
		t.Fatalf("same-file legacy + effort-only SlotMain = %+v", got)
	}
}

func TestProjectSettingsFindingsReportsModels(t *testing.T) {
	dir := t.TempDir()
	sanDir := filepath.Join(dir, ".san")
	if err := os.MkdirAll(sanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"models": {"main": "auto", "compaction": "openai:api_key/gpt-5-mini", "subagent": "same-provider-worker", "reflect.memory": "inherit"}, "auto": ["google:vertex/gemini-2.5-flash"]}`
	if err := os.WriteFile(filepath.Join(sanDir, "settings.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	findings := ProjectSettingsFindings(dir)
	foundModels, foundPool := false, false
	for _, f := range findings {
		if strings.Contains(f, "route models for: compaction, main") {
			foundModels = true
		}
		if strings.Contains(f, "define auto model pool: google:vertex/gemini-2.5-flash") {
			foundPool = true
		}
		if strings.Contains(f, "reflect.memory") || strings.Contains(f, "subagent") {
			t.Fatalf("inherit or bare same-provider slot should not trigger trust finding: %q", f)
		}
	}
	if !foundModels || !foundPool {
		t.Fatalf("ProjectSettingsFindings = %v, want compaction/main model routing and auto pool findings", findings)
	}
}

func TestUpdateModelSlotAtPersistsAndResets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := UpdateModelSlotAt(SlotCompaction, ModelConfig{Model: "google:vertex/gemini-2.5-flash", Effort: "low", Strict: true}, ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt(set) error = %v", err)
	}
	data, err := LoadForCwd(t.TempDir())
	if err != nil {
		t.Fatalf("LoadForCwd error = %v", err)
	}
	got := data.ResolveModelConfig(SlotCompaction)
	if got.Model != "google:vertex/gemini-2.5-flash" || got.Effort != "low" || !got.Strict {
		t.Fatalf("loaded SlotCompaction = %+v", got)
	}
	if err := UpdateModelSlotAt(SlotCompaction, ModelConfig{}, ScopeUser); err != nil {
		t.Fatalf("UpdateModelSlotAt(reset) error = %v", err)
	}
	data, err = LoadForCwd(t.TempDir())
	if err != nil {
		t.Fatalf("LoadForCwd after reset error = %v", err)
	}
	if got := data.ResolveModelConfig(SlotCompaction); !got.IsZero() {
		t.Fatalf("SlotCompaction after reset = %+v, want zero", got)
	}
}
