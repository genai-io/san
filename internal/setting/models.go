package setting

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"gopkg.in/yaml.v3"
)

// ModelSlot identifies one AI call site or category in settings.json ("models").
type ModelSlot string

const (
	SlotMain           ModelSlot = "main"
	SlotDesk           ModelSlot = "desk"
	SlotBlink          ModelSlot = "blink"
	SlotRouter         ModelSlot = "router"
	SlotSubagent       ModelSlot = "subagent"
	SlotAutopilot      ModelSlot = "autopilot"
	SlotAutopilotJudge ModelSlot = "autopilot.judge"
	SlotAutopilotSteer ModelSlot = "autopilot.steer"
	SlotCompaction     ModelSlot = "compaction"
	SlotReflect        ModelSlot = "reflect"
	SlotReflectRecall  ModelSlot = "reflect.recall"
	SlotReflectMemory  ModelSlot = "reflect.memory"
	SlotReflectSkill   ModelSlot = "reflect.skill"
	SlotReflectRecap   ModelSlot = "reflect.recap"
	SlotBranchSummary  ModelSlot = "branchSummary"
	SlotBtw            ModelSlot = "btw"
	SlotSuggest        ModelSlot = "suggest"
	SlotHook           ModelSlot = "hook"
	SlotImage          ModelSlot = "image"
)

// ImageModelConfig declares a custom image-generation endpoint/model under
// settings.json ("imageModels"). It lets users plug in any OpenAI-images,
// OpenRouter, or Gemini-compatible gateway without writing Go code.
type ImageModelConfig struct {
	API       string            `json:"api,omitempty"`       // "openai-images", "google-genai", "google-vertex", "openrouter-images", "openrouter-chat-images"
	BaseURL   string            `json:"baseURL,omitempty"`   // Custom endpoint base URL
	Model     string            `json:"model,omitempty"`     // Upstream model ID sent to the API
	APIKeyEnv string            `json:"apiKeyEnv,omitempty"` // Environment variable holding the API key
	Project   string            `json:"project,omitempty"`   // GCP project ID for google-vertex
	Region    string            `json:"region,omitempty"`    // GCP region for google-vertex
	Headers   map[string]string `json:"headers,omitempty"`   // Extra HTTP headers
}

func cloneImageModels(m map[string]ImageModelConfig) map[string]ImageModelConfig {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]ImageModelConfig, len(m))
	for k, v := range m {
		v.Headers = maps.Clone(v.Headers)
		out[k] = v
	}
	return out
}

func mergeImageModels(base, overlay map[string]ImageModelConfig) map[string]ImageModelConfig {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := cloneImageModels(base)
	if out == nil {
		out = make(map[string]ImageModelConfig, len(overlay))
	}
	for k, v := range overlay {
		v.Headers = maps.Clone(v.Headers)
		out[k] = v
	}
	return out
}

// ParentModelSlot returns the category slot that slot inherits from before
// falling back to the active session model, or "" for top-level slots.
func ParentModelSlot(slot ModelSlot) ModelSlot {
	switch slot {
	case SlotBranchSummary:
		return SlotCompaction
	case SlotAutopilotJudge, SlotAutopilotSteer:
		return SlotAutopilot
	case SlotReflectRecall, SlotReflectMemory, SlotReflectSkill, SlotReflectRecap:
		return SlotReflect
	default:
		return ""
	}
}

// ModelConfig configures one AI model slot. In JSON/YAML it accepts either a
// compact string ("google:vertex/claude-sonnet-4-6", "inherit") or an object
// ({"model": "openai:api_key/gpt-5-mini", "effort": "low", "strict": true}).
type ModelConfig struct {
	Model  string `json:"model,omitempty" yaml:"model,omitempty"`
	Effort string `json:"effort,omitempty" yaml:"effort,omitempty"`
	Strict bool   `json:"strict,omitempty" yaml:"strict,omitempty"`
}

