package setting

import (
	"reflect"
	"testing"

	"github.com/genai-io/san/internal/core"
)

// TestCloneCopiesEveryField guards against Clone() drift that would silently
// revert a setting to its default at startup (it has dropped AutoSkill and
// bashPreviewLines before). The source sets every field of Data — a new field
// left out of it fails the test — and the clone must equal it without sharing
// any pointer, slice or map.
func TestCloneCopiesEveryField(t *testing.T) {
	yes, no, three := true, false, 3
	skill := AutoSkillSettings{Skills: AutoSkillPermissions{DenyCreate: true}, Strategy: "custom"}
	src := &Data{
		Permissions:             PermissionSettings{DefaultMode: "plan", Allow: []string{"Read"}, Deny: []string{"Bash(rm:*)"}, Ask: []string{"Write"}},
		Model:                   "claude-opus-4-7",
		SubagentModel:           "inherit",
		Models:                  map[ModelSlot]ModelConfig{SlotCompaction: {Model: "openai:api_key/gpt-5-mini", Effort: "low"}},
		ImageModels:             map[string]ImageModelConfig{"local": {API: "openai-images", BaseURL: "http://localhost:8188/v1", Model: "flux", Headers: map[string]string{"X": "1"}}},
		Auto:                    []AutoModelEntry{{Model: "google:vertex/gemini-2.5-flash"}, {Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}}},
		AutoInstruction:         "Prefer flash for quick checks.",
		Hooks:                   map[string][]Hook{"PreToolUse": {{Matcher: "Bash", Hooks: []HookCmd{{Type: "command", Command: "true"}}}}},
		Env:                     map[string]string{"K": "v"},
		EnabledPlugins:          map[string]bool{"p": true},
		DisabledTools:           map[string]bool{"WebFetch": true},
		DeferredTools:           map[string]bool{"Cron": true, "mcp__codegraph__explore": false},
		Theme:                   "dark",
		SearchProvider:          "exa",
		AllowBypass:             &yes,
		AllowImageInput:         &no,
		AutoUpdate:              &no,
		AutoMemory:              &no,
		AutoMemoryDirectory:     "~/notes",
		MemoryRecallLookup:      MemoryRecallWait,
		MemoryRecallTimeout:     "3s",
		MemoryPreviewLines:      100,
		MemoryPreviewKB:         12,
		MemoryUpdate:            &yes,
		StreamFirstChunkTimeout: "5m",
		StreamIdleTimeout:       "2m",
		HookUITimeout:           "30s",
		Compaction:              &core.CompactionPolicy{Percent: 75, TokensK: 100},
		MCP:                     &MCPPolicy{ToolLoading: MCPToolLoadingDeferred, AutoDeferTools: &three, AutoDeferPercent: &three},
		ContextBar:              &yes,
		GitBar:                  &yes,
		ThinkingDisplay:         ThinkingDisplayCollapsed,
		BashPreviewLines:        &three,
		AgentPreviewLines:       &three,
		Persona:                 "ml-researcher",
		AutoSkill:               skill,
		SkillUpdate:             &yes,
		AutoPilot:               AutoPilotSettings{Model: "openai/gpt"},
		Voice:                   VoiceSettings{Enabled: &yes, Speak: &yes, InputDevice: ":0"},
		Desk:                    DeskSettings{AutoJoin: &yes, Autonomy: "assist", Terminal: DeskTerminalSettings{Enabled: &yes, Scope: "current", Agents: []string{"custom"}}},
		Recap:                   RecapSettings{AfterMinutes: 9, Turns: 7},
		LastOperationMode:       "auto",
	}
	v := reflect.ValueOf(*src)
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Fatalf("set Data.%s in this test's source so Clone is checked for it", v.Type().Field(i).Name)
		}
	}

	dst := src.Clone()
	if !reflect.DeepEqual(dst, src) {
		t.Fatalf("Clone differs from its source:\n got %+v\nwant %+v", dst, src)
	}
	*dst.BashPreviewLines = 9
	*dst.MCP.AutoDeferTools = 99
	dst.DeferredTools["Cron"] = false
	*dst.Desk.AutoJoin = false
	*dst.Voice.Enabled = false
	*dst.Voice.Speak = false
	dst.Voice.InputDevice = ":9"
	*dst.Desk.Terminal.Enabled = false
	dst.Desk.Terminal.Agents[0] = "mutated"
	dst.Permissions.Allow[0] = "changed"
	dst.Env["K"] = "changed"
	dst.Models[SlotCompaction] = ModelConfig{Model: "changed"}
	dst.Auto[1].Efforts[0] = "changed"
	dst.Hooks["PreToolUse"][0].Hooks[0].Command = "changed"
	if *src.BashPreviewLines != 3 || *src.MCP.AutoDeferTools != 3 || !src.DeferredTools["Cron"] || !*src.Desk.AutoJoin || !*src.Voice.Enabled || !*src.Voice.Speak || src.Voice.InputDevice != ":0" || src.Permissions.Allow[0] != "Read" || src.Env["K"] != "v" || src.Models[SlotCompaction].Model != "openai:api_key/gpt-5-mini" || src.Auto[1].Efforts[0] != "low" || src.Hooks["PreToolUse"][0].Hooks[0].Command != "true" {
		t.Fatal("Clone shares storage with its source")
	}
}

// TestMergeSettingsPreservesAutoSkill guards the merger gap that left the
// entire L1 feature unreachable from settings.json: mergeSettings used to
// drop the AutoSkill field on every load and every save merge.
func TestMergeSettingsPreservesAutoSkill(t *testing.T) {
	base := &Data{
		AutoSkill: AutoSkillSettings{
			Skills: AutoSkillPermissions{DenyUpdate: true},
		},
	}
	overlay := &Data{
		AutoSkill: AutoSkillSettings{
			Skills:   AutoSkillPermissions{DenyCreate: true},
			Strategy: "overlay strategy",
		},
	}
	got := mergeSettings(base, overlay)

	// Skills field-merges: Deny* OR across levels (overlay's DenyCreate + base's
	// DenyUpdate both survive); the shared Strategy coalesces from the overlay.
	if !got.AutoSkill.Skills.DenyCreate || !got.AutoSkill.Skills.DenyUpdate || got.AutoSkill.Strategy != "overlay strategy" {
		t.Errorf("Skills: got %+v, want merged overlay", got.AutoSkill.Skills)
	}

	// Symmetric: a base-only field survives an overlay that doesn't mention it.
	baseOnly := &Data{AutoSkill: AutoSkillSettings{Skills: AutoSkillPermissions{DenyDelete: true}}}
	emptyOverlay := &Data{}
	got = mergeSettings(baseOnly, emptyOverlay)
	if !got.AutoSkill.Skills.DenyDelete {
		t.Errorf("base-only AutoSkill must survive empty overlay; got %+v", got.AutoSkill)
	}
}
