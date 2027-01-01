package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/genai-io/san/docs"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/filecache"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/fs"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"go.uber.org/zap"
)

// BuildParams contains all values needed to construct a core.Agent.
// The app layer assembles this from env, services, and workspace state.
type BuildParams struct {
	SessionID      string
	Provider       llm.Provider
	ModelID        string
	MaxTokens      int
	ThinkingEffort string
	// CompactClient overrides the summarization model for automatic compaction
	// while keeping context-budget calculation on the main client. Nil uses the
	// main client.
	CompactClient *llm.Client
	// RecallTarget overrides the model used by MemoryRecaller. Nil uses the
	// main provider/model at its lowest thinking effort.
	RecallTarget *llm.ResolvedModel

	CWD     string
	CWDFunc func() string // dynamic CWD for tool execution; falls back to CWD if nil
	// AllowCrossDirResume skips saved-vs-requested CWD validation on Resume for
	// global non-project sessions (such as San Desk).
	AllowCrossDirResume bool

	// Stream timeout tuning. Zero values (default) use the core defaults:
	// FirstChunkTimeout = 5m, IdleTimeout = 3m.
	StreamFirstChunkTimeout time.Duration
	StreamIdleTimeout       time.Duration

	// AgentCatalog provides discovery summaries of enabled predefined agents.
	// Full agent prompts stay in the worker's own context.
	AgentCatalog func() string

	// Persona overrides the system-prompt parts (identity / behavior / rules)
	// from the active persona. Empty fields keep San's built-in defaults.
	Persona system.Persona

	DisabledTools  map[string]bool
	DisableImages  bool            // policy-level opt-out of image input
	DeferredTools  map[string]bool // true defers built-in/native tools behind ToolSearch/ToolCall
	DeferredActive bool            // keeps ToolSearch/ToolCall registered for deferred MCP sessions
	DeferredMCP    func() []core.Tool
	MCPTools       []core.Tool
	NativeTools    []core.Tool     // host-owned tools, subject to the same permission gate
	Tasks          *task.RunSet    // nil retains the native default
	Skills         *skill.Registry // nil retains the native default
	Plugins        *plugin.Registry
	PluginRoot     func() string // optional session-owned invocation scope

	AutoMemory AutoMemoryConfig
	// CompactionPolicy is read before inference; nil uses the default policy.
	CompactionPolicy func() core.CompactionPolicy

	// ShellDirHelp overrides cwd guidance without changing execution behavior.
	// Empty keeps the default for hosts that apply directory changes.
	ShellDirHelp string

	// PermissionRules and PermissionJudge are the two stages of the
	// pre-execution permission gate: the rules stage applies the static rules
	// (permit/reject/prompt); the judge stage is the LLM judge consulted
	// only on a gray-zone prompt (AutoPilot.Permission). CanApproveByHook
	// guards the way past both: it vets a PreToolUse hook's "allow" against the
	// settings, so a hook cannot waive a deny rule, the circuit breaker, a
	// confirmation tier or an explicit ask rule. Nil fails closed.
	PermissionRules  PermDecisionFunc
	PermissionJudge  PermJudgeFunc
	CanApproveByHook PermHookApprovalFunc

	// ResultFilter may replace a tool result before the model is told about it — an
	// output too large for the window, kept elsewhere and referenced. Nil
	// sends every result through as it came.
	ResultFilter core.ResultFilter

	HookEngine   hook.Handler
	AskUser      tool.AskUserFunc
	ToolActivity func(toolCallID string, msg string)
	// BashPromptResponder answers prompts a command raises *while it runs*
	// (AutoPilot.BashPrompt plus the masked secret input) — a separate concern
	// from the pre-execution gate above.
	BashPromptResponder tool.BashPromptResponderProvider

	// OnEvent observes every agent lifecycle event synchronously, alongside
	// outbox delivery. Used by the trace writer; nil leaves recording off.
	OnEvent func(core.Event)
	OnStep  func(context.Context)
	// Recording owns native runtime and utility-call records. Application hosts
	// always bind it; unrecorded embedders and focused tests may leave it nil.
	Recording *session.Session
	Route     *session.RouteMeta
	recorder  *session.Recorder
	resuming  bool

	// FileCache tracks the files the session touched; an automatic compaction
	// restores the most recent ones. Nil restores none.
	FileCache *filecache.Cache
	// DeskReminder supplies the main session's current Desk reminder, if any.
	DeskReminder func() string
	// SubagentModels supplies the main session's Auto subagent model pool reminder, if any.
	SubagentModels func() string
	// DeferredDirectory supplies the bare-name directory of deferred built-in and MCP tools.
	DeferredDirectory func() string
	// DocsDir points to San's materialized local docs directory (e.g. ~/.san/docs)
	// so main sessions can read San documentation on demand.
	DocsDir string
	// FileViews tracks read versions for Read-before-Edit/Write checks, not content.
	// Hosts retain it across runtime rebuilds; nil uses the TUI's default views.
	FileViews *fs.FileViews

	// ToolResponse receives native ToolResult.HookResponse payloads, not model
	// output or SDK Details, synchronously before ToolEnd. Hosts retain them by
	// call ID until PostTool. Must be concurrency-safe; nil uses the TUI store.
	ToolResponse func(callID string, response any)
}

