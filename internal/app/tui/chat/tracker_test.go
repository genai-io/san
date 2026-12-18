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

func TestTrackerAndWaitIndicatorReactToVerticalResizeAndVisibility(t *testing.T) {
	tr := NewTracker()
	items := []*todo.Item{
		{ID: "1", Subject: "Step 1", Status: todo.StatusInProgress},
		{ID: "2", Subject: "Step 2", Status: todo.StatusPending},
		{ID: "3", Subject: "Step 3", Status: todo.StatusPending},
		{ID: "4", Subject: "Step 4", Status: todo.StatusPending},
		{ID: "5", Subject: "Step 5", Status: todo.StatusPending},
	}
	tr.SetParams(TrackerListParams{Items: items, StreamActive: true})

	tall := tr.Render(tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 80, Height: 30}}, 80)
	short := tr.Render(tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 80, Height: 10}}, 80)
	tallAgain := tr.Render(tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 80, Height: 30}}, 80)
	if len(tall) <= len(short) || len(short) != 2 || len(tallAgain) != len(tall) {
		t.Fatalf("vertical-only resize clamp failed: tall=%d short=%d tallAgain=%d", len(tall), len(short), len(tallAgain))
	}

	w := NewWaitIndicator()
	w.Start("Compacting…")
	trackerVis := false
	w.SetVisibilityContext(func(tui.Size) (bool, bool) { return trackerVis, false })
	ctx := tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 80, Height: 24}}
	if rows := w.Render(ctx, 80); len(rows) == 0 || !strings.Contains(ansi.Strip(rows[0]), "Compacting…") {
		t.Fatalf("expected wait row when tracker hidden, got %#v", rows)
	}
	trackerVis = true
	if rows := w.Render(ctx, 80); len(rows) != 0 {
		t.Fatalf("stale wait cache returned rows after tracker became visible: %#v", rows)
	}
}

func TestTrackerProgressScalesWithTerminalWidth(t *testing.T) {
	tr := NewTracker()
	bg := &todo.Item{
		ID:              "1",
		Subject:         "同步示例服务配置变量",
		Status:          todo.StatusInProgress,
		StatusChangedAt: time.Now().Add(-94 * time.Second),
		Metadata:        map[string]any{"background_task_id": "t-demo"},
	}
	longProgress := "Bash(set -e repo=repos/example-service-deploy-workspace; svc=example-backend-api; cfg=$svc/staging/values.yaml; ./scripts/lint-config.sh --strict $repo/$svc -f $repo/$cfg && git -C $repo status)"
	tr.SetParams(TrackerListParams{
		Items:        []*todo.Item{bg},
		StreamActive: true,
		Executing:    func(*todo.Item) bool { return true },
		WorkerStatus: func(string) task.TaskInfo {
			return task.TaskInfo{ID: "t-demo", Status: task.StatusRunning, Progress: longProgress}
		},
	})

	narrow := ansi.Strip(tr.Render(tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 90, Height: 24}}, 90)[1])
	wide := ansi.Strip(tr.Render(tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 200, Height: 24}}, 200)[1])

	if ansi.Width(wide) <= ansi.Width(narrow)+50 {
		t.Fatalf("expected wide tracker row to show much more progress than narrow:\nnarrow (%d): %s\nwide (%d): %s", ansi.Width(narrow), narrow, ansi.Width(wide), wide)
	}
	if !strings.Contains(narrow, "…)") || !strings.Contains(wide, "…)") {
		t.Fatalf("expected truncated tool progress to preserve closing paren:\nnarrow: %s\nwide: %s", narrow, wide)
	}
	if !strings.Contains(wide, "values.yaml;") {
		t.Fatalf("expected wide tracker row to display past the old 60-char cutoff:\n%s", wide)
	}
	if ansi.Width(wide) > 200*87/100 {
		t.Fatalf("expected wide tracker row to respect ~85%% width budget, got width %d:\n%s", ansi.Width(wide), wide)
	}
}

func TestTrackerRunningItemKeepsProgressWhenSubjectFillsBudgetOn80Cols(t *testing.T) {
	tr := NewTracker()
	bg := &todo.Item{
		ID:              "1",
		Subject:         "Investigate flaky integration test in subagent",
		Status:          todo.StatusInProgress,
		StatusChangedAt: time.Now().Add(-94 * time.Second),
		Metadata:        map[string]any{"background_task_id": "t-demo"},
	}
	tr.SetParams(TrackerListParams{
		Items:        []*todo.Item{bg},
		StreamActive: true,
		Executing:    func(*todo.Item) bool { return true },
		WorkerStatus: func(string) task.TaskInfo {
			return task.TaskInfo{ID: "t-demo", Status: task.StatusRunning, Progress: "Bash(go test ./internal/subagent/...)"}
		},
	})

	row := ansi.Strip(tr.Render(tui.RenderContext{Theme: DarkTheme(), Viewport: tui.Size{Width: 80, Height: 24}}, 80)[1])
	if !strings.Contains(row, "Bash(") || !strings.Contains(row, "…)") {
		t.Fatalf("expected 80-col running tracker row to keep truncated progress instead of dropping it:\n%s", row)
	}
	if ansi.Width(row) > 80 {
		t.Fatalf("expected row to stay within 80 cols, got %d:\n%s", ansi.Width(row), row)
	}
}
