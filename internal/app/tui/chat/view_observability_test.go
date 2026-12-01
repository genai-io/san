package chat

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool/toolresult"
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

	body, compact := FitActiveBody(p, strings.Count(view, "\n"))
	body = ansi.Strip(body)
	if !compact || !strings.Contains(body, "Read(Makefile)\n") || strings.Contains(body, "Read(Makefile)\n\n") || !strings.Contains(body, "git diff") {
		t.Fatalf("tight layout should keep activity and command without a blank row: %q", body)
	}
}

func TestToolBatchSeparatesVisibleCalls(t *testing.T) {
	bash := core.ToolCall{ID: "bash", Name: "Bash", Input: `{"command":"pwd"}`}
	multiline := bash
	multiline.ID = "multiline"
	multiline.Input = `{"command":"printf first\n\nprintf last"}`
	running := core.ToolCall{ID: "running", Name: "Bash", Input: `{"command":"echo working"}`}
	write := core.ToolCall{ID: "write", Name: "Write", Input: `{"file_path":"example.txt","content":"new"}`}
	read := core.ToolCall{ID: "read", Name: "Read", Input: `{"file_path":"example.txt"}`}
	for _, tc := range []struct {
		name string
		call core.ToolCall
	}{
		{"short receipt", read},
		{"command with internal blank", multiline},
		{"live output", running},
		{"file diff", write},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := ToolCallsParams{Width: 80, BashPreviewLines: 2, ToolProgress: map[string]ToolProgress{
				running.ID: {Tail: "working\nstill working", LineCount: 2},
			}, ResultMap: map[string]ToolResultData{
				write.ID: {ToolName: "Write", Details: toolresult.FileChangeDetails{UnifiedDiff: "@@ -0,0 +1 @@\n+new\n", AddedLines: 1, IsNewFile: true}},
			}}
			p.ToolCalls = []core.ToolCall{tc.call}
			first := RenderToolCalls(p)
			p.ToolCalls = []core.ToolCall{bash}
			last := RenderToolCalls(p)
			// Invisible tracker bookkeeping must not become a group of its own.
			p.ToolCalls = []core.ToolCall{tc.call, {ID: "task", Name: "TaskUpdate"}, bash}
			if got, want := RenderToolCalls(p), first+"\n"+last; got != want {
				t.Fatalf("tool block spacing: got %q, want %q", got, want)
			}
		})
	}
}

func TestShortLiveViewDropsToolGapBeforeContent(t *testing.T) {
	calls := []core.ToolCall{
		{ID: "first", Name: "Bash", Input: `{"command":"printf first\n\nprintf last"}`},
		{ID: "next", Name: "Bash", Input: `{"command":"pwd"}`},
	}
	p := RenderContext{Width: 80, Messages: []core.ChatMessage{{Role: core.ChatAssistant, ToolCalls: calls}}}
	full := RenderActiveBody(p)
	rows := strings.Count(full, "\n") + 1
	if got, compact := FitActiveBody(p, rows); compact || got != full {
		t.Fatalf("layout changed even though all rows fit: %q", got)
	}
	body, compact := FitActiveBody(p, rows-1)
	tight := ansi.Strip(body)
	if !compact || strings.Count(tight, "\n") != rows-2 || !strings.Contains(tight, "printf first") || !strings.Contains(tight, "printf last") || !strings.Contains(tight, "(pwd)") {
		t.Fatalf("tight layout should drop only the separator: %q", tight)
	}
	if strings.Count(ansi.Strip(full), "\n\n") != strings.Count(tight, "\n\n")+1 {
		t.Fatalf("only the boundary gap should disappear: %q", tight)
	}
}
