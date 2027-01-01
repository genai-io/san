package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/filecache"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/setting/trust"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/fs"
	_ "github.com/genai-io/san/internal/tool/register"
	"github.com/genai-io/sdk-go/pkg/ai/auth"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// Options configures the interactive TUI Host.
type Options struct {
	Run           setting.RunOptions
	Mode          tui.Mode
	Terminal      term.Terminal       // nil uses term.NewTTY()
	ImageProtocol *ansi.ImageProtocol // nil auto-detects on TTY (respecting SAN_IMAGE_PROTOCOL)
}

// Host is the single-owner interactive TUI host that wires San's runtime,
// session, permissions, and commands onto tui.App.
type Host struct {
	engine            *tui.App
	view              *View
	runOpts           setting.RunOptions
	cwd               string
	mode              setting.OperationMode
	startupMode       setting.OperationMode
	thinking          chat.ThinkingMode
	bashPreviewLines  int
	agentPreviewLines int
	expanded          bool
	showBar           bool
	showGitBar        bool
	modeHint          bool // shows "(shift+tab to cycle)" briefly on startup
	pendingQueue      promptQueue

	// Feature handles
	settings     *setting.Settings
	sessionPerms *setting.SessionPermissions
	llmConn      *llm.Conn
	store        *llm.Store
	sessions     *session.Store
	session      *session.Session
	runtime      *runtime.Runtime
	tools        *tool.Registry
	hooks        *hook.Engine
	hooksMu      sync.RWMutex
	skills       *skill.Registry
	subagents    *subagent.Registry
	commands     *command.Registry
	tasks        *task.RunSet
	cron         *cron.Scheduler
	tracker      *todo.Store
	mcp          *mcp.ServerSet
	plugins      *plugin.Registry
	personas     *persona.Registry
	reminders    *reminder.Queue
	fileCache    *filecache.Cache
	fileViews    *fs.FileViews

	// Active conversation state (UI goroutine owned)
	router                    *llm.Router
	provider                  llm.Provider
	currentModel              *llm.CurrentModelInfo
	activeRoute               string
	activeRouteReason         string
	autoAnnounced             bool
	lastDisplayedModel        string
	routeState                llm.RouteSessionState
	thinkingEffort            string
	thinkingKeywordActive     bool
	thinkingKeywordPrev       string
	disabledTools             map[string]bool
	autoPilot                 setting.AutoPilotSettings
	cachedUserInstructions    string
	cachedProjectInstructions string
	workerMu                  sync.Mutex
	pendingPrompts            []func()
	sessionBgCtx              context.Context
	sessionBgCancel           context.CancelFunc
	compacting                bool
	compactCancel             context.CancelFunc
	compactSeq                uint64
	branchSummarizing         bool
	branchSummarizeCancel     context.CancelFunc
	branchSummarizeSeq        uint64
	routing                   bool
	routeCancel               context.CancelFunc
	routeCleanup              func()
	routeSeq                  uint64
	autoFast                  autoFastState
	autoVoice                 autoVoiceState
	gitStatus                 git.GitStatus
	gitPollInFlight           bool
	gitPollPending            bool
	contextTokens             int
	cost                      llm.CostTotal
	streaming                 bool
	activeAssistant           *chat.AssistantMessage
	lastFailedAssistant       *chat.AssistantMessage
	activeTools               map[string]*chat.ToolCall
	activeSideNotes           []*chat.SideNote
	allTools                  []*chat.ToolCall
	allDeskToolGroups         []*chat.DeskToolGroup
	allEnvelopes              []*chat.Envelope
	allDeskInbounds           []*chat.DeskInbound
	allAssistants             []*chat.AssistantMessage
	allCompacts               []*chat.CompactBoundary
	maxTranscriptNodes        int
	trimTranscriptTrigger     int
	hardTranscriptNodes       int
	trimmedNodes              int
	trimNotice                *chat.Annotation
	agentIdentities           map[string]chat.AgentDisplay
	nextAgentColor            int
	taskCompletionsShown      map[string]bool
	awaitingTaskApprovals     map[string]bool
	activeOverlay             *tui.OverlayHandle
	activeOverlayComp         tui.Component
	activeAutopilot           *overlay.Autopilot
	termSize                  term.Size
	outboxCancel              context.CancelFunc
	activeOutbox              <-chan core.Event
	permCancel                context.CancelFunc
	mcpConnectCancel          context.CancelFunc
	spinnerStop               chan struct{}
	quotaStop                 chan struct{}
	copilotQuota              copilotQuotaState
	chatgptUsage              chatgptUsageState
	fetchCopilotQuotaFn       func(context.Context) (llm.CopilotQuota, error)
	fetchChatGPTUsageFn       func(context.Context) (auth.CodexUsage, error)
	lastCtrlC                 time.Time
	statusMsg                 string
	statusSeq                 uint64

	// Autopilot runtime state
	autopilotSnap           atomic.Pointer[autopilotSnapshot]
	autopilotReq            *autopilotRequest
	autopilotDeciding       bool
	autopilotContinuations  int
	autopilotRecoveries     int
	autopilotOfferDismissed bool
	beforeGoal              *setting.AutoPilotSettings
	judgeApprovals          atomic.Int64
	judgeEscalations        atomic.Int64
	pendingDecisions        sync.Map
	isGit                   bool

	// /loop cron, /desk, images, and background reflection state
	cronQueue               []string
	cronStop                chan struct{}
	dsk                     deskWorkerState
	deskMode                *deskHostState
	running                 atomic.Bool
	wasStarted              atomic.Bool
	terminal                term.Terminal
	pendingImages           map[int]core.Attachment
	nextImageID             int
	memoryUpdate            *memoryUpdateReq
	autoSkill               autoSkillState
	skillUsedThisTurn       bool
	updateInstalled         string
	updateFailedVer         string
	updateFailedErr         error
	promptSuggestCancel     context.CancelFunc
	stopHookSeq             uint64
	agentDisabledToolsSig   string
	agentDisableImages      bool
	agentAutoMemory         runtime.AutoMemoryConfig
	agentSubagentAutoSelect bool
	agentReloadPending      bool
	toolExposureMu          sync.RWMutex
	mcpExposureLocked       mcp.ExposureMode
	deferredLocked          map[string]bool
	personaOverride         string
	compressions            int
	unfocusedSince          time.Time
	recap                   recapState
	asyncHooks              asyncHookQueue
	fileWatchCancel         context.CancelFunc
	fileWatchDone           chan struct{}
	watchPaths              map[string]time.Time
	watchMu                 sync.Mutex
	activeTaskViewer        *overlay.ListPanel
	activeTaskViewerBuild   func() []overlay.ListRow
	copyText                func(string)
}

// Run initializes San's services and runs the tui-go interactive Host.
func Run(opts Options) (runErr error) {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := initServices(cwd); err != nil {
		return err
	}
	defer func() {
		if shutErr := task.Default().Shutdown(); shutErr != nil {
			runErr = errors.Join(runErr, shutErr)
		}
		if srv := mcp.Default(); srv != nil {
			if mcpErr := srv.Close(); mcpErr != nil {
				runErr = errors.Join(runErr, mcpErr)
			}
		}
	}()

	host, err := NewHost(cwd, opts)
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, host.Close())
	}()

	err = host.Run(context.Background())
	if host.engine != nil && host.engine.Mode() == tui.ModeFullscreen {
		if transcript := host.renderExitTranscript(); transcript != "" {
			fmt.Print(transcript)
		}
	}
	if host.updateFailedErr != nil {
		fmt.Printf("\nAuto-update to v%s failed: %v\nRun `san update` to retry.\n", host.updateFailedVer, host.updateFailedErr)
	}
	th := chat.DarkTheme()
	if host.engine != nil && host.engine.Theme() != nil {
		th = host.engine.Theme()
	}
	if hint := renderExitHintFor(host.session, host.cwd, host.activeProfile().DeskSessionStore, th); hint != "" {
		fmt.Println()
		fmt.Println(hint)
		fmt.Println()
	}
	return err
}

