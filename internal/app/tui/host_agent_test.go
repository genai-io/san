package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestHostContextRemindersSubagentExecutorAndResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	// Seed project AGENTS.md and an active project skill.
	if err := os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("# Test Guide\nAlways verify subagent wiring.\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	skillDir := filepath.Join(cwd, ".san", "skills", "ctx-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: ctx-skill\ndescription: Skill for context verification\n---\nBody.\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	skill.Initialize(skill.Options{CWD: cwd})
	if err := skill.Default().SetState("ctx-skill", skill.StateActive, "project"); err != nil {
		t.Fatalf("activate ctx-skill: %v", err)
	}

	h, ht := newTestHost(t, 160, 34)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.cwd = cwd
	h.skills = skill.Default()
	h.refreshMemoryContext(cwd, "session_start")
	h.reminders.ResetConversation()
	h.bindSessionLifecycle()

	// 1. Reminders and /context must include System prompt, Tools, Skills, and Memory files (AGENTS.md).
	pending := strings.Join(h.reminders.Pending(), "\n")
	for _, want := range []string{`source="environment"`, `source="skills-directory"`, "ctx-skill", `source="memory-project"`, "Always verify subagent wiring"} {
		if !strings.Contains(pending, want) {
			t.Fatalf("pending reminders missing %q:\n%s", want, pending)
		}
	}
	usage := h.contextUsage()
	if usage.SystemPrompt == 0 || usage.Tools == 0 || usage.Skills == 0 || usage.MemoryFiles == 0 {
		t.Fatalf("expected non-zero context usage breakdown, got %+v", usage)
	}
	h.Submit("/context")
	h.Engine().RenderNow()
	ctxScreen := strings.Join(ht.ScreenLines(), "\n")
	for _, want := range []string{"System prompt", "Tools", "Skills", "Memory files"} {
		if !strings.Contains(ctxScreen, want) {
			t.Fatalf("/context screen missing %q:\n%s", want, ctxScreen)
		}
	}

	// 2. Agent tool must have a configured executor (must NOT return "agent executor not configured").
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}
	h.reconfigureAgentTool()

	agentTool, ok := h.tools.Get(tool.ToolAgent)
	if !ok {
		t.Fatalf("Agent tool not registered")
	}
	res := agentTool.Execute(context.Background(), map[string]any{"prompt": "hi", "subagent_type": "nonexistent-type-check"}, cwd)
	if strings.Contains(res.Error, "agent executor not configured") || strings.Contains(res.Output, "agent executor not configured") {
		t.Fatalf("Agent tool executor not configured after reconfigureAgentTool(): %+v", res)
	}

	// 3. Task lifecycle tracks created worker with Bubble Tea "≣ Tasks" footer and marks it completed.
	info := task.TaskInfo{
		ID:              "t-1234",
		Type:            task.TaskTypeBash,
		Status:          task.StatusRunning,
		ParentSessionID: h.session.ID(),
		Description:     "Run unit check",
		Command:         "echo ok",
	}
	todo.TrackWorker(h.tracker, info)
	h.refreshTracker()
	rctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 160, Height: 30}}
	trackerPlain := ansi.Strip(strings.Join(h.layout.Tracker.Render(rctx, 160).Rows, "\n"))
	if !strings.Contains(trackerPlain, "≣ Tasks") || !strings.Contains(trackerPlain, "Run unit check") {
		t.Fatalf("expected Bubble Tea tracker header and worker row, got:\n%s", trackerPlain)
	}
	info.Status = task.StatusCompleted
	info.Output = "ok"
	todo.CompleteWorker(h.tracker, info)
	if !h.tracker.AllMarkedCompleted() {
		t.Fatalf("expected tracker worker to be marked completed")
	}
	if msg, ok := hostTaskCompletionMessage(info); !ok || !strings.Contains(msg.Content, `<task-notification task-id="t-1234" status="completed"`) {
		t.Fatalf("unexpected task completion message: ok=%v msg=%+v", ok, msg)
	}

	// 4. AgentEnvelope renders Bubble Tea identity-colored task notice ("● Run go version · Completed").
	env := chat.NewAgentEnvelope(`<task-notification task-id="t1" status="completed" description="Run go version">ok</task-notification>`, h.agentIdentities, h.agentColors())
	envPlain := ansi.Strip(strings.Join(env.Render(rctx, 160).Rows, "\n"))
	if !strings.Contains(envPlain, "● Run go version · Completed") {
		t.Fatalf("AgentEnvelope render = %q, want %q", envPlain, "● Run go version · Completed")
	}

	// 5. Wide terminal width: AssistantMessage and SideNote must use full width rather than capping at 100 cols.
	longText := strings.Repeat("Kubernetes container orchestration scales workloads reliably across clusters. ", 3)
	am := chat.NewAssistantMessage(chat.ThinkingHidden)
	am.SetText(longText)
	am.Finish(false)
	amRows := am.Render(rctx, 160).Rows
	maxW := 0
	for _, r := range amRows {
		if w := ansi.Width(ansi.Strip(r)); w > maxW {
			maxW = w
		}
	}
	if maxW <= 115 {
		t.Fatalf("expected AssistantMessage on 160-col screen to wrap past 115 cols, got maxW=%d:\n%s", maxW, ansi.Strip(strings.Join(amRows, "\n")))
	}

	sn := chat.NewSideNoteSettled("wide check", longText)
	snRows := sn.Render(rctx, 160).Rows
	maxSnW := 0
	for _, r := range snRows[1:] { // answer lines below question block
		if w := ansi.Width(ansi.Strip(r)); w > maxSnW {
			maxSnW = w
		}
	}
	if maxSnW <= 115 {
		t.Fatalf("expected SideNote answer on 160-col screen to wrap past 115 cols, got maxW=%d:\n%s", maxSnW, ansi.Strip(strings.Join(snRows, "\n")))
	}

	// Verify session projection usage restoration helper.
	if err := h.session.Append(context.Background(), session.Event{
		Payload: session.InferenceStartPayload{Purpose: session.PurposeTurn},
	}); err == nil {
		startSeq := h.session.Head()
		u := ai.Usage{Input: 4000, Output: 500}
		_ = h.session.Append(context.Background(), session.Event{
			Source:  &session.EventRef{Seq: startSeq},
			Payload: session.InferenceFinishPayload{Outcome: session.OutcomeSuccess, Usage: &u},
		})
		snap := h.session.Snapshot()
		if got := lastBranchContextTokens(&snap); got != 4500 {
			t.Fatalf("lastBranchContextTokens = %d, want 4500", got)
		}
	}
}
