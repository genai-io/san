package agent

import (
	"strings"
	"testing"
)

func TestAgentSchemaKeepsValidationAndDenialGuidance(t *testing.T) {
	description := agentSchema("").Description
	for _, phrase := range []string{
		"Delegate when the user requests it",
		"only task-local context", "Include the validation plan",
		"Do not retry permission-denied commands", "failed tool and reason",
		"Check uncertain side effects before retrying failed work",
	} {
		if !strings.Contains(description, phrase) {
			t.Errorf("description missing %q", phrase)
		}
	}
	properties := agentToolParameters["properties"].(map[string]any)
	if len(properties) != 8 || properties["tools"] != nil || properties["allow_tools"] == nil || properties["deny_tools"] == nil || properties["action"] == nil || properties["name"] == nil || properties["agent_id"] != nil {
		t.Fatalf("Agent parameters = %v, want 8 unified agent lifecycle fields without agent_id", properties)
	}
	if _, exists := properties["resume_task_id"]; exists {
		t.Fatal("Agent must not expose legacy resume_task_id")
	}
	if !strings.Contains(description, `action="continue"`) || !strings.Contains(description, `action="list"`) {
		t.Fatal("lifecycle action guidance missing")
	}
}
