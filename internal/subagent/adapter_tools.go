package subagent

import (
	"slices"

	"github.com/genai-io/san/internal/tool"
)

// PrepareAgentTools returns both the actual catalogue for approval and the opaque
// policy the approved call must carry into execution.
func (a *ExecutorAdapter) PrepareAgentTools(req tool.AgentExecRequest) ([]string, any, error) {
	resolved, err := a.selectTools(req)
	if err != nil {
		return nil, nil, err
	}
	return slices.Clone(resolved.tools), resolved, nil
}
