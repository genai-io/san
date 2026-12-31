package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/log"
	infrashell "github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/fs"
	"github.com/genai-io/san/internal/tool/perm"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"go.uber.org/zap"
)

// ProviderResolver turns a vendor (and optional auth method) into a live
// provider so a subagent can run on a different vendor or auth method than its
// parent. The app wires an *llm.ProviderPool; unresolved explicit overrides
// fall back to the parent provider.
type ProviderResolver interface {
	Resolve(ctx context.Context, provider llm.ProviderID, auth llm.AuthMethod, modelID string) (llm.Provider, error)
}

// Executor runs agent LLM loops
type Executor struct {
	parentTools                func() []string
	parentDeferredTools        func() []string
	interactions               tool.AgentInteractions
	provider                   llm.Provider
	registry                   *Registry
	resolver                   ProviderResolver // resolves "vendor/model" overrides; nil = same-provider only
	modelRouter                *llm.Router      // unified model router when wired by host
	cwd                        string
	parentModelID              string // Parent conversation's model ID (used when inheriting)
	defaultModel               string // Configured model for the default worker; empty inherits.
	compactionPolicy           func() core.CompactionPolicy
	parentPermissionModeGetter func() PermissionMode
	hooks                      hook.Handler
	childHooks                 func(*session.Session, llm.Provider, string) (hook.Handler, func(llm.Provider, string), func())
	store                      *session.Store
	parent                     *session.Session
	parentSessionID            string              // Parent session ID for linking subagent sessions
	projectInstructions        string              // project memory (AGENTS.md) for edit-capable subagents
	skillsPrompt               string              // available skills section for capable subagents
	resolveSkill               func(string) string // nil uses the TUI registry
	mcpServers                 *mcp.ServerSet      // tool schemas, execution, per-subagent server sets
	disabledToolsMu            sync.RWMutex
	disabledTools              map[string]bool // effective global disabled tools, copied on set/read
	imagesDisabled             bool            // policy-level opt-out of image input
	tasks                      *task.RunSet
	messaging                  bool
	permissionResolver         func(*session.Session, bool, tool.AgentInteractionSource) tool.Resolver
	toolContext                func(context.Context, string) context.Context
	postTool                   func(hook.Handler, core.ToolResult, any) error
}

type runConfig struct {
	ceiling     []string
	config      *AgentConfig
	provider    llm.Provider // provider this run talks to (parent's, or a routed vendor)
	modelID     string
	effort      string
	strict      bool
	routeName   string
	routeReason string
	maxSteps    int
	displayName string
	brief       system.SubagentBrief // identity/charter for this run; immutable
	permMode    PermissionMode
}

// NewExecutor creates a new agent executor. parentModelID is used for model
// inheritance; hookEngine, when non-nil, fires subagent lifecycle hooks.
// Headless callers inherit the safe default permission policy unless they set a
// parent permission mode getter.
func NewExecutor(llmProvider llm.Provider, cwd string, parentModelID string, hookEngine hook.Handler) *Executor {
	return &Executor{
		provider:      llmProvider,
		registry:      Default(),
		messaging:     true,
		cwd:           cwd,
		parentModelID: parentModelID,
		hooks:         hookEngine,
	}
}

// SetCompactionPolicy supplies the owner's live policy before launching workers.
func (e *Executor) SetCompactionPolicy(policy func() core.CompactionPolicy) {
	e.compactionPolicy = policy
}

// ConfigureOwner binds a host's worker resources before launching any runs.
// Permission must enforce the parent policy even for child bypass/allow rules.
// Background policies must never retain a prompt-scoped transport receiver.
func (e *Executor) ConfigureOwner(tasks *task.RunSet, registry *Registry, permission func(*session.Session, bool, tool.AgentInteractionSource) tool.Resolver, toolContext func(context.Context, string) context.Context) {
	e.tasks, e.registry, e.permissionResolver, e.toolContext = tasks, registry, permission, toolContext
}

// SetMessaging controls TUI message routes independently of task ownership.
// Hosts with their own transport disable it before launching workers.
func (e *Executor) SetMessaging(enabled bool) { e.messaging = enabled }

// SetChildHooks supplies a fresh handler bound to the created child's owner.
// It must not reconfigure a handler shared with the parent or another child.
func (e *Executor) SetChildHooks(factory func(*session.Session, llm.Provider, string) (hook.Handler, func(llm.Provider, string), func())) {
	e.childHooks = factory
}

// SetPostTool observes owned handoffs before they are consumed by worker CWD handling.
func (e *Executor) SetPostTool(post func(hook.Handler, core.ToolResult, any) error) {
	e.postTool = post
}

func (e *Executor) taskPool() *task.RunSet {
	if e.tasks != nil {
		return e.tasks
	}
	return task.Default()
}

// SetInteractions configures UI forwarding before any workers are launched.
func (e *Executor) SetInteractions(interactions tool.AgentInteractions) {
	e.interactions = interactions
}

// SetParentPermissionMode provides the parent session's live permission mode.
// It is evaluated for every run so mode="default" follows mode changes made
// after the executor was configured, including entering bypass mode.
func (e *Executor) SetParentPermissionMode(getMode func() PermissionMode) {
	e.parentPermissionModeGetter = getMode
}

func (e *Executor) currentParentPermissionMode() PermissionMode {
	if e.parentPermissionModeGetter == nil {
		return PermissionDefault
	}
	return NormalizePermissionMode(string(e.parentPermissionModeGetter()))
}

// SetProjectInstructions provides the project's instruction memory
// (AGENTS.md). Edit-capable subagents receive it as a
// <system-reminder> so their changes follow project conventions; read-only
// agents do not carry it.
func (e *Executor) SetProjectInstructions(instructions string) {
	e.projectInstructions = instructions
}

// SetResolver enables cross-provider routing: a subagent whose model is an
// explicit "vendor/model" override resolves through this resolver instead of
// reusing the parent's provider. Unavailable routes fall back to the parent.
func (e *Executor) SetResolver(r ProviderResolver) {
	e.resolver = r
}

// SetModelRouter wires the unified llm.Router so subagents and their
// compaction calls honor settings.json "models" (including auth method, effort,
// and strict fallback policy).
func (e *Executor) SetModelRouter(r *llm.Router) {
	e.modelRouter = r
}

// SetSkillsDirectory provides the skills directory section so subagents
// with the Skill tool can see and invoke available skills.
func (e *Executor) SetSkillsDirectory(skillsPrompt string) {
	e.skillsPrompt = skillsPrompt
}

// SetMCPDependencies wires MCP tool access and server connections.
func (e *Executor) SetMCPDependencies(registry *mcp.ServerSet) {
	e.mcpServers = registry
}