func initServices(cwd string) error {
	setting.Initialize(setting.Options{CWD: cwd})
	llm.Initialize()

	_ = plugin.Initialize(context.Background(), plugin.Options{CWD: cwd})
	source := ext.Plugin{Registry: plugin.Default()}
	skill.Initialize(skill.Options{CWD: cwd, PluginSkillPaths: source.SkillPaths})
	persona.Initialize(cwd)
	command.Initialize(command.Options{
		CWD:                cwd,
		PluginCommandPaths: source.CommandPaths,
		DynamicProviders:   []func() []command.Info{skillCommandInfos, mcpPromptCommandInfos},
	})
	_ = subagent.Initialize(subagent.Options{CWD: cwd, PluginAgentPaths: source.AgentPaths})
	_ = mcp.Initialize(mcp.Options{CWD: cwd, PluginServers: source.MCPServers})

	runtime.Initialize()
	_ = task.Initialize(task.Options{})
	cron.Initialize(cron.Options{
		StoragePath: filepath.Join(confdir.Dir(cwd), "scheduled_tasks.json"),
	})
	_ = cron.Default().LoadDurable()
	fs.SetEnvProvider(plugin.PluginEnv)
	plugin.SetRootProvider(func() string { return runtime.Default().PluginRoot() })
	hookSettings := setting.Default().Snapshot()
	plugin.MergePluginHooksIntoSettings(hookSettings)
	hook.Initialize(hook.Options{
		Settings:    hookSettings,
		CWD:         cwd,
		ModelID:     llm.Default().ModelID(),
		EnvProvider: plugin.PluginEnv,
	})
	return nil
}

// NewHost constructs a wired Host without starting the event loop (also used
// directly in headless tests).
func NewHost(cwd string, opts Options) (*Host, error) {
	profile := &defaultRuntimeProfile
	if opts.Run.DeskMode == setting.DeskModeHost {
		profile = &deskRuntimeProfile
	}
	var store *session.Store
	var err error
	if opts.Run.NoSession {
		store = session.OpenMemoryStore("memory", cwd, cwd)
	} else if profile.DeskSessionStore {
		store, err = session.OpenNamedStore(context.Background(), "desk", cwd)
		if err != nil {
			return nil, err
		}
	} else {
		store, err = session.OpenStore(context.Background(), cwd)
		if err != nil {
			return nil, err
		}
	}
	if opts.Run.PluginDir != "" && plugin.Default() != nil {
		if err := plugin.Default().LoadFromPath(context.Background(), opts.Run.PluginDir); err != nil {
			log.Logger().Warn("load plugin dir", zap.String("dir", opts.Run.PluginDir), zap.Error(err))
		} else {
			source := ext.Plugin{Registry: plugin.Default()}
			skill.Initialize(skill.Options{CWD: cwd, PluginSkillPaths: source.SkillPaths})
			command.Initialize(command.Options{
				CWD:                cwd,
				PluginCommandPaths: source.CommandPaths,
				DynamicProviders:   []func() []command.Info{skillCommandInfos, mcpPromptCommandInfos},
			})
			_ = subagent.Initialize(subagent.Options{CWD: cwd, PluginAgentPaths: source.AgentPaths})
			_ = mcp.Initialize(mcp.Options{CWD: cwd, PluginServers: source.MCPServers})
			if hook.DefaultEngine() != nil && setting.Default() != nil {
				hookSettings := setting.Default().Snapshot()
				plugin.MergePluginHooksIntoSettings(hookSettings)
				hook.DefaultEngine().SetSettings(hookSettings)
			}
		}
	}
	personaOverride := ""
	if opts.Run.Persona != "" && persona.Default() != nil {
		if err := persona.Default().Validate(opts.Run.Persona); err != nil {
			return nil, err
		}
		personaOverride = opts.Run.Persona
	}
	untrustedFindings := trust.ReviewAndTrustIfClean(cwd)
	llmStore := llm.Default().Store()
	if llmStore == nil {
		llmStore, _ = llm.NewStoreForCwd(cwd)
	}

	tasks := task.Default()
	settings := setting.Default()
	showBar := false
	showGitBar := true
	opMode := setting.ModeNormal
	thinkingMode := chat.ThinkingCollapsed
	bashPreview := 4
	agentPreview := 4
	var autoPilot setting.AutoPilotSettings
	var disabledTools map[string]bool
	if settings != nil {
		disabledTools = settings.DisabledTools()
		if snap := settings.Snapshot(); snap != nil {
			showBar = snap.ShowContextBar()
			showGitBar = snap.ShowGitBar()
			if m := snap.StartupMode(); m != "" {
				opMode = setting.OperationModeFromString(m)
				if opMode == setting.ModeBypassPermissions && !settings.AllowBypass() {
					opMode = setting.ModeNormal
				}
			}
			switch snap.ThinkingDisplayMode() {
			case setting.ThinkingDisplayFull:
				thinkingMode = chat.ThinkingExpanded
			case setting.ThinkingDisplayHidden:
				thinkingMode = chat.ThinkingHidden
			default:
				thinkingMode = chat.ThinkingCollapsed
			}
			bashPreview = snap.BashPreviewLineCount()
			agentPreview = snap.AgentPreviewLineCount()
			autoPilot = snap.AutoPilot.Clone()
		}
	}
	showGitBar = showGitBar && profile.GitBar
	h := &Host{
		runOpts:               opts.Run,
		cwd:                   cwd,
		mode:                  opMode,
		startupMode:           opMode,
		thinking:              thinkingMode,
		bashPreviewLines:      bashPreview,
		agentPreviewLines:     agentPreview,
		showBar:               showBar,
		showGitBar:            showGitBar,
		modeHint:              true,
		settings:              settings,
		sessionPerms:          setting.NewSessionPermissions(),
		llmConn:               llm.Default(),
		store:                 llmStore,
		sessions:              store,
		runtime:               runtime.Default(),
		tools:                 tool.Default(),
		hooks:                 hook.DefaultEngine(),
		skills:                skill.Default(),
		subagents:             subagent.Default(),
		commands:              command.Default(),
		tasks:                 tasks,
		cron:                  cron.Default(),
		tracker:               todo.NewStoreWithTasks(tasks),
		mcp:                   mcp.Default(),
		plugins:               plugin.Default(),
		personas:              persona.Default(),
		reminders:             reminder.NewQueue(),
		fileCache:             filecache.New(),
		fileViews:             fs.NewFileViews(),
		disabledTools:         disabledTools,
		autoPilot:             autoPilot,
		isGit:                 setting.IsGitRepo(cwd),
		activeTools:           make(map[string]*chat.ToolCall),
		agentIdentities:       make(map[string]chat.AgentDisplay),
		taskCompletionsShown:  make(map[string]bool),
		awaitingTaskApprovals: make(map[string]bool),
		pendingImages:         make(map[int]core.Attachment),
		personaOverride:       personaOverride,
		terminal:              opts.Terminal,
	}
	desk.BindSession(func() string {
		if h.session == nil {
			return ""
		}
		return h.session.ID()
	})
	h.sessionPerms.AddWorkingDirectory(cwd)
	h.applyOperationMode(opMode)

	// Resolve saved provider/model or explicit env-only --model override.
	h.resolveInitialModel(llmStore)

	h.copyText = func(text string) {
		seq := []byte(ansi.OSC52(text))
		if opts.Terminal != nil {
			_, _ = opts.Terminal.Write(seq)
		} else {
			_, _ = os.Stdout.Write(seq)
			go writeSystemClipboard(text)
		}
		h.showStatus(fmt.Sprintf("Copied %d chars", len([]rune(text))))
	}

	welcome := chat.NewWelcome(cwd)
	h.view = newView(welcome, chat.ComposerOptions{
		OnSubmit:          h.Submit,
		OnChange:          h.updateSlashSuggestions,
		OnInterrupt:       h.Interrupt,
		OnCycleMode:       h.CycleOperationMode,
		OnPopQueuedPrompt: h.popQueuedPrompt,
		OnScrollToBottom:  h.scrollToBottom,
		OnPasteImage:      h.pasteImageFromClipboard,
		OnPasteText:       h.pasteImageFromPath,
		OnAcceptMission:   h.acceptMissionOffer,
		OnCopy:            h.copyText,
		Completer:         h.completeCommand,
	})
	h.view.showGitBar = showGitBar
	h.loadInputHistory(cwd)

	initialTheme := chat.DarkTheme()
	if setting.LoadTheme() == "light" {
		initialTheme = chat.LightTheme()
	}

	imgProto := opts.ImageProtocol
	if imgProto == nil {
		if raw := os.Getenv("SAN_IMAGE_PROTOCOL"); raw != "" {
			if p, ok := ansi.ParseImageProtocol(raw); ok {
				imgProto = &p
			}
		}
	}

	h.engine = tui.New(tui.Options{
		Terminal:      newFocusInterceptTerminal(opts.Terminal, h.onTerminalFocus, h.onTerminalResize),
		Mode:          opts.Mode,
		ExitOutput:    tui.ExitClean,
		ClearOnShrink: false,
		Theme:         initialTheme,
		ImageProtocol: imgProto,
		OnColorScheme: func(dark bool) {
			if dark {
				h.engine.SetTheme(chat.DarkTheme())
			} else {
				h.engine.SetTheme(chat.LightTheme())
			}
			h.refreshStatus()
		},
		OnCopy: h.copyText,
		OnOpenURL: func(url string) {
			_ = launcher.OpenURL(url)
		},
	})
	h.engine.SetRoot(h.view.Root)
	h.engine.SetFocus(h.view.Composer)
	h.engine.OnKey(h.handleGlobalKey)

	if err := h.openOrResumeSession(context.Background()); err != nil {
		if h.runOpts.ResumeID != "" {
			return nil, err
		}
		log.Logger().Warn("tui session open fallback", zap.Error(err))
	}
	if h.isDeskHost() {
		if err := h.initDeskHost(); err != nil {
			_ = h.closeActiveSession()
			if h.sessions != nil {
				_ = h.sessions.Close()
				h.sessions = nil
			}
			desk.BindSession(nil)
			return nil, err
		}
	} else {
		h.autoJoinDeskIfConfigured()
	}
	h.wireMCPToolsChanged()
	h.wireReminderProviders()
	h.refreshMemoryContext(cwd, "session_start")
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	h.wireTaskLifecycle()
	h.configureAsyncHookCallback()
	h.bindSessionLifecycle()
	h.rebuildAutopilotJudge()
	h.refreshMissionOffer()
	if len(untrustedFindings) > 0 {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("%s is not trusted, so its configuration is off:\n- %s\nRun /trust to turn it on.",
			setting.TrustKey(cwd), strings.Join(untrustedFindings, "\n- ")))
	}
	h.refreshStatus()
	h.syncVoiceComposer()
	return h, nil
}

