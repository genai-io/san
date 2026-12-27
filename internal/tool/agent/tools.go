package agent

import (
	"fmt"

	"github.com/genai-io/san/internal/tool"
)

const agentToolSelectorPattern = `^([a-zA-Z0-9_.:/-]+|mcp__[a-zA-Z0-9.-]+(_[a-zA-Z0-9.-]+)*__\*)$`

func parseAgentTools(params map[string]any) (allow, deny []string, err error) {
	if _, present := params["tools"]; present {
		return nil, nil, fmt.Errorf("Agent no longer accepts tools; use allow_tools or deny_tools")
	}
	allow, err = parseToolList(params, "allow_tools")
	if err != nil {
		return nil, nil, err
	}
	deny, err = parseToolList(params, "deny_tools")
	return allow, deny, err
}

func parseToolList(params map[string]any, field string) ([]string, error) {
	raw, present := params[field]
	if !present {
		return nil, nil
	}
	var names []string
	switch list := raw.(type) {
	case []string:
		if list != nil {
			names = append([]string{}, list...)
		}
	case []any:
		if list != nil {
			names = make([]string, len(list))
			for i, item := range list {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("%s[%d] must be a tool name or mcp__<server>__* wildcard", field, i)
				}
				names[i] = s
			}
		}
	}
	if names == nil {
		return nil, fmt.Errorf("%s must be an array of tool names or mcp__<server>__* wildcards", field)
	}
	seen := make(map[string]bool, len(names))
	for i, s := range names {
		if !tool.IsValidToolSelector(s) {
			return nil, fmt.Errorf("%s[%d] must be a tool name or mcp__<server>__* wildcard", field, i)
		}
		if seen[s] {
			return nil, fmt.Errorf("duplicate tool name %q", s)
		}
		seen[s] = true
	}
	return names, nil
}