// SetDisabledTools supplies the effective global disabled-tool policy inherited
// by subsequently built subagents. The map is copied so settings reloads and
// concurrent runs cannot mutate a tool set while it is being constructed.
func (e *Executor) SetDisabledTools(disabled map[string]bool) {
	e.disabledToolsMu.Lock()
	e.disabledTools = maps.Clone(disabled)
	e.disabledToolsMu.Unlock()
}

func (e *Executor) disabledToolsSnapshot() map[string]bool {
	e.disabledToolsMu.RLock()
	defer e.disabledToolsMu.RUnlock()
	return maps.Clone(e.disabledTools)
}

// SetDisableImages enforces a policy-level opt-out of image input across
// subsequently built subagents.
func (e *Executor) SetDisableImages(disabled bool) {
	e.disabledToolsMu.Lock()
	e.imagesDisabled = disabled
	e.disabledToolsMu.Unlock()
}

func (e *Executor) disableImages() bool {
	e.disabledToolsMu.RLock()
	defer e.disabledToolsMu.RUnlock()
	return e.imagesDisabled
}

func (e *Executor) imageMode(provider llm.Provider, modelID string) fs.ImageMode {
	if e.disableImages() {
		return fs.ImagesBlockedByPolicy
	}
	if provider != nil && modelID != "" && !llm.SupportsImages(provider, modelID) {
		return fs.ImagesUnsupported
	}
	return fs.ImagesAllowed
}

// SetSessions binds persistence before launching workers. A nil parent creates
// top-level agent sessions; parent-owned command launches may omit a call ID.
func (e *Executor) SetSessions(store *session.Store, parent *session.Session) error {
	if store == nil || (parent != nil && !parent.OwnedBy(store)) {
		return fmt.Errorf("sessions require a store and matching parent owner")
	}
	e.store, e.parent = store, parent
	e.parentSessionID = ""
	if parent != nil {
		e.parentSessionID = parent.ID()
	}
	return nil
}

// SetDefaultModel configures the default worker independently of tool arguments.
// Configure before launching runs. Empty or "inherit" selects the parent model.
func (e *Executor) SetDefaultModel(model string) {
	e.defaultModel = strings.TrimSpace(model)
}

func (e *Executor) configuredModel(config *AgentConfig, name string) string {
	if strings.TrimSpace(name) == "" || config.displayOnly {
		if e.modelRouter != nil && e.modelRouter.SubagentAutoModelSelectionEnabled() {
			return setting.AutoRouteName
		}
		return e.defaultModel
	}
	return config.Model
}

// ParentModelID returns the parent model ID
func (e *Executor) ParentModelID() string {
	return e.parentModelID
}

// SupportsAutoModelSelection reports whether models.subagent is "auto" and
// settings.auto has at least one connected, selectable model entry.
func (e *Executor) SupportsAutoModelSelection() bool {
	return e != nil && e.modelRouter != nil && e.modelRouter.SubagentAutoModelSelectionEnabled()
}

// ValidateAutoModelSelection validates a parent-chosen (model, effort) pair
// against the user's settings.auto whitelist.
func (e *Executor) ValidateAutoModelSelection(model, effort string) (string, string, error) {
	if e == nil || e.modelRouter == nil {
		return "", "", fmt.Errorf("subagent Auto model pool is not enabled")
	}
	return e.modelRouter.ValidateSubagentAutoModel(model, effort)
}

// PinnedAgentModel returns the concrete model pinned by a named custom agent
// definition, or "" for unnamed/display-only agents or agents using inherit/auto.
func (e *Executor) PinnedAgentModel(name string, resolvedConfig any) string {
	if e == nil || strings.TrimSpace(name) == "" {
		return ""
	}
	var cfg *AgentConfig
	switch c := resolvedConfig.(type) {
	case *toolSelection:
		if c != nil {
			cfg = c.definition
		}
	case *AgentConfig:
		cfg = c
	}
	if cfg == nil {
		if c, ok := e.resolveAgentConfig(name); ok {
			cfg = c
		}
	}
	if cfg == nil || cfg.displayOnly {
		return ""
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" || strings.EqualFold(model, "inherit") || setting.IsAutoModel(model) {
		return ""
	}
	return model
}

// Run executes an agent request and returns the result.
// For background agents, this should be called in a goroutine.
//
// Every exit path fires the SubagentStop hook with the same AgentID the
// SubagentStart hook carried. Cancelled runs persist their conversation and
// partial output for inspection.
func (e *Executor) Run(ctx context.Context, req tool.AgentExecRequest) (*AgentResult, error) {
	if req.ResumeTaskID != "" {
		return nil, fmt.Errorf("continuation requires background execution")
	}
	if req.ParentToolCallID == "" {
		req.ParentToolCallID = core.ToolCallIDFromContext(ctx)
	}
	run, err := e.prepareRun(ctx, req)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(task.WithSessionID(ctx, run.parentID()))
	defer cancel()
	run.req.TaskID = generateShortID()
	run.checkpoint = newContinuationState(run, run.parentID(), run.req.TaskID)
	if err := e.prepareLaunchInbox(ctx, run); err != nil {
		return nil, err
	}
	defer func() {
		if run.inbox != nil {
			run.inbox.close()
		}
	}()
	worker, err := e.taskPool().TryCreateForegroundAgentTask(run.req.TaskID, run.cfg.config.Name, req.Description, ctx, cancel)
	if err != nil {
		return nil, err
	}
	worker.SetLaunchState(run.checkpoint)
	worker.SetPermissionMode(string(run.cfg.permMode))
	result, err := e.runPrepared(ctx, run)
	if result != nil {
		worker.SetSourceMessageSeq(worker.GetStatus().Attempt, result.SourceMessageSeq)
		worker.SetIdentity(run.cfg.config.Name, result.AgentID)
		worker.SetInspectionFile(result.TranscriptPath)
		worker.AppendOutput([]byte(result.Content))
		worker.UpdateProgress(result.StepCount, result.TokenUsage.Input+result.TokenUsage.Output)
	}
	endErr := err
	if endErr == nil && result != nil && !result.Success {
		endErr = fmt.Errorf("%s", result.Error)
	}
	worker.Complete(endErr)
	return result, err
}

