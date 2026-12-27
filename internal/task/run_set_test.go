package task

import (
	"context"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRunSet_CreateAndGet(t *testing.T) {
	m := NewRunSet()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, "echo", "test")
	cmd.Start()

	task := m.CreateBashTask(ctx, cmd, "echo test", "Test task", cancel)

	if task.ID == "" {
		t.Error("task ID should not be empty")
	}

	retrieved, ok := m.Get(task.ID)
	if !ok {
		t.Error("should find created task")
	}
	if retrieved.GetID() != task.ID {
		t.Error("retrieved task should match created task")
	}
}

func TestRunSet_GetNotFound(t *testing.T) {
	m := NewRunSet()

	_, ok := m.Get("nonexistent")
	if ok {
		t.Error("should not find nonexistent task")
	}
}

func TestRunSet_List(t *testing.T) {
	m := NewRunSet()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create multiple tasks
	for range 3 {
		cmd := exec.CommandContext(ctx, "echo", "test")
		cmd.Start()
		m.CreateBashTask(ctx, cmd, "echo test", "Test task", cancel)
	}

	tasks := m.List()
	if len(tasks) != 3 {
		t.Errorf("expected 3 tasks, got %d", len(tasks))
	}
}

func TestRunSet_ListRunning(t *testing.T) {
	m := NewRunSet()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create 3 tasks
	var tasks []*BashTask
	for range 3 {
		cmd := exec.CommandContext(ctx, "echo", "test")
		cmd.Start()
		task := m.CreateBashTask(ctx, cmd, "echo test", "Test task", cancel)
		tasks = append(tasks, task)
	}

	// Complete one task
	tasks[0].Complete(0, nil)

	running := m.ListRunning()
	if len(running) != 2 {
		t.Errorf("expected 2 running tasks, got %d", len(running))
	}
}

func TestRunSet_Remove(t *testing.T) {
	m := NewRunSet()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, "echo", "test")
	cmd.Start()

	task := m.CreateBashTask(ctx, cmd, "echo test", "Test task", cancel)
	taskID := task.ID

	m.Remove(taskID)

	_, ok := m.Get(taskID)
	if ok {
		t.Error("task should be removed")
	}
}

func TestRunSet_GenerateUniqueIDs(t *testing.T) {
	m := NewRunSet()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ids := make(map[string]bool)

	for range 100 {
		cmd := exec.CommandContext(ctx, "echo", "test")
		cmd.Start()
		task := m.CreateBashTask(ctx, cmd, "echo test", "Test task", cancel)

		if ids[task.ID] {
			t.Errorf("duplicate ID generated: %s", task.ID)
		}
		ids[task.ID] = true
	}
}

func TestRunSet_RegisterTask(t *testing.T) {
	m := NewRunSet()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, "echo", "test")
	cmd.Start()

	// Create task manually and register
	task := NewBashTask("manual-id", "echo test", "Manual task", cmd, cancel, "")
	m.RegisterTask(task)

	retrieved, ok := m.Get("manual-id")
	if !ok {
		t.Error("should find registered task")
	}
	if retrieved.GetID() != "manual-id" {
		t.Error("retrieved task should match registered task")
	}
}

func TestRunSet_TryCreateAgentTaskConcurrentUniqueness(t *testing.T) {
	m := NewRunSet()
	ctxA := WithSessionID(context.Background(), "session-a")
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := "Reviewer"
			if i%2 == 1 {
				name = "reviewer"
			}
			_, err := m.TryCreateForegroundAgentTask(NewID(), name, "check", ctxA, func() {})
			if err == nil {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Fatalf("concurrent duplicate starts succeeded %d times, want 1", got)
	}
	// Once the running agent finishes, starting a fresh one with the same name succeeds
	// with a strictly higher CreatedSeq and a distinct task ID.
	var first *AgentTask
	for _, bt := range m.List() {
		if at, ok := bt.(*AgentTask); ok && at.parentSessionID == "session-a" {
			first = at
			break
		}
	}
	if first == nil {
		t.Fatal("missing winning agent task")
	}
	first.Complete(nil)
	second, err := m.TryCreateForegroundAgentTask(NewID(), "reviewer", "fresh run", ctxA, func() {})
	if err != nil {
		t.Fatalf("expected fresh start after completion to succeed: %v", err)
	}
	if second.GetID() == first.GetID() || second.GetStatus().CreatedSeq <= first.GetStatus().CreatedSeq {
		t.Fatalf("fresh task did not get distinct ID and higher CreatedSeq: first=%+v second=%+v", first.GetStatus(), second.GetStatus())
	}
	// Same holds after Kill().
	if err := second.Kill(); err != nil {
		t.Fatal(err)
	}
	third, err := m.TryCreateAgentTask(NewID(), "reviewer", "after kill", ctxA, func() {})
	if err != nil {
		t.Fatalf("expected fresh start after kill to succeed: %v", err)
	}
	if third.GetStatus().CreatedSeq <= second.GetStatus().CreatedSeq {
		t.Fatalf("third task did not get higher CreatedSeq: second=%d third=%d", second.GetStatus().CreatedSeq, third.GetStatus().CreatedSeq)
	}
	// A different session may still register the same name while session-a's third is running.
	ctxB := WithSessionID(context.Background(), "session-b")
	if _, err := m.TryCreateAgentTask(NewID(), "reviewer", "other session", ctxB, func() {}); err != nil {
		t.Fatalf("different session rejected same agent name: %v", err)
	}
}
