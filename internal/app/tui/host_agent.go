package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genai-io/san/internal/app/ask"
	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
	"go.uber.org/zap"
)

// ── Context: reminders, memory instructions, persona, and /context ──────────

func (h *Host) wireReminderProviders() {
	if h.reminders == nil {
		return
	}
	h.reminders.Register(reminder.ProviderEnvironment, func() string {
		return reminder.FormatEnvironment(h.cwd, reminder.Today())
	})
	if !h.isDeskHost() {
		h.reminders.Register(reminder.ProviderSkillsDirectory, func() string {
			if h.skills == nil {
				return ""
			}
			return h.skills.PromptSection()
		})
	}
	h.reminders.Register(reminder.ProviderMemoryUser, func() string {
		return h.cachedUserInstructions
	})
	if !h.isDeskHost() {
		h.reminders.Register(reminder.ProviderMemoryProject, func() string {
			return h.cachedProjectInstructions
		})
	}
	h.reminders.Register(reminder.ProviderDesk, h.deskReminder)
	h.reminders.Register(reminder.ProviderSubagentModels, h.subagentModelsReminder)
	h.reminders.Register(reminder.ProviderDeferredTools, h.deferredDirectoryReminder)
}

func (h *Host) subagentModelsReminder() string {
	if h.effectiveDisabledTools()[tool.ToolSubagent] {
		return ""
	}
	return h.modelRouter().SubagentAutoPoolReminder()
}

func (h *Host) mcpPolicy() setting.MCPPolicy {
	if h.settings == nil {
		return setting.MCPPolicy{}
	}
	return h.settings.MCP()
}

func (h *Host) deferredOverrides() map[string]bool {
	h.toolExposureMu.RLock()
	locked := h.deferredLocked
	h.toolExposureMu.RUnlock()
	if locked != nil {
		return maps.Clone(locked)
	}
	if h.settings == nil {
		return setting.WithDefaultDeferredToolsForLoading(nil, setting.MCPPolicy{}.ResolvedLoading())
	}
	return h.settings.DeferredTools()
}

func (h *Host) liveDeferredOverrides() map[string]bool {
	if h.settings == nil {
		return setting.WithDefaultDeferredToolsForLoading(nil, setting.MCPPolicy{}.ResolvedLoading())
	}
	return h.settings.DeferredTools()
}

func (h *Host) lockedMCPExposureMode() mcp.ExposureMode {
	h.toolExposureMu.RLock()
	defer h.toolExposureMu.RUnlock()
	return h.mcpExposureLocked
}

func (h *Host) isToolExposureLocked() bool {
	h.toolExposureMu.RLock()
	defer h.toolExposureMu.RUnlock()
	return h.mcpExposureLocked != "" || h.deferredLocked != nil
}

func (h *Host) unlockToolExposure() {
	h.toolExposureMu.Lock()
	h.mcpExposureLocked = ""
	h.deferredLocked = nil
	h.toolExposureMu.Unlock()
}

// invalidateToolExposureOnCacheBoundary unlocks tool exposure at a confirmed
// prompt-cache boundary (e.g. /compact or physical model switch) and schedules
// a runtime rebuild only if the freshly evaluated policy actually differs.
func (h *Host) invalidateToolExposureOnCacheBoundary() {
	h.toolExposureMu.RLock()
	prevMode := h.mcpExposureLocked
	prevDef := maps.Clone(h.deferredLocked)
	h.toolExposureMu.RUnlock()

	h.unlockToolExposure()

	if prevMode == "" && prevDef == nil {
		return
	}
	nextMode := h.mcpExposureDecision().Mode
	nextDef := h.liveDeferredOverrides()
	if prevMode != nextMode || !maps.Equal(prevDef, nextDef) {
		h.agentReloadPending = true
		if h.reminders != nil {
			h.reminders.RequeueProvider(reminder.ProviderDeferredTools)
		}
	}
}

func (h *Host) mcpHasConnectingServers() bool {
	if h.mcp == nil {
		return false
	}
	for _, srv := range h.mcp.List() {
		if srv.Status == mcp.StatusConnecting {
			return true
		}
	}
	return false
}

func (h *Host) mcpContextWindow() int {
	window, _ := chat.GetContextLimits(h.store, h.currentModel, h.sessionMaxOutput())
	return window
}

func (h *Host) mcpExposureDecision() mcp.ExposureDecision {
	policy := h.mcpPolicy()
	if h.mcp == nil {
		return mcp.ExposureDecision{Mode: mcp.ExposureDirect, Configured: policy.ResolvedLoading(), WindowTokens: h.mcpContextWindow()}
	}
	schemas := h.mcp.ToolSchemas()
	overrides := h.deferredOverrides()
	disabled := h.effectiveDisabledTools()
	window := h.mcpContextWindow()
	if locked := h.lockedMCPExposureMode(); locked != "" {
		return mcp.EvaluateWithLockedMode(schemas, locked, policy, overrides, disabled, window)
	}
	return mcp.ResolveExposure(schemas, policy, overrides, disabled, window)
}

