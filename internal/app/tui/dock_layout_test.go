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

	// 2. Queueing 2 follow-up prompts renders both rows directly ABOVE Tasks with 1 blank
	// breathing row, and Tasks stays anchored on the exact same screen Y (zero jump!).
	h.layout.Queue.SetItems([]string{"顺便帮我查一下 CI", "再看一下 PR 状态"})
	linesWithQueue := renderLines()
	tasksRowAfter := findRow(linesWithQueue, "≣ Tasks")
	firstQueueRow := findRow(linesWithQueue, "顺便帮我查一下 CI")
	secondQueueRow := findRow(linesWithQueue, "再看一下 PR 状态")
	if tasksRowAfter != tasksRowBefore {
		t.Fatalf("Tasks jumped vertically when queueing messages: before=%d after=%d\n%s",
			tasksRowBefore, tasksRowAfter, strings.Join(linesWithQueue, "\n"))
	}
	if firstQueueRow < 0 || secondQueueRow != firstQueueRow+1 || secondQueueRow != tasksRowAfter-2 {
		t.Fatalf("expected 2 stacked queued rows 2 rows above Tasks (1 blank breathing row), first=%d second=%d tasks=%d:\n%s",
			firstQueueRow, secondQueueRow, tasksRowAfter, strings.Join(linesWithQueue, "\n"))
	}
	if strings.TrimSpace(linesWithQueue[secondQueueRow+1]) != "" {
		t.Fatalf("expected blank breathing row between queued rows and Tasks, got %q", linesWithQueue[secondQueueRow+1])
	}
	if !strings.HasPrefix(linesWithQueue[firstQueueRow], "❭ ") || !strings.HasPrefix(linesWithQueue[secondQueueRow], "❭ ") {
		t.Fatalf("expected queued rows to start with prompt glyph '❭ ', got %q / %q", linesWithQueue[firstQueueRow], linesWithQueue[secondQueueRow])
	}
	if strings.Contains(linesWithQueue[firstQueueRow], "Queued") || strings.Contains(linesWithQueue[secondQueueRow], "Queued") {
		t.Fatalf("expected queued rows to omit leading 'Queued' label, got %q / %q", linesWithQueue[firstQueueRow], linesWithQueue[secondQueueRow])
	}
	if !strings.Contains(linesWithQueue[secondQueueRow], "↑ edit") {
		t.Fatalf("expected edit hint on last queued row, got %q", linesWithQueue[secondQueueRow])
	}

	// 3. Expanded queue selection (↑ navigation) shows selectable rows cleanly.
	h.layout.Queue.SetSelectIdx(1)
	linesExpanded := renderLines()
	if row := findRow(linesExpanded, "再看一下 PR 状态"); row < 0 {
		t.Fatalf("expected expanded queue selection to display second prompt:\n%s", strings.Join(linesExpanded, "\n"))
	}
	h.layout.Queue.SetSelectIdx(-1)

	// 4. Without Tasks, queued rows + explicit Wait keep a 1-row breathing gap.
	info.Status = task.StatusCompleted
	todo.CompleteWorker(h.tracker, info)
	h.markTaskCompletionShown(info.ID, 0)
	h.refreshTracker()
	linesWaitQueue := renderLines()
	qRow := findRow(linesWaitQueue, "再看一下 PR 状态")
	wRow := findRow(linesWaitQueue, "Drafting command…")
	if qRow < 0 || wRow < 0 || wRow != qRow+2 || strings.TrimSpace(linesWaitQueue[qRow+1]) != "" {
		t.Fatalf("expected 1 blank breathing row between last queued row (%d) and Wait (%d):\n%s",
			qRow, wRow, strings.Join(linesWaitQueue, "\n"))
	}
}