// EnsureDocsDir materializes San's embedded documentation under ~/.san/docs
// and returns the directory path, or "" if the directory cannot be prepared.
func EnsureDocsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	dir := filepath.Join(confdir.Dir(home), "docs")
	if err := docs.EnsureDir(dir); err != nil {
		log.Logger().Warn("failed to materialize san docs", zap.String("dir", dir), zap.Error(err))
		return ""
	}
	return dir
}

// System returns the system prompt these params build. Exported so a caller
// can inspect the prompt — its size, its sections — before any session exists;
// buildAgent renders from this same function, so the two cannot drift.
func (p BuildParams) System() core.System {
	return system.Build(core.ScopeMain,
		system.WithPersona(p.Persona),
		system.WithDocsDir(p.DocsDir),
		system.WithEnvironment(system.Environment{
			Shell: shell.DefaultShellName(),
			HasGH: p.hasGH(),
		}),
	)
}

func (p BuildParams) hasGH() bool {
	for _, sh := range shell.Shells() {
		if !p.DisabledTools[sh.Kind.ToolName()] && sh.HasCommand("gh") {
			return true
		}
	}
	return false
}

// StripToolImages wraps tools to omit ai.BlockImage outputs whenever image
// input is disabled by policy or unsupported by the active model.
func StripToolImages(tools []core.Tool, disableImages bool, provider llm.Provider, modelID string) []core.Tool {
	mode := resolveImageMode(disableImages, provider, modelID)
	if mode == fs.ImagesAllowed || len(tools) == 0 {
		return tools
	}
	reason := imageOmitReason(mode)
	out := make([]core.Tool, len(tools))
	for i, t := range tools {
		out[i] = tool.StripImages(t, reason)
	}
	return out
}

func resolveImageMode(disableImages bool, provider llm.Provider, modelID string) fs.ImageMode {
	if disableImages {
		return fs.ImagesBlockedByPolicy
	}
	if provider != nil && modelID != "" && !llm.SupportsImages(provider, modelID) {
		return fs.ImagesUnsupported
	}
	return fs.ImagesAllowed
}

func (p BuildParams) imageMode() fs.ImageMode {
	return resolveImageMode(p.DisableImages, p.Provider, p.ModelID)
}

func imageOmitReason(mode fs.ImageMode) string {
	if mode == fs.ImagesBlockedByPolicy {
		return "image input is disabled by policy"
	}
	return "current model does not support image input"
}

