package subagent

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
)

type summaryProvider struct{ driver *aitest.Driver }

func (p summaryProvider) Client(string, map[string]string) (*ai.Client, error) {
	if p.driver != nil {
		return p.driver.Client(), nil
	}
	return aitest.Always(aitest.Says("did steps 1-3")).Client(), nil
}
func (summaryProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }
func (summaryProvider) Name() string                                        { return "summary" }

func TestSubagentCompactionRetainsChildWriterAndOriginalTask(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := session.OpenStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	parent, err := store.Create(t.Context(), session.CreateOptions{ID: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := store.Create(t.Context(), session.CreateOptions{ID: "child"})
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	original := child
	const task = "Preserve the original task exactly."
	messages := []core.Message{core.UserMessage(task, nil), core.UserMessage("progress", nil), core.UserMessage("more progress", nil)}
	for i := range messages {
		messages[i].ID = core.NewMessageID()
	}
	if err := child.Append(t.Context(), session.Event{Payload: session.MessageAppendPayload{Messages: messages}}); err != nil {
		t.Fatal(err)
	}
	compact := subagentCompactFunc(llm.NewClient(summaryProvider{}, "m", 0), task, child, nil)
	result, err := compact(t.Context(), messages)
	if err != nil {
		t.Fatal(err)
	}
	child = parent // Reconfiguration must not redirect the prepared result.
	message := core.UserMessage(core.FormatCompactSummary(result.Summary), nil)
	message.ID = core.NewMessageID()
	if err := result.Finish(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	if err := result.Close(); err != nil {
		t.Fatal(err)
	}
	p := original.Snapshot()
	active := p.Messages()
	if len(active) != 1 || active[0].ID != message.ID || strings.Count(active[0].Text(), task) != 1 {
		t.Fatal("child summary lost task, message identity or final formatting")
	}
	p = child.Snapshot()
	if len(p.Events()) != 1 {
		t.Fatal("compaction wrote into parent/replacement session")
	}
}

// A compacted subagent keeps its task word for word, not as the summarizer's
// paraphrase — and exactly once, however many times it is compacted.
func TestSubagentCompactionKeepsTaskVerbatim(t *testing.T) {
	const task = "Audit internal/llm for unchecked errors; report file:line only."
	driver := aitest.Always(aitest.Says("did steps 1-3"))
	var policy core.CompactionPolicy
	compact := subagentCompactFunc(llm.NewClient(summaryProvider{driver}, "m", 0), task, nil, func() core.CompactionPolicy { return policy })

	msgs := []core.Message{core.UserMessage(task, nil), core.UserMessage("progress", nil)}
	for round := 1; round <= 2; round++ {
		wantPrompt := system.CompactPrompt()
		if round == 2 {
			wantPrompt = "Keep worker progress."
			policy = core.CompactionPolicy{Prompt: "Worker", Prompts: map[string]string{"Worker": wantPrompt}}
		}
		result, err := compact(context.Background(), msgs)
		summary := result.Summary
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if got := driver.Last().System; got != wantPrompt {
			t.Fatalf("round %d: compaction prompt = %q, want %q", round, got, wantPrompt)
		}
		if !strings.HasPrefix(summary, "did steps 1-3") || strings.Count(summary, task) != 1 {
			t.Fatalf("round %d: summary lost or duplicated the task:\n%s", round, summary)
		}
		msgs = []core.Message{core.UserMessage(core.FormatCompactSummary(summary), nil), core.UserMessage("more", nil)}
	}
}

func TestSubagentCompactionIncrementalAndRejectsTruncation(t *testing.T) {
	const task = "Inspect auth.go and update tests."
	driver := aitest.New(
		aitest.Says("round 1 briefing"),
		aitest.Says("round 2 briefing"),
		aitest.Replies(ai.Response{Content: ai.TextContent("cut off"), StopReason: ai.StopMaxTokens}),
	)
	compact := subagentCompactFunc(llm.NewClient(summaryProvider{driver}, "m", 0), task, nil, nil)

	msgs1 := []core.Message{
		core.UserMessage(task, nil),
		core.AssistantMessage("reading", "", []core.ToolCall{{ID: "1", Name: "Read", Input: `{"file_path":"auth.go"}`}}),
	}
	res1, err := compact(t.Context(), msgs1)
	if err != nil {
		t.Fatalf("round 1: %v", err)
	}
	if driver.Last().System != system.CompactPrompt() {
		t.Fatalf("round 1 prompt = %q, want CompactPrompt", driver.Last().System)
	}
	if !strings.Contains(res1.Summary, "<read-files>\nauth.go\n</read-files>") {
		t.Fatalf("round 1 summary missing tracked file:\n%s", res1.Summary)
	}

	msgs2 := []core.Message{
		core.UserMessage(core.FormatCompactSummary(res1.Summary), nil),
		core.AssistantMessage("editing", "", []core.ToolCall{{ID: "2", Name: "Edit", Input: `{"file_path":"auth.go"}`}}),
	}
	res2, err := compact(t.Context(), msgs2)
	if err != nil {
		t.Fatalf("round 2: %v", err)
	}
	if driver.Last().System != system.CompactUpdatePrompt() {
		t.Fatalf("round 2 prompt = %q, want CompactUpdatePrompt", driver.Last().System)
	}
	if !strings.Contains(driver.Last().Messages[0].Text(), "<previous-summary>\nround 1 briefing\n</previous-summary>") {
		t.Fatalf("round 2 request missing <previous-summary>:\n%s", driver.Last().Messages[0].Text())
	}
	if !strings.Contains(res2.Summary, "<modified-files>\nauth.go\n</modified-files>") || strings.Contains(res2.Summary, "<read-files>") {
		t.Fatalf("round 2 summary should move auth.go to modified-files:\n%s", res2.Summary)
	}

	// Truncated response must fail rather than commit an incomplete summary.
	if _, err := compact(t.Context(), msgs2); err == nil {
		t.Fatal("expected StopMaxTokens compaction response to fail")
	}
}
