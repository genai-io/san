// Model lifecycle: construction (newModel/newBaseModel), startup-time
// option application (--continue / --resume / --plugin-dir), plugin-change
// state reload, memory-context priming, task lifecycle wiring, and
// SessionEnd shutdown.
package tuilegacy

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/genai-io/san/internal/group"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
)

func newModel(opts setting.RunOptions) (*model, error) {
	base := newBaseModel()
	m := &base

	m.conv.OnNotice = m.recordNotice
	id := m.sessionID()
	group.BindSession(func() string { return id })
	m.userInput.Autopilot.SetMissionRefiner(m.missionRefine)
	m.userInput.Autopilot.SetConfigSource(func() setting.AutoPilotSettings { return m.env.AutoPilot })
	m.userInput.Autopilot.SetEngagedSource(m.autopilotEngaged)
	m.userInput.Autopilot.SetModelSource(m.autopilotModelRefs)
	m.userInput.Autopilot.SetEffortSource(m.autopilotModelEfforts)
	m.userInput.Settings.SetCompactionPreview(m.contextLimits)
	m.wireReminderProviders()
	if err := m.applyRunOptions(opts); err != nil {
		return nil, err
	}
	if _, err := m.openCurrentSession(); err != nil {
		return nil, err
	}
	m.wireTaskLifecycle(m.features.Hook)
	m.configureAsyncHookCallback()
	m.ensureMemoryContextLoaded()
	m.ReconfigureAgentTool()
	m.applyPersonaSkills()
	m.applyPersonaAgents()
	m.conv.AutoMemoryStore = m.autoMemoryStore()
	// After the run options: a -c / -r start has adopted its session's task
	// directory by now, and this is a no-op for it. Before, every resume left
	// an empty tasks/<startup-id>/ behind and kept writing there.
	m.initTaskStorage(m.sessionID())
	return m, nil
}

func newBaseModel() model {
	features := newAppFeatures()
	learnedStores := newLearnedStoreContext(appCwd, features.Setting)
	environment := newEnv(features.LLM, appCwd, features.Setting.IsGitRepo(appCwd))
	applyStartupSettings(&environment, features.Setting.Snapshot(), appCwd, features.Setting.AllowBypass(), features.Hook)
	m := model{
		userInput:        input.New(appCwd, defaultWidth, commandSuggestionMatcher(features.Command, features.Flow), selectorBindings(features, learnedStores)),
		conv:             chat.NewModel(defaultWidth),
		mainNotices:      make(chan mainNotice, 64),
		flowMain:         newFlowMainBridge(),
		mcpToolsChanged:  make(chan struct{}, 1),
		asyncHookQueue:   &asyncHookQueue{},
		env:              environment,
		features:         features,
		learnedStores:    learnedStores,
		judgeApprovals:   new(atomic.Int64),
		judgeEscalations: new(atomic.Int64),
		pendingDecisions: new(sync.Map),
		autopilot:        new(atomic.Pointer[autopilotSnapshot]),
	}
	m.bindMCPTools()
	return m
}

func selectorBindings(features appFeatures, learnedStores *learnedStoreContext) input.SelectorBindings {
	return input.SelectorBindings{
		AgentRegistry: features.Subagent, PersonaRegistry: features.Persona, SkillRegistry: features.Skill,
		MCPServers: features.MCP, PluginRegistry: features.Plugin, Setting: features.Setting,
		LoadDisabled: features.Setting.DisabledToolsAt, UpdateDisabled: features.Setting.UpdateDisabledToolAt,
		HeldOn: toolsHeldOn,
		Reflection: input.ReflectionSources{
			Workspace: learnedStores.Snapshot,
			Learned:   newLearnedSkillStore(learnedStores.Snapshot),
		},
	}
}