// Schemas returns the built-in tool definitions these params produce: the
// standard set after the disabled-tools filter, plus any conditional extras.
// MCP tools are not included — they arrive as ready-made core.Tools rather
// than schemas, and are wired in separately.
func (p BuildParams) Schemas() []core.ToolSchema {
	return (&tool.Set{
		Disabled:      p.DisabledTools,
		AgentCatalog:  p.AgentCatalog,
		ShellDirHelp:  p.ShellDirHelp,
		DisableImages: p.imageMode() != fs.ImagesAllowed,
	}).Tools()
}

// ToolSchemas returns the tool definitions an agent built from p sends, MCP
// tools and ToolSearch/ToolCall/ToolScript included, in the order it sends them.
func (p BuildParams) ToolSchemas() []core.ToolSchema {
	tools := tool.AdaptToolRegistry(p.Schemas(), func() string { return p.CWD })
	p.applyTools(tools, nil, nil)
	return tools.Schemas()
}

func (p BuildParams) applyTools(
	tools *core.Tools,
	gateRef *core.Gate,
	postTool func(ctx context.Context, call ai.ToolCall, res sdkagent.Result, err error),
) func() []core.Tool {
	var deferredStatic []core.Tool
	if len(p.DeferredTools) > 0 {
		for _, t := range tools.All() {
			name := t.Schema().Name
			if p.DeferredTools[name] {
				deferredStatic = append(deferredStatic, t)
				tools.Remove(name, "deferred:"+name)
			}
		}
	}
	for _, t := range p.NativeTools {
		name := t.Schema().Name
		if p.DisabledTools[name] {
			continue
		}
		if p.DeferredTools[name] {
			deferredStatic = append(deferredStatic, t)
			continue
		}
		tools.Add(t, "native:"+name)
	}
	imgMode := p.imageMode()
	wrapTool := func(t core.Tool) core.Tool {
		if imgMode == fs.ImagesAllowed {
			return t
		}
		return tool.StripImages(t, imageOmitReason(imgMode))
	}
	for _, t := range p.MCPTools {
		if p.DisabledTools[t.Schema().Name] {
			continue
		}
		tools.Add(wrapTool(t), "mcp:"+t.Schema().Name)
	}
	var deferredCatalog func() []core.Tool
	hasDeferredMCP := p.DeferredActive || (p.DeferredMCP != nil && len(p.DeferredMCP()) > 0)
	if len(deferredStatic) > 0 || hasDeferredMCP {
		deferredMCP := p.DeferredMCP
		catalog := func() []core.Tool {
			var extra []core.Tool
			if deferredMCP != nil {
				for _, t := range deferredMCP() {
					extra = append(extra, wrapTool(t))
				}
			}
			out := make([]core.Tool, 0, len(deferredStatic)+len(extra))
			out = append(out, deferredStatic...)
			out = append(out, extra...)
			return out
		}
		if p.DisabledTools[tool.ToolToolCall] {
			// Promote mode: ToolCall is disabled, so ToolSearch loads matched
			// deferred tools directly into req.Tools for native invocation.
			searchTool := tool.NewDeferredSearchTool(catalog, func(item core.Tool) {
				tools.Add(item, "promoted:"+item.Schema().Name)
			})
			tools.Add(searchTool, "deferred:"+tool.ToolToolSearch)
		} else {
			searchTool, callTool := tool.NewDeferredTools(catalog)
			tools.Add(searchTool, "deferred:"+tool.ToolToolSearch)
			tools.Add(callTool, "deferred:"+tool.ToolToolCall)
			deferredCatalog = catalog
		}
	}
	if !p.DisabledTools[tool.ToolToolScript] {
		deferredMCP := p.DeferredMCP
		scriptCatalog := func() []core.Tool {
			direct := tools.All()
			var extra []core.Tool
			if deferredMCP != nil {
				for _, t := range deferredMCP() {
					extra = append(extra, wrapTool(t))
				}
			}
			out := make([]core.Tool, 0, len(direct)+len(deferredStatic)+len(extra))
			out = append(out, direct...)
			out = append(out, deferredStatic...)
			out = append(out, extra...)
			return out
		}
		var gate core.Gate
		if gateRef != nil {
			gate = func(ctx context.Context, call sdkagent.PreToolContext) (sdkagent.Decision, error) {
				if *gateRef == nil {
					return sdkagent.Decision{}, nil
				}
				return (*gateRef)(ctx, call)
			}
		}
		tools.Add(tool.NewToolScriptTool(tool.ToolScriptConfig{
			Catalog:  scriptCatalog,
			Gate:     gate,
			PostTool: postTool,
		}), "script:"+tool.ToolToolScript)
	}
	return deferredCatalog
}

