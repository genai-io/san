package tuilegacy

import (
	"fmt"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/core"
)

// BenchmarkLiveFrame measures one live frame, which renders on every message.
func BenchmarkLiveFrame(b *testing.B) {
	streaming := func(content string) *model {
		m := fixedComposerModel(120, 40)
		m.conv.Append(core.ChatMessage{ID: "reply", Role: core.ChatAssistant, Content: content})
		m.conv.Stream.Active, m.conv.Stream.MessageID = true, "reply"
		return m
	}
	waiting := func(content string) *model {
		m := fixedComposerModel(120, 40)
		calls := []core.ToolCall{{ID: "test", Name: "Bash", Input: `{"command":"go test ./..."}`}}
		m.conv.Append(core.ChatMessage{Role: core.ChatAssistant, Content: content, ToolCalls: calls})
		m.conv.Tool.Track(calls)
		m.conv.Tool.MarkStarted("test")
		m.conv.Stream.Active = true
		return m
	}
	shells := func(height int) *model {
		m := fixedComposerModel(120, height)
		m.env.BashPreviewLines = 3
		var calls []core.ToolCall
		for i := range 4 {
			calls = append(calls, core.ToolCall{ID: fmt.Sprint("sh", i), Name: "Bash", Input: fmt.Sprintf(`{"command":"make check-%d"}`, i)})
		}
		m.conv.Append(core.ChatMessage{Role: core.ChatAssistant, ToolCalls: calls})
		m.conv.Tool.Track(calls)
		m.conv.Tool.Progress = map[string]chat.ToolProgress{}
		for _, call := range calls {
			m.conv.Tool.MarkStarted(call.ID)
			m.conv.Tool.Progress[call.ID] = chat.ToolProgress{Tail: strings.Repeat("ok\n", 3), LineCount: 3}
		}
		m.conv.Stream.Active = true
		return m
	}
	workers := fixedComposerModel(120, 30)
	calls := reviewerCalls(4)
	workers.conv.Messages = []core.ChatMessage{{Role: core.ChatAssistant, ToolCalls: calls}}
	setReviewerActivity(workers, calls)

	code := func(lines int) string {
		return "```go\n" + strings.Repeat("\tx := compute(a, b, c) // comment\n", lines)
	}
	for _, bench := range []struct {
		name string
		m    *model
	}{
		{"idle", fixedComposerModel(120, 40)},
		{"stream/code-300", streaming(code(300))},
		{"stream/code-3000", streaming(code(3000))},
		{"waiting/code-300", waiting(code(300) + "```")},
		{"waiting/list-100", waiting(strings.Repeat("- item with `code` and **bold**\n", 100))},
		{"shells/fit", shells(40)},
		{"shells/tight", shells(16)},
		{"workers", workers},
	} {
		b.Run(bench.name, func(b *testing.B) {
			bench.m.viewString()
			b.ReportAllocs()
			for b.Loop() {
				bench.m.viewString()
			}
		})
	}
}