func (h *Host) lockMCPExposure() mcp.ExposureMode {
	h.toolExposureMu.RLock()
	lockedMode := h.mcpExposureLocked
	lockedDef := h.deferredLocked
	h.toolExposureMu.RUnlock()

	if lockedMode == "" {
		decision := h.mcpExposureDecision()
		lockedMode = decision.Mode
		// If autoConnectMCP() is still connecting configured servers when Turn 1
		// starts in auto mode, lock to deferred so late-connecting servers never
		// dump schemas into req.Tools mid-session and invalidate the prompt cache.
		if decision.Configured == setting.MCPToolLoadingAuto && lockedMode == mcp.ExposureDirect && h.mcpHasConnectingServers() {
			lockedMode = mcp.ExposureDeferred
		}
	}
	if lockedDef == nil {
		lockedDef = make(map[string]bool)
		if h.settings != nil {
			maps.Copy(lockedDef, h.settings.DeferredTools())
		} else {
			maps.Copy(lockedDef, setting.WithDefaultDeferredToolsForLoading(nil, setting.MCPPolicy{}.ResolvedLoading()))
		}
	}

	h.toolExposureMu.Lock()
	if h.mcpExposureLocked == "" {
		h.mcpExposureLocked = lockedMode
	}
	if h.deferredLocked == nil {
		h.deferredLocked = lockedDef
	}
	mode := h.mcpExposureLocked
	h.toolExposureMu.Unlock()
	return mode
}

func (h *Host) mcpDirectTools() []core.Tool {
	if h.mcp == nil {
		return nil
	}
	direct := mcp.DirectTools(h.mcp, h.mcpExposureDecision().Mode, h.deferredOverrides(), h.effectiveDisabledTools())
	var modelID string
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	return runtime.StripToolImages(direct, !h.imagesAllowed(), h.provider, modelID)
}

func (h *Host) mcpDeferredActive(mode mcp.ExposureMode, overrides, disabled map[string]bool) bool {
	if h.mcp == nil || !h.mcp.HasConfiguredServers() {
		return false
	}
	if mode == mcp.ExposureDeferred {
		return true
	}
	for name, deferred := range overrides {
		if deferred && mcp.IsMCPTool(name) && !disabled[name] {
			return true
		}
	}
	return false
}

func (h *Host) builtinCatalogFunc() func() string {
	if h.isDeskHost() {
		return nil
	}
	return func() string {
		if h.subagents == nil {
			return ""
		}
		return h.subagents.AgentCatalog()
	}
}

func (h *Host) deferredStaticSchemas(overrides, disabled map[string]bool) (schemas []core.ToolSchema, tokens int) {
	if len(overrides) == 0 {
		return nil, 0
	}
	base := (&tool.Set{
		Disabled:     disabled,
		AgentCatalog: h.builtinCatalogFunc(),
	}).Tools()
	for _, s := range base {
		if overrides[s.Name] {
			schemas = append(schemas, s)
			tokens += core.EstimateToolSchemaTokens(s)
		}
	}
	for _, t := range h.deskNativeTools() {
		s := t.Schema()
		if !disabled[s.Name] && overrides[s.Name] {
			schemas = append(schemas, s)
			tokens += core.EstimateToolSchemaTokens(s)
		}
	}
	return schemas, tokens
}

func (h *Host) deferredDirectoryReminder() string {
	overrides := h.deferredOverrides()
	disabled := h.effectiveDisabledTools()
	mode := h.mcpExposureDecision().Mode
	return formatDeferredDirectory(h.mcp, mode, overrides, disabled, func() []core.ToolSchema {
		schemas, _ := h.deferredStaticSchemas(overrides, disabled)
		return schemas
	}())
}

func formatDeferredDirectory(servers *mcp.ServerSet, mode mcp.ExposureMode, overrides, disabled map[string]bool, staticSchemas []core.ToolSchema) string {
	all := make([]core.ToolSchema, 0, len(staticSchemas))
	all = append(all, staticSchemas...)
	if servers != nil {
		_, deferredMCP := mcp.PartitionTools(servers.ToolSchemas(), mode, overrides, disabled)
		all = append(all, deferredMCP...)
	}
	return tool.FormatDeferredReminder(all, disabled[tool.ToolToolCall])
}

func (h *Host) refreshMemoryContext(cwd, loadReason string) {
	files := system.LoadMemoryFiles(cwd)
	if h.hooks != nil {
		for _, f := range files {
			h.hooks.ExecuteAsync(hook.InstructionsLoaded, hook.HookInput{
				FilePath:   f.Path,
				MemoryType: memoryTypeForLevel(f.Level),
				LoadReason: loadReason,
			})
		}
	}
	h.cachedUserInstructions, h.cachedProjectInstructions = system.FormatInstructions(files)
}