// DeferredBuiltinNames returns the enabled built-in/native tool names that
// BuildParams defers behind ToolSearch/ToolCall, so subagent parent ceilings
// remain intact even when main defers a built-in tool.
func (p BuildParams) DeferredBuiltinNames() []string {
	if len(p.DeferredTools) == 0 {
		return nil
	}
	var out []string
	for _, s := range p.Schemas() {
		if p.DeferredTools[s.Name] {
			out = append(out, s.Name)
		}
	}
	for _, t := range p.NativeTools {
		name := t.Schema().Name
		if !p.DisabledTools[name] && p.DeferredTools[name] {
			out = append(out, name)
		}
	}
	return out
}

type buildOption func(*core.Config, *llm.Client)

func withoutOutbox() buildOption {
	return func(cfg *core.Config, _ *llm.Client) { cfg.OutboxBuf = -1 }
}

func withRequestContext(appendContext func([]core.Message, bool) ([]core.Message, func() core.Event)) buildOption {
	return func(cfg *core.Config, _ *llm.Client) { cfg.Inference.AppendContext = appendContext }
}

func withClient(capture func(*llm.Client)) buildOption {
	return func(_ *core.Config, c *llm.Client) { capture(c) }
}

func buildAgent(p BuildParams, opts ...buildOption) (core.Agent, *PermissionGate, error) {
	if p.Provider == nil {
		return nil, nil, fmt.Errorf("no LLM provider configured")
	}
	if p.Recording != nil && p.PermissionRules == nil {
		return nil, nil, fmt.Errorf("typed runtime requires a permission policy")
	}
	if err := p.prepareRecording(); err != nil {
		return nil, nil, err
	}

	client := llm.NewClient(p.Provider, p.ModelID, p.MaxTokens)
	client.SetThinkingEffort(p.ThinkingEffort)
	client.SetDisableImages(p.DisableImages)

	sys := p.System()

	cwdFunc := p.CWDFunc
	if cwdFunc == nil {
		cwd := p.CWD
		cwdFunc = func() string { return cwd }
	}

	var providerName, transcriptPath string
	if p.Provider != nil {
		providerName = p.Provider.Name()
	}
	if p.Recording != nil {
		transcriptPath = p.Recording.Path()
	}
	configDir, skillsDir := setting.UserEnvDirs()
	runtimeMeta := setting.RuntimeEnvMeta{
		SessionID:      p.SessionID,
		Provider:       providerName,
		Model:          p.ModelID,
		TranscriptPath: transcriptPath,
		ConfigDir:      configDir,
		SkillsDir:      skillsDir,
	}

	imgMode := p.imageMode()
	schemas := p.Schemas()
	var adaptOpts []tool.AdaptOption
	toolContext := func(ctx context.Context) context.Context {
		ctx = fs.WithImageMode(ctx, imgMode)
		ctx = tool.WithMessageSource(ctx, "", 0)
		if p.Recording != nil {
			snapshot := p.Recording.Snapshot()
			if source, ok := snapshot.ToolCallSource(core.ToolCallIDFromContext(ctx)); ok {
				ctx = tool.WithMessageSource(ctx, source.Session, source.Seq)
			}
		}
		if p.Tasks != nil {
			ctx = task.WithRunSet(task.WithSessionID(ctx, p.SessionID), p.Tasks)
		}
		if p.Plugins != nil {
			ctx = plugin.WithRegistry(ctx, p.Plugins)
			if p.PluginRoot != nil {
				ctx = plugin.WithRoot(ctx, p.PluginRoot())
			}
			ctx = fs.WithShellEnvProvider(ctx, plugin.PluginEnv)
		}
		meta := runtimeMeta
		meta.ProjectDir = cwdFunc()
		ctx = fs.AppendShellEnv(ctx, setting.RuntimeEnv(meta)...)
		if p.Skills != nil {
			ctx = skill.WithRegistry(ctx, p.Skills)
		}
		if p.FileViews != nil {
			return fs.WithFileViews(ctx, p.FileViews)
		}
		return ctx
	}
	adaptOpts = append(adaptOpts, tool.WithToolContext(toolContext))
	if p.ToolResponse != nil {
		adaptOpts = append(adaptOpts, tool.WithSideEffectHandler(p.ToolResponse))
	}
	if p.AskUser != nil {
		adaptOpts = append(adaptOpts, tool.WithAskUser(p.AskUser))
	}
	if p.ToolActivity != nil {
		adaptOpts = append(adaptOpts, tool.WithToolActivity(p.ToolActivity))
	}
	if p.BashPromptResponder != nil {
		adaptOpts = append(adaptOpts, tool.WithBashPromptResponderProvider(p.BashPromptResponder))
	}
	pg := NewPermissionGate(p.PermissionRules)
	pg.SetJudge(p.PermissionJudge)
	pg.SetHookAllowCheck(p.CanApproveByHook)
	disabledTools, hasPermissionRules := p.DisabledTools, p.PermissionRules != nil
	adaptOpts = append(adaptOpts, tool.WithPermissionCheck(func(ctx context.Context, name string, input map[string]any) (bool, string) {
		if disabledTools[name] || !hasPermissionRules {
			return false, "agent execution is unavailable"
		}
		return pg.Check(ctx, name, input, false, "")
	}))
	var ag core.Agent
	adaptOpts = append(adaptOpts, tool.WithMessagesGetterProvider(func() []core.Message {
		if ag == nil {
			return nil
		}
		return ag.Messages()
	}))
	tools := tool.AdaptToolRegistry(schemas, cwdFunc, adaptOpts...)
	var scriptGate core.Gate
	scriptPostTool := func(_ context.Context, call ai.ToolCall, res sdkagent.Result, err error) {
		eng, ok := p.HookEngine.(*hook.Engine)
		if !ok || eng == nil {
			return
		}
		tr := core.ToolResult{
			ToolCallID: call.ID,
			ToolName:   call.Name,
			Content:    sdkagent.ResultContent(res, err),
			IsError:    err != nil,
		}
		PostTool(tr, tool.PopSideEffect(call.ID), eng, WorkspaceCallbacks{})
	}
	deferredCatalog := p.applyTools(tools, &scriptGate, scriptPostTool)

	compactClient := client
	if p.CompactClient != nil {
		compactClient = p.CompactClient
		if p.DisableImages {
			compactClient.SetDisableImages(true)
		}
	}
	cache := p.FileCache
	compactFunc := func(ctx context.Context, msgs []core.Message) (core.Compaction, error) {
		scope := p.Recording.Completion(session.PurposeCompaction)
		budget := client.ContextBudget()
		threshold := client.CompactionThresholdFunc(p.CompactionPolicy)()
		keepBudget := budget
		if threshold > 0 && (keepBudget == 0 || threshold < keepBudget) {
			keepBudget = threshold
		}
		keep := core.KeepRecentTokens
		if keepBudget > 0 {
			keep = min(keep, keepBudget/4)
		}
		toSummarize, kept, splitTurn := core.SplitTurnCompaction(msgs, keep)
		var through uint64
		var prevRead, prevMod []string
		if p.Recording != nil {
			snap := p.Recording.Snapshot()
			if prev := snap.LastCompactionDetails(); prev != nil {
				prevRead, prevMod = prev.ReadFiles, prev.ModifiedFiles
			}
			if len(kept) > 0 {
				if cut, ok := snap.CompactionThrough(toSummarize, kept); ok {
					through = cut
				} else {
					toSummarize, kept, splitTurn = msgs, nil, false
				}
			}
		}
		readFiles, modifiedFiles := core.TrackedFilesForCompaction(toSummarize, prevRead, prevMod)
		var details *session.CompactDetails
		if splitTurn || len(readFiles) > 0 || len(modifiedFiles) > 0 {
			details = &session.CompactDetails{
				ReadFiles:     readFiles,
				ModifiedFiles: modifiedFiles,
				SplitTurn:     splitTurn,
			}
		}
		tokensBefore := (&ai.Request{Messages: msgs}).EstimateTokens()
		result := scope.Compaction("", session.CompactionOptions{
			Through:      through,
			TokensBefore: tokensBefore,
			Details:      details,
		})
		summarizeMsgs := compactClient.RequestMessages(toSummarize)
		text, incremental := core.PrepareCompactionText(summarizeMsgs, core.CompactionTextOptions{SplitTurn: splitTurn})
		resp, err := compactClient.CompleteUncached(ctx, system.ResolveCompactPrompt(p.CompactionPolicy, incremental), []core.Message{core.UserMessage(text, nil)}, nil, core.CompactMaxTokens, scope.Admission())
		if err != nil {
			return result, err
		}
		summary, err := core.ValidateSummaryResponse(resp, "compaction")
		if err != nil {
			return result, err
		}
		summary = core.WithTrackedFiles(summary, readFiles, modifiedFiles)
		if len(kept) == 0 {
			result.Summary = core.WithRecentRequests(summary, msgs, budget)
		} else {
			result.Summary = summary
			result.Kept = kept
		}
		result.Reminders = postCompactReminders(cwdFunc(), cache, budget)
		if p.Skills != nil {
			result.Reminders = append(result.Reminders, reminder.WrapWithSource(p.Skills.PromptSection(), reminder.ProviderSkillsDirectory))
		}
		if p.DeskReminder != nil {
			result.Reminders = append(result.Reminders, reminder.WrapWithSource(p.DeskReminder(), reminder.ProviderDesk))
		}
		if p.SubagentModels != nil {
			result.Reminders = append(result.Reminders, reminder.WrapWithSource(p.SubagentModels(), reminder.ProviderSubagentModels))
		}
		if p.DeferredDirectory != nil {
			result.Reminders = append(result.Reminders, reminder.WrapWithSource(p.DeferredDirectory(), reminder.ProviderDeferredTools))
		}
		return result, nil
	}

	permissionGate := tool.HookedPermission(p.HookEngine, pg)
	if p.recorder != nil {
		permissionGate = tool.HookedPermission(p.HookEngine, pg, p.recorder.RecordPermission)
	}
	if deferredCatalog != nil {
		permissionGate = tool.GateDeferredTarget(permissionGate, func(name string) bool {
			for _, item := range deferredCatalog() {
				if item.Schema().Name == name {
					return true
				}
			}
			return false
		})
	}
	wrappedGate := func(ctx context.Context, call sdkagent.PreToolContext) (sdkagent.Decision, error) {
		return permissionGate(core.WithToolCallID(toolContext(ctx), call.Call.ID), call)
	}
	// ToolScript inner tools.call invocations have synthetic child IDs that are
	// not top-level assistant tool.call events in the session transcript, so they
	// enforce hooks, rules, and interactive approval cards without recording
	// orphan permission.decide events (or invoking judge FinishPermission).
	scriptPG := pg.WithRules(p.PermissionRules)
	scriptPG.SetJudge(nil)
	innerPermissionGate := tool.HookedPermission(p.HookEngine, scriptPG)
	scriptGate = func(ctx context.Context, call sdkagent.PreToolContext) (sdkagent.Decision, error) {
		return innerPermissionGate(core.WithToolCallID(toolContext(ctx), call.Call.ID), call)
	}
	if err := p.recordCatalogues(sys, tools); err != nil {
		pg.Close()
		return nil, nil, err
	}
	cfg := core.Config{
		ID: "main",
		Inference: core.InferenceConfig{
			ResolveClient: client.TurnClient,
			AdaptMessages: client.RequestMessages,
			Options:       client.CallOptions,
		},
		Compaction: core.CompactionConfig{
			Budget:    client.CompactionThresholdFunc(p.CompactionPolicy),
			Summarize: compactFunc,
		},
		System:       sys,
		Tools:        tools,
		Gate:         wrappedGate,
		ResultFilter: p.ResultFilter,
		OnEvent:      p.OnEvent,
		OnStep:       p.OnStep,

		StreamFirstChunkTimeout: p.StreamFirstChunkTimeout,
		StreamIdleTimeout:       p.StreamIdleTimeout,
	}
	for _, opt := range opts {
		opt(&cfg, client)
	}
	if p.recorder != nil {
		cfg.InferenceAdmission = p.recorder.InferenceAdmission
		cfg.ToolAdmission = p.recorder.ToolAdmission
		cfg.OutputAdmission = p.recorder.OutputAdmission
	}
	ag = core.NewAgent(cfg)
	if p.recorder != nil {
		if err := p.recorder.Err(); err != nil {
			pg.Close()
			return nil, nil, &llm.RecordingError{Err: err}
		}
	}

	return ag, pg, nil
}

