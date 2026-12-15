package tui

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
)

func TestDockRhythmZeroJumpAndMergedTaskStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 110, 26)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})

	renderLines := func() []string {
		h.Engine().RequestRender()
		h.Engine().RenderNow()
		return ht.ScreenLines()
	}
	findRow := func(lines []string, needle string) int {
		for i, l := range lines {
			if strings.Contains(l, needle) {
				return i
			}
		}
		return -1
	}

	// 1. Running background task + explicit wait phase ("Drafting command…"):
	// wait phase folds flush-right into the "≣ Tasks" header row with zero extra row.
	h.streaming = true
	info := task.TaskInfo{
		ID:              "bg-dock-1",
		Type:            task.TaskTypeBash,
		Status:          task.StatusRunning,
		ParentSessionID: h.session.ID(),
		Description:     "Run make test",
		Command:         "make test",
	}
	todo.TrackWorker(h.tracker, info)
	h.refreshTracker()
	h.layout.Wait.StartProgress(chat.FormatToolProgressLabel("Bash"), 2458)

	linesBeforeQueue := renderLines()
	tasksRowBefore := findRow(linesBeforeQueue, "≣ Tasks")
	draftRowBefore := findRow(linesBeforeQueue, "Drafting command…")
	if tasksRowBefore < 0 || draftRowBefore != tasksRowBefore {
		t.Fatalf("expected Drafting command… merged onto ≣ Tasks header row (tasks=%d, draft=%d):\n%s",
			tasksRowBefore, draftRowBefore, strings.Join(linesBeforeQueue, "\n"))
	}
	if !strings.HasPrefix(linesBeforeQueue[tasksRowBefore], " ≣ Tasks") {
		t.Fatalf("expected ≣ Tasks aligned on symmetric 1-col inset, got %q", linesBeforeQueue[tasksRowBefore])
	}
	if !strings.Contains(linesBeforeQueue[tasksRowBefore], "2.4 KB") {
		t.Fatalf("expected streaming byte size on merged header row, got %q", linesBeforeQueue[tasksRowBefore])
	}

	// 2. Queueing 2 follow-up prompts renders a 1-row pill ABOVE Tasks with 1 blank
	// breathing row, and Tasks stays anchored on the exact same screen Y (zero jump!).
	h.layout.Queue.SetItems([]string{"顺便帮我查一下 CI", "再看一下 PR 状态"})
	linesWithQueue := renderLines()
	tasksRowAfter := findRow(linesWithQueue, "≣ Tasks")
	queueRow := findRow(linesWithQueue, "Queued")
	if tasksRowAfter != tasksRowBefore {
		t.Fatalf("Tasks jumped vertically when queueing messages: before=%d after=%d\n%s",
			tasksRowBefore, tasksRowAfter, strings.Join(linesWithQueue, "\n"))
	}
	if queueRow < 0 || queueRow != tasksRowAfter-2 {
		t.Fatalf("expected compact Queued pill 2 rows above Tasks (1 blank breathing row), queue=%d tasks=%d:\n%s",
			queueRow, tasksRowAfter, strings.Join(linesWithQueue, "\n"))
	}
	if strings.TrimSpace(linesWithQueue[queueRow+1]) != "" {
		t.Fatalf("expected blank breathing row between Queued pill and Tasks, got %q", linesWithQueue[queueRow+1])
	}
	if !strings.Contains(linesWithQueue[queueRow], "+1 more queued") {
		t.Fatalf("expected '+1 more queued' in compact pill, got %q", linesWithQueue[queueRow])
	}

	// 3. Expanded queue selection (↑ navigation) shows selectable rows cleanly.
	h.layout.Queue.SetSelectIdx(1)
	linesExpanded := renderLines()
	if row := findRow(linesExpanded, "再看一下 PR 状态"); row < 0 {
		t.Fatalf("expected expanded queue selection to display second prompt:\n%s", strings.Join(linesExpanded, "\n"))
	}
	h.layout.Queue.SetSelectIdx(-1)

	// 4. Without Tasks, Queued pill + explicit Wait keep a 1-row breathing gap.
	info.Status = task.StatusCompleted
	todo.CompleteWorker(h.tracker, info)
	h.markTaskCompletionShown(info.ID, 0)
	h.refreshTracker()
	linesWaitQueue := renderLines()
	qRow := findRow(linesWaitQueue, "Queued")
	wRow := findRow(linesWaitQueue, "Drafting command…")
	if qRow < 0 || wRow < 0 || wRow != qRow+2 || strings.TrimSpace(linesWaitQueue[qRow+1]) != "" {
		t.Fatalf("expected 1 blank breathing row between Queued pill (%d) and Wait (%d):\n%s",
			qRow, wRow, strings.Join(linesWaitQueue, "\n"))
	}
}