func (h *Host) ensureMemoryContextLoaded() {
	if h.cachedUserInstructions != "" || h.cachedProjectInstructions != "" {
		return
	}
	h.refreshMemoryContext(h.cwd, "session_start")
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

func (h *Host) activePersona() *persona.Persona {
	if h.personas == nil {
		return nil
	}
	name := h.personaOverride
	if name == "" && h.settings != nil {
		if snap := h.settings.Snapshot(); snap != nil {
			name = snap.Persona
		}
	}
	if name == "" || name == persona.DefaultName {
		return nil
	}
	p, ok := h.personas.Get(name)
	if !ok || p.IsBuiltin() {
		log.Logger().Warn("configured persona not found; using built-in default",
			zap.String("persona", name))
		return nil
	}
	return p
}

func (h *Host) personaPrompt() system.Persona {
	var out system.Persona
	if p := h.activePersona(); p != nil {
		out = system.Persona{Identity: p.Identity, Behavior: p.Behavior, Rules: p.Rules}
	}
	if h.isDeskHost() {
		if strings.TrimSpace(out.Identity) == "" {
			out.Identity = deskHostStaticIdentity()
		}
		deskRules := deskHostStaticRules()
		if out.Rules != "" {
			out.Rules += "\n\n" + deskRules
		} else {
			out.Rules = deskRules
		}
	}
	return out
}

func (h *Host) applyPersonaSkills() {
	if h.skills == nil {
		return
	}
	if p := h.activePersona(); p != nil {
		var states map[string]string
		if p.Settings != nil {
			states = p.Settings.Skills
		}
		h.skills.LoadPersona(p.SkillDirs, states)
		return
	}
	h.skills.ClearPersona()
}

func (h *Host) applyPersonaAgents() {
	if h.subagents == nil {
		return
	}
	if p := h.activePersona(); p != nil && p.Settings != nil && len(p.Settings.Agents) > 0 {
		h.subagents.LoadPersona(p.Settings.Agents)
		return
	}
	h.subagents.ClearPersona()
}

func (h *Host) autoMemoryStore() system.MemoryStore {
	if !h.activeProfile().AutoMemory || h.settings == nil || !h.settings.AutoMemory() {
		return ""
	}
	return setting.MemoryStoreFor(h.cwd)
}

func (h *Host) currentAutoMemory() runtime.AutoMemoryConfig {
	if !h.activeProfile().AutoMemory || h.settings == nil {
		return runtime.AutoMemoryConfig{}
	}
	return runtime.AutoMemoryConfig{
		Store:       h.autoMemoryStore(),
		Recall:      h.settings.MemoryRecall(),
		IndexLimits: h.settings.MemoryPreview(),
	}
}

func (h *Host) effectiveDisabledTools() map[string]bool {
	var disabled map[string]bool
	if h.settings != nil {
		disabled = maps.Clone(h.settings.DisabledTools())
	} else {
		disabled = maps.Clone(h.disabledTools)
	}
	if disabled == nil {
		disabled = make(map[string]bool)
	}
	if h.skills == nil || !h.skills.HasModelInvocable() {
		disabled[tool.ToolSkill] = true
	}
	if !disabled[tool.ToolGenerateImage] {
		var snap *setting.Data
		if h.settings != nil {
			snap = h.settings.Snapshot()
		}
		if !llm.HasImageGenerator(h.store, snap) {
			disabled[tool.ToolGenerateImage] = true
		}
	}
	if h.isDeskHost() {
		for _, name := range []string{
			tool.ToolEdit,
			tool.ToolWrite,
			tool.ToolWebFetch,
			tool.ToolWebSearch,
			tool.ToolSubagent,
			tool.ToolPeer,
			tool.ToolSkill,
			tool.ToolCron,
			tool.ToolGenerateImage,
			tool.ToolToolScript,
		} {
			disabled[name] = true
		}
	}
	return disabled
}

func (h *Host) imagesAllowed() bool {
	if h.settings == nil {
		return !setting.ImageInputDisabledByEnv()
	}
	return h.settings.AllowImageInput()
}

// promptParams builds the side-effect-free system prompt and toolset inputs
// shared by buildRuntimeParams and /context accounting.
func (h *Host) promptParams() runtime.BuildParams {
	decision := h.mcpExposureDecision()
	mode := decision.Mode
	overrides := maps.Clone(h.deferredOverrides())
	disabled := maps.Clone(h.effectiveDisabledTools())
	servers := h.mcp
	mcpDirect := mcp.DirectTools(servers, mode, overrides, disabled)
	staticDeferred, _ := h.deferredStaticSchemas(overrides, disabled)

	agentCatalog := h.builtinCatalogFunc()
	skills := h.skills
	if h.isDeskHost() {
		skills = nil
	}

	// Capture immutable snapshots so tool/compaction goroutines never race on Host fields.
	deferredMCPFn := func() []core.Tool {
		return mcp.DeferredTools(servers, mode, overrides, disabled)
	}
	deferredDirFn := func() string {
		return formatDeferredDirectory(servers, mode, overrides, disabled, staticDeferred)
	}
	var modelID string
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	return runtime.BuildParams{
		Provider:          h.provider,
		ModelID:           modelID,
		CWD:               h.cwd,
		Persona:           h.personaPrompt(),
		AgentCatalog:      agentCatalog,
		DisabledTools:     disabled,
		DisableImages:     !h.imagesAllowed(),
		DeferredTools:     overrides,
		DeferredActive:    h.mcpDeferredActive(mode, overrides, disabled),
		DeferredMCP:       deferredMCPFn,
		MCPTools:          mcpDirect,
		NativeTools:       h.deskNativeTools(),
		AutoMemory:        h.currentAutoMemory(),
		Skills:            skills,
		DeskReminder:      h.deskReminder,
		SubagentModels:    h.subagentModelsReminder,
		DeferredDirectory: deferredDirFn,
		DocsDir:           runtime.EnsureDocsDir(),
	}
}

func firstValidDuration(vals ...string) time.Duration {
	for _, v := range vals {
		if v == "" {
			continue
		}
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return 0
}

// ── Subagent executor configuration ─────────────────────────────────────────

func (h *Host) bindSessionLifecycle() {
	if h.session == nil {
		return
	}
	if oldHooks := h.currentHooks(); oldHooks != nil {
		next := oldHooks.ForSession(h.session.ID(), h.cwd, h.session.Path())
		next.SetPermissionMode(h.mode.PersistenceName())
		h.hooksMu.Lock()
		h.hooks = next
		h.hooksMu.Unlock()
		oldHooks.Shutdown()
		h.configureAsyncHookCallback()
		if h.provider != nil && h.currentModel != nil {
			apphook.Bind(h.hooks, h.provider, h.session, h.currentModel.ModelID, h.modelRouter())
		}
	}
	h.initTaskStorage(h.session.ID())
	h.bindMainBroker(h.session)
	h.reconfigureAgentTool()
	if h.reminders != nil {
		snap := h.session.Snapshot()
		if !snap.HasMessages() {
			h.reminders.RequeueSystemReminders()
		}
	}
}

func (h *Host) initTaskStorage(sessionID string) {
	if h.tasks != nil {
		h.tasks.SetSessionID(sessionID)
	}
	if h.tracker == nil || h.tracker.StorageDir() != "" {
		return
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		log.Logger().Warn("failed to get home directory for task storage", zap.Error(err))
		return
	}
	listID := setting.Getenv("TASK_LIST_ID")
	if listID == "" {
		listID = sessionID
	}
	if listID == "" {
		return
	}
	dir := task.ListDir(homeDir, listID)
	if err := h.tracker.SetStorageDir(dir); err != nil {
		log.Logger().Warn("task tracker storage unavailable", zap.String("dir", dir), zap.Error(err))
	}
	if h.tasks != nil {
		outputs := filepath.Join(dir, "outputs")
		if err := h.tasks.SetOutputDir(outputs); err != nil {
			log.Logger().Warn("task output directory unavailable", zap.String("dir", outputs), zap.Error(err))
		}
	}
}

func (h *Host) newSubagentExecutor(interactive bool) *subagent.Executor {
	if h.provider == nil || h.currentModel == nil || h.session == nil {
		return nil
	}
	h.ensureMemoryContextLoaded()

	executor := subagent.NewExecutor(h.provider, h.cwd, h.currentModel.ModelID, h.hooks)
	var interactions *hostInteractions
	if interactive {
		interactions = &hostInteractions{host: h}
		executor.SetInteractions(interactions)
	}
	if h.settings != nil {
		executor.SetDefaultModel(h.settings.SubagentModel())
		executor.SetCompactionPolicy(h.settings.Compaction)
	}
	router := h.modelRouter()
	executor.SetModelRouter(router)
	perms := h.sessionPerms
	executor.SetParentPermissionMode(func() subagent.PermissionMode {
		if perms == nil {
			return subagent.PermissionDefault
		}
		return subagent.InheritedPermissionMode(perms.CurrentMode())
	})
	if h.sessions != nil {
		if err := executor.SetSessions(h.sessions, h.session); err != nil {
			log.Logger().Warn("failed to bind subagent sessions", zap.Error(err))
			return nil
		}
	}
	settings := h.settings
	executor.ConfigureOwner(h.tasks, h.subagents, func(child *session.Session, _ bool, source tool.AgentInteractionSource) tool.Resolver {
		return newHostWorkerResolver(settings, perms, interactions, child, source)
	}, nil)

	parentHooks := h.hooks
	executor.SetChildHooks(func(owner *session.Session, provider llm.Provider, model string) (hook.Handler, func(llm.Provider, string), func()) {
		if parentHooks == nil {
			return nil, nil, nil
		}
		return apphook.BindChild(apphook.ForChild(parentHooks, owner), provider, owner, model, router)
	})
	files := h.fileCache
	executor.SetPostTool(func(handler hook.Handler, result core.ToolResult, effect any) error {
		engine, _ := handler.(*hook.Engine)
		runtime.PostTool(result, effect, engine, runtime.WorkspaceCallbacks{
			TouchFile: func(path string) {
				if files != nil {
					files.Touch(path)
				}
			},
		})
		return nil
	})
	executor.SetProjectInstructions(h.cachedProjectInstructions)
	if h.skills != nil {
		executor.SetSkillsDirectory(h.skills.PromptSection())
	}
	executor.SetMCPDependencies(h.mcp)
	executor.SetDisabledTools(h.effectiveDisabledTools())
	executor.SetDisableImages(!h.imagesAllowed())
	if h.runtime != nil {
		params := h.promptParams()
		executor.SetParentTools(h.runtime.ParentToolSource(h.session, params.ToolSchemas(), params.DeferredBuiltinNames(), params.DeferredMCP))
		executor.SetParentDeferredTools(h.runtime.ParentDeferredTools(h.session, params.DeferredMCP))
	}
	return executor
}

func (h *Host) reconfigureAgentTool() {
	executor := h.newSubagentExecutor(true)
	if executor == nil {
		return
	}

	adapter := subagent.NewExecutorAdapter(executor)
	type executorSetter interface{ SetExecutor(tool.AgentExecutor) }
	if h.tools != nil {
		if t, ok := h.tools.Get(tool.ToolSubagent); ok {
			if setter, ok := t.(executorSetter); ok {
				setter.SetExecutor(adapter)
			}
		}
	}
}

// ── Worker interactions & permission resolver ───────────────────────────────

type hostInteractions struct {
	host *Host
}

func (hi *hostInteractions) Approve(ctx context.Context, source tool.AgentInteractionSource, request *perm.PermissionRequest, _ map[string]any) (bool, string) {
	if hi.host == nil || request == nil {
		return false, "approval UI unavailable"
	}
	if request.CallerAgent == "" {
		request.CallerAgent = source.Label()
	}
	return hi.host.requestWorkerApproval(ctx, source.TaskID, request)
}

func (hi *hostInteractions) Ask(ctx context.Context, source tool.AgentInteractionSource, request *tool.QuestionRequest) (*tool.QuestionResponse, error) {
	if hi.host == nil {
		return &tool.QuestionResponse{Cancelled: true}, fmt.Errorf("question UI unavailable")
	}
	return hi.host.askUserQuestionWithCaller(ctx, request, source.Label())
}

type hostWorkerResolver struct {
	settings     *setting.Settings
	grants       *setting.SessionPermissions
	interactions tool.AgentInteractions
	child        *session.Session
	cwd          string
	mode         setting.OperationMode
	source       tool.AgentInteractionSource
}

func newHostWorkerResolver(settings *setting.Settings, grants *setting.SessionPermissions, interactions tool.AgentInteractions, child *session.Session, source tool.AgentInteractionSource) tool.Resolver {
	p := &hostWorkerResolver{
		settings:     settings,
		grants:       grants,
		interactions: interactions,
		child:        child,
		cwd:          source.WorkingDirectory,
		mode:         setting.ModeNormal,
		source:       source,
	}
	if child != nil {
		snap := child.Snapshot()
		cfg := snap.Config()
		if cfg.Mode != nil {
			p.mode = setting.OperationModeFromString(*cfg.Mode)
		}
	}
	return p
}

func (p *hostWorkerResolver) Resolve(ctx context.Context, name string, input map[string]any, forced bool, reason string) perm.Resolution {
	if p.child == nil || p.settings == nil || p.grants == nil {
		return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: "worker permission owner unavailable"}
	}
	if err := p.child.Err(); err != nil {
		return perm.Resolution{Err: err}
	}
	if err := ctx.Err(); err != nil {
		return perm.Resolution{Decision: "cancelled", By: perm.ByUser, Reason: err.Error()}
	}
	grants := p.grants.Snapshot()
	grants.Mode = p.mode
	policy := runtime.PermissionPolicy{Settings: p.settings, Session: grants}
	d := policy.Decide(name, input)
	if d.Decision == perm.Reject || (d.Decision == perm.Permit && !forced) {
		decision := "deny"
		if d.Decision == perm.Permit {
			decision = "allow"
		}
		return perm.Resolution{Decision: decision, By: d.By, Scope: d.Scope, Reason: d.Reason}
	}
	if p.interactions == nil {
		return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: "worker approval UI unavailable"}
	}
	if forced {
		d.Description = reason
	}
	req := &runtime.PermGateRequest{
		Context:     ctx,
		RequestID:   core.NewMessageID(),
		ToolCallID:  core.ToolCallIDFromContext(ctx),
		ToolName:    name,
		Description: d.Description,
		Input:       input,
	}
	view, err := ask.PreparePermission(req, p.cwd, p.mode.PersistenceName(), p.settings, grants)
	if err != nil {
		return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: err.Error()}
	}
	view.OnceOnly, view.AllowRules = true, nil
	source := p.source
	source.ToolCallID = req.ToolCallID
	if view.CallerAgent == "" {
		view.CallerAgent = source.Label()
	}
	allow, respReason := p.interactions.Approve(ctx, source, view, input)
	if ctx.Err() != nil {
		return perm.Resolution{Decision: "cancelled", By: perm.ByUser, Reason: ctx.Err().Error()}
	}
	if allow {
		return perm.Resolution{Decision: "allow", By: perm.ByUser, Scope: "once", Reason: respReason}
	}
	return perm.Resolution{Decision: "deny", By: perm.ByUser, Scope: "once", Reason: respReason}
}

