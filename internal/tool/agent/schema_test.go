package agent

import (
	"strings"
	"testing"
)

func TestAgentToolSchemaMatchesBuilder(t *testing.T) {
	if got := (&AgentTool{}).Schema().Description; got != agentSchema("").Description {
		t.Fatalf("Agent schema differs from its builder: %q", got)
	}
	for _, removed := range []string{"Available agent definitions", "Select explore", "Select edit", "YOLO", "General"} {
		if strings.Contains(agentSchema("").Description, removed) {
			t.Fatalf("Agent description still exposes worker variants: %q", removed)
		}
	}
}

func TestAgentSchemaRequiresBenefitAndContextIndependence(t *testing.T) {
	description := agentSchema("").Description
	for _, want := range []string{
		"Delegate when the user requests it",
		"when it clearly helps and needs little prior context; otherwise work directly",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("Agent description should contain %q", want)
		}
	}
}

func TestAgentSchemaRetainsDelegationGuidance(t *testing.T) {
	description := agentSchema("").Description
	for _, want := range []string{
		"only task-local context",
		"Include the validation plan",
		"report the failed tool and reason",
		"When delegating multiple independent tasks, launch them concurrently",
		"Use foreground execution when you need the result to proceed",
		"background execution when you can continue independent work",
		"Do not duplicate delegated work",
		"Verify the result before reporting it",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("Agent description should retain %q guidance", want)
		}
	}
}

func TestAgentBackgroundGuidancePreservesContinuation(t *testing.T) {
	properties := agentToolParameters["properties"].(map[string]any)
	background := properties["run_in_background"].(map[string]any)
	description := background["description"].(string)
	for _, want := range []string{"Defaults to false for new work", "independent work"} {
		if !strings.Contains(description, want) {
			t.Errorf("background description should contain %q", want)
		}
	}
}

func TestAgentSchemaExplainsNameResolution(t *testing.T) {
	properties := agentToolParameters["properties"].(map[string]any)
	name, ok := properties["name"].(map[string]any)
	if !ok {
		t.Fatal("Agent schema should expose name")
	}
	desc, _ := name["description"].(string)
	if !strings.Contains(desc, "Unique name") || !strings.Contains(desc, "predefined agent") {
		t.Fatalf("name description = %q", desc)
	}
}

func TestAgentSchemaExposesUnifiedFiveActionsWithoutAgentID(t *testing.T) {
	properties := agentToolParameters["properties"].(map[string]any)
	action, ok := properties["action"].(map[string]any)
	if !ok {
		t.Fatal("Agent schema should expose action")
	}
	enum, _ := action["enum"].([]string)
	if len(enum) != 5 || enum[0] != "start" || enum[1] != "continue" || enum[2] != "inspect" || enum[3] != "list" || enum[4] != "kill" {
		t.Fatalf("action enum = %v, want [start continue inspect list kill]", enum)
	}
	if _, ok := properties["agent_id"]; ok {
		t.Fatal("Agent schema must not expose agent_id")
	}
}

func TestAgentSchemaOmitsPermissionMode(t *testing.T) {
	properties := agentToolParameters["properties"].(map[string]any)
	if _, exists := properties["mode"]; exists {
		t.Fatal("Agent schema still exposes a permission selector")
	}
}

func TestAgentSchemaOmitsModelOverride(t *testing.T) {
	properties := agentToolParameters["properties"].(map[string]any)
	if _, ok := properties["model"]; ok {
		t.Fatal("Agent schema should not expose a model override")
	}
}