// Engine exposes the underlying tui.App for tests.
func (h *Host) Engine() *tui.App { return h.engine }

// View exposes the root View for tests.
func (h *Host) View() *View { return h.view }

func (h *Host) isRunning() bool {
	return h != nil && h.running.Load()
}

// runDeskAsync executes blocking off-UI work (such as external terminal CLI calls)
// in a background goroutine while the TUI is running, marshaling the returned UI
// callback back onto the engine loop. In headless unit tests (!isRunning), it
// runs synchronously.
func (h *Host) runDeskAsync(work func() func()) {
	if !h.isRunning() {
		if apply := work(); apply != nil {
			apply()
		}
		return
	}
	go func() {
		apply := work()
		if apply == nil || h.engine == nil || !h.isRunning() {
			return
		}
		h.engine.Update(func() {
			if !h.isRunning() {
				return
			}
			apply()
		})
	}()
}

// Run starts the spinner loop, optional initial prompt, and blocks on tui.App.Run.
func (h *Host) Run(ctx context.Context) error {
	h.wasStarted.Store(true)
	h.running.Store(true)
	defer h.running.Store(false)
	h.executeStartupHooks()
	h.startSpinnerLoop()
	defer h.stopSpinnerLoop()
	h.startQuotaLoop()
	defer h.stopQuotaLoop()
	h.startCronLoop()
	defer h.stopCronLoop()
	h.startAutoUpdate()
	h.autoConnectMCP()
	h.startDeskPolling()
	defer h.stopDeskPolling()
	h.startDeskHostLoops()
	defer h.stopDeskHostLoops()
	if h.sessions != nil {
		store := h.sessions
		cleanCtx, cleanCancel := context.WithTimeout(ctx, 5*time.Second)
		cleanDone := make(chan struct{})
		go func() {
			defer close(cleanDone)
			_, _ = store.Clean(cleanCtx, session.CleanOptions{})
		}()
		defer func() {
			cleanCancel()
			<-cleanDone
		}()
	}
	h.refreshStatus()
	if h.shouldPollGit() {
		h.pollGitBarAsync()
	}
	// Clear the transient startup mode hint after 5 seconds (matching original San).
	time.AfterFunc(5*time.Second+50*time.Millisecond, func() {
		h.engine.Update(func() {
			if !h.modeHint {
				return
			}
			h.modeHint = false
			h.refreshStatus()
			h.redraw()
		})
	})

	if h.runOpts.Resume && h.runOpts.ResumeID == "" {
		h.engine.Update(func() { h.openSessionPicker() })
	} else if strings.TrimSpace(h.runOpts.Prompt) != "" {
		prompt := strings.TrimSpace(h.runOpts.Prompt)
		h.engine.Update(func() { h.Submit(prompt) })
	}

	return h.engine.Run(ctx)
}

func (h *Host) sessionBackgroundContext() context.Context {
	if h.sessionBgCtx == nil {
		h.sessionBgCtx, h.sessionBgCancel = context.WithCancel(context.Background())
	}
	return h.sessionBgCtx
}

func (h *Host) cancelSessionBackgroundContext() {
	if h.sessionBgCancel != nil {
		h.sessionBgCancel()
		h.sessionBgCancel = nil
		h.sessionBgCtx = nil
	}
}

func (h *Host) cancelSessionBackground() {
	h.stopAllVoice()
	h.cancelSessionBackgroundContext()
	h.cancelCompaction()
	h.cancelBranchSummary()
	h.cancelPendingRoute()
	h.cancelAutopilot()
	h.cancelMemoryUpdate()
	h.teardownAutoSkill()
	h.clearPromptSuggestion()
	h.resetRecap()
}

func (h *Host) closeActiveSession() error {
	if h.session == nil {
		return nil
	}
	sess := h.session
	h.session = nil
	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = sess.DiscardCompletions(drainCtx)
	return sess.Close()
}

// Close tears down background pumps, runtime, and session recording cleanly.
func (h *Host) Close() error {
	h.stopPumps()
	if h.mcpConnectCancel != nil {
		h.mcpConnectCancel()
		h.mcpConnectCancel = nil
	}
	h.stopQuotaLoop()
	h.stopCronLoop()
	h.cancelSessionBackground()
	h.stopFileWatcher()
	mail.Unregister(mail.Main)
	task.SetLifecycleHandler(nil)
	h.exitDesk()
	desk.BindSession(nil)
	var err error
	if h.runtime != nil && h.runtime.Active() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err = errors.Join(err, h.runtime.Stop(stopCtx))
		cancel()
	}
	h.executeShutdownHooks()
	err = errors.Join(err, h.closeActiveSession())
	if h.sessions != nil {
		err = errors.Join(err, h.sessions.Close())
		h.sessions = nil
	}
	return err
}

