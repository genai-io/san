package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

func TestRuntimeIdentityForegroundExposesOnlyAgentName(t *testing.T) {
	identity := toolresult.AgentIdentity{ID: "private-hook", Name: "reviewer", CallID: "private-call", SessionID: "private-session"}
	a := NewAgentTool()
	a.SetExecutor(&recordingExecutor{runResult: &tool.AgentExecResult{Success: true, Content: "finding", Identity: identity}})
	result := a.Execute(context.Background(), map[string]any{"name": "reviewer", "prompt": "work"}, ".")
	details, ok := result.Details.(toolresult.AgentDetails)
	if !ok || details.Identity != identity {
		t.Fatalf("lost identity: %#v", result.Details)
	}
	if details.Response == nil || *details.Response != "finding" {
		t.Fatalf("display response contains routing metadata: %#v", details.Response)
	}
	if !strings.Contains(result.FormatForLLM(), "Agent: "+identity.Name) {
		t.Fatalf("foreground result has no follow-up name: %q", result.FormatForLLM())
	}
	for _, value := range []string{identity.ID, identity.CallID, identity.SessionID} {
		if strings.Contains(result.FormatForLLM(), value) {
			t.Fatalf("internal identity leaked: %q", result.FormatForLLM())
		}
	}
}
