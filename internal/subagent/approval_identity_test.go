package subagent

import (
	"context"
	"strings"
	"testing"
)

func TestInteractionUsesFullConfiguredNameWithoutChangingRuntime(t *testing.T) {
	for _, name := range []string{"", "Full configured Worker 名称"} {
		run := &preparedRun{cfg: &runConfig{config: &AgentConfig{Name: name}, displayName: "Agent"}, hookID: "worker-id"}
		source := run.interactionSource(context.Background())
		want := name
		if want == "" {
			want = "Agent"
		}
		if source.AgentName != want || !strings.Contains(source.Label(), want) {
			t.Fatalf("source=%+v label=%q", source, source.Label())
		}
		if run.cfg.displayName != "Agent" {
			t.Fatal("runtime name changed")
		}
	}
}