// ── Background task lifecycle & broker mail delivery ────────────────────────

type hostTaskLifecycle struct {
	onCreated   func(task.TaskInfo)
	onCompleted func(task.TaskInfo)
}

func (f hostTaskLifecycle) TaskCreated(info task.TaskInfo)   { f.onCreated(info) }
func (f hostTaskLifecycle) TaskCompleted(info task.TaskInfo) { f.onCompleted(info) }

func (h *Host) wireTaskLifecycle() {
	fireHook := func(event hook.EventType, info task.TaskInfo) {
		if h.hooks == nil {
			return
		}
		h.hooks.ExecuteAsync(event, hook.HookInput{
			TaskID:          info.ID,
			TaskSubject:     hostTaskSubject(info),
			TaskDescription: info.Description,
		})
	}

	task.SetLifecycleHandler(hostTaskLifecycle{
		onCreated: func(info task.TaskInfo) {
			h.workerMu.Lock()
			if h.tasks != nil && info.ParentSessionID != "" && info.ParentSessionID != h.tasks.SessionID() {
				h.workerMu.Unlock()
				return
			}
			fireHook(hook.TaskCreated, info)
			if info.OwnerAgentID == "" && h.tracker != nil {
				todo.TrackWorker(h.tracker, info)
			}
			h.workerMu.Unlock()
			if h.engine != nil {
				h.engine.Update(func() {
					if h.refreshTracker() {
						h.engine.RequestRender()
					}
				})
			}
		},
		onCompleted: func(info task.TaskInfo) {
			h.workerMu.Lock()
			selected := h.tasks == nil || info.ParentSessionID == "" || info.ParentSessionID == h.tasks.SessionID()
			if selected {
				fireHook(hook.TaskCompleted, info)
				if info.OwnerAgentID == "" && h.tracker != nil {
					todo.CompleteWorker(h.tracker, info)
				}
			}
			h.workerMu.Unlock()

			if info.OwnerAgentID == "" && !selected {
				return
			}
			if msg, ok := hostTaskCompletionMessage(info); ok {
				if info.OwnerAgentID != "" {
					mail.SendCompletion(msg)
				} else {
					mail.Send(msg)
				}
			}
		},
	})
}

