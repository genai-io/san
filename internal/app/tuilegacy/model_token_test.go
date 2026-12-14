package tuilegacy

import (
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"

	"os"
	"path/filepath"
	"testing"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/todo"
)

// The bottom-right ctx readout must reflect only the most recent infer call's
// full context, never a running sum across the turn's infer steps. Two
// consecutive OnInference calls (as happens around a tool loop): the second
// must fully replace the first, not accumulate on top of it.
func TestOnInferenceUsesLatestCallNotAccumulated(t *testing.T) {
	m := &model{}

	// First infer: a large cached prompt. ctx = full prompt (fresh + cached).
	m.OnInference(&ai.Response{Usage: core.Usage{
		Input:     500,
		Output:    80,
		CacheRead: 140000,
	}})
	if m.env.InputTokens != 140500 || m.env.OutputTokens != 80 {
		t.Fatalf("first update = in:%d out:%d, want in:140500 out:80", m.env.InputTokens, m.env.OutputTokens)
	}
	// The readout counts the reply too: the next call sends it back.
	if m.env.ContextTokens != 140580 {
		t.Fatalf("ContextTokens = %d, want prompt plus reply 140580", m.env.ContextTokens)
	}

	// Second infer in the same turn: ctx must become THIS call's full context,
	// not the sum of both calls (which would be 281800).
	m.OnInference(&ai.Response{Usage: core.Usage{
		Input:     300,
		Output:    25,
		CacheRead: 141000,
	}})
	if m.env.InputTokens != 141300 || m.env.OutputTokens != 25 {
		t.Fatalf("latest update = in:%d out:%d, want in:141300 out:25 (latest full context, not accumulated)", m.env.InputTokens, m.env.OutputTokens)
	}
}

// The ctx readout must count the cached prompt (reported separately in
// Anthropic-style usage) so it reflects real window occupancy: the full prompt
// is fresh + cache read + cache creation.
func TestOnInferenceCountsCachedPromptInContext(t *testing.T) {
	m := &model{}

	m.OnInference(&ai.Response{Usage: core.Usage{
		Input:      500,
		Output:     80,
		CacheRead:  140000,
		CacheWrite: 1000,
	}})

	if want := 141500; m.env.InputTokens != want {
		t.Fatalf("context InputTokens = %d, want %d (fresh + cache read + cache creation)", m.env.InputTokens, want)
	}
}

func TestResumeCommandForSessionRequiresPersistedTranscript(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(cwd, "session.jsonl")

	if got := resumeCommandForSession("session-1", transcriptPath, cwd); got != "" {
		t.Fatalf("resumeCommandForSession() = %q, want empty command for missing transcript", got)
	}

	if err := os.WriteFile(transcriptPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	if got := resumeCommandForSession("session-1", transcriptPath, cwd); got != "san -r session-1" {
		t.Fatalf("resumeCommandForSession() = %q, want san -r session-1", got)
	}
	if got := resumeCommandForSession("session-1", transcriptPath, "/work/it's linked"); got != `cd '/work/it'\''s linked' && san -r session-1` {
		t.Fatalf("resume from another directory: %q", got)
	}
}

func TestOnInferenceClearsCompactedStatusOnNextInfer(t *testing.T) {
	m := &model{}
	m.userInput.Provider.StatusMessage = "compacted"

	m.OnInference(&ai.Response{Usage: core.Usage{Input: 400, Output: 25}})

	if m.userInput.Provider.StatusMessage != "" {
		t.Fatalf("StatusMessage = %q, want compacted badge cleared on next infer", m.userInput.Provider.StatusMessage)
	}
}

// ResetContextDisplay zeroes the bottom-right context readout (latest infer
// call's input/output) so a post-compaction transitional frame doesn't show
// stale occupancy until the next infer.
func TestResetContextDisplayZeroesContextReadout(t *testing.T) {
	m := &model{}
	m.env.InputTokens = 1200
	m.env.OutputTokens = 80

	m.env.ResetContextDisplay()

	if m.env.InputTokens != 0 || m.env.OutputTokens != 0 {
		t.Fatalf("context display reset = in:%d out:%d, want zeros", m.env.InputTokens, m.env.OutputTokens)
	}
}

// The agent's echo of a user message must not reach the conversation: every
// path that hands one to the agent (idle submit, queue release, cron prompt,
// async hook, a notice delivered mid-turn) appends it at the call site, so
// acting on the echo would double-display it.
func TestAgentMessageEchoIsIgnored(t *testing.T) {
	m := &model{
		userInput: input.Model{Queue: input.NewQueue()},
		conv:      chat.NewModel(80),
		features:  appFeatures{Tracker: todo.NewStore(), Agent: &runtime.Runtime{}},
	}

	echo := sdkagent.MessageAdded{Message: core.UserMessage("anything", nil)}
	cmd, handled := chat.Update(m, &m.conv, chat.AgentOutboxMsg{Event: echo})

	if !handled {
		t.Fatal("chat.Update did not handle an agent outbox message")
	}
	if cmd != nil {
		t.Fatal("an echoed user message produced work")
	}
	if len(m.conv.Messages) != 0 {
		t.Fatalf("conv messages = %d, want 0 (echo must not append)", len(m.conv.Messages))
	}
}
