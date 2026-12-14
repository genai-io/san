package tuilegacy

import (
	"testing"

	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/tool"
)

func TestOrdinaryMainRuntimeOffersWorkerMessaging(t *testing.T) {
	group.Release()
	for _, explicitlyDisabled := range []bool{false, true} {
		data := setting.NewData()
		if explicitlyDisabled {
			data.DisabledTools = map[string]bool{tool.ToolSendMessage: true}
		}
		m := &model{features: appFeatures{Setting: setting.New(data)}}
		params := runtime.BuildParams{DisabledTools: m.disabledTools()}
		offered := false
		for _, schema := range params.ToolSchemas() {
			if schema.Name == tool.ToolSendMessage {
				offered = true
			}
		}
		if offered == explicitlyDisabled {
			t.Fatalf("ordinary main session SendMessage offered=%v, explicit disable=%v", offered, explicitlyDisabled)
		}
	}
}

func TestMainRuntimePrunesUnavailableSkillAndSendMessage(t *testing.T) {
	group.Release()

	// Without enabled skills, Skill is pruned.
	m := &model{features: appFeatures{Setting: setting.New(setting.NewData()), Skill: skill.NewRegistry()}}
	if !m.disabledTools()[tool.ToolSkill] {
		t.Fatal("Skill should be pruned when no skills are enabled")
	}

	// Enabling a skill exposes Skill again.
	m.features.Skill = skill.NewRegistryForTest(map[string]*skill.Skill{"demo": {Name: "demo", State: skill.StateEnable}}, nil, nil)
	if m.disabledTools()[tool.ToolSkill] {
		t.Fatal("Skill should be available when at least one skill is enabled")
	}

	// Disabling Agent also prunes SendMessage and AgentStop outside a group.
	data := setting.NewData()
	data.DisabledTools = map[string]bool{tool.ToolAgent: true, tool.ToolAgentStop: false}
	m.features.Setting = setting.New(data)
	disabled := m.disabledTools()
	if !disabled[tool.ToolSendMessage] || !disabled[tool.ToolAgentStop] {
		t.Fatalf("SendMessage and AgentStop should be pruned when Agent is disabled: %+v", disabled)
	}
}
