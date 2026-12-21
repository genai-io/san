package skill

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	IconSkill = "⚡"
)

// SkillTool allows the LLM to invoke skills programmatically.
// Loading instructions is auto-allowed by default; PermissionAwareTool is kept
// so explicit ask rules or hooks still render skill metadata when prompting.
type SkillTool struct{}

func (t *SkillTool) Name() string { return "Skill" }

func (t *SkillTool) Description() string {
	return "Execute a skill within the main conversation"
}

func (t *SkillTool) Icon() string { return IconSkill }

func (t *SkillTool) RequiresPermission() bool {
	return false
}

// PreparePermission prepares a permission request with skill metadata
func (t *SkillTool) PreparePermission(ctx context.Context, params map[string]any, cwd string) (*perm.PermissionRequest, error) {
	skillName, err := tool.RequireString(params, "skill")
	if err != nil {
		return nil, fmt.Errorf("skill parameter is required")
	}

	args := tool.GetString(params, "args")

	// Find skill in registry
	if skill.FromContext(ctx) == nil {
		return nil, fmt.Errorf("skill registry not initialized")
	}

	sk, ok := skill.FromContext(ctx).Get(skillName)
	if !ok {
		return nil, fmt.Errorf("skill not found: %s", skillName)
	}

	// Check if skill is enabled and model-invocable
	if !sk.IsEnabled() {
		return nil, fmt.Errorf("skill is disabled: %s", sk.FullName())
	}
	if sk.DisableModelInvocation {
		return nil, fmt.Errorf("skill %s cannot be invoked by the model (use /%s)", sk.FullName(), sk.FullName())
	}

	// Build description
	desc := fmt.Sprintf("Load skill: %s", sk.FullName())
	if args != "" {
		desc = fmt.Sprintf("Load skill: %s with args: %s", sk.FullName(), args)
	}

	return &perm.PermissionRequest{
		ID:          tool.GenerateRequestID(),
		ToolName:    t.Name(),
		Description: desc,
		SkillMeta: &perm.SkillMetadata{
			SkillName:   sk.FullName(),
			Description: sk.Description,
			Args:        args,
			ScriptCount: len(sk.Scripts),
			RefCount:    len(sk.References),
			Scripts:     sk.Scripts,
			References:  sk.References,
		},
	}, nil
}

// ExecuteApproved executes the skill after user approval
func (t *SkillTool) ExecuteApproved(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.execute(ctx, params, cwd)
}

// Execute runs the tool (for direct execution when permission is pre-approved)
func (t *SkillTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.execute(ctx, params, cwd)
}

// execute is the internal implementation
func (t *SkillTool) execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	start := time.Now()

	skillName := tool.GetString(params, "skill")
	if skillName == "" {
		return toolresult.NewErrorResult(t.Name(), "skill parameter is required")
	}

	args := tool.GetString(params, "args")

	// Find skill in registry
	if skill.FromContext(ctx) == nil {
		return toolresult.NewErrorResult(t.Name(), "skill registry not initialized")
	}

	sk, ok := skill.FromContext(ctx).Get(skillName)
	if !ok {
		return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("skill not found: %s", skillName))
	}

	// Check if skill is enabled and model-invocable
	if !sk.IsEnabled() {
		return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("skill is disabled: %s", sk.FullName()))
	}
	if sk.DisableModelInvocation {
		return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("skill %s cannot be invoked by the model (use /%s)", sk.FullName(), sk.FullName()))
	}

	name := sk.FullName()
	prompt := sk.InvocationPrompt()
	if prompt == "" {
		return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("skill has no instructions: %s", name))
	}

	subtitle := name
	scriptCount, refCount := len(sk.Scripts), len(sk.References)
	var output string
	if alreadyLoaded(ctx, name, prompt) {
		output = fmt.Sprintf("<skill-already-loaded name=%q>\nThe full skill instructions are already in the conversation. Follow them for the current request.\n", name)
		if args != "" {
			output += "User arguments: " + args + "\n"
		}
		output += "</skill-already-loaded>"
		subtitle += " (already loaded)"
		scriptCount, refCount = 0, 0
	} else {
		output = withArgs(prompt, args)
	}

	return toolresult.ToolResult{
		Success: true,
		Output:  output,
		Metadata: toolresult.ResultMetadata{
			Title:     t.Name(),
			Icon:      t.Icon(),
			Subtitle:  subtitle,
			Duration:  time.Since(start),
			ItemCount: scriptCount + refCount,
		},
		SkillInfo: &toolresult.SkillResultInfo{
			SkillName:   name,
			ScriptCount: scriptCount,
			RefCount:    refCount,
		},
	}
}

func withArgs(prompt, args string) string {
	if args == "" {
		return prompt
	}
	return strings.Replace(prompt, "\n", "\nUser arguments: "+args+"\n\n", 1)
}

// alreadyLoaded checks the latest invocation of this skill in active history
// against the current full prompt. Listings, summaries and receipts don't count.
func alreadyLoaded(ctx context.Context, name, prompt string) bool {
	getter := tool.GetMessagesGetter(ctx)
	if getter == nil {
		return false
	}
	header, _, _ := strings.Cut(prompt, "\n")
	header += "\n"
	command := "<command-name>" + name + "</command-name>\n\n"
	messages := getter()
	for i, m := range slices.Backward(messages) {
		if m.Role != ai.RoleUser {
			continue
		}
		results := m.ToolResults()
		if len(results) == 0 {
			if inline, ok := strings.CutPrefix(m.Text(), command); ok && strings.HasPrefix(inline, header) {
				const closeTag = "</skill-invocation>"
				end := strings.LastIndex(inline, closeTag+"\n\n")
				return end >= 0 && inline[:end+len(closeTag)] == prompt
			}
			continue
		}
		for _, result := range slices.Backward(results) {
			if result.IsError || result.ToolName != tool.ToolSkill {
				continue
			}
			text := result.Text()
			if !strings.HasPrefix(text, header) {
				continue
			}
			// A batch of results follows its calls. Reconstruct the expected
			// output with the old arguments so they aren't treated as instructions.
			if i > 0 && messages[i-1].Role == ai.RoleAssistant {
				for _, call := range messages[i-1].ToolCalls() {
					if call.ID == result.ToolCallID && call.Name == tool.ToolSkill {
						params, err := core.ParseToolInput(call.Input)
						return err == nil && text == withArgs(prompt, tool.GetString(params, "args"))
					}
				}
			}
			return false
		}
	}
	return false
}

func init() {
	tool.Register(&SkillTool{})
}
