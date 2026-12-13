package tool

import (
	"testing"

	"github.com/genai-io/san/internal/core"
)

func schemasContain(schemas []core.ToolSchema, name string) bool {
	for _, s := range schemas {
		if s.Name == name {
			return true
		}
	}
	return false
}

// Cron is parent-only: scheduling creates state that outlives the worker and
// belongs to the session owner. Even an explicit allow list cannot opt a
// subagent back in.
func TestSubagentsCannotUseCronTools(t *testing.T) {
	cronTools := []string{ToolCron}

	main := (&Set{}).Tools()
	for _, name := range cronTools {
		if !schemasContain(main, name) {
			t.Errorf("main conversation should keep %s", name)
		}
	}

	agentAll := (&Set{IsAgent: true}).Tools()
	for _, name := range cronTools {
		if schemasContain(agentAll, name) {
			t.Errorf("subagent (all tools) must not get %s", name)
		}
	}

	agentAllow := (&Set{IsAgent: true, Allow: cronTools}).Tools()
	for _, name := range cronTools {
		if schemasContain(agentAllow, name) {
			t.Errorf("subagent must not get %s even when it is allow-listed", name)
		}
	}

	tools := AdaptToolRegistry(agentAll, func() string { return "" })
	if tools.Get(ToolCron) != nil {
		t.Errorf("subagent must have no executor for %s", ToolCron)
	}
}