func (e *Executor) runPrepared(ctx context.Context, run *preparedRun) (out *AgentResult, runErr error) {
	defer func() {
		if run.inbox != nil {
			run.inbox.seal()
		}
		// Stop hooks may record asynchronously. Drain their owned handler while
		// the child writer is still live, then release its claim exactly once.
		if run.stopHooks != nil {
			run.stopHooks()
		}
		if run.recording != nil {
			var recorderErr error
			if run.recorder != nil {
				recorderErr = run.recorder.Err()
			}
			persistErr := errors.Join(recorderErr, run.recording.Err(), run.recording.Close())
			if run.checkpoint != nil {
				run.checkpoint.cwd, run.checkpoint.persistenceErr, run.checkpoint.cfg = run.currentCwd(), persistErr, run.cfg
			}
			runErr = errors.Join(runErr, persistErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := e.openSession(ctx, run); err != nil {
		return nil, err
	}
	if run.hookFactory != nil && !run.hooksBound {
		run.hooks, run.rebindHooks, run.stopHooks = run.hookFactory(run.recording, run.cfg.provider, run.cfg.modelID)
		run.hooksBound = true
	}
	e.logRunStart(run)
	e.fireSubagentStart(run.hooks, run.req, run.hookID)

	result, err := e.executePreparedRun(ctx, run)
	if err != nil {
		if unfinished := e.buildUnfinishedAgentResult(run, result); unfinished != nil {
			return unfinished, err
		}
		e.fireSubagentStop(run.hooks, run.req, run.hookID, "", "")
		return nil, fmt.Errorf("LLM completion failed: %w", err)
	}

	return e.buildAgentResult(run, result), nil
}

// RunBackground executes an agent in the background and returns the task.
func (e *Executor) RunBackground(req tool.AgentExecRequest) (*task.AgentTask, error) {
	req.Background = true
	ctx, cancel := context.WithCancel(task.WithSessionID(context.Background(), e.parentSessionID))
	// Resolve inherited permissions before registration and goroutine scheduling,
	// not later when the parent may already have changed modes.
	if e.interactions == nil {
		req.OnQuestion = nil // Headless background workers have no question channel.
	}
	var run *preparedRun
	var agentTask *task.AgentTask
	var err error
	if req.ResumeTaskID != "" {
		if e.store == nil {
			cancel()
			return nil, fmt.Errorf("native continuation requires live session persistence")
		}
		found, ok := e.taskPool().Get(req.ResumeTaskID)
		if ok {
			agentTask, ok = found.(*task.AgentTask)
		}
		if !ok || agentTask.GetStatus().ParentSessionID != e.parentSessionID {
			cancel()
			return nil, fmt.Errorf("task not found in parent session")
		}
		if agentTask.IsRunning() {
			cancel()
			return nil, fmt.Errorf("task is currently running")
		}
		state, ok := agentTask.LaunchState().(*continuationState)
		if !ok || state.sessionID == "" {
			cancel()
			return nil, fmt.Errorf("native continuation checkpoint unavailable")
		}
		if _, enabled := e.resolveAgentConfig(state.req.Agent); !enabled {
			cancel()
			return nil, fmt.Errorf("the original agent definition is now disabled")
		}
		if err = e.validateRequest(req); err != nil {
			cancel()
			return nil, err
		}
		prior := agentTask.GetStatus()
		if req.ResumeAttempt > 0 && req.ResumeAttempt != prior.Attempt {
			cancel()
			return nil, fmt.Errorf("selected execution changed before continuation")
		}
		next := state.req
		next.Background = true
		next.Prompt, next.ResumeTaskID = req.Prompt, req.ResumeTaskID
		next.SourceSession, next.SourceSeq = req.SourceSession, req.SourceSeq
		next.ParentToolCallID = req.ParentToolCallID
		next.OnIdentity = req.OnIdentity
		next.OnQuestion = req.OnQuestion
		next.OnTextDelta, next.OnTextEnd = req.OnTextDelta, req.OnTextEnd
		next.OnToolStart, next.OnToolResult = req.OnToolStart, req.OnToolResult
		next.ActivityMaxChars = req.ActivityMaxChars
		// Each explicit continuation gets a finite step budget. Retain the
		// original budget unless the caller explicitly supplies a new one;
		// configuration, model and permission policy remain frozen.
		cfg := *state.cfg
		if req.MaxSteps > 0 {
			cfg.maxSteps = req.MaxSteps
		}
		run = &preparedRun{hookFactory: e.childHooks, hooks: e.hooks, store: e.store, parent: e.parent, originalPrompt: state.originalPrompt, reminders: state.reminders, priorFailure: string(prior.Status) + " " + prior.Error, req: next, cfg: &cfg, cwd: state.cwd, checkpoint: state, startedAt: time.Now(), hookID: "a" + generateShortID()}
		run.req.TaskID = agentTask.GetID()
		if err := e.admitContinuation(ctx, cancel, agentTask, prior.Attempt, run); err != nil {
			return nil, err
		}
	} else {
		run, err = e.prepareRun(ctx, req)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	identity := run.cfg.config.Name

	if agentTask == nil {
		run.req.TaskID = generateShortID()
		run.checkpoint = newContinuationState(run, run.parentID(), run.req.TaskID)
		if err := e.prepareLaunchInbox(ctx, run); err != nil {
			cancel()
			return nil, err
		}
		agentTask, err = e.taskPool().TryCreateAgentTask(
			run.req.TaskID,
			identity,
			req.Description,
			ctx,
			cancel,
		)
		if err != nil {
			if run.inbox != nil {
				run.inbox.close()
			}
			cancel()
			return nil, err
		}
		agentTask.SetLaunchState(run.checkpoint)
	}
	agentTask.SetIdentity(identity, "")
	agentTask.SetPermissionMode(string(run.cfg.permMode))

	run.req.TaskID = agentTask.GetID()
	run.reportIdentity() // Report on the spawning call, before returning the launch.
	if e.tasks != nil {
		// Owned background runs cannot retain the spawning call's reporters.
		run.req.OnIdentity, run.req.OnQuestion = nil, nil
		run.req.OnTextDelta, run.req.OnTextEnd = nil, nil
		run.req.OnToolStart, run.req.OnToolResult = nil, nil
	}
	run.req.OnActivity = func(msg string) {
		agentTask.AppendProgress(msg)
		agentTask.SetLiveView(msg)
	}

	generation := agentTask.GetStatus().Attempt
	e.taskPool().Run(func() {
		defer cancel()
		defer func() {
			if run.inbox != nil {
				run.inbox.close()
			}
		}()

		result, err := e.runPrepared(ctx, run)
		if result != nil {
			agentTask.SetSourceMessageSeq(generation, result.SourceMessageSeq)
		}
		if run.recording != nil {
			agentTask.SetInspectionFile(run.recording.Path())
		}
		if run.checkpoint != nil {
			agentTask.SetIdentity(identity, run.checkpoint.sessionID)
		}
		if err != nil {
			// A cancelled run still returns its partial work — keep it in the
			// task output and record its persisted session for inspection.
			if result != nil {
				if result.Content != "" {
					agentTask.AppendOutput([]byte(result.Content + "\n"))
				}
				agentTask.SetIdentity(identity, result.AgentID)
				agentTask.UpdateProgress(result.StepCount, result.TokenUsage.Input+result.TokenUsage.Output)
			}
			agentTask.AppendOutput([]byte(fmt.Sprintf("Error: %v\n", err)))
			agentTask.CompleteAttempt(generation, err)
			return
		}

		if result.Content != "" {
			agentTask.AppendOutput([]byte(result.Content))
		}

		agentTask.SetIdentity(identity, result.AgentID)
		agentTask.UpdateProgress(result.StepCount, result.TokenUsage.Input+result.TokenUsage.Output)

		if result.Success {
			agentTask.CompleteAttempt(generation, nil)
		} else {
			agentTask.CompleteAttempt(generation, fmt.Errorf("%s", result.Error))
		}
	})

	return agentTask, nil
}

func (e *Executor) validateRequest(req tool.AgentExecRequest) error {
	if req.ResumeTaskID != "" && (req.AllowTools != nil || req.DenyTools != nil) {
		return fmt.Errorf("cannot replace a continuing worker's pinned tools")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return fmt.Errorf("agent prompt cannot be empty")
	}
	switch strings.TrimSpace(req.Mode) {
	case "", "default", "explore", "edit":
		return nil
	default:
		return fmt.Errorf("invalid agent mode %q: must be explore, edit, or default", req.Mode)
	}
}

func baseAgentConfig() *AgentConfig {
	return &AgentConfig{
		Description:    baseAgentDescription,
		Model:          "inherit",
		PermissionMode: PermissionDefault,
		MaxSteps:       defaultMaxSteps,
	}
}

// resolveAgentConfigFrom returns the base configuration for an omitted or
// unknown name. A matching enabled definition overrides the base configuration;
// a matching disabled definition is rejected instead of silently bypassed.
func resolveAgentConfigFrom(registry *Registry, name string) (*AgentConfig, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return baseAgentConfig(), true
	}
	if registry == nil {
		return displayOnlyAgentConfig(name), true
	}
	if config, exists, enabled := registry.LookupAgent(name); exists {
		return config, enabled
	}
	return displayOnlyAgentConfig(name), true
}

// displayOnlyAgentConfig preserves an unknown requested name for identity and
// UI display while otherwise using the base agent template. In particular it
// has no custom prompt, skills, tool rules, model override, or mode override.
func displayOnlyAgentConfig(name string) *AgentConfig {
	config := baseAgentConfig()
	config.Name = strings.TrimSpace(name)
	config.displayOnly = true
	return config
}

func (e *Executor) resolveAgentConfig(name string) (*AgentConfig, bool) {
	return resolveAgentConfigFrom(e.registry, name)
}

func (e *Executor) resolveRequestAgentConfig(req tool.AgentExecRequest) (*AgentConfig, bool) {
	if req.ResolvedAgentConfig != nil {
		config, ok := req.ResolvedAgentConfig.(*AgentConfig)
		return config, ok && config != nil
	}
	return e.resolveAgentConfig(req.Agent)
}

func (e *Executor) prepareRunConfig(ctx context.Context, req tool.AgentExecRequest) (*runConfig, error) {
	resolved, err := e.selectTools(req)
	if err != nil {
		return nil, err
	}
	config := resolved.definition
	permMode := resolved.mode
	displayName := displayAgentName(config.Name)

	maxSteps := config.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	if req.MaxSteps > 0 {
		maxSteps = req.MaxSteps
	}

	overrideModel := strings.TrimSpace(req.Model)
	if overrideModel == "" {
		if e.modelRouter != nil {
			if strings.TrimSpace(req.Agent) != "" && !config.displayOnly {
				overrideModel = strings.TrimSpace(config.Model)
			}
		} else {
			overrideModel = strings.TrimSpace(e.configuredModel(config, req.Agent))
		}
	}
	overrideEffort := strings.TrimSpace(req.Effort)
	if overrideEffort == "" {
		overrideEffort = strings.TrimSpace(config.Effort)
	}
	target, err := e.resolveTarget(ctx, overrideModel, overrideEffort, req.Prompt, req.AutoSelected)
	if err != nil {
		return nil, err
	}

	return &runConfig{
		ceiling:     resolved.tools,
		config:      config,
		provider:    target.provider,
		modelID:     target.modelID,
		effort:      target.effort,
		strict:      target.strict,
		routeName:   target.routeName,
		routeReason: target.routeReason,
		maxSteps:    maxSteps,
		displayName: displayName,
		brief:       e.buildBrief(config, permMode),
		permMode:    permMode,
	}, nil
}

func (e *Executor) fireSubagentStart(handler hook.Handler, req tool.AgentExecRequest, agentHookID string) {
	if handler == nil {
		return
	}
	handler.ExecuteAsync(hook.SubagentStart, hook.HookInput{
		AgentName:   strings.TrimSpace(req.Agent),
		AgentID:     agentHookID,
		Description: req.Description,
	})
}

func (e *Executor) buildAgent(ctx context.Context, run *preparedRun, onToolExec func(string, map[string]any), onEvent func(core.Event)) (core.Agent, func(), error) {
	rc := run.cfg
	cleanup := func() {}

	// Connecting a named server can itself start a subprocess. Do not activate
	// servers for which the owner has delegated no tools.
	servers := slices.DeleteFunc(slices.Clone(rc.config.McpServers), func(server string) bool {
		return !slices.ContainsFunc(rc.ceiling, func(name string) bool { return strings.HasPrefix(name, "mcp__"+server+"__") })
	})
	if len(servers) > 0 && e.mcpServers != nil {
		mcpCleanup, errs := mcp.ConnectServers(ctx, e.mcpServers, servers)
		if mcpCleanup != nil {
			cleanup = mcpCleanup
		}
		for _, err := range errs {
			log.Logger().Warn("Agent MCP server connection failed", zap.Error(err))
		}
	}

	imgMode := e.imageMode(rc.provider, rc.modelID)
	schemas := e.buildWorkerSchemas(rc.config, rc.permMode, rc.ceiling, imgMode != fs.ImagesAllowed)
	brief := rc.brief
	brief.ToolConstraints = effectiveToolConstraints(rc.config, rc.permMode, schemas)
	brief.ToolGuidance = fileReadToolGuidance(schemas, rc.permMode)
	// Subagent system prompt deliberately omits skills and memory — those
	// ride on the first user message as <system-reminder> blocks built by
	// loadConversation, keeping subagents on the same harness channel
	// pattern as the main agent.
	run.hasGH = subagentHasGH(schemas, rc.config, rc.permMode, e.permissionResolver != nil)
	sys := system.Build(core.ScopeSubagent,
		system.WithSubagentIdentity(brief),
		system.WithEnvironment(system.Environment{
			Cwd:   run.currentCwd(),
			Date:  time.Now().Format("2006-01-02"),
			Shell: infrashell.DefaultShellName(),
			HasGH: run.hasGH,
		}),
	)
	run.system = sys
	var subSessionID, subProvider, subTranscript string
	if run.recording != nil {
		subSessionID = run.recording.ID()
		subTranscript = run.recording.Path()
	}
	if rc.provider != nil {
		subProvider = rc.provider.Name()
	}
	configDir, skillsDir := setting.UserEnvDirs()
	runtimeMeta := setting.RuntimeEnvMeta{
		SessionID:      subSessionID,
		Provider:       subProvider,
		Model:          rc.modelID,
		TranscriptPath: subTranscript,
		ConfigDir:      configDir,
		SkillsDir:      skillsDir,
	}

	var ag core.Agent
	var callDirs sync.Map
	adaptOpts := []tool.AdaptOption{
		tool.WithExecutionCWD(func(ctx context.Context) (string, error) {
			if cwd, ok := callDirs.LoadAndDelete(core.ToolCallIDFromContext(ctx)); ok {
				return cwd.(string), nil
			}
			return "", fmt.Errorf("worker execution directory was not authorized")
		}),
		tool.WithToolContext(func(ctx context.Context) context.Context {
			ctx = fs.WithImageMode(ctx, imgMode)
			ctx = task.WithRunSet(task.WithSessionID(ctx, run.parentID()), e.taskPool())
			if e.toolContext != nil {
				ctx = e.toolContext(ctx, rc.config.SourceFile)
			}
			meta := runtimeMeta
			meta.ProjectDir = run.currentCwd()
			ctx = fs.AppendShellEnv(ctx, setting.RuntimeEnv(meta)...)
			ctx = tool.WithMessageSource(ctx, "", 0)
			snapshot := run.recording.Snapshot()
			if source, ok := snapshot.ToolCallSource(core.ToolCallIDFromContext(ctx)); ok {
				ctx = tool.WithMessageSource(ctx, source.Session, source.Seq)
			}
			return ctx
		}),
		tool.WithSideEffectHandler(run.storeSideEffect),
		tool.WithMessagesGetterProvider(func() []core.Message {
			if ag == nil {
				return nil
			}
			return ag.Messages()
		}),
	}
	if e.interactions != nil {
		adaptOpts = append(adaptOpts, tool.WithAskUser(func(ctx context.Context, request *tool.QuestionRequest) (*tool.QuestionResponse, error) {
			return e.interactions.Ask(ctx, run.interactionSource(ctx), request)
		}))
	} else if run.req.OnQuestion != nil {
		adaptOpts = append(adaptOpts, tool.WithAskUser(tool.AskUserFunc(run.req.OnQuestion)))
	}
	tools := tool.AdaptToolRegistry(schemas, run.currentCwd, adaptOpts...)

	// Add MCP tool executors
	if e.mcpServers != nil {
		omitReason := "current model does not support image input"
		if imgMode == fs.ImagesBlockedByPolicy {
			omitReason = "image input is disabled by policy"
		}
		for _, t := range mcp.AsCoreTools(schemas, e.mcpServers) {
			if imgMode != fs.ImagesAllowed {
				t = tool.StripImages(t, omitReason)
			}
			tools.Add(t, "mcp:"+t.Schema().Name)
		}
	}

	cause := "boot"
	if run.recorder != nil || run.req.ResumeTaskID != "" {
		cause = "resume"
	}
	recorder := session.NewRecorder(run.recording, rc.provider.Name())
	run.recorder = recorder
	permissionGate := tool.HookedPermission(run.hooks, childPermission{available: func(name string) bool {
		return slices.ContainsFunc(schemas, func(s core.ToolSchema) bool { return s.Name == name }) && within(e.parentCeiling(), name) && !e.disabledToolsSnapshot()[name]
	}, source: run.interactionSource, child: run.recording, config: rc.config, mode: rc.permMode, parent: e.permissionResolver, background: run.req.Background}, recorder.RecordPermission)
	gate := core.Gates(activity(onToolExec), func(ctx context.Context, call sdkagent.PreToolContext) (sdkagent.Decision, error) {
		if e.toolContext != nil {
			ctx = e.toolContext(ctx, rc.config.SourceFile)
		}
		cwd := run.currentCwd()
		decision, err := permissionGate(core.WithToolCallID(ctx, call.Call.ID), call)
		if err == nil && !decision.Block {
			callDirs.Store(call.Call.ID, cwd)
		}
		return decision, err
	})

	llmClient := llm.NewClient(rc.provider, rc.modelID, 0)
	llmClient.SetDisableImages(e.disableImages())
	if rc.effort != "" {
		llmClient.SetThinkingEffort(rc.effort)
	}
	compactClient := llmClient
	if e.modelRouter != nil {
		workerTarget := llm.ResolvedModel{Provider: rc.provider, ModelID: rc.modelID, ThinkingEffort: rc.effort}
		if resolved, err := e.modelRouter.Route(ctx, llm.RouteRequest{
			Slot:     setting.SlotCompaction,
			Fallback: workerTarget,
		}); err != nil {
			compactClient = llm.NewFailingClient(err)
		} else if !resolved.SameTarget(workerTarget) || resolved.ThinkingEffort != workerTarget.ThinkingEffort {
			if c := resolved.Client(e.modelRouter.Store(), 0); c != nil {
				c.SetDisableImages(e.disableImages())
				compactClient = c
			}
		}
	}
	agentConfig := core.Config{
		Inference: core.InferenceConfig{
			ResolveClient: llmClient.TurnClient,
			AdaptMessages: llmClient.RequestMessages,
			Options:       llmClient.CallOptions,
		},
		Compaction: core.CompactionConfig{
			Budget:    llmClient.CompactionThresholdFunc(e.compactionPolicy),
			Summarize: subagentCompactFunc(compactClient, run.originalPrompt, run.recording, e.compactionPolicy, run.reminders...),
		},
		System:    sys,
		Tools:     tools,
		Gate:      gate,
		MaxSteps:  rc.maxSteps,
		OutboxBuf: -1,
		OnEvent:   onEvent,
	}
	if recorder != nil {
		var instructions []session.NamedInstruction
		for _, section := range sys.Sections() {
			if text := section.Render(); text != "" {
				instructions = append(instructions, session.NamedInstruction{Name: section.Name, InstructionSection: session.InstructionSection{Content: text, Slot: int(section.Slot)}})
			}
		}
		if err := recorder.RecordCatalogues(ctx, instructions, tools.Schemas(), nil, cause); err != nil {
			cleanup()
			return nil, func() {}, err
		}
		agentConfig.InferenceAdmission = recorder.InferenceAdmission
		agentConfig.ToolAdmission = recorder.ToolAdmission
		agentConfig.OutputAdmission = recorder.OutputAdmission
		agentConfig.OnEvent = func(ev core.Event) { recorder.RecordEvent(ev); onEvent(ev) }
	}
	ag = core.NewAgent(agentConfig)

	return ag, cleanup, nil
}

func fileReadToolGuidance(schemas []core.ToolSchema, mode PermissionMode) string {
	read, shell := false, ""
	for _, schema := range schemas {
		switch {
		case schema.Name == tool.ToolRead:
			read = true
		case tool.IsShellTool(schema.Name):
			shell = schema.Name
		}
	}
	if read {
		guidance := "Use Read for file contents, with offset/limit for excerpts."
		if shell != "" {
			guidance += " Use the shell for search, file discovery, git, and commands; avoid cat/head/tail/sed just to display a file."
		}
		return guidance
	}
	var guidance string
	switch shell {
	case tool.ToolBash:
		guidance = bashReadFallbackGuidance(bashShell().HasCommand)
	case tool.ToolPowerShell:
		guidance = "Read is unavailable. Read file contents with PowerShell using Get-Content path or Get-Content path -TotalCount 100, subject to the tool constraints."
	default:
		return "No built-in file-reading tool is available. Report the task as blocked if the source cannot be inspected with the tools offered; do not claim an unverified review is complete."
	}
	if NormalizePermissionMode(string(mode)) == PermissionExplore {
		guidance += " Python, Node, and other interpreters are not classified as read-only, even when a script only reads files."
	}
	return guidance
}

func bashShell() infrashell.Shell {
	for _, sh := range infrashell.Shells() {
		if sh.Kind != infrashell.ShellPowerShell {
			return sh
		}
	}
	return infrashell.Shell{Kind: infrashell.ShellBash}
}

func subagentHasGH(schemas []core.ToolSchema, config *AgentConfig, permMode PermissionMode, canPrompt bool) bool {
	var allowRules, denyRules ToolList
	if config != nil {
		allowRules = config.AllowTools
		denyRules = config.DenyTools
	}
	var prompt perm.PermissionFunc
	if canPrompt {
		prompt = func(context.Context, string, map[string]any) (bool, string) { return true, "" }
	}
	check := subagentPermissionFuncWithPrompt(permMode, allowRules, denyRules, prompt)
	probe := map[string]any{"command": "gh pr view"}
	for _, sh := range infrashell.Shells() {
		toolName := sh.Kind.ToolName()
		if !slices.ContainsFunc(schemas, func(s core.ToolSchema) bool { return s.Name == toolName }) {
			continue
		}
		if !sh.HasCommand("gh") {
			continue
		}
		if allowed, _ := check(context.Background(), toolName, probe); allowed {
			return true
		}
	}
	return false
}

func bashReadFallbackGuidance(hasCommand func(string) bool) string {
	var cmds []string
	if hasCommand("cat") {
		cmds = append(cmds, "cat path")
	}
	if hasCommand("head") {
		cmds = append(cmds, "head -n 100 path")
	}
	if hasCommand("rg") {
		cmds = append(cmds, "rg -n '^' path")
	} else if hasCommand("grep") {
		cmds = append(cmds, "grep -n '^' path")
	}
	switch len(cmds) {
	case 0:
		return "Read is unavailable. Read file contents with Bash, subject to the tool constraints."
	case 1:
		return fmt.Sprintf("Read is unavailable. Read file contents with Bash using %s, subject to the tool constraints.", cmds[0])
	case 2:
		return fmt.Sprintf("Read is unavailable. Read file contents with Bash using %s or %s, subject to the tool constraints.", cmds[0], cmds[1])
	default:
		return fmt.Sprintf("Read is unavailable. Read file contents with Bash using %s, or %s, subject to the tool constraints.", strings.Join(cmds[:len(cmds)-1], ", "), cmds[len(cmds)-1])
	}
}

// subagentCompactFunc summarizes the conversation on the run's own model so
// long subagent runs survive context-window pressure instead of dying on
// prompt-too-long. The task is re-attached verbatim after the summary: it is
// the one message a one-shot worker cannot afford to have paraphrased.
func subagentCompactFunc(client *llm.Client, task string, owner *session.Session, policy func() core.CompactionPolicy, reminders ...string) func(context.Context, []core.Message) (core.Compaction, error) {
	return func(ctx context.Context, msgs []core.Message) (core.Compaction, error) {
		scope := owner.Completion(session.PurposeCompaction)
		var prevRead, prevMod []string
		if owner != nil {
			snap := owner.Snapshot()
			if prev := snap.LastCompactionDetails(); prev != nil {
				prevRead, prevMod = prev.ReadFiles, prev.ModifiedFiles
			}
		}
		readFiles, modifiedFiles := core.TrackedFilesForCompaction(msgs, prevRead, prevMod)
		var details *session.CompactDetails
		if len(readFiles) > 0 || len(modifiedFiles) > 0 {
			details = &session.CompactDetails{
				ReadFiles:     readFiles,
				ModifiedFiles: modifiedFiles,
			}
		}
		result := scope.Compaction("", session.CompactionOptions{
			TokensBefore: (&ai.Request{Messages: msgs}).EstimateTokens(),
			Details:      details,
		})
		text, incremental := core.PrepareCompactionText(client.RequestMessages(msgs), core.CompactionTextOptions{})
		resp, err := client.CompleteUncached(ctx, system.ResolveCompactPrompt(policy, incremental), []core.Message{core.UserMessage(text, nil)}, nil, core.CompactMaxTokens, scope.Admission())
		if err != nil {
			return result, err
		}
		summary, err := core.ValidateSummaryResponse(resp, "compaction")
		if err != nil {
			return result, err
		}
		summary = core.WithTrackedFiles(summary, readFiles, modifiedFiles)
		result.Summary = withOriginalTask(summary, task)
		result.Reminders = reminders
		return result, nil
	}
}

// withOriginalTask appends the run's task, verbatim, to a compaction summary.
func withOriginalTask(summary, task string) string {
	if task == "" {
		return summary
	}
	return summary + core.OriginalTaskHeader + task
}

func (r *preparedRun) taskMessage() core.Message {
	msg := core.UserMessage(r.originalPrompt, nil)
	msg.Content = reminder.AppendBlocks(msg.Content, r.reminders...)
	return msg
}

// collectSubagentReminders returns the <system-reminder> blocks for the
// subagent's first user message. Subagents get the skills directory (so they
// can invoke capabilities) and — when they can modify the workspace — the
// project's instructions so their edits follow project conventions.
func (e *Executor) collectSubagentReminders(skills string, mode PermissionMode, allow ToolList) []string {
	var reminders []string
	reminders = append(reminders, wrapNonEmpty(skills)...)
	if canEditWorkspace(mode, allow, e.interactions != nil) {
		reminders = append(reminders, wrapNonEmpty(e.projectInstructions)...)
	}
	return reminders
}

func wrapNonEmpty(body string) []string {
	if w := reminder.Wrap(body); w != "" {
		return []string{w}
	}
	return nil
}

// canEditWorkspace reports whether the subagent can change files in the
// workspace — the signal for whether project conventions are worth handing it.
// True when the permission mode auto-accepts mutations (edit/bypass), or when
// an explicit allow_tools rule grants an edit-class tool (Edit/Write/…) even
// under a mode, such as default, that would otherwise deny them. A live UI can
// approve default-mode edits once, so those workers need the same conventions.
func canEditWorkspace(mode PermissionMode, allow ToolList, canPrompt bool) bool {
	switch operationMode(mode) {
	case setting.ModeAutoAccept, setting.ModeBypassPermissions:
		return true
	}
	return slices.ContainsFunc(allow.Names(), perm.IsEditTool) ||
		(canPrompt && allow == nil && setting.ModeDefault(tool.ToolWrite, operationMode(mode)).Behavior == perm.Prompt)
}

func interpretStopReason(result *core.Result, maxSteps int) (success bool, errMsg string) {
	success = result.StopReason == core.StopEndTurn
	switch result.StopReason {
	case core.StopMaxSteps:
		errMsg = fmt.Sprintf("reached maximum steps (%d)", maxSteps)
	case core.StopTruncated:
		errMsg = "the answer was cut off, and carrying on did not finish it"
	case core.StopRefused:
		errMsg = "the model declined to answer"
	case core.StopCanceled:
		errMsg = "agent cancelled"
	case core.StopHook, core.StopError:
		errMsg = result.StopDetail
	}
	return success, errMsg
}

// fireSubagentStop fires on every run exit — success, cancellation, or error
// — with the same AgentID that SubagentStart carried, so hook consumers can
// pair the two events. The session id travels via the transcript path.
func (e *Executor) fireSubagentStop(handler hook.Handler, req tool.AgentExecRequest, agentHookID, agentTranscriptPath, resultContent string) {
	if handler == nil {
		return
	}

	handler.ExecuteAsync(hook.SubagentStop, hook.HookInput{
		AgentName:            strings.TrimSpace(req.Agent),
		AgentID:              agentHookID,
		AgentTranscriptPath:  agentTranscriptPath,
		LastAssistantMessage: resultContent,
		StopHookActive:       handler.StopHookActive(),
	})
}

type resolvedTarget struct {
	provider    llm.Provider
	modelID     string
	effort      string
	strict      bool
	routeName   string
	routeReason string
}

func (e *Executor) resolveTarget(ctx context.Context, modelRef, effort, prompt string, autoSelected bool) (resolvedTarget, error) {
	if e.modelRouter != nil {
		override := setting.ModelConfig{Model: modelRef, Effort: effort, Strict: autoSelected}
		if parsed, err := llm.ParseModelRef(modelRef); err == nil && !parsed.Inherit && parsed.Provider == "" && parsed.ModelID != "" && !setting.IsAutoModel(parsed.ModelID) {
			override.Model = resolveModelAlias(parsed.ModelID)
		}
		resolved, err := e.modelRouter.Route(ctx, llm.RouteRequest{
			Slot:     setting.SlotSubagent,
			Override: override,
			Fallback: llm.ResolvedModel{Provider: e.provider, ModelID: e.parentModelID},
			Hints:    llm.RouteHints{Prompt: prompt},
		})
		if err != nil {
			return resolvedTarget{}, err
		}
		routeName, routeReason := resolved.RouteName, resolved.RouteReason
		if autoSelected && routeName == "" {
			routeName = setting.AutoRouteName
			routeReason = "selected"
		}
		return resolvedTarget{
			provider:    resolved.Provider,
			modelID:     resolved.ModelID,
			effort:      resolved.ThinkingEffort,
			strict:      resolved.Strict,
			routeName:   routeName,
			routeReason: routeReason,
		}, nil
	}
	p, m, err := e.resolveModel(ctx, modelRef, "")
	return resolvedTarget{provider: p, modelID: m, effort: effort}, err
}

// resolveModel picks the provider and model id for a run, by priority:
// 1. Explicit request override (req.Model)
// 2. Agent configuration (config.Model)
// 3. Parent conversation model ("inherit" or empty)
//
// An explicit "vendor/model" override routes to that vendor through the
// resolver only when a linked provider can be resolved. Otherwise it falls
// back to the parent conversation. Every other form — an alias, a bare model
// id, or "inherit" — stays on the parent's provider, preserving prior behavior.
func (e *Executor) resolveModel(ctx context.Context, requestModel, configModel string) (llm.Provider, string, error) {
	ref := strings.TrimSpace(requestModel)
	if ref == "" {
		ref = strings.TrimSpace(configModel)
	}
	parsed, err := llm.ParseModelRef(ref)
	if err != nil || parsed.Inherit {
		return e.provider, e.parentModelID, nil
	}
	if parsed.Provider != "" {
		if e.resolver == nil {
			return e.provider, e.parentModelID, nil
		}
		p, err := e.resolver.Resolve(ctx, parsed.Provider, parsed.AuthMethod, parsed.ModelID)
		if err != nil || p == nil {
			return e.provider, e.parentModelID, nil
		}
		return p, parsed.ModelID, nil
	}
	// A bare id or alias stays on the parent provider; a model it lacks fails
	// the first request and retries on the parent model.
	return e.provider, resolveModelAlias(parsed.ModelID), nil
}

func shouldRetryWithParentModel(err error, modelID, parentModelID string) bool {
	if err == nil || parentModelID == "" || modelID == "" || modelID == parentModelID {
		return false
	}
	var admission *ai.AdmissionError
	var agentAdmission *sdkagent.AdmissionError
	var recording *llm.RecordingError
	var hookRecording *hook.RecordingError
	if errors.As(err, &admission) || errors.As(err, &agentAdmission) || errors.As(err, &recording) || errors.As(err, &hookRecording) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "model_not_found") || strings.Contains(msg, "model not found") || strings.Contains(msg, "model_not_exist")
}

// operationMode maps a subagent PermissionMode to the setting.OperationMode that
// drives the shared mode-default table (setting.ModeDefault). dontAsk never
// prompts; auto aliases to acceptEdits until the safety classifier ships.
func operationMode(mode PermissionMode) setting.OperationMode {
	switch NormalizePermissionMode(string(mode)) {
	case PermissionExplore:
		return setting.ModeReadOnly
	case PermissionAcceptEdits, PermissionAuto:
		return setting.ModeAutoAccept
	case PermissionBypass:
		return setting.ModeBypassPermissions
	case PermissionDontAsk:
		return setting.ModeDontAsk
	default:
		return setting.ModeNormal
	}
}

// InheritedPermissionMode is the mode an unnamed subagent inherits from a session in
// mode. Autopilot's judge cannot answer for a subagent, so it inherits
// only the edit posture.
func InheritedPermissionMode(mode setting.OperationMode) PermissionMode {
	switch mode {
	case setting.ModeAutoAccept, setting.ModeAutoPilot:
		return PermissionAcceptEdits
	case setting.ModeBypassPermissions:
		return PermissionBypass
	case setting.ModeDontAsk:
		return PermissionDontAsk
	case setting.ModeReadOnly:
		return PermissionExplore
	default:
		return PermissionDefault
	}
}

// skillsDirectoryFor returns the skills section body for the agent, gated on
// its tool allow list — a subagent without the Skill tool gets no skills
// section.
func (e *Executor) skillsDirectoryFor(config *AgentConfig) string {
	if config == nil {
		return ""
	}
	if config.AllowTools == nil || config.AllowTools.HasName("Skill") {
		return e.skillsPrompt
	}
	return ""
}

func subagentPermissionFuncWithPrompt(mode PermissionMode, allowRules, denyRules ToolList, prompt perm.PermissionFunc) perm.PermissionFunc {
	mode = NormalizePermissionMode(string(mode))
	opMode := operationMode(mode)
	display := displayPermissionMode(mode)

	return func(ctx context.Context, name string, input map[string]any) (bool, string) {
		if denyRules.Matches(name, input) {
			return false, fmt.Sprintf("tool %s is blocked by deny_tools", name)
		}
		// Circuit breaker: a recursive removal of the filesystem root or the
		// home directory is a hard deny in every mode, bypass included.
		if reason := setting.CircuitBreakerReason(name, input); reason != "" {
			return false, fmt.Sprintf("tool %s blocked: %s", name, reason)
		}
		// Bypass mode skips both confirmation tiers: after deny_tools and the
		// breaker above, permit every executable worker tool. Keep the
		// parent-only restriction below so a worker still cannot spawn agents
		// or manipulate main-only state.
		if opMode == setting.ModeBypassPermissions && !tool.IsParentOnlyTool(name) {
			return true, ""
		}
		// Outside bypass, both confirmation tiers are hard denies, so a greedy
		// allow_tools pattern cannot smuggle destruction through.
		if reason, _ := setting.ConfirmationTier(name, input); reason != "" {
			return false, fmt.Sprintf("tool %s blocked: %s", name, reason)
		}
		// Parent-only tools never reach a worker, even via allow_tools —
		// checked here so the safe-tool auto-permit below cannot resurrect a
		// hallucinated tracker or cron call.
		if tool.IsParentOnlyTool(name) {
			return false, fmt.Sprintf("tool %s is reserved for the main conversation", name)
		}
		// Explore is an authoritative read-only boundary. Explicit allow rules
		// may narrow its tools but cannot elevate it to workspace mutation.
		if mode == PermissionExplore {
			switch {
			case perm.IsSafeTool(name), name == tool.ToolSkill:
				return true, ""
			case tool.IsShellTool(name):
				command, _ := input["command"].(string)
				if setting.IsReadOnlyShellCommand(name, command) {
					return true, ""
				}
				return false, fmt.Sprintf("tool %s is denied in %s mode: only commands classified as read-only are allowed; general-purpose interpreters are not classified as read-only", name, display)
			}
			return false, fmt.Sprintf("tool %s is denied in %s mode", name, display)
		}
		if allowRules.Allows(name, input) {
			return true, ""
		}
		// A provably read-only Bash command (search, listing, git inspection)
		// is as safe as the dedicated read-only tools, which also run without
		// being listed in allow_tools. Checked after deny_tools so agents can
		// still block Bash outright.
		if tool.IsShellTool(name) {
			if cmd, ok := input["command"].(string); ok && setting.IsReadOnlyShellCommand(name, cmd) {
				return true, ""
			}
		}
		// allow_tools mentions this tool but no pattern matched — the agent
		// declared a constrained whitelist, so deny rather than fall through.
		if allowRules.HasName(name) {
			return false, fmt.Sprintf("tool %s call is outside the allow_tools constraint", name)
		}
		// Loading a skill's instructions has no side effects of its own — the
		// actions those instructions trigger are still gated per tool call —
		// so Skill works in every mode, matching the skills listing already
		// embedded in the worker's prompt.
		if name == tool.ToolSkill {
			return true, ""
		}
		switch setting.ModeDefault(name, opMode).Behavior {
		case perm.Permit:
			return true, ""
		case perm.Reject:
			return false, fmt.Sprintf("tool %s is denied in %s mode", name, display)
		default: // perm.Prompt only; hard rejects above never reach the UI.
			if prompt != nil {
				return prompt(ctx, name, input)
			}
			return false, fmt.Sprintf("%s permission denied: command or tool would require approval in %s mode; no live session UI is available. Pre-authorize it in allow_tools or have the parent execute it", name, display)
		}
	}
}

// filterSchemasForPermission narrows the LLM-visible tool set to what the
// agent can actually use under its mode + allow_tools. UX hint only — the
// permission gate is still authoritative. A non-nil allowTools acts as a
// whitelist regardless of mode.
func filterSchemasForPermission(schemas []core.ToolSchema, mode PermissionMode, allowTools ToolList, canPrompt bool) []core.ToolSchema {
	mode = NormalizePermissionMode(string(mode))
	whitelist := allowTools != nil

	filtered := make([]core.ToolSchema, 0, len(schemas))
	for _, schema := range schemas {
		if whitelist {
			if allowTools.HasName(schema.Name) && (mode != PermissionExplore || modeAllowsSchema(mode, schema.Name)) {
				filtered = append(filtered, schema)
			}
			continue
		}
		if modeAllowsSchema(mode, schema.Name) || (canPrompt && !tool.IsParentOnlyTool(schema.Name) && setting.ModeDefault(schema.Name, operationMode(mode)).Behavior == perm.Prompt) {
			filtered = append(filtered, schema)
		}
	}
	return filtered
}

func modeAllowsSchema(mode PermissionMode, name string) bool {
	if perm.IsSafeTool(name) {
		return true
	}
	switch mode {
	case PermissionBypass, PermissionAuto:
		return true
	case PermissionAcceptEdits:
		if perm.IsEditTool(name) {
			return true
		}
	}
	// Read-only Bash invocations are permitted in every mode, so the Bash
	// schema stays visible even to explore/read-only agents — it is their
	// search tool. Skill stays visible for the same reason the gate permits
	// it: the worker's prompt already lists available skills.
	return tool.IsShellTool(name) || name == tool.ToolSkill
}

// newAgentToolSet creates a tool.Set for subagents with global and per-agent
// exclusions eagerly initialized.
func newAgentToolSet(allow, disallow []string, disabled map[string]bool, mcpGetter func() []core.ToolSchema) *tool.Set {
	s := &tool.Set{
		Allow: slices.Clone(allow), Disallow: slices.Clone(disallow), Disabled: maps.Clone(disabled),
		MCP: mcpGetter, IsAgent: true,
	}
	s.InitDisallowSet()
	return s
}

// generateShortID creates a short random hex ID for background tasks.
func generateShortID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}
