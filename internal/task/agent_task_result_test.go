package task

import (
	"context"
	"strings"
	"testing"
)

func TestAgentTaskAppendOutputStillRetainsTail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	task := NewAgentTask("append", "agent", "append", ctx, cancel, "")
	task.AppendOutput([]byte("old output"))
	task.AppendOutput([]byte(strings.Repeat("x", maxOutputBufferSize) + "tail"))
	got := task.GetOutput()
	if len(got) != maxOutputBufferSize || !strings.HasSuffix(got, "tail") || strings.Contains(got, "old output") {
		t.Fatalf("append tail contract changed: bytes=%d", len(got))
	}
}

func TestForegroundAgentTaskSkipsLifecycle(t *testing.T) {
	observer := &testTaskObserver{}
	SetLifecycleHandler(observer)
	defer SetLifecycleHandler(nil)
	m := NewRunSet()
	ctx, cancel := context.WithCancel(WithSessionID(context.Background(), "session"))
	defer cancel()
	foreground := m.CreateForegroundAgentTask("foreground", "reviewer", "normal", ctx, cancel)
	foreground.Complete(nil)
	if len(observer.created) != 0 || len(observer.completed) != 0 {
		t.Fatalf("foreground emitted lifecycle: %+v", observer)
	}
}