func (h *Host) handleGlobalKey(e term.KeyEvent) bool {
	// Any keypress immediately stops TTS playback and cancels pending spoken briefs.
	h.bargeInVoiceSpeech()
	// If transcript text is currently selected (e.g. mouse drag in fullscreen mode
	// on Windows/Linux/macOS), Ctrl+C copies the selection instead of clearing the
	// composer draft, interrupting a turn, cancelling a docked prompt, or exiting.
	if key := e.String(); strings.EqualFold(key, "ctrl+c") || strings.EqualFold(key, "ctrl+shift+c") {
		if h.view != nil && h.view.Composer != nil {
			if sel := h.view.Composer.Selection(); sel != "" {
				h.view.Composer.ClearSelection()
				h.copyText(sel)
				return true
			}
		}
		if h.engine != nil && h.engine.CopySelection() {
			h.engine.ClearSelection()
			return true
		}
	}
	// While a modal overlay or docked turn prompt is active, let it receive
	// keys directly (including Ctrl+C on docked Approval/Question prompts so
	// they reject/cancel cleanly instead of stranding a dead prompt on screen).
	// Still allow Ctrl+Y to cancel an active voice session as defense-in-depth.
	if (h.promptActive() || h.activeOverlay != nil) && h.autoVoice.phase != voiceIdle && strings.EqualFold(e.String(), "ctrl+y") {
		h.cancelVoice(h.voiceCancelMessage())
		return true
	}
	if h.promptActive() {
		if h.handleDeskPromptActiveKey(e) {
			return true
		}
		return false
	}
	if h.activeOverlay != nil {
		if e.String() == "ctrl+c" {
			h.dismissOverlay()
			h.engine.RequestRender()
			return true
		}
		return false
	}
	if h.handleVoiceKey(e) {
		return true
	}
	if h.handleDeskGlobalKey(e) {
		return true
	}
	switch e.String() {
	case "ctrl+c":
		// Clear a non-empty draft before interrupting a streaming turn (matching tuilegacy).
		if h.view.Composer.Text() != "" {
			h.view.Composer.SetText("")
			h.view.Suggestions.Clear()
			h.clearPendingImages()
			return true
		}
		if h.streaming || h.compacting || h.branchSummarizing || h.autopilotDeciding {
			h.Interrupt()
			return true
		}
		now := time.Now()
		if !h.lastCtrlC.IsZero() && now.Sub(h.lastCtrlC) < time.Second {
			h.engine.Quit()
			return true
		}
		h.lastCtrlC = now
		h.showStatus("Press Ctrl+C again to exit")
		return true

	case "ctrl+d":
		if h.view.Composer.Text() == "" {
			h.engine.Quit()
			return true
		}
		return false

	case "ctrl+f":
		h.engine.StartSearch()
		return true

	case "ctrl+p":
		h.openCommandPalette()
		return true

	case "ctrl+t":
		h.CycleThinkingEffort()
		return true

	case "alt+t":
		h.view.hideTracker = !h.view.hideTracker
		h.redraw()
		return true

	case "ctrl+e":
		h.ToggleToolsExpanded()
		return true

	case "ctrl+o":
		if !h.streaming && len(h.allTools) == 0 && len(h.allEnvelopes) == 0 && len(h.allDeskInbounds) == 0 && !h.hasFoldableCompact() && !h.memberPageHasExpandables() {
			h.openSessionPicker()
			return true
		}
		h.ToggleToolsExpanded()
		return true

	case "ctrl+u":
		if h.pendingQueue.clear() > 0 {
			h.refreshQueuePreview()
			h.redraw()
			return true
		}
		return false

	case "ctrl+l":
		h.resetConversation()
		return true

	case "alt+up":
		h.engine.JumpPrevPrompt()
		return true

	case "alt+down":
		h.engine.JumpNextPrompt()
		return true
	}
	return false
}

// ToggleTUIMode switches live between ModeFullscreen and ModeInline.
func (h *Host) ToggleTUIMode() {
	if !h.activeProfile().ScreenModeToggle {
		if msg := h.activeProfile().disabledCommandReason("mode"); msg != "" {
			h.addAnnotation(chat.AnnotationInfo, msg)
		}
		return
	}
	if h.engine.Mode() == tui.ModeFullscreen {
		h.engine.SetMode(tui.ModeInline)
	} else {
		h.engine.SetMode(tui.ModeFullscreen)
	}
	h.redraw()
}

func (h *Host) hasFoldableCompact() bool {
	for _, cb := range h.allCompacts {
		if cb.Foldable() {
			return true
		}
	}
	return false
}

func (h *Host) memberPageHasExpandables() bool {
	if !h.deskViewingMemberPage() || h.view == nil || h.view.Document == nil {
		return false
	}
	for _, c := range h.view.Document.Children() {
		switch node := c.(type) {
		case *chat.ToolCall, *chat.Envelope, *chat.DeskInbound:
			return true
		case *chat.CompactBoundary:
			if node.Foldable() {
				return true
			}
		}
	}
	return false
}

// ToggleToolsExpanded expands or collapses every ToolCall in the conversation
// history in place.
func (h *Host) ToggleToolsExpanded() {
	h.expanded = !h.expanded
	for _, tc := range h.allTools {
		tc.SetExpanded(h.expanded)
	}
	for _, grp := range h.allDeskToolGroups {
		grp.SetExpanded(h.expanded)
	}
	for _, env := range h.allEnvelopes {
		env.SetExpanded(h.expanded)
	}
	for _, msg := range h.allDeskInbounds {
		msg.SetExpanded(h.expanded)
	}
	for _, cb := range h.allCompacts {
		cb.SetExpanded(h.expanded)
	}
	if h.deskViewingMemberPage() && h.view != nil && h.view.Document != nil {
		for _, c := range h.view.Document.Children() {
			switch node := c.(type) {
			case *chat.ToolCall:
				node.SetExpanded(h.expanded)
			case *chat.Envelope:
				node.SetExpanded(h.expanded)
			case *chat.DeskInbound:
				node.SetExpanded(h.expanded)
			case *chat.CompactBoundary:
				node.SetExpanded(h.expanded)
			}
		}
	}
	h.redraw()
}

// CycleThinkingDisplay toggles collapsed -> expanded -> hidden across all
// historical and active assistant messages.
func (h *Host) CycleThinkingDisplay() {
	switch h.thinking {
	case chat.ThinkingCollapsed:
		h.thinking = chat.ThinkingExpanded
	case chat.ThinkingExpanded:
		h.thinking = chat.ThinkingHidden
	default:
		h.thinking = chat.ThinkingCollapsed
	}
	for _, am := range h.allAssistants {
		am.SetThinkingMode(h.thinking)
	}
	h.engine.RequestRender()
}

// applyOperationMode updates Host.mode, syncs SessionPermissions, and notifies hooks.
func (h *Host) applyOperationMode(mode setting.OperationMode) {
	h.mode = mode
	if h.sessionPerms != nil {
		h.sessionPerms.SetMode(mode)
	}
	if h.hooks != nil {
		h.hooks.SetPermissionMode(mode.PersistenceName())
	}
	h.syncDeskState()
}

