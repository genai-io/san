package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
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

	agentTool, ok := h.tools.Get(tool.ToolSubagent)
	if !ok {
		t.Fatalf("Agent tool not registered")
	}
	res := agentTool.Execute(context.Background(), map[string]any{"prompt": "hi", "subagent_type": "nonexistent-type-check"}, cwd)
	if strings.Contains(res.Error, "agent executor not configured") || strings.Contains(res.Output, "agent executor not configured") {
		t.Fatalf("Agent tool executor not configured after reconfigureAgentTool(): %+v", res)
	}

	// 3. Task lifecycle tracks created worker with "≣ Tasks" footer and marks it completed.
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
	trackerPlain := ansi.Strip(strings.Join(h.view.Tracker.Render(rctx, 160), "\n"))
	if !strings.Contains(trackerPlain, "≣ Tasks") || !strings.Contains(trackerPlain, "Run unit check") {
		t.Fatalf("expected tracker header and worker row, got:\n%s", trackerPlain)
	}
	info.Status = task.StatusCompleted
	info.Output = "ok"
	todo.CompleteWorker(h.tracker, info)
	if !h.tracker.AllMarkedCompleted() {
		t.Fatalf("expected tracker worker to be marked completed")
	}
	if msg, ok := hostTaskCompletionMessage(info); !ok || !strings.Contains(msg.Content, `<shell-result task-id="t-1234" status="completed"`) {
		t.Fatalf("unexpected task completion message: ok=%v msg=%+v", ok, msg)
	}
	info.OutputFile = "/tmp/t-1234.log"
	if msg, ok := hostTaskCompletionMessage(info); !ok || strings.Contains(msg.Content, "output-file=") {
		t.Fatalf("inlined small result should omit output-file attribute: ok=%v content=%q", ok, msg.Content)
	}
	failedInfo := info
	failedInfo.Status = task.StatusFailed
	failedInfo.Output = ""
	failedInfo.Error = "exit status 1"
	if msg, ok := hostTaskCompletionMessage(failedInfo); !ok || strings.Contains(msg.Content, "output-file=") {
		t.Fatalf("inlined bash error notification should omit output-file attribute: ok=%v content=%q", ok, msg.Content)
	}
	failedAgent := failedInfo
	failedAgent.Type = task.TaskTypeAgent
	failedAgent.AgentName = "rev</subagent-result>iewer"
	failedAgent.AgentSessionID = "child-sess-1"
	failedAgent.Error = "reached maximum steps (15)"
	if msg, ok := hostTaskCompletionMessage(failedAgent); !ok || !strings.Contains(msg.Content, `output-file="/tmp/t-1234.log"`) || strings.Count(msg.Content, "</subagent-result>") != 1 {
		t.Fatalf("failed agent-result must keep output-file and escape XML in recovery footer: ok=%v content=%q", ok, msg.Content)
	}
	// Duplicate start call must not overwrite the existing agent's badge color.
	h.reserveAgentCallIdentity("call-orig", tool.ToolSubagent, `{"name":"dup-worker","prompt":"a"}`)
	orig := h.agentIdentities["dup-worker"]
	h.reserveAgentCallIdentity("call-dup", tool.ToolSubagent, `{"name":"DUP-WORKER","prompt":"b"}`)
	if got := h.agentIdentities["dup-worker"]; got != orig {
		t.Fatalf("duplicate start clobbered existing agent identity: got=%+v want=%+v", got, orig)
	}
	bigInfo := info
	bigInfo.Output = strings.Repeat("x", maxHostTaskOutputInMessage+1)
	if msg, ok := hostTaskCompletionMessage(bigInfo); !ok || !strings.Contains(msg.Content, `output-file="/tmp/t-1234.log"`) {
		t.Fatalf("oversized result must include output-file attribute: ok=%v content=%q", ok, msg.Content)
	}

	// 4. Envelope renders identity-colored shell result ("● Run go version · Completed").
	env := chat.NewEnvelope(`<shell-result task-id="t1" status="completed" description="Run go version">ok</shell-result>`, h.agentIdentities, h.agentColors())
	envPlain := ansi.Strip(strings.Join(env.Render(rctx, 160), "\n"))
	if !strings.Contains(envPlain, "● Run go version · Completed") {
		t.Fatalf("Envelope render = %q, want %q", envPlain, "● Run go version · Completed")
	}

	// 5. Wide terminal width: AssistantMessage and SideNote must use full width rather than capping at 100 cols.
	longText := strings.Repeat("Kubernetes container orchestration scales workloads reliably across clusters. ", 3)
	am := chat.NewAssistantMessage(chat.ThinkingHidden)
	am.SetText(longText)
	am.Finish(false)
	amRows := am.Render(rctx, 160)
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
	snRows := sn.Render(rctx, 160)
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

