package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestSkillReuse(t *testing.T) {
	const (
		name    = "wiki:lookup"
		body    = "Look up the project index before answering."
		oldArgs = "Find the first page\n\nInclude its title."
		newArgs = "Find the second page."
		receipt = `<skill-already-loaded name="wiki:lookup">`
	)
	cwd := t.TempDir()
	path := filepath.Join(cwd, "SKILL.md")
	write := func(t *testing.T, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("---\nname: lookup\n---\n\n"+text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(t, body)
	reg := skill.NewRegistryForTest(map[string]*skill.Skill{name: {
		Name: "lookup", Namespace: "wiki", State: skill.StateActive, FilePath: path,
	}}, nil, nil)
	var messages []core.Message
	ctx := tool.WithMessagesGetter(skill.WithRegistry(t.Context(), reg), func() []core.Message { return messages })
	st := &SkillTool{}
	invoke := func(t *testing.T, args string) string {
		t.Helper()
		// The short name resolves to the same registered skill as the full name.
		result := st.Execute(ctx, map[string]any{"skill": "lookup", "args": args}, cwd)
		if !result.Success {
			t.Fatalf("Skill: %s", result.Error)
		}
		return result.FormatForLLM()
	}

	first := invoke(t, oldArgs)
	if !strings.Contains(first, body) || !strings.Contains(first, oldArgs) {
		t.Fatalf("initial invocation lost instructions or args: %q", first)
	}
	followUp := core.UserMessage(newArgs, nil)
	fromTool := func(toolName, output string, failed bool) []core.Message {
		return []core.Message{
			core.AssistantMessage("", "", []core.ToolCall{{ID: "first", Name: toolName, Input: `{"skill":"wiki:lookup","args":"Find the first page\n\nInclude its title."}`}}),
			core.ToolResultMessage(core.ToolResult{ToolCallID: "first", ToolName: toolName, Content: ai.TextContent(output), IsError: failed}),
			followUp,
		}
	}
	command := "<command-name>" + name + "</command-name>\n\n"
	inline := core.UserMessage(command+reg.SkillInvocationPrompt(name)+"\n\n"+oldArgs, nil)
	for _, tc := range []struct {
		name  string
		chain []core.Message
		reuse bool
	}{
		{"earlier tool result", fromTool(tool.ToolSkill, first, false), true},
		{"current slash invocation", []core.Message{inline}, true},
		{"earlier slash invocation", []core.Message{inline, followUp}, true},
		{"compacted into a summary", []core.Message{core.UserMessage(core.FormatCompactSummary("We used wiki:lookup."), nil), followUp}, false},
		{"command tag alone", []core.Message{core.UserMessage(command+newArgs, nil)}, false},
		{"receipt alone", fromTool(tool.ToolSkill, receipt, false), false},
		{"truncated result", fromTool(tool.ToolSkill, strings.TrimSuffix(first, "\n</skill-invocation>"), false), false},
		{"failed result", fromTool(tool.ToolSkill, first, true), false},
		{"output of another tool", fromTool(tool.ToolRead, first, false), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages = tc.chain
			got := invoke(t, newArgs)
			if reused := strings.HasPrefix(got, receipt); reused != tc.reuse || strings.Contains(got, body) == tc.reuse {
				t.Errorf("reuse = %v, want %v; output: %q", reused, tc.reuse, got)
			}
			if !strings.Contains(got, newArgs) || strings.Contains(got, oldArgs) {
				t.Errorf("wrong invocation arguments: %q", got)
			}
		})
	}

	t.Run("changed instructions", func(t *testing.T) {
		const updated = "Use the new project index before answering."
		write(t, updated)
		for _, chain := range [][]core.Message{fromTool(tool.ToolSkill, first, false), {inline}} {
			messages = chain
			if got := invoke(t, newArgs); !strings.Contains(got, updated) || strings.HasPrefix(got, receipt) {
				t.Errorf("changed skill instructions were not loaded: %q", got)
			}
		}
	})
}