// resumeOperationMode restores a session's recorded mode without allowing a
// session file to escalate into bypassPermissions or dontAsk.
func resumeOperationMode(recorded string, startup setting.OperationMode) setting.OperationMode {
	if recorded == "" {
		return startup
	}
	switch mode := setting.OperationModeFromString(recorded); mode {
	case setting.ModeAutoAccept, setting.ModeAutoPilot:
		return mode
	case setting.ModeBypassPermissions, setting.ModeDontAsk:
		return startup
	default:
		return setting.ModeNormal
	}
}

func (h *Host) cancelCompaction() {
	h.compactSeq++
	if h.compactCancel != nil {
		h.compactCancel()
		h.compactCancel = nil
	}
	if h.compacting {
		h.compacting = false
		if h.view != nil && h.view.Wait != nil {
			h.view.Wait.Stop()
		}
	}
}

func (h *Host) cancelBranchSummary() {
	h.branchSummarizeSeq++
	if h.branchSummarizeCancel != nil {
		h.branchSummarizeCancel()
		h.branchSummarizeCancel = nil
	}
	if h.branchSummarizing {
		h.branchSummarizing = false
		if h.view != nil && h.view.Wait != nil {
			h.view.Wait.Stop()
		}
	}
}

func (h *Host) cancelPendingRoute() {
	h.routeSeq++
	if h.routeCancel != nil {
		h.routeCancel()
		h.routeCancel = nil
	}
	if cleanup := h.routeCleanup; cleanup != nil {
		h.routeCleanup = nil
		cleanup()
	}
	h.routing = false
}

func (h *Host) currentHooks() *hook.Engine {
	h.hooksMu.RLock()
	defer h.hooksMu.RUnlock()
	return h.hooks
}

func (h *Host) shutdownSessionHooks() {
	if hooks := h.currentHooks(); hooks != nil {
		hooks.Shutdown()
	}
}

func (h *Host) modelRouter() *llm.Router {
	if h.router == nil {
		h.router = llm.NewRouter(h.store, func() *setting.Data {
			if h.settings == nil {
				return nil
			}
			return h.settings.Snapshot()
		})
	}
	return h.router
}

func (h *Host) mainTarget() llm.ResolvedModel {
	if h.provider == nil || h.currentModel == nil {
		return llm.ResolvedModel{}
	}
	return llm.ResolvedModel{
		Provider:       h.provider,
		ProviderID:     h.currentModel.Provider,
		AuthMethod:     h.currentModel.AuthMethod,
		ModelID:        h.currentModel.ModelID,
		ThinkingEffort: h.effectiveThinkingEffort(),
	}
}

func (h *Host) routeSlot(slot setting.ModelSlot, override ...setting.ModelConfig) (llm.ResolvedModel, error) {
	var ov setting.ModelConfig
	if len(override) > 0 {
		ov = override[0]
	}
	return h.modelRouter().Route(context.Background(), llm.RouteRequest{
		Slot:                slot,
		Override:            ov,
		Fallback:            h.mainTarget(),
		DefaultLowestEffort: slot == setting.SlotReflectRecall || slot == setting.SlotSuggest,
	})
}

func (h *Host) activeMainSlot() setting.ModelSlot {
	if h != nil && h.isDeskHost() {
		return setting.SlotDesk
	}
	return setting.SlotMain
}

func (h *Host) persistThinkingEffort(effort string) {
	if h.currentModel == nil {
		return
	}
	if h.isDeskHost() {
		ref := llm.FormatModelRef(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID)
		if h.activeRoute != "" {
			ref = h.activeRoute
		}
		if err := setting.UpdateModelSlotAt(setting.SlotDesk, setting.ModelConfig{Model: ref, Effort: effort}, setting.ScopeUser); err == nil {
			h.reloadSettingsLive()
		}
		return
	}
	if h.store != nil {
		_ = h.store.SetThinkingEffortFor(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID, effort)
	}
}

func (h *Host) savedThinkingEffort(store *llm.Store, model *llm.CurrentModelInfo) string {
	if h.isDeskHost() && model != nil && model.ModelID != "" {
		if cfg := setting.UserModelSlot(setting.SlotDesk); !cfg.IsZero() && cfg.Effort != "" && modelConfigMatchesCurrent(cfg.Model, model) {
			return cfg.Effort
		}
	}
	if store == nil || model == nil || model.ModelID == "" {
		return ""
	}
	return store.ThinkingEffortFor(model.Provider, model.AuthMethod, model.ModelID)
}

func modelConfigMatchesCurrent(ref string, model *llm.CurrentModelInfo) bool {
	if model == nil || strings.TrimSpace(ref) == "" {
		return false
	}
	parsed, err := llm.ParseModelRef(ref)
	if err != nil || parsed.ModelID == "" {
		return false
	}
	if !strings.EqualFold(parsed.ModelID, model.ModelID) {
		return false
	}
	if parsed.Provider != "" && parsed.Provider != model.Provider {
		return false
	}
	if parsed.AuthMethod != "" && model.AuthMethod != "" && parsed.AuthMethod != model.AuthMethod {
		return false
	}
	return true
}

func (h *Host) effectiveThinkingEffort() string {
	if h.currentModel == nil {
		return h.thinkingEffort
	}
	selected := h.thinkingEffort
	if selected == "" {
		selected = h.savedThinkingEffort(h.store, h.currentModel)
	}
	if resolved := llm.ResolveThinkingEffortForModel(h.provider, h.store, h.currentModel, selected); resolved != "" {
		return resolved
	}
	return h.thinkingEffort
}

func (h *Host) syncEffectiveThinkingEffort() {
	if h.currentModel == nil || h.thinkingKeywordActive {
		return
	}
	effort := h.effectiveThinkingEffort()
	if effort == h.thinkingEffort {
		return
	}
	h.thinkingEffort = effort
	if h.runtime != nil {
		h.runtime.SetThinkingEffort(effort)
	}
}

func (h *Host) applyThinkingEffort(effort string, userExplicit bool) {
	if userExplicit {
		h.thinkingKeywordActive = false
		h.thinkingKeywordPrev = ""
	}
	h.thinkingEffort = effort
	if h.activeRoute != "" && h.routeState.RouteName == h.activeRoute && h.routeState.Active.Provider != nil {
		h.routeState.Active.ThinkingEffort = effort
		h.routeState.ActiveCandidate = setting.ModelConfig{}
	}
	if h.runtime != nil {
		h.runtime.SetThinkingEffort(effort)
	}
	h.refreshStatus()
	h.syncDeskState()
	h.redraw()
}

func (h *Host) restoreThinkingKeywordOverride() {
	if !h.thinkingKeywordActive {
		return
	}
	prev := h.thinkingKeywordPrev
	h.thinkingKeywordActive = false
	h.thinkingKeywordPrev = ""
	h.applyThinkingEffort(prev, false)
}

// resetSessionScopedState isolates session-scoped permissions, read-before-modify
// stamps, and file cache across /clear, /resume, and /fork.
func (h *Host) resetSessionScopedState() {
	h.restoreThinkingKeywordOverride()
	h.routeState = llm.RouteSessionState{}
	h.activeRouteReason = ""
	h.autoAnnounced = false
	h.lastDisplayedModel = ""
	h.autoFast.reset()
	h.stopAllVoice()
	h.toolExposureMu.Lock()
	h.mcpExposureLocked = ""
	h.deferredLocked = nil
	h.toolExposureMu.Unlock()
	h.sessionPerms = setting.NewSessionPermissions()
	h.sessionPerms.AddWorkingDirectory(h.cwd)
	h.applyOperationMode(h.mode)
	h.fileViews = fs.NewFileViews()
	if h.fileCache != nil {
		h.fileCache.Clear()
	}
}