func applyStartupSettings(environment *env, settings *setting.Data, cwd string, allowBypass bool, hookEngine *hook.Engine) {
	if settings == nil {
		return
	}
	environment.ApplyDefaultPermissionMode(settings.StartupMode(), cwd, allowBypass)
	hookEngine.SetPermissionMode(environment.OperationModeName())
	environment.ShowContextBar = settings.ShowContextBar()
	environment.ShowGitBar = settings.ShowGitBar()
	environment.ThinkingDisplay = settings.ThinkingDisplayMode()
	environment.BashPreviewLines = settings.BashPreviewLineCount()
	environment.AgentPreviewLines = settings.AgentPreviewLineCount()
	environment.AutoPilot = settings.AutoPilot.Clone()
}

func (m *model) applyRunOptions(opts setting.RunOptions) error {
	if opts.PluginDir != "" {
		ctx := context.Background()
		if err := m.features.Plugin.LoadFromPath(ctx, opts.PluginDir); err != nil {
			return fmt.Errorf("failed to load plugins from %s: %w", opts.PluginDir, err)
		}
		if err := m.ReloadAfterPluginChange(); err != nil {
			return err
		}
	}

	if opts.Prompt != "" {
		m.env.initialPrompt = initialPromptMsg{text: opts.Prompt}
	}
	m.env.Version = opts.Version

	if opts.Persona != "" {
		if err := m.features.Persona.Validate(opts.Persona); err != nil {
			return err
		}
		if err := m.setActivePersona(opts.Persona); err != nil {
			return err
		}
	}

	if opts.NoSession {
		m.features.SessionStore = session.OpenMemoryStore("memory", m.env.CWD, m.env.CWD)
	}

	if opts.Continue && !opts.NoSession {
		if err := m.applyContinueOption(); err != nil {
			return err
		}
	}

	if opts.Resume && !opts.NoSession {
		if err := m.applyResumeOption(opts.ResumeID); err != nil {
			return err
		}
	}

	return nil
}

// ReloadAfterPluginChange rebuilds the state that plugins contribute to after
// the active plugin set changes — a --plugin-dir load at startup, or a /plugin
// install / uninstall mid-session. It reloads the project's feature services,
// re-merges plugin hooks, and re-wires the agent tool, persona, and reminders
// so the running session reflects the new set.
func (m *model) ReloadAfterPluginChange() error {
	// Plugins were just loaded by the caller; rebuild the project's feature
	// services (not the plugins themselves) and re-point at them.
	m.reloadProjectFeatures(m.env.CWD)

	m.syncSettingsToHookEngine()
	m.ReconfigureAgentTool()
	m.applyPersonaSkills()
	m.applyPersonaAgents()

	// Refresh skills/memory reminders so the LLM sees the updated skill set
	// in the next user message instead of waiting for the next conversation.
	m.features.Reminder.RequeueSystemReminders()

	return nil
}

func (m *model) applyContinueOption() error {
	if err := m.ensureSessionStore(); err != nil {
		return err
	}
	query := session.ListQuery{All: true, WithMessages: true, Limit: 200}
	for {
		page, err := m.features.SessionStore.List(context.Background(), query)
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			if item.Overview.Parent == "" && item.Err == nil {
				return m.loadSessionByID(item.Overview.SessionID)
			}
		}
		if page.Next == "" {
			return fmt.Errorf("no previous session to continue")
		}
		query.Cursor = page.Next
	}
}

func (m *model) applyResumeOption(id string) error {
	if err := m.ensureSessionStore(); err != nil {
		return err
	}
	if id != "" {
		return m.loadSessionByID(id)
	}
	m.userInput.Session.PendingSelector = true
	return nil
}

func (m *model) ensureMemoryContextLoaded() {
	if m.env.CachedUserInstructions != "" || m.env.CachedProjectInstructions != "" {
		return
	}
	m.refreshMemoryContext(m.env.CWD, "session_start")
}