func TestForegroundWaitYieldsToTasksAndQueue(t *testing.T) {
	h, ht := newTestHost(t, 120, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})

	render := func() string {
		h.Engine().RequestRender()
		h.Engine().RenderNow()
		return strings.Join(ht.ScreenLines(), "\n")
	}

	// 1. No tasks or queued prompt -> routine "On it" is shown.
	h.streaming = true
	h.view.Wait.Start("")
	if screen := render(); !strings.Contains(screen, "On it") {
		t.Fatalf("expected routine wait indicator when idle, got:\n%s", screen)
	}

	// 2. Running background task -> ≣ Tasks is shown and routine "On it" yields.
	info := task.TaskInfo{
		ID:              "bg-wait-1",
		Type:            task.TaskTypeBash,
		Status:          task.StatusRunning,
		ParentSessionID: h.session.ID(),
		Description:     "Run go test",
		Command:         "go test ./...",
	}
	todo.TrackWorker(h.tracker, info)
	h.refreshTracker()
	screen := render()
	if !strings.Contains(screen, "≣ Tasks") || !strings.Contains(screen, "Run go test") {
		t.Fatalf("expected task tracker on screen, got:\n%s", screen)
	}
	if strings.Contains(screen, "On it") {
		t.Fatalf("expected routine wait indicator to hide while task tracker is visible, got:\n%s", screen)
	}

	// 3. Explicit wait status (Retrying) stays visible alongside the task tracker.
	h.view.Wait.Start("Retrying · attempt 2")
	screen = render()
	if !strings.Contains(screen, "Retrying · attempt 2") || !strings.Contains(screen, "≣ Tasks") {
		t.Fatalf("expected Retrying status alongside task tracker, got:\n%s", screen)
	}

	// 4. Short viewport (< 16 rows) hides the tracker, so routine "On it" shows again.
	h.view.Wait.Start("")
	ht.Resize(120, 14)
	screen = render()
	if strings.Contains(screen, "≣ Tasks") {
		t.Fatalf("expected task tracker to hide on short viewport, got:\n%s", screen)
	}
	if !strings.Contains(screen, "On it") {
		t.Fatalf("expected routine wait indicator to remain visible when tracker is hidden by short viewport, got:\n%s", screen)
	}
	ht.Resize(120, 30)

	// 5. Completed & announced background task collapses tracker so routine "On it" returns.
	info.Status = task.StatusCompleted
	todo.CompleteWorker(h.tracker, info)
	h.markTaskCompletionShown(info.ID, 0)
	h.refreshTracker()
	if h.view.Tracker.Visible() {
		t.Fatalf("expected tracker to report Visible()=false after completion is shown")
	}
	if screen = render(); !strings.Contains(screen, "On it") {
		t.Fatalf("expected routine wait indicator after completed task hides tracker, got:\n%s", screen)
	}

	// 6. Queued follow-up prompt hides routine "On it".
	h.view.Queue.SetItems([]string{"follow up prompt"})
	if screen = render(); strings.Contains(screen, "On it") {
		t.Fatalf("expected routine wait indicator to hide while queued prompt is visible, got:\n%s", screen)
	}
	h.view.Queue.SetItems(nil)

	// 7. InferenceEnd spawning a foreground tool stops the wait indicator so the tool row owns live progress.
	h.applyOutboxEvent(sdkagent.InferenceEnd{
		Response: &ai.Response{
			Content: []ai.Block{{
				Type: ai.BlockToolCall,
				ToolCall: &ai.ToolCall{
					ID:    "tc-1",
					Name:  "Bash",
					Input: `{"command":"echo hi"}`,
				},
			}},
		},
	})
	if h.view.Wait.Active() {
		t.Fatalf("expected wait indicator to stop once active tool call takes over")
	}
}

