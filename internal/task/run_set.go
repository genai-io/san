package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// gracefulStopTimeout is how long a Stop'd task gets to exit on its own
// before Kill escalates. Named because BackgroundTask.Stop's contract points
// at it: implementers rely on this escalation instead of enforcing their own
// deadline.
const gracefulStopTimeout = 2 * time.Second

// RunSet tracks background bash and subagent tasks.
//
// Nothing prunes tasks: they are kept for the life of the process, because
// TaskOutput resolves a task ID through this map and has no fallback to the
// output file on disk, so forgetting one would mean answering "task not
// found" for work the model ran minutes ago. What each task holds is bounded
// instead, by appendCapped.
type RunSet struct {
	work      sync.WaitGroup
	active    atomic.Int64
	mu        sync.RWMutex
	tasks     map[string]BackgroundTask
	nextSeq   uint64
	outputDir string
	sessionID string
}

// NewRunSet creates a new *RunSet.
func NewRunSet() *RunSet {
	return &RunSet{
		tasks: make(map[string]BackgroundTask),
	}
}

// CreateBashTask creates and registers a new bash task
func (m *RunSet) CreateBashTask(ctx context.Context, cmd *exec.Cmd, command, description string, cancel context.CancelFunc) *BashTask {
	id := NewID()
	task := NewBashTask(id, command, description, cmd, cancel, m.outputPath(id))
	task.parentSessionID = m.ownerSession(ctx)
	task.ownerAgentID = OwnerAgentIDFromContext(ctx)
	m.RegisterTask(task)
	return task
}

// CreateAgentTask creates and registers an agent-backed background task using
// this run set's output store.
func (m *RunSet) CreateAgentTask(id, agentName, description string, ctx context.Context, cancel context.CancelFunc) *AgentTask {
	task := NewAgentTask(id, agentName, description, ctx, cancel, m.outputPath(id))
	task.parentSessionID = m.ownerSession(ctx)
	m.RegisterTask(task)
	return task
}

// TryCreateAgentTask atomically checks that no running agent with the same name
// (case-insensitive) exists in the same parent session, then registers the new
// background agent task. Completed, failed, or killed agents do not block
// starting a fresh instance with the same name.
func (m *RunSet) TryCreateAgentTask(id, agentName, description string, ctx context.Context, cancel context.CancelFunc) (*AgentTask, error) {
	owner := m.ownerSession(ctx)
	t := NewAgentTask(id, agentName, description, ctx, cancel, m.outputPath(id))
	t.parentSessionID = owner
	if err := m.registerUniqueAgent(t); err != nil {
		return nil, err
	}
	notifyTaskCreated(t.GetStatus())
	return t, nil
}

func (m *RunSet) registerUniqueAgent(t *AgentTask) error {
	trimmed := strings.TrimSpace(t.AgentName)
	m.mu.Lock()
	defer m.mu.Unlock()
	if trimmed != "" {
		for _, existing := range m.tasks {
			if existing.GetType() != TaskTypeAgent {
				continue
			}
			info := existing.GetStatus()
			sameOwner := t.parentSessionID == "" || info.ParentSessionID == "" || info.ParentSessionID == t.parentSessionID
			if sameOwner && info.Status == StatusRunning && strings.EqualFold(strings.TrimSpace(info.AgentName), trimmed) {
				return fmt.Errorf("agent %q is already running; use action=\"continue\" to steer it, or pick a different name", trimmed)
			}
		}
	}
	m.nextSeq++
	t.createdSeq = m.nextSeq
	m.tasks[t.GetID()] = t
	return nil
}

// SetOutputDir changes only this run set's output store. Multiple run sets can
// therefore coexist without redirecting one another's task logs.
func (m *RunSet) SetOutputDir(dir string) error {
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.outputDir = dir
	m.mu.Unlock()
	return nil
}

// outputPath is where a task's log lives, or "" when output is not persisted.
// The task creates the file itself, outside the registry lock.
func (m *RunSet) outputPath(taskID string) string {
	m.mu.RLock()
	dir := m.outputDir
	m.mu.RUnlock()
	if dir == "" || taskID == "" {
		return ""
	}
	return filepath.Join(dir, taskID+".log")
}