func (h *Host) bindMainBroker(owner *session.Session) {
	if owner == nil {
		return
	}
	mail.Register(mail.Main, func(message mail.Message) bool {
		if message.SessionID != "" && message.SessionID != owner.ID() {
			return false
		}
		if h.engine == nil {
			return false
		}
		h.engine.Update(func() {
			h.deliverMainMail(owner, message)
		})
		return true
	})
}

func (h *Host) deliverMainMail(owner *session.Session, msg mail.Message) {
	if owner != nil && owner != h.session {
		return
	}
	if msg.SessionID != "" && h.session != nil && msg.SessionID != h.session.ID() {
		return
	}
	if msg.TaskCompletion != nil && msg.TaskCompletion.Attempt > 0 && h.tasks != nil {
		if worker, known := h.tasks.Get(msg.TaskCompletion.TaskID); known && worker.GetStatus().Attempt > msg.TaskCompletion.Attempt {
			return
		}
	}

	if msg.TaskCompletion != nil {
		h.markTaskCompletionShown(msg.TaskCompletion.TaskID, msg.TaskCompletion.Attempt)
	}
	h.refreshTracker()

	if chat.IsEnvelope(msg.Content) {
		env := chat.NewEnvelope(msg.Content, h.agentIdentities, h.agentColors())
		env.SetExpanded(h.expanded)
		h.allEnvelopes = append(h.allEnvelopes, env)
		// Keep an empty streaming assistant node below arrived notices so its
		// forthcoming reply renders after the envelope it is responding to.
		h.insertBeforeActiveAssistant(env)
	} else if msg.Subject != "" {
		h.addAnnotation(chat.AnnotationInfo, msg.Subject)
	}
	if strings.TrimSpace(msg.Content) == "" {
		h.engine.RequestRender()
		return
	}
	if h.provider == nil || h.currentModel == nil {
		h.engine.RequestRender()
		return
	}

	var src *session.EventRef
	if msg.SourceSession != "" || msg.SourceSeq != 0 {
		src = &session.EventRef{Session: msg.SourceSession, Seq: msg.SourceSeq}
	}
	pending := runtime.PendingInput{
		Message: core.UserMessage(msg.Content, nil),
		Source:  src,
	}
	if src != nil {
		pending.Destination = owner
	}

	wasStreaming := h.streaming
	if !wasStreaming {
		if err := h.ensureRuntime(); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to deliver background notification: %v", err))
			return
		}
		h.streaming = true
		h.autoFast.startMainTurn()
		h.view.Wait.Start("")
	}
	if err := h.runtime.SendInput(pending); err != nil {
		if !wasStreaming {
			h.streaming = false
			h.view.Wait.Stop()
		}
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to deliver background notification: %v", err))
		return
	}
	h.engine.RequestRender()
}

