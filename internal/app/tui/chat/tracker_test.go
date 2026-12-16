package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

func TestTrackerPlanWorkersHistoryAndInlineStatus(t *testing.T) {
	tr := NewTracker()
	tr.SetInlineStatus(func(th *theme.Theme, maxW int) string {
		return th.Fg(th.Muted, "✦ Thinking")
	})

	planDone := &todo.Item{ID: "1", Subject: "Design", Status: todo.StatusCompleted}
	planOpen := &todo.Item{ID: "2", Subject: "Implement", ActiveForm: "Implementing", Status: todo.StatusInProgress, StatusChangedAt: time.Now().Add(-3 * time.Second)}
	bgRun := &todo.Item{
		ID: "3", Subject: "Run tests", Status: todo.StatusInProgress,
		Metadata: map[string]any{"background_task_id": "t-run"},
	}
	bgFailedDone := &todo.Item{
		ID: "4", Subject: "Old job", Status: todo.StatusCompleted,
		Metadata: map[string]any{
			"background_task_id":       "t-old",
			"background_status_detail": string(task.StatusFailed),
		},
	}

	tr.SetParams(TrackerListParams{
		Items:        []*todo.Item{planDone, planOpen, bgRun, bgFailedDone},
		StreamActive: true,
		Executing:    func(item *todo.Item) bool { return item.ID == "2" || item.ID == "3" },
		CompletionShown: func(id string) bool {
			return id == "t-old"
		},
		WorkerStatus: func(id string) task.TaskInfo {
			if id == "t-run" {
				return task.TaskInfo{ID: id, Status: task.StatusRunning, Progress: "go test ./..."}
			}
			return task.TaskInfo{}
		},
	})
	if !tr.Visible() {
		t.Fatal("expected tracker visible")
	}

	ctx := tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 100, Height: 30}}
	plain := ansi.Strip(strings.Join(tr.Render(ctx, 100), "\n"))
	for _, want := range []string{"Tasks (50%)", "Plan", "Background workers", "Implementing", "go test ./...", "/tasks · 1 failed"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in tracker:\n%s", want, plain)
		}
	}

	// Without a right-aligned history hint, inlineStatus renders flush-right on the header row.
	tr.SetParams(TrackerListParams{
		Items:        []*todo.Item{planDone, planOpen},
		StreamActive: true,
		Executing:    func(item *todo.Item) bool { return item.ID == "2" },
	})
	plainNoHistory := ansi.Strip(strings.Join(tr.Render(ctx, 100), "\n"))
	if !strings.Contains(plainNoHistory, "✦ Thinking") {
		t.Fatalf("missing inlineStatus in tracker:\n%s", plainNoHistory)
	}

	// When all items settle and stream is idle, tracker collapses and exposes ComposerHistory.
	tr.SetParams(TrackerListParams{
		Items:           []*todo.Item{bgFailedDone},
		StreamActive:    false,
		CompletionShown: func(string) bool { return true },
	})
	if tr.Visible() {
		t.Fatal("expected tracker hidden when only announced completed background task remains")
	}
	if tr.ComposerHistory() != "1 failed" {
		t.Fatalf("ComposerHistory = %q, want %q", tr.ComposerHistory(), "1 failed")
	}
}