func (m *model) wireTaskLifecycle(hookEngine hook.Handler) {
	if m.workerMu == nil {
		m.workerMu = new(sync.Mutex)
	}
	trackerSvc := m.features.Tracker

	fireHook := func(event hook.EventType, info task.TaskInfo) {
		if hookEngine == nil {
			return
		}
		hookEngine.ExecuteAsync(event, hook.HookInput{
			TaskID:          info.ID,
			TaskSubject:     taskSubject(info),
			TaskDescription: info.Description,
		})
	}

	task.SetLifecycleHandler(taskLifecycleFunc{
		onCreated: func(info task.TaskInfo) {
			m.workerMu.Lock()
			defer m.workerMu.Unlock()
			if info.ParentSessionID != "" && info.ParentSessionID != m.features.Task.SessionID() {
				return
			}
			fireHook(hook.TaskCreated, info)

			// The entry is born here rather than off the launching tool's
			// result, so that it exists before the task can possibly finish:
			// the manager notifies from inside CreateBashTask / RegisterTask,
			// while the goroutine that can complete the task is only started
			// afterwards. Reading it off the tool result instead let a
			// short-lived task complete an entry that did not exist yet.
			if info.OwnerAgentID == "" {
				todo.TrackWorker(trackerSvc, info)
				if info.Scheduler {
					msg := taskMessage(info, "running")
					m.notifyMain(mainNotice{SessionID: info.ParentSessionID, Display: msg.Content, FromAgent: true})
				}
			}
		},
		onCompleted: func(info task.TaskInfo) {
			m.workerMu.Lock()
			selected := info.ParentSessionID == "" || info.ParentSessionID == m.features.Task.SessionID()
			if selected {
				fireHook(hook.TaskCompleted, info)
				if info.OwnerAgentID == "" {
					todo.CompleteWorker(trackerSvc, info)
				}
			}
			m.workerMu.Unlock()

			// Child delivery is independent of the currently displayed main session.
			if info.OwnerAgentID == "" && !selected {
				return
			}
			if msg, ok := taskCompletionMessage(info); ok {
				if info.SchedulerManaged() && info.OwnerAgentID == "" {
					m.notifyMain(mainNotice{
						SessionID: info.ParentSessionID, Display: msg.Content, FromAgent: true,
						FinishedTaskID: info.ID, FinishedAttempt: info.Attempt,
					})
					return
				}
				if info.OwnerAgentID != "" {
					mail.SendCompletion(msg)
				} else {
					mail.Send(msg)
				}
			}
		},
	})
}

// notifyMain posts a broker-routed notice to the main loop and always reports it
// delivered. The broker's delivery contract forbids blocking, but a subagent
// completion is main's only signal that a background worker finished, so it
// must not be dropped: on a full channel we hand the notice to a short-lived
// goroutine that blocks on the send instead of discarding it. The Update loop
// drains continuously, so the goroutine settles promptly.
func (m *model) notifyMain(n mainNotice) bool {
	select {
	case m.mainNotices <- n:
	default:
		go func() { m.mainNotices <- n }()
	}
	return true
}

type taskLifecycleFunc struct {
	onCreated   func(task.TaskInfo)
	onCompleted func(task.TaskInfo)
}

func (f taskLifecycleFunc) TaskCreated(info task.TaskInfo)   { f.onCreated(info) }
func (f taskLifecycleFunc) TaskCompleted(info task.TaskInfo) { f.onCompleted(info) }

func (m *model) FireSessionEnd(reason string) {
	m.cancelAutopilot()
	m.cancelGroupControl()
	m.discardPendingMessages()
	m.closeUserPrompts()
	// Bounded for the same reason as runPromptSubmitHook: this runs on the
	// bubbletea goroutine while the user is quitting, and a SessionEnd hook
	// that blocks makes the quit itself look hung.
	ctx, cancel := context.WithTimeout(context.Background(), m.uiHookBudget())
	defer cancel()
	m.features.Hook.Execute(ctx, hook.SessionEnd, hook.HookInput{
		Reason: reason,
	})
	m.features.Hook.ClearSessionHooks()
	if m.fileWatcher != nil {
		m.fileWatcher.stop()
	}
	mail.Unregister(mail.Main)
}