// CycleOperationMode cycles Default -> Accept Edits -> Autopilot -> YOLO.
func (h *Host) CycleOperationMode() {
	if h.isDeskHost() {
		h.cycleDeskAutonomy()
		return
	}
	allowBypass := h.settings != nil && h.settings.AllowBypass()
	h.modeHint = false
	h.applyOperationMode(h.mode.NextWithBypass(allowBypass))
	_ = setting.UpdateLastOperationMode(h.mode)
	h.refreshAutopilotSnapshot()
	h.refreshMissionOffer()
	h.refreshStatus()
	h.redraw()
}

func (h *Host) toggleTheme() {
	if h.engine.Theme().Appearance == theme.AppearanceDark {
		h.engine.SetTheme(chat.LightTheme())
		_ = setting.SaveTheme("light")
	} else {
		h.engine.SetTheme(chat.DarkTheme())
		_ = setting.SaveTheme("dark")
	}
	h.redraw()
}

func (h *Host) redraw() {
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) showStatus(message string) {
	h.statusSeq++
	seq := h.statusSeq
	h.statusMsg = message
	h.refreshStatus()
	h.redraw()
	time.AfterFunc(2500*time.Millisecond, func() {
		h.engine.Update(func() {
			if h.statusSeq != seq {
				return
			}
			h.statusMsg = ""
			h.refreshStatus()
			h.redraw()
		})
	})
}

func (h *Host) popQueuedPrompt() (string, bool) {
	item, ok := h.pendingQueue.pop()
	if !ok {
		return "", false
	}
	h.restoreQueuedImages(item.images)
	h.refreshQueuePreview()
	h.redraw()
	return item.text, true
}

func (h *Host) scrollToBottom() {
	if h.view != nil && h.view.Transcript != nil {
		h.view.Transcript.ScrollToBottom()
		h.refreshStatus()
		h.engine.RequestRepaint()
	}
}

func (h *Host) physicalModelDisplayName() string {
	if h.currentModel == nil {
		return ""
	}
	phys := h.currentModel.ModelID
	if h.store != nil {
		if name := h.store.CachedModelDisplayName(h.currentModel.ModelID); name != "" {
			phys = name
		}
	}
	return phys
}

func (h *Host) modelDisplayName() string {
	phys := h.physicalModelDisplayName()
	if phys == "" {
		if h.activeRoute != "" {
			return h.activeRoute
		}
		return ""
	}
	if h.activeRoute != "" {
		return fmt.Sprintf("%s → %s", h.activeRoute, phys)
	}
	return phys
}

func (h *Host) refreshStatus() {
	if h.view == nil {
		return
	}
	hasUnread := h.streaming && h.view.Transcript != nil && !h.view.Transcript.PinnedBottom()
	deskSelf, deskOnline, deskHold, deskWaiting := h.deskStatusSnapshot()
	maxOutput := h.sessionMaxOutput()
	window, _ := chat.GetContextLimits(h.store, h.currentModel, maxOutput)
	threshold := 0
	if h.settings != nil && window > 0 {
		threshold = chat.GetCompactionThreshold(h.settings.Compaction(), h.store, h.currentModel, maxOutput)
	}
	hookStatus := ""
	if h.hooks != nil {
		hookStatus = h.hooks.CurrentStatusMessage()
	}
	autoActive := setting.IsAutoModel(h.activeRoute)
	modelName := h.modelDisplayName()
	if autoActive {
		modelName = h.physicalModelDisplayName()
	}
	autoPending := autoActive && !h.autoAnnounced && h.contextTokens == 0 && modelName != ""
	if h.view.Wait != nil && !h.routing {
		if autoActive && !autoPending && modelName != "" {
			h.view.Wait.SetModel(modelName)
		} else {
			h.view.Wait.SetModel("")
		}
	}
	voiceEnabled := h.voiceModeEnabled()
	voiceAvail := h.voiceAvailable()
	voiceUnavailable := ""
	if voiceEnabled && !voiceAvail {
		voiceUnavailable = h.voiceUnavailableReason()
	}
	h.view.StatusBar.Update(chat.Status{
		OperationMode:       h.mode,
		ModeHint:            h.modeHint,
		AutoActive:          autoActive,
		AutoPending:         autoPending,
		ModelName:           modelName,
		RouteReason:         h.activeRouteReason,
		Thinking:            h.effectiveThinkingEffort(),
		Message:             h.statusMsg,
		HasUnreadOutput:     hasUnread,
		ContextTokens:       h.contextTokens,
		ContextWindow:       window,
		Cost:                h.cost,
		ShowBar:             h.showBar,
		SubscriptionUsage:   h.subscriptionUsageLabel(),
		AutopilotThinking:   h.autopilotDeciding,
		JudgeApprovals:      h.judgeApprovals.Load(),
		JudgeEscalations:    h.judgeEscalations.Load(),
		CompactionThreshold: threshold,
		Compressions:        h.compressions,
		HookStatusMessage:   hookStatus,
		DeskSelf:            deskSelf,
		DeskOnline:          deskOnline,
		DeskHold:            deskHold,
		DeskWaiting:         deskWaiting,
		DeskAutonomy:        h.deskAutonomyLabel(),
		DeskAutoWake:        h.deskMode != nil && h.deskMode.autoWakeActive,
		VoiceEnabled:        voiceEnabled,
		VoiceAvailable:      voiceAvail,
		VoiceSpeak:          h.voiceSpeakEnabled(),
		VoiceUnavailable:    voiceUnavailable,
		VoiceLive:           h.autoVoice.realtimeBridge != nil,
		VoiceLiveOpening:    h.autoVoice.realtimeOpening,
		VoiceLiveMode:       h.realtimeVoiceModeLabel(),
	})
}

func (h *Host) shouldPollGit() bool {
	return h.showGitBar || (h.autoFastEnabled() && h.activeProfile().GitBar)
}

func (h *Host) pollGitBarAsync() {
	if h.engine == nil {
		return
	}
	if h.gitPollInFlight {
		h.gitPollPending = true
		return
	}
	h.gitPollInFlight = true
	h.gitPollPending = false
	cwd := h.cwd
	go func() {
		st, err := readGitStatus(cwd)
		h.engine.Update(func() {
			h.gitPollInFlight = false
			if h.cwd != cwd {
				h.gitPollPending = false
				if h.shouldPollGit() {
					h.pollGitBarAsync()
				}
				return
			}
			if err != nil {
				h.gitStatus = git.GitStatus{}
			} else {
				h.gitStatus = st
			}
			if h.showGitBar && h.view != nil && h.view.GitBar != nil {
				h.view.GitBar.SetSnapshot(gitSnapshotFromStatus(h.gitStatus))
				h.engine.RequestRender()
			}
			if h.gitPollPending {
				h.gitPollPending = false
				if h.shouldPollGit() {
					h.pollGitBarAsync()
				}
			}
		})
	}()
}

func readGitStatus(cwd string) (git.GitStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return git.ReadGitStatus(ctx, cwd)
}

func gitSnapshotFromStatus(st git.GitStatus) chat.GitSnapshot {
	return chat.GitSnapshot{
		Repository: st.Repository,
		Branch:     st.Branch,
		Staged:     st.Staged,
		Modified:   st.Modified,
		Untracked:  st.Untracked,
		Conflicts:  st.Conflicts,
		Ahead:      st.Ahead,
		Behind:     st.Behind,
	}
}

func (h *Host) appendToolCallNode(tc *chat.ToolCall) {
	if h.isDeskHost() && h.deskMode != nil && chat.IsDeskToolName(tc.Name()) {
		dm := h.deskMode
		if n := len(dm.savedDeskNodes); n > 0 {
			if grp, ok := dm.savedDeskNodes[n-1].(*chat.DeskToolGroup); ok {
				grp.Add(tc)
				if h.deskViewingMemberPage() {
					dm.unread[chat.DeskTargetDesk] = true
					h.syncDeskBar()
				} else if h.view.Transcript.PinnedBottom() {
					h.view.Transcript.ScrollToBottom()
				}
				if h.engine != nil {
					h.engine.RequestRender()
				}
				return
			}
		}
		grp := chat.NewDeskToolGroup(tc)
		grp.SetExpanded(h.expanded)
		h.allDeskToolGroups = append(h.allDeskToolGroups, grp)
		h.appendDocumentNode(grp)
		return
	}
	h.appendDocumentNode(tc)
}