const maxHostTaskOutputInMessage = 20000

func hostTaskCompletionMessage(info task.TaskInfo) (mail.Message, bool) {
	status := hostTaskStatusLabel(info.Status)
	if status == "" {
		return mail.Message{}, false
	}
	description := hostTaskSubject(info)
	if description == "" {
		description = "Background task"
	}

	result := strings.TrimSpace(info.Output)
	isAgent := info.Type == task.TaskTypeAgent
	var b strings.Builder
	if isAgent {
		agentName := strings.TrimSpace(info.AgentName)
		if agentName == "" {
			agentName = info.ID
		}
		fmt.Fprintf(&b, `<subagent-result name="%s" status="%s"`, html.EscapeString(agentName), status)
		if info.Attempt > 0 {
			fmt.Fprintf(&b, ` attempt="%d"`, info.Attempt)
		}
		if description != "" && !strings.EqualFold(description, agentName) {
			fmt.Fprintf(&b, ` description="%s"`, html.EscapeString(description))
		}
	} else {
		fmt.Fprintf(&b, `<shell-result task-id="%s" status="%s"`, html.EscapeString(info.ID), status)
		if info.Attempt > 0 {
			fmt.Fprintf(&b, ` attempt="%d"`, info.Attempt)
		}
		if info.Failure.Kind != "" {
			fmt.Fprintf(&b, ` failure-kind="%s" exit-code="%d"`, html.EscapeString(string(info.Failure.Kind)), info.ExitCode)
			if info.Failure.Signal != "" {
				fmt.Fprintf(&b, ` signal="%s"`, html.EscapeString(info.Failure.Signal))
			}
			if info.Failure.Timeout > 0 {
				fmt.Fprintf(&b, ` timeout-ms="%d"`, info.Failure.Timeout.Milliseconds())
			}
		}
		if info.Lifetime != "" {
			fmt.Fprintf(&b, ` lifetime="%s"`, html.EscapeString(string(info.Lifetime)))
		}
		if description != "" {
			fmt.Fprintf(&b, ` description="%s"`, html.EscapeString(description))
		}
	}
	oversized := len(result) > maxHostTaskOutputInMessage
	needsOutputFile := oversized || (result == "" && (info.Error == "" || isAgent))
	if info.OutputFile != "" && info.OutputError == "" && needsOutputFile {
		fmt.Fprintf(&b, ` output-file="%s"`, html.EscapeString(info.OutputFile))
	}
	b.WriteString(">\n")
	if info.Error != "" {
		b.WriteString("Error: ")
		b.WriteString(tool.EscapeXMLText(info.Error))
		b.WriteString("\n")
	}
	if info.OutputError != "" {
		b.WriteString(tool.EscapeXMLText("Output log unavailable: " + info.OutputError))
		b.WriteString("\n")
	}
	if info.Error != "" && result != "" {
		b.WriteString("\nPartial output:\n")
	}
	switch {
	case len(result) > maxHostTaskOutputInMessage && info.OutputError != "":
		head := utf8Head(result, maxHostTaskOutputInMessage)
		b.WriteString(tool.EscapeXMLText(head))
		fmt.Fprintf(&b, "\n… %d retained bytes omitted. The output log is incomplete; this is only a preview.", len(result)-len(head))
	case len(result) > maxHostTaskOutputInMessage && info.OutputFile != "":
		fmt.Fprintf(&b, "Output is %d bytes — too large to inline. Read the full result from the output file above.", len(result))
	case result != "":
		b.WriteString(tool.EscapeXMLText(result))
	}
	if info.Status == task.StatusFailed && isAgent && info.AgentSessionID != "" {
		agentName := strings.TrimSpace(info.AgentName)
		if agentName == "" {
			agentName = info.ID
		}
		recovery := fmt.Sprintf("Recovery decision required: inspect the failure and partial findings. Choose whether to finish directly, resume with Subagent(action=\"continue\", name=%q, prompt=\"...\"), or report a blocker. Do not copy full history into the parent or blindly repeat uncertain side effects. Never bypass a denied command.", agentName)
		b.WriteString("\n\n")
		b.WriteString(tool.EscapeXMLText(recovery))
	}
	if isAgent {
		b.WriteString("\n</subagent-result>")
	} else {
		b.WriteString("\n</shell-result>")
	}

	subject := fmt.Sprintf("%s %s", description, status)
	if info.OutputError != "" {
		subject += " · output log unavailable"
	}
	recipient := info.OwnerAgentID
	if recipient == "" {
		recipient = mail.Main
	}
	var srcSession string
	if info.SourceMessageSeq != 0 {
		srcSession = info.AgentSessionID
	}
	return mail.Message{
		SourceSession: srcSession,
		SourceSeq:     info.SourceMessageSeq,
		SessionID:     info.ParentSessionID,
		From:          info.ID,
		To:            recipient,
		Subject:       subject,
		Content:       b.String(),
		TaskCompletion: &mail.TaskCompletion{
			TaskID: info.ID, Attempt: info.Attempt,
		},
	}, true
}

