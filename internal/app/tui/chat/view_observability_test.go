package chat

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/core"
)

func TestWorkerMetadataSurvivesRecentHistory(t *testing.T) {
	activity := retainAgentActivity(nil, "Model: actual-worker-model")
	for i := 0; i < 30; i++ {
		activity = retainAgentActivity(activity, fmt.Sprintf("Read file%d", i))
	}
	if !slices.Contains(activity, "Model: actual-worker-model") {
		t.Fatalf("worker model not retained: %#v", activity)
	}
	if len(activity) != maxAgentActivityHistory+1 {
		t.Fatalf("recent history not bounded: %#v", activity)
	}
}

func TestWorkerHeadersBeforeExpandedDetails(t *testing.T) {
	var calls []core.ToolCall
	for i := 0; i < 4; i++ {
		calls = append(calls, core.ToolCall{ID: fmt.Sprint(i), Name: "Agent", Input: fmt.Sprintf(`{"description":"worker%d","prompt":"long details"}`, i)})
	}
	for _, expanded := range []bool{false, true} {
		p := RenderContext{
			Messages:     []core.ChatMessage{{Role: core.ChatAssistant, ToolCalls: calls, ToolCallsExpanded: expanded}},
			PendingCalls: calls, Width: 80,
		}
		view, active := RenderActiveWorkers(p, 4)
		if !active || strings.Count(view, "\n") != 3 {
			t.Fatalf("wrong worker budget: %q", view)
		}
		for i := 0; i < 4; i++ {
			if !strings.Contains(view, fmt.Sprintf("worker%d", i)) {
				t.Fatalf("missing worker%d: %s", i, view)
			}
		}
		view, _ = RenderActiveWorkers(p, 2)
		if !strings.Contains(view, "3 active workers omitted") {
			t.Fatalf("missing overflow: %s", view)
		}
	}
}

func TestLiveToolStartsBelowAgentActivity(t *testing.T) {
	calls := []core.ToolCall{
		{ID: "audit", Name: "Agent", Input: `{"description":"Audit changes"}`},
		{ID: "shell", Name: "Bash", Input: `{"command":"git status\ngit diff","description":"Check workspace"}`},
	}
	started := time.Now()
	p := RenderContext{
		Messages:          []core.ChatMessage{{Role: core.ChatAssistant, ToolCalls: calls}},
		PendingCalls:      calls,
		ToolStartedAt:     map[string]time.Time{"audit": started, "shell": started},
		TaskActivity:      map[int][]string{0: {"Read(README.md)", "Read(Makefile)"}},
		AgentPreviewLines: 2,
		Width:             80,
	}
	view := ansi.Strip(RenderActiveBody(p))
	_, shell, ok := strings.Cut(view, "Read(Makefile)\n\n")
	header, command, _ := strings.Cut(shell, "\n")
	if !ok || !strings.Contains(header, "Check workspace") || !strings.HasPrefix(strings.TrimSpace(command), "$ git status") {
		t.Fatalf("want a blank row after Agent activity, not inside the shell block: %q", view)
	}

	compact, active := RenderActiveWorkers(p, 6)
	if compact = ansi.Strip(compact); !active || strings.Contains(compact, "\n\n") || !strings.Contains(compact, "Read(Makefile)") || !strings.Contains(compact, "git diff") {
		t.Fatalf("tight layout should keep activity and command without a blank row: %q", compact)
	}
}
