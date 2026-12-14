// Hook-forwarding model methods and related helpers.
// These methods use m.features.Hook to fire lifecycle events,
// replacing the former env hook methods that used singletons directly.
package tuilegacy

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"

	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
)

func (m *model) fireStopFailureHook(lastAssistantContent string, err error) {
	m.features.Hook.ExecuteAsync(hook.StopFailure, hook.HookInput{
		LastAssistantMessage: lastAssistantContent,
		Error:                err.Error(),
		StopHookActive:       m.features.Hook.StopHookActive(),
	})
}

func (m *model) executeStartupHooks(ctx context.Context) hook.HookOutcome {
	m.features.Hook.ExecuteAsync(hook.Setup, hook.HookInput{
		Trigger: "init",
	})
	// A session ID exists even for a new session; restored messages are what
	// mark a resume.
	source := "startup"
	if len(m.conv.Messages) > 0 {
		source = "resume"
	}
	return m.features.Hook.Execute(ctx, hook.SessionStart, hook.HookInput{
		Source: source,
		Model:  m.env.GetModelID(),
	})
}

// pendingStopHook identifies the pending decision and its session/runtime.
type pendingStopHook struct {
	session *session.Session
	outbox  <-chan core.Event
}

type stopHookResultMsg struct {
	pending *pendingStopHook
	Blocked bool
	Reason  string
	Err     error
	Result  core.Result
}

func (m *model) fireIdleHooksCmd(result core.Result) tea.Cmd {
	pending := &pendingStopHook{session: m.features.Session, outbox: m.AgentOutbox()}
	m.pendingStopHook = pending
	check := runtime.NewStopCheck(m.features.Hook, core.LastAssistantChatContent(m.conv.Messages))
	return func() tea.Msg {
		decision := check.Run(context.Background())
		return stopHookResultMsg{pending: pending, Blocked: decision.Blocked, Reason: decision.Reason, Err: decision.Err, Result: result}
	}
}

// defaultUIHookBudget bounds a hook that the bubbletea goroutine waits on.
//
// The engine's own default is 600 seconds (hook.defaultTimeout), which suits a
// detached hook. Applied to a gate sitting between a keypress and the submit it
// means a hook that blocks — a network call, an unreachable host, a stray
// `read` — takes the entire UI with it for ten minutes: nothing repaints, and
// Esc and Ctrl+C queue up behind the very loop that would dispatch them.
//
// The cap applies even to a hook that configured a longer timeout of its own.
// That configuration is reasonable for a hook running off the UI goroutine; on
// this path it amounts to asking for a frozen terminal. A hook cut short fails
// open — the engine logs it, and the user's prompt is not blocked because their
// hook hung. A deployment with a legitimately slow gate can raise the budget
// via the hookUITimeout setting (see uiHookBudget).
const defaultUIHookBudget = 5 * time.Second

// uiHookBudget resolves the deadline for a hook the bubbletea goroutine waits
// on. It honors the hookUITimeout setting so a legitimately slow prompt gate can
// raise it, falling back to defaultUIHookBudget for an empty, unparseable, or
// non-positive value.
func (m *model) uiHookBudget() time.Duration {
	if raw := m.features.Setting.HookUITimeout(); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return defaultUIHookBudget
}

func (m *model) runPromptSubmitHook(ctx context.Context, prompt string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, m.uiHookBudget())
	defer cancel()

	return runtime.RunPromptSubmitHook(ctx, prompt, m.features.Hook, m.features.Reminder)
}

func (m *model) switchProvider(p llm.Provider) {
	m.env.LLMProvider = p
	m.features.LLM.SetProvider(p)
	apphook.Bind(m.features.Hook, p, m.features.Session, m.env.GetModelID())
}

func (m *model) refreshMemoryContext(cwd, loadReason string) {
	files := system.LoadMemoryFiles(cwd)
	for _, f := range files {
		m.features.Hook.ExecuteAsync(hook.InstructionsLoaded, hook.HookInput{
			FilePath:   f.Path,
			MemoryType: memoryTypeForLevel(f.Level),
			LoadReason: loadReason,
		})
	}
	m.env.CachedUserInstructions, m.env.CachedProjectInstructions = system.FormatInstructions(files)
}

// syncSettingsToHookEngine hands the engine the current settings with plugin
// hooks folded in.
//
// The merge has to happen on the snapshot that is actually passed on. Settings
// .Snapshot() deep-copies on every call, so merging into a separate one — as
// both reload paths used to — writes the plugin hooks into a clone that is
// immediately discarded, and the engine receives a clean copy with none of
// them. A plugin's hooks then stopped firing after any cwd change or plugin
// install, silently. init.go gets this right by binding the snapshot first;
// doing the merge here means a caller cannot get it wrong.
func (m *model) syncSettingsToHookEngine() {
	settings := m.features.Setting.Snapshot()
	plugin.MergePluginHooksIntoSettings(settings)
	m.features.Hook.SetSettings(settings)
}

func memoryTypeForLevel(level string) string {
	switch level {
	case "global":
		return "User"
	case "local":
		return "Local"
	default:
		return "Project"
	}
}