func (h *Host) appendDocumentNode(c tui.Component) {
	if h.isDeskHost() && h.deskMode != nil {
		dm := h.deskMode
		wasEmpty := len(dm.savedDeskNodes) == 0
		dm.savedDeskNodes = append(dm.savedDeskNodes, c)
		if h.deskViewingMemberPage() {
			h.trimTranscript()
			dm.unread[chat.DeskTargetDesk] = true
			h.syncDeskBar()
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return
		}
		if wasEmpty && h.view.DeskLanding != nil {
			h.view.Document.Remove(h.view.DeskLanding)
		}
		h.view.Document.Append(c)
		h.trimTranscript()
		if wasEmpty || h.view.Transcript.PinnedBottom() {
			h.view.Transcript.ScrollToBottom()
		} else {
			h.refreshStatus()
		}
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return
	}
	h.view.Document.Append(c)
	h.trimTranscript()
	if h.view.Transcript.PinnedBottom() {
		h.view.Transcript.ScrollToBottom()
	} else {
		h.refreshStatus()
	}
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) removeDocumentNode(c tui.Component) {
	var pruned prunedNodeSet
	pruned.add(c)
	h.pruneTrackedNodes(&pruned)
	if h.isDeskHost() && h.deskMode != nil {
		h.deskMode.savedDeskNodes = slices.DeleteFunc(h.deskMode.savedDeskNodes, func(n tui.Component) bool { return n == c })
		if !h.deskViewingMemberPage() {
			h.view.Document.Remove(c)
			if len(h.deskMode.savedDeskNodes) == 0 && h.view.DeskLanding != nil {
				h.view.Document.Append(h.view.DeskLanding)
			}
		}
		return
	}
	h.view.Document.Remove(c)
}

func (h *Host) insertBeforeActiveAssistant(c tui.Component) {
	if h.activeAssistant == nil || !h.activeAssistant.Empty() {
		h.appendDocumentNode(c)
		return
	}
	active := h.activeAssistant
	if h.isDeskHost() && h.deskMode != nil {
		dm := h.deskMode
		if idx := slices.IndexFunc(dm.savedDeskNodes, func(n tui.Component) bool { return n == active }); idx >= 0 {
			dm.savedDeskNodes = slices.Insert(dm.savedDeskNodes, idx, c)
		} else {
			dm.savedDeskNodes = append(dm.savedDeskNodes, c)
		}
		if h.deskViewingMemberPage() {
			h.trimTranscript()
			dm.unread[chat.DeskTargetDesk] = true
			h.syncDeskBar()
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return
		}
		h.view.Document.Remove(active)
		h.view.Document.Append(c)
		h.view.Document.Append(active)
		h.trimTranscript()
		if h.view.Transcript.PinnedBottom() {
			h.view.Transcript.ScrollToBottom()
		} else {
			h.refreshStatus()
		}
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return
	}
	h.view.Document.Remove(active)
	h.view.Document.Append(c)
	h.view.Document.Append(active)
	h.trimTranscript()
	if h.view.Transcript.PinnedBottom() {
		h.view.Transcript.ScrollToBottom()
	} else {
		h.refreshStatus()
	}
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) addAnnotation(kind chat.AnnotationKind, text string) *chat.Annotation {
	a := chat.NewAnnotation(kind, text)
	h.appendDocumentNode(a)
	return a
}

func (h *Host) updateAnnotation(a *chat.Annotation, kind chat.AnnotationKind, text string) {
	if a == nil {
		h.addAnnotation(kind, text)
		return
	}
	a.Set(kind, text)
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) persistAnnotation(text string) {
	if h.session == nil || strings.TrimSpace(text) == "" {
		return
	}
	ctx := context.Background()
	if err := h.session.Append(ctx, session.Event{
		Payload: session.AnnotationAddPayload{Text: text},
	}); err == nil {
		_ = h.session.Save(ctx)
	}
}

func (h *Host) showOverlay(comp tui.Component, opts tui.OverlayOptions) {
	if h.autoVoice.phase == voiceRecording {
		h.cancelVoice("")
	}
	h.dismissOverlay()
	if h.view != nil && h.view.Suggestions != nil {
		h.view.Suggestions.Clear()
	}
	h.activeOverlayComp = comp
	h.activeOverlay = h.engine.ShowOverlay(comp, opts)
}

func (h *Host) dismissOverlay() {
	if h.activeAutopilot != nil {
		h.activeAutopilot.Cancel()
		h.activeAutopilot = nil
	}
	h.activeTaskViewer = nil
	h.activeTaskViewerBuild = nil
	h.activeOverlayComp = nil
	if h.activeOverlay != nil {
		h.activeOverlay.Hide()
		h.activeOverlay = nil
	}
}

func (h *Host) onTerminalResize(sz term.Size) {
	if h.engine == nil {
		return
	}
	h.engine.Update(func() {
		h.applyTerminalResize(sz)
	})
}