func hostTaskStatusLabel(status task.TaskStatus) string {
	switch status {
	case task.StatusCompleted:
		return "completed"
	case task.StatusFailed:
		return "failed"
	case task.StatusKilled:
		return "killed"
	case task.StatusStopped:
		return "stopped"
	default:
		return ""
	}
}

func hostTaskSubject(info task.TaskInfo) string {
	switch info.Type {
	case task.TaskTypeAgent:
		name := strings.TrimSpace(info.AgentName)
		desc := strings.TrimSpace(info.Description)
		switch {
		case strings.EqualFold(name, "agent") && desc != "":
			return desc
		case name != "" && desc != "" && !strings.EqualFold(name, desc):
			return name + ": " + desc
		case desc != "":
			return desc
		case name != "":
			return name
		}
	case task.TaskTypeBash:
		if info.Description != "" {
			return info.Description
		}
		if info.Command != "" {
			return info.Command
		}
	}
	return info.Description
}

func utf8Head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// ── /context breakdown accounting ───────────────────────────────────────────

func (h *Host) sessionMaxOutput() int {
	if h.store == nil || h.currentModel == nil {
		return 0
	}
	maxOut := h.store.EffectiveMaxOutput(h.currentModel.Provider, h.store.ResolveAuthMethod(h.currentModel), h.currentModel.ModelID)
	return llm.OutputCap(maxOut)
}

func (h *Host) contextUsage() chat.ContextUsage {
	maxOutput := h.sessionMaxOutput()
	window, budget := chat.GetContextLimits(h.store, h.currentModel, maxOutput)
	var threshold int
	if h.settings != nil {
		threshold = chat.GetCompactionThreshold(h.settings.Compaction(), h.store, h.currentModel, maxOutput)
	}
	usage := chat.ContextUsage{
		ModelName:           h.modelDisplayName(),
		ContextWindow:       window,
		ContextBudget:       budget,
		CompactionThreshold: threshold,
		ContextTokens:       h.contextTokens,
	}
	if h.store != nil && h.currentModel != nil {
		_, _, usage.Overridden = h.store.ContextLimit(h.currentModel.ModelID)
	}

	var sys core.System
	var tools *core.Tools
	var messages []core.Message
	if h.runtime != nil && h.runtime.Active() {
		sys, tools = h.runtime.System(), h.runtime.Tools()
		messages = h.runtime.Messages()
	} else {
		messages = h.activeMessages()
	}
	if sys == nil || tools == nil {
		params := h.promptParams()
		usage.SystemPrompt = ai.EstimateTokens(params.System().Prompt())
		for _, schema := range params.ToolSchemas() {
			size := core.EstimateToolSchemaTokens(schema)
			if mcp.IsMCPTool(schema.Name) {
				usage.MCPTools += size
			} else {
				usage.Tools += size
			}
		}
	} else {
		usage.SystemPrompt = ai.EstimateTokens(sys.Prompt())
		for _, t := range tools.All() {
			size := core.EstimateToolSchemaTokens(t.Schema())
			if mcp.IsMCPTool(t.Schema().Name) {
				usage.MCPTools += size
				continue
			}
			usage.Tools += size
		}
	}
	defBuiltins, defBuiltinTok := h.deferredStaticSchemas(h.deferredOverrides(), h.effectiveDisabledTools())
	decision := h.mcpExposureDecision()
	usage.DeferredTools = len(defBuiltins) + decision.DeferredTools
	usage.DeferredTokens = defBuiltinTok + decision.DeferredTokens

	for _, msg := range messages {
		addHostContextUsage(&usage, hostMessageWire(msg))
	}
	if h.reminders != nil {
		for _, pending := range h.reminders.Pending() {
			addHostContextUsage(&usage, pending)
		}
	}
	return usage
}