// RegisterTask registers an existing task
func (m *RunSet) RegisterTask(task BackgroundTask) {
	m.mu.Lock()
	if at, ok := task.(*AgentTask); ok && at.createdSeq == 0 {
		m.nextSeq++
		at.createdSeq = m.nextSeq
	}
	m.tasks[task.GetID()] = task
	m.mu.Unlock()

	notifyTaskCreated(task.GetStatus())
}

// NewID mints a short random task ID. Exported because callers that create
// a task through this run set need the id before the task exists.
func NewID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// Get retrieves a task by ID
func (m *RunSet) Get(id string) (BackgroundTask, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	task, ok := m.tasks[id]
	return task, ok
}

// List returns all tasks
func (m *RunSet) List() []BackgroundTask {
	m.mu.RLock()
	defer m.mu.RUnlock()

	tasks := make([]BackgroundTask, 0, len(m.tasks))
	for _, t := range m.tasks {
		tasks = append(tasks, t)
	}
	return tasks
}

// ListRunning returns all running tasks
func (m *RunSet) ListRunning() []BackgroundTask {
	m.mu.RLock()
	defer m.mu.RUnlock()

	tasks := make([]BackgroundTask, 0)
	for _, t := range m.tasks {
		if t.IsRunning() {
			tasks = append(tasks, t)
		}
	}
	return tasks
}

// HasRunning reports whether any task is running. Callers that only need the
// answer should prefer it over len(ListRunning()), which allocates a slice of
// every running task to be measured and thrown away.
func (m *RunSet) HasRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	for _, t := range m.tasks {
		if t.IsRunning() {
			return true
		}
	}
	return false
}

// IsRunning reports whether the task with this ID exists and is running.
func (m *RunSet) IsRunning(id string) bool {
	t, ok := m.Get(id)
	return ok && t.IsRunning()
}

// Remove drops a task from the run set. Production code never calls it — see
// RunSet for why tasks are otherwise kept forever. It exists so that tests
// sharing the process-global run set can put it back as they found it.
func (m *RunSet) Remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tasks, id)
}

// Kill terminates a task by ID
func (m *RunSet) Kill(id string) error {
	m.mu.RLock()
	task, ok := m.tasks[id]
	m.mu.RUnlock()

	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}

	if !task.IsRunning() {
		return fmt.Errorf("task already completed: %s", id)
	}
	if agent, ok := task.(*AgentTask); ok {
		return m.KillAttempt(id, agent.GetStatus().Attempt)
	}

	// Try graceful stop first
	if err := task.Stop(); err != nil {
		// If stop fails, try kill
		return task.Kill()
	}

	// Wait for graceful exit with timeout
	timer := time.NewTimer(gracefulStopTimeout)
	defer timer.Stop()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if !task.IsRunning() {
				return nil
			}
		case <-timer.C:
			// Graceful stop timed out, force kill
			return task.Kill()
		}
	}
}

// CreateForegroundAgentTask retains a session without background lifecycle notices.
func (m *RunSet) CreateForegroundAgentTask(id, name, description string, ctx context.Context, cancel context.CancelFunc) *AgentTask {
	t := NewAgentTask(id, name, description, ctx, cancel, m.outputPath(id))
	t.parentSessionID = m.ownerSession(ctx)
	t.foreground = true
	m.mu.Lock()
	m.nextSeq++
	t.createdSeq = m.nextSeq
	m.tasks[id] = t
	m.mu.Unlock()
	return t
}

// TryCreateForegroundAgentTask atomically enforces per-session agent name
// uniqueness before registering a foreground agent task.
func (m *RunSet) TryCreateForegroundAgentTask(id, name, description string, ctx context.Context, cancel context.CancelFunc) (*AgentTask, error) {
	t := NewAgentTask(id, name, description, ctx, cancel, m.outputPath(id))
	t.parentSessionID = m.ownerSession(ctx)
	t.foreground = true
	if err := m.registerUniqueAgent(t); err != nil {
		return nil, err
	}
	return t, nil
}