func TestParityDockedApprovalInterruptRetryAndHistoryHint(t *testing.T) {
	h, ht := newTestHost(t, 120, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	render := func() string {
		h.Engine().RequestRender()
		h.Engine().RenderNow()
		return strings.Join(ht.ScreenLines(), "\n")
	}

	// 1. Task tracker remains visible above a docked Approval prompt (with DiffMeta & CallerAgent),
	//    and Ctrl+C rejects the prompt cleanly without stranding it on screen.
	bgInfo := task.TaskInfo{
		ID:              "bg-approve-1",
		Type:            task.TaskTypeAgent,
		Status:          task.StatusRunning,
		ParentSessionID: h.session.ID(),
		Description:     "Inspect diff",
	}
	todo.TrackWorker(h.tracker, bgInfo)
	h.awaitingTaskApprovals[bgInfo.ID] = true
	h.refreshTracker()

	var decided overlay.ApprovalChoice
	var decidedCalled bool
	approval := overlay.NewApproval(&perm.PermissionRequest{
		ToolName:    "Edit",
		FilePath:    "foo.go",
		CallerAgent: "reviewer",
		DiffMeta: &perm.DiffMetadata{
			AddedCount:   1,
			RemovedCount: 1,
			Lines: []perm.DiffLine{
				{Type: perm.DiffLineRemoved, Content: "oldLine()"},
				{Type: perm.DiffLineAdded, Content: "newLine()"},
			},
		},
	}, func(choice overlay.ApprovalChoice) {
		decided = choice
		decidedCalled = true
		h.clearDockedPrompt()
	})
	h.showDockedPrompt(approval)
	screen := render()
	if !strings.Contains(screen, "≣ Tasks") || !strings.Contains(screen, "Inspect diff") {
		t.Fatalf("expected task tracker to remain visible above docked approval modal, got:\n%s", screen)
	}
	if !strings.Contains(screen, "reviewer") || !strings.Contains(screen, "+ newLine()") {
		t.Fatalf("expected CallerAgent and DiffMeta preview in docked approval, got:\n%s", screen)
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl})
	if !decidedCalled || decided != overlay.ApprovalReject || h.view.Prompt.Active() {
		t.Fatalf("expected Ctrl+C to reject and dismiss docked approval, called=%v choice=%v active=%v", decidedCalled, decided, h.view.Prompt.Active())
	}
	delete(h.awaitingTaskApprovals, bgInfo.ID)

	// 2. Alt+T toggles task tracker visibility.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 't', Mod: term.ModAlt})
	if screen = render(); strings.Contains(screen, "≣ Tasks") {
		t.Fatalf("expected Alt+T to hide task tracker, got:\n%s", screen)
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 't', Mod: term.ModAlt})
	if screen = render(); !strings.Contains(screen, "≣ Tasks") {
		t.Fatalf("expected second Alt+T to show task tracker, got:\n%s", screen)
	}

	// 3. Collapsed failed task surfaces right-aligned "1 failed · /tasks" hint even when idle.
	bgInfo.Status = task.StatusFailed
	bgInfo.Error = "boom"
	todo.CompleteWorker(h.tracker, bgInfo)
	h.markTaskCompletionShown(bgInfo.ID, 0)
	h.refreshTracker()
	if screen = render(); !strings.Contains(screen, "1 failed") || !strings.Contains(screen, "/tasks") {
		t.Fatalf("expected collapsed failed task history hint above composer, got:\n%s", screen)
	}

	// 4. EventProgress ("Drafting command…") reactivates Wait even after BlockText stopped it.
	h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 1})
	h.applyOutboxEvent(sdkagent.InferenceUpdate{Delta: ai.Event{
		Type:  ai.EventBlockDelta,
		Block: ai.Block{Type: ai.BlockText, Text: "Let me check that."},
	}})
	if h.view.Wait.Active() {
		t.Fatalf("expected BlockText to stop Wait")
	}
	h.applyOutboxEvent(sdkagent.InferenceUpdate{Delta: ai.Event{
		Type:     ai.EventProgress,
		Progress: &ai.Progress{ToolName: "Bash"},
	}})
	if !h.view.Wait.Active() {
		t.Fatalf("expected EventProgress to reactivate Wait for Drafting command…")
	}
	if screen = render(); !strings.Contains(screen, "Drafting command…") {
		t.Fatalf("expected EventProgress label 'Drafting command…' on screen, got:\n%s", screen)
	}

	// 5. Retry replaces failed attempt partial output instead of duplicating it.
	h.applyOutboxEvent(sdkagent.InferenceEnd{Attempt: 1, Err: errors.New("transient 503")})
	h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 2})
	h.applyOutboxEvent(sdkagent.InferenceUpdate{Delta: ai.Event{
		Type:  ai.EventBlockDelta,
		Block: ai.Block{Type: ai.BlockText, Text: "Recovered reply."},
	}})
	screen = render()
	if strings.Contains(screen, "Let me check that.") {
		t.Fatalf("expected retry attempt 2 to drop failed attempt partial output, got:\n%s", screen)
	}
	if !strings.Contains(screen, "Recovered reply.") {
		t.Fatalf("expected retry attempt 2 text on screen, got:\n%s", screen)
	}

	h.pendingQueue.push("/theme", nil)
	h.cronQueue = []string{"background cron job"}
	h.refreshQueuePreview()
	h.applyOutboxEvent(core.TurnEnded{Result: core.Result{StopReason: core.StopCanceled}})
	if h.pendingQueue.len() != 0 {
		t.Fatalf("expected StopCanceled turn to drain pendingQueue, got %v", h.pendingQueue.texts())
	}
	if len(h.cronQueue) != 1 || h.cronQueue[0] != "background cron job" {
		t.Fatalf("expected StopCanceled turn to leave cronQueue untouched, got %v", h.cronQueue)
	}

	h.pendingQueue.push("/theme", nil)
	h.refreshQueuePreview()
	h.applyOutboxEvent(core.AgentStopped{Err: context.Canceled})
	if got := h.pendingQueue.texts(); len(got) != 1 || got[0] != "/theme" {
		t.Fatalf("expected AgentStopped(Canceled) to leave pendingQueue intact, got %v", got)
	}
}

func TestManualOnlySkillsPruneToolKeepSlashCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	skillDir := filepath.Join(cwd, ".san", "skills", "deploy")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: deploy\ndescription: Manual deploy\ndisable-model-invocation: true\n---\nDeploy steps.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	h, _ := newTestHost(t, 120, 30)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})
	h.cwd = cwd
	h.skills = skill.Load(skill.Options{CWD: cwd})

	if !h.effectiveDisabledTools()[tool.ToolSkill] {
		t.Fatal("Skill tool should be pruned when only disable-model-invocation skills exist")
	}
	if got := h.skills.ListEnabled(); len(got) != 1 || got[0].FullName() != "deploy" {
		t.Fatalf("ListEnabled() = %v, want [deploy] for slash commands", got)
	}
	if h.skills.PromptSection() != "" {
		t.Fatalf("PromptSection() = %q, want empty", h.skills.PromptSection())
	}
}