// MemoryRecaller uses RecallTarget when configured, otherwise the main model at
// its lowest reasoning effort.
func (p BuildParams) MemoryRecaller() Recaller {
	provider, modelID := p.Provider, p.ModelID
	effort := LowestEffort(p.Provider, nil, &llm.CurrentModelInfo{ModelID: p.ModelID})
	if p.RecallTarget != nil && p.RecallTarget.Provider != nil && p.RecallTarget.ModelID != "" {
		provider, modelID = p.RecallTarget.Provider, p.RecallTarget.ModelID
		if p.RecallTarget.ThinkingEffort != "" {
			effort = p.RecallTarget.ThinkingEffort
		} else {
			effort = LowestEffort(provider, nil, p.RecallTarget.CurrentModelInfo())
		}
	}
	r := Recaller{Provider: provider, Model: modelID, Effort: effort, Recording: p.Recording, IndexLimits: p.AutoMemory.IndexLimits}
	if p.AutoMemory.Recall.Mode == setting.MemoryRecallWait {
		r.Timeout = p.AutoMemory.Recall.Timeout
		if r.Timeout <= 0 {
			r.Timeout = 5 * time.Second
		}
	}
	return r
}

// environmentReminder formats volatile execution context (date, cwd) for
// headless runs and post-compaction restoration.
func environmentReminder(cwd string) string {
	return reminder.WrapWithSource(reminder.FormatEnvironment(cwd, reminder.Today()), reminder.ProviderEnvironment)
}

// instructionReminders reads the same user and project instructions as the TUI.
func instructionReminders(cwd string) []string {
	user, project := system.FormatInstructions(system.LoadMemoryFiles(cwd))
	return []string{
		reminder.WrapWithSource(user, reminder.ProviderMemoryUser),
		reminder.WrapWithSource(project, reminder.ProviderMemoryProject),
	}
}

// postCompactReminders is what an automatic compaction re-attaches: the
// current environment, instructions, and the files most recently read or edited
// when files is set — as many as fit in a quarter of a known budget, so
// compaction still shrinks.
func postCompactReminders(cwd string, files *filecache.Cache, budget int) []string {
	reminders := append([]string{environmentReminder(cwd)}, instructionReminders(cwd)...)
	if files == nil {
		return reminders
	}
	restored, _ := files.RestoreRecent()
	if budget > 0 {
		room := budget // bytes: a quarter of the budget's tokens at ~4 bytes each
		for i, f := range restored {
			room -= len(f.Content)
			if room < 0 {
				restored = restored[:i]
				break
			}
		}
	}
	if len(restored) > 0 {
		reminders = append(reminders, reminder.WrapWithSource(filecache.FormatRestoredFiles(restored), reminder.SourceRestoredFiles))
	}
	return reminders
}