func addHostContextUsage(usage *chat.ContextUsage, text string) {
	conversation := ai.EstimateTokens(text)
	for _, block := range reminder.Blocks(text) {
		size := ai.EstimateTokens(block.Text)
		switch block.Source {
		case reminder.ProviderSkillsDirectory:
			usage.Skills += size
			conversation -= size
		case reminder.ProviderMemoryUser, reminder.ProviderMemoryProject, reminder.ProviderMemoryAuto, reminder.ProviderMemoryRecall:
			usage.MemoryFiles += size
			conversation -= size
		}
	}
	if conversation > 0 {
		usage.Messages += conversation
	}
}

func hostMessageWire(msg core.Message) string {
	var b strings.Builder
	for _, block := range msg.Content {
		switch block.Type {
		case ai.BlockText, ai.BlockThinking:
			b.WriteString(block.Text)
		case ai.BlockToolCall:
			if block.ToolCall != nil {
				b.WriteString(block.ToolCall.Name)
				b.WriteString(block.ToolCall.Input)
			}
		case ai.BlockToolResult:
			if block.ToolResult != nil {
				b.WriteString(block.ToolResult.Content.Text())
			}
		}
	}
	return b.String()
}

// ── Agent display identities, colors & tracker liveness ─────────────────────

func (h *Host) agentColors() map[string]string {
	if h.subagents == nil {
		return nil
	}
	configs := h.subagents.ListConfigs()
	if len(configs) == 0 {
		return nil
	}
	colors := make(map[string]string, len(configs))
	for _, cfg := range configs {
		if cfg == nil || cfg.Name == "" || cfg.Color == "" {
			continue
		}
		colors[strings.ToLower(cfg.Name)] = cfg.Color
	}
	return colors
}

func (h *Host) reserveAgentCallIdentity(callID, toolName, rawInput string) {
	toolName, rawInput = tool.ResolveToolCall(toolName, rawInput)
	if callID == "" || toolName != tool.ToolSubagent {
		return
	}
	if h.agentIdentities == nil {
		h.agentIdentities = make(map[string]chat.AgentDisplay)
	}
	if _, exists := h.agentIdentities[callID]; exists {
		return
	}
	var args struct {
		Action      string `json:"action"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal([]byte(rawInput), &args)
	action := strings.ToLower(strings.TrimSpace(args.Action))
	name := strings.TrimSpace(args.Name)
	if action != "" && action != "start" {
		if name != "" {
			if d, ok := h.agentIdentities[strings.ToLower(name)]; ok {
				h.agentIdentities[callID] = d
			} else if d, ok := h.agentIdentities[name]; ok {
				h.agentIdentities[callID] = d
			}
		}
		return
	}
	if name != "" {
		if existing, exists := h.agentIdentities[strings.ToLower(name)]; exists {
			h.agentIdentities[callID] = existing
			return
		}
	}
	if name == "" {
		name = strings.Join(strings.Fields(args.Description), " ")
	}
	const paletteLen = 6
	d := chat.AgentDisplay{
		ID:       callID,
		Name:     name,
		ColorKey: h.nextAgentColor,
	}
	h.agentIdentities[callID] = d
	if name != "" {
		h.agentIdentities[name] = d
		h.agentIdentities[strings.ToLower(name)] = d
	}
	h.nextAgentColor = (h.nextAgentColor + 1) % paletteLen
}

func (h *Host) bindAgentResultIdentity(callID string, details any) {
	ad, ok := details.(toolresult.AgentDetails)
	if !ok {
		return
	}
	if h.agentIdentities == nil {
		h.agentIdentities = make(map[string]chat.AgentDisplay)
	}
	var d chat.AgentDisplay
	var has bool
	for _, key := range []string{strings.ToLower(strings.TrimSpace(ad.Identity.Name)), strings.TrimSpace(ad.Identity.Name), ad.TaskID, ad.Identity.ID, callID} {
		if key != "" {
			if existing, ok := h.agentIdentities[key]; ok {
				d, has = existing, true
				break
			}
		}
	}
	if !has {
		const paletteLen = 6
		d = chat.AgentDisplay{ID: callID, ColorKey: h.nextAgentColor}
		h.nextAgentColor = (h.nextAgentColor + 1) % paletteLen
	}
	if id := strings.TrimSpace(ad.Identity.ID); id != "" {
		d.ID = id
	} else if ad.TaskID != "" {
		d.ID = ad.TaskID
	}
	if name := strings.TrimSpace(ad.Identity.Name); name != "" {
		d.Name = name
	}
	for _, key := range []string{callID, ad.TaskID, ad.Identity.ID, d.Name, strings.ToLower(d.Name)} {
		if key != "" {
			h.agentIdentities[key] = d
		}
	}
}

func hostTaskCompletionKey(id string, attempt int) string {
	if attempt <= 0 {
		return id
	}
	return fmt.Sprintf("%s#%d", id, attempt)
}

func (h *Host) markTaskCompletionShown(id string, attempt int) {
	if id == "" {
		return
	}
	if h.taskCompletionsShown == nil {
		h.taskCompletionsShown = make(map[string]bool)
	}
	h.taskCompletionsShown[hostTaskCompletionKey(id, attempt)] = true
}

func (h *Host) taskCompletionShown(id string) bool {
	if id == "" || h.tasks == nil {
		return true
	}
	worker, known := h.tasks.Get(id)
	if !known {
		return true
	}
	return h.taskCompletionsShown[hostTaskCompletionKey(id, worker.GetStatus().Attempt)]
}

func (h *Host) executingTrackerItem(it *todo.Item) bool {
	if it == nil {
		return false
	}
	id := todo.BackgroundTaskID(it)
	if id == "" {
		return h.streaming
	}
	if h.tasks == nil {
		return false
	}
	worker, ok := h.tasks.Get(id)
	if !ok {
		return false
	}
	return worker.GetStatus().Status == task.StatusRunning
}