func (h *Host) applyTerminalResize(sz term.Size) {
	h.termSize = sz
	if h.view != nil && h.view.Root != nil {
		tui.InvalidateTree(h.view.Root)
	}
	if h.activeOverlayComp != nil {
		tui.InvalidateTree(h.activeOverlayComp)
	}
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

// renderExitTranscript renders only the conversation document (never the dead
// composer/status dock chrome) for primary-screen scrollback after exiting
// ModeFullscreen.
func (h *Host) renderExitTranscript() string {
	if h.session == nil || h.view == nil || h.view.Document == nil {
		return ""
	}
	snap := h.session.Snapshot()
	if !snap.HasMessages() {
		return ""
	}
	width := h.viewportWidth()
	if width <= 0 {
		width = 80
	}
	ctx := tui.RenderContext{
		Theme:    h.engine.Theme(),
		Viewport: term.Size{Width: width, Height: max(24, h.termSize.Height)},
	}
	lines := h.view.Document.Render(ctx, width)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func (h *Host) viewportWidth() int {
	if h.termSize.Width > 0 {
		return h.termSize.Width
	}
	return 100
}

func (h *Host) promptActive() bool {
	return h.view != nil && h.view.Prompt != nil && h.view.Prompt.Active()
}

func (h *Host) showDockedPrompt(comp tui.Component) {
	if h.autoVoice.phase == voiceRecording {
		h.cancelVoice("Recording cancelled")
	}
	h.dismissOverlay()
	if h.view == nil || h.view.Prompt == nil {
		return
	}
	h.view.Suggestions.Clear()
	h.view.Prompt.Set(comp)
	for _, tc := range h.activeTools {
		tc.SetDockedModalActive(true)
	}
	for _, env := range h.allEnvelopes {
		env.SetDockedModalActive(true)
	}
	h.syncDeskState()
	if h.engine != nil {
		h.engine.SetFocus(h.view.Prompt)
		h.engine.RequestRender()
	}
	if sp, ok := comp.(interface{ PromptSummary() string }); ok {
		h.maybeSpeakProactiveBrief(auto.BriefRequest{
			Kind:          auto.BriefPrompt,
			PromptSummary: sp.PromptSummary(),
		})
	}
}

func (h *Host) clearDockedPrompt() {
	if !h.promptActive() {
		return
	}
	h.bargeInVoiceSpeech()
	h.view.Prompt.Clear()
	h.syncDeskState()
	if len(h.pendingPrompts) > 0 {
		next := h.pendingPrompts[0]
		h.pendingPrompts = h.pendingPrompts[1:]
		next()
		return
	}
	for _, tc := range h.activeTools {
		tc.SetDockedModalActive(false)
	}
	for _, env := range h.allEnvelopes {
		env.SetDockedModalActive(false)
	}
	if h.engine != nil {
		h.engine.SetFocus(h.view.Composer)
		h.engine.RequestRender()
	}
}

func (h *Host) dismissDockedPromptIf(comp tui.Component) {
	if h.view == nil || h.view.Prompt == nil || h.view.Prompt.Current() != comp {
		return
	}
	h.clearDockedPrompt()
}

func (h *Host) startSpinnerLoop() {
	h.spinnerStop = make(chan struct{})
	stop := h.spinnerStop
	go func() {
		// Refresh sub-second wait timers at 4x the calm 360ms breathing
		// cadence (90ms) while keeping LiveStar/LiveDot frames on LiveDotFPS.
		const clockDivisor = 4
		ticker := time.NewTicker(chat.LiveDotFPS / clockDivisor)
		defer ticker.Stop()
		subTick := 0
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				subTick++
				breathTick := subTick%clockDivisor == 0
				h.engine.Update(func() {
					changed := false
					modalActive := h.promptActive()
					if h.activeAssistant != nil && h.activeAssistant.TickThinking() {
						changed = true
					}
					if h.view.Wait.Active() {
						if breathTick {
							h.view.Wait.Tick()
							changed = true
						} else if h.view.Wait.TickClock() {
							changed = true
						}
					}
					if breathTick {
						if !modalActive {
							for _, tc := range h.activeTools {
								tc.Tick()
								changed = true
							}
						}
						for _, sn := range h.activeSideNotes {
							if sn.Active() {
								sn.Tick()
								changed = true
							}
						}
						if h.recap.card != nil && h.recap.card.Tick() {
							changed = true
						}
						if h.activeAutopilot != nil && h.activeAutopilot.Tick() {
							changed = true
						}
						if h.activeTaskViewer != nil && h.activeTaskViewerBuild != nil && (subTick/clockDivisor)%3 == 0 {
							h.activeTaskViewer.Reload(h.activeTaskViewerBuild())
							changed = true
						}
						if h.refreshTracker() {
							changed = true
						}
						if h.drainAsyncHookQueue() {
							changed = true
						}
					} else {
						if !modalActive {
							for _, tc := range h.activeTools {
								if tc.TickClock() {
									changed = true
								}
							}
						}
						for _, sn := range h.activeSideNotes {
							if sn.TickClock() {
								changed = true
							}
						}
					}
					// Refresh git status every ~3s when the git bar is enabled (matching tuilegacy).
					if h.showGitBar && subTick%33 == 0 {
						h.pollGitBarAsync()
					}
					if changed {
						h.engine.RequestRender()
					}
				})
			}
		}
	}()
}

func (h *Host) stopSpinnerLoop() {
	if h.spinnerStop != nil {
		close(h.spinnerStop)
		h.spinnerStop = nil
	}
}

func (h *Host) refreshTracker() bool {
	if h.tracker == nil || h.view == nil || h.view.Tracker == nil {
		return false
	}
	items := h.tracker.List()
	anyRunning := false
	for _, it := range items {
		if it.Status == todo.StatusInProgress && h.executingTrackerItem(it) {
			anyRunning = true
			break
		}
	}
	had := h.view.Tracker.Visible()
	hadHistory := h.view.Tracker.ComposerHistory()
	h.view.Tracker.SetParams(chat.TrackerListParams{
		Items:            items,
		StreamActive:     h.streaming,
		CompletionShown:  h.taskCompletionShown,
		Blockers:         h.tracker.OpenBlockers,
		Executing:        h.executingTrackerItem,
		AgentColors:      h.agentColors(),
		AwaitingApproval: h.awaitingTaskApprovals,
		WorkerStatus: func(id string) task.TaskInfo {
			if h.tasks != nil {
				if worker, ok := h.tasks.Get(id); ok {
					return worker.GetStatus()
				}
			}
			return task.TaskInfo{}
		},
	})
	history := h.view.Tracker.ComposerHistory()
	if h.view.Wait != nil {
		h.view.Wait.SetHistoryHint(history)
	}
	if anyRunning {
		h.view.Tracker.Tick()
	}
	return had != h.view.Tracker.Visible() || hadHistory != history || anyRunning
}

func (h *Host) stopPumps() {
	if h.outboxCancel != nil {
		h.outboxCancel()
		h.outboxCancel = nil
	}
	h.activeOutbox = nil
	if h.permCancel != nil {
		h.permCancel()
		h.permCancel = nil
	}
}

type exitResumeInfo struct {
	dir  string
	id   string
	desk bool
}

func resolveExitResume(sess *session.Session, currentCWD string) (exitResumeInfo, bool) {
	return resolveExitResumeFor(sess, currentCWD, false)
}

func resolveExitResumeFor(sess *session.Session, currentCWD string, isDesk bool) (exitResumeInfo, bool) {
	if sess == nil || sess.Path() == "" {
		return exitResumeInfo{}, false
	}
	if _, err := os.Stat(sess.Path()); err != nil {
		return exitResumeInfo{}, false
	}
	snap := sess.Snapshot()
	if !isDesk && !snap.HasMessages() {
		return exitResumeInfo{}, false
	}
	info := exitResumeInfo{id: sess.ID(), desk: isDesk}
	if !isDesk {
		savedCWD := strings.TrimSpace(snap.ExecutionCWD())
		if savedCWD == "" {
			savedCWD = strings.TrimSpace(snap.Identity().InitialCWD)
		}
		if savedCWD != "" && currentCWD != "" {
			cleanSaved := filepath.Clean(savedCWD)
			cleanCurr := filepath.Clean(currentCWD)
			if cleanSaved != cleanCurr {
				info.dir = cleanSaved
			}
		}
	}
	return info, true
}

func (e exitResumeInfo) escapedDir() string {
	return strings.ReplaceAll(e.dir, "'", `'\''`)
}

func (e exitResumeInfo) command() string {
	if e.desk {
		return "san desk -r " + e.id
	}
	cmd := "san -r " + e.id
	if e.dir != "" {
		return fmt.Sprintf("cd '%s' && %s", e.escapedDir(), cmd)
	}
	return cmd
}

func formatExitHint(sess *session.Session, currentCWD string) string {
	info, ok := resolveExitResume(sess, currentCWD)
	if !ok {
		return ""
	}
	return info.command()
}

func renderExitHint(sess *session.Session, currentCWD string, th *theme.Theme) string {
	return renderExitHintFor(sess, currentCWD, false, th)
}

func renderExitHintFor(sess *session.Session, currentCWD string, isDesk bool, th *theme.Theme) string {
	info, ok := resolveExitResumeFor(sess, currentCWD, isDesk)
	if !ok {
		return ""
	}
	if th == nil {
		th = chat.DarkTheme()
	}

	// Keep the command alone on its line with no prefix so triple-click copies it cleanly.
	cmdBin := th.Style().Fg(th.Focus).Bold()
	var cmdLine string
	if info.desk {
		cmdLine = cmdBin.Render("san desk") + " " + th.Fg(th.Muted, "-r") + " " + th.Fg(th.TextBright, info.id)
	} else {
		cmdLine = cmdBin.Render("san") + " " + th.Fg(th.Muted, "-r") + " " + th.Fg(th.TextBright, info.id)
		if info.dir != "" {
			cmdLine = cmdBin.Render("cd") + " " +
				th.Fg(th.Text, "'"+info.escapedDir()+"'") + " " +
				th.Fg(th.Dim, "&&") + " " + cmdLine
		}
	}

	return th.Fg(th.Dim, "Resume:") + "\n" + cmdLine
}
