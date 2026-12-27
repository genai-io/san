package agent

import (
	"context"
	"testing"
)

func TestApprovalCanonicalAgentName(t *testing.T) {
	for _, name := range []string{"reviewer", "Full configured Worker 名称"} {
		worker := NewAgentTool()
		worker.SetExecutor(&recordingExecutor{configOK: true})
		req, err := worker.PreparePermission(context.Background(), map[string]any{"name": name, "prompt": "Inspect"}, ".")
		if err != nil {
			t.Fatal(err)
		}
		if req.AgentMeta.AgentName != name {
			t.Fatalf("name=%q want %q", req.AgentMeta.AgentName, name)
		}
	}
}