func (m ModelConfig) IsZero() bool {
	return strings.TrimSpace(m.Model) == "" && strings.TrimSpace(m.Effort) == "" && !m.Strict
}

func (m ModelConfig) IsInherit() bool {
	return strings.EqualFold(strings.TrimSpace(m.Model), "inherit")
}

func (m ModelConfig) normalized() ModelConfig {
	return ModelConfig{
		Model:  strings.TrimSpace(m.Model),
		Effort: strings.TrimSpace(m.Effort),
		Strict: m.Strict,
	}
}

type modelConfigObject struct {
	Model          string `json:"model,omitempty" yaml:"model,omitempty"`
	Effort         string `json:"effort,omitempty" yaml:"effort,omitempty"`
	ThinkingEffort string `json:"thinkingEffort,omitempty" yaml:"thinkingEffort,omitempty"`
	Strict         bool   `json:"strict,omitempty" yaml:"strict,omitempty"`
}

func (m *ModelConfig) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*m = ModelConfig{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*m = ModelConfig{Model: strings.TrimSpace(s)}
		return nil
	}
	var obj modelConfigObject
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	effort := strings.TrimSpace(obj.Effort)
	if effort == "" {
		effort = strings.TrimSpace(obj.ThinkingEffort)
	}
	*m = ModelConfig{
		Model:  strings.TrimSpace(obj.Model),
		Effort: effort,
		Strict: obj.Strict,
	}
	return nil
}

func (m ModelConfig) MarshalJSON() ([]byte, error) {
	n := m.normalized()
	if n.Effort == "" && !n.Strict {
		return json.Marshal(n.Model)
	}
	return json.Marshal(struct {
		Model  string `json:"model,omitempty"`
		Effort string `json:"effort,omitempty"`
		Strict bool   `json:"strict,omitempty"`
	}{
		Model:  n.Model,
		Effort: n.Effort,
		Strict: n.Strict,
	})
}

func (m *ModelConfig) UnmarshalYAML(value *yaml.Node) error {
	if value != nil && value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value == nil {
		*m = ModelConfig{}
		return nil
	}
	switch value.Kind {
	case 0:
		*m = ModelConfig{}
		return nil
	case yaml.ScalarNode:
		var s string
		if err := value.Decode(&s); err != nil {
			return err
		}
		*m = ModelConfig{Model: strings.TrimSpace(s)}
		return nil
	case yaml.MappingNode:
		var obj modelConfigObject
		if err := value.Decode(&obj); err != nil {
			return err
		}
		effort := strings.TrimSpace(obj.Effort)
		if effort == "" {
			effort = strings.TrimSpace(obj.ThinkingEffort)
		}
		*m = ModelConfig{
			Model:  strings.TrimSpace(obj.Model),
			Effort: effort,
			Strict: obj.Strict,
		}
		return nil
	default:
		return fmt.Errorf("unsupported model config YAML node kind %d", value.Kind)
	}
}

func (m ModelConfig) MarshalYAML() (any, error) {
	n := m.normalized()
	if n.Effort == "" && !n.Strict {
		return n.Model, nil
	}
	return struct {
		Model  string `yaml:"model,omitempty"`
		Effort string `yaml:"effort,omitempty"`
		Strict bool   `yaml:"strict,omitempty"`
	}{
		Model:  n.Model,
		Effort: n.Effort,
		Strict: n.Strict,
	}, nil
}

// ResolveModelConfig returns the effective ModelConfig for slot by walking
// slot -> ParentModelSlot(slot) and reconciling legacy fields (model,
// subagentModel, autoPilot.model/thinkingEffort). An explicit "inherit" stops
// inheritance so a fine-grained slot can reset a category override back to the
// active session model.
func (d *Data) ResolveModelConfig(slot ModelSlot) ModelConfig {
	if d == nil {
		return ModelConfig{}
	}
	direct, hasDirect := d.slotConfig(slot)
	if hasDirect && direct.IsInherit() {
		return ModelConfig{Model: "inherit", Effort: direct.Effort, Strict: direct.Strict}
	}
	parent := ParentModelSlot(slot)
	if parent == "" {
		return direct
	}
	base, hasBase := d.slotConfig(parent)
	if !hasDirect {
		return base
	}
	if !hasBase || base.IsInherit() {
		return direct
	}
	out := direct
	if out.Model == "" {
		out.Model = base.Model
		if out.Effort == "" {
			out.Effort = base.Effort
		}
	}
	out.Strict = out.Strict || base.Strict
	return out
}

func (d *Data) slotConfig(slot ModelSlot) (ModelConfig, bool) {
	legacy := d.legacySlotConfig(slot)
	if cfg, ok := d.Models[slot]; ok && !cfg.IsZero() {
		out := cfg.normalized()
		if out.Model == "" && legacy.Model != "" {
			out.Model = legacy.Model
		}
		if out.Effort == "" && out.Model == legacy.Model && legacy.Effort != "" {
			out.Effort = legacy.Effort
		}
		return out, true
	}
	if !legacy.IsZero() {
		return legacy, true
	}
	return ModelConfig{}, false
}

func (d *Data) legacySlotConfig(slot ModelSlot) ModelConfig {
	switch slot {
	case SlotMain:
		if s := strings.TrimSpace(d.Model); s != "" {
			return ModelConfig{Model: s}
		}
	case SlotSubagent:
		if s := strings.TrimSpace(d.SubagentModel); s != "" {
			return ModelConfig{Model: s}
		}
	case SlotAutopilot:
		m := strings.TrimSpace(d.AutoPilot.Model)
		e := strings.TrimSpace(d.AutoPilot.ThinkingEffort)
		if m != "" || e != "" {
			return ModelConfig{Model: m, Effort: e}
		}
	case SlotBlink:
		if cfg, ok := d.Models[SlotRouter]; ok && !cfg.IsZero() {
			return cfg.normalized()
		}
	case SlotRouter:
		if cfg, ok := d.Models[SlotBlink]; ok && !cfg.IsZero() {
			return cfg.normalized()
		}
	}
	return ModelConfig{}
}

func mergeModels(base, overlay map[ModelSlot]ModelConfig) map[ModelSlot]ModelConfig {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[ModelSlot]ModelConfig, len(base)+len(overlay))
	maps.Copy(out, base)
	// Deterministic alias precedence: if overlay defines both SlotBlink and
	// legacy SlotRouter, SlotBlink always wins regardless of map iteration order.
	overlayHasBlink := !overlay[SlotBlink].IsZero()
	for slot, cfg := range overlay {
		if cfg.IsZero() {
			continue
		}
		if slot == SlotRouter && overlayHasBlink {
			continue
		}
		if slot == SlotBlink {
			delete(out, SlotRouter)
		} else if slot == SlotRouter {
			delete(out, SlotBlink)
		}
		out[slot] = cfg.normalized()
	}
	return out
}

func mergeModelsWithLegacy(base map[ModelSlot]ModelConfig, overlay *Data) map[ModelSlot]ModelConfig {
	if overlay == nil {
		return mergeModels(base, nil)
	}
	out := mergeModels(base, overlay.Models)
	if len(out) == 0 {
		return out
	}
	applyLegacy := func(slot ModelSlot, legacy ModelConfig) {
		if legacy.IsZero() {
			return
		}
		if ov, ok := overlay.Models[slot]; ok && !ov.IsZero() {
			return
		}
		if cur, ok := out[slot]; ok && !cur.IsZero() {
			if legacy.Model != "" {
				out[slot] = legacy
			} else if legacy.Effort != "" {
				cur.Effort = legacy.Effort
				out[slot] = cur
			}
		}
	}
	applyLegacy(SlotMain, overlay.legacySlotConfig(SlotMain))
	applyLegacy(SlotSubagent, overlay.legacySlotConfig(SlotSubagent))
	applyLegacy(SlotAutopilot, overlay.legacySlotConfig(SlotAutopilot))
	return out
}
