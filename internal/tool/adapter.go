package tool

import (
	"context"
	"fmt"
	"sync"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// sideEffects stores HookResponse values keyed by tool call ID.
// The TUI retrieves these when handling PostTool events to apply
// environment side effects (cwd changes, file cache, background tasks).
var sideEffects sync.Map

// TODO(sdk-go): write tools with agent.ToolFunc and report progress with agent.Report; this adapter and tool/params.go then go.
// PopSideEffect retrieves and removes the HookResponse for a tool call.
// Returns nil if no side effect was stored.
func PopSideEffect(toolCallID string) any {
	val, ok := sideEffects.LoadAndDelete(toolCallID)
	if !ok {
		return nil
	}
	return val
}

// AskUserFunc poses a structured question to the user and returns their answer.
// The AskUserQuestion tool calls it mid-execution; the TUI layer supplies the
// implementation via AgentToUI.Ask().
type AskUserFunc func(ctx context.Context, req *QuestionRequest) (*QuestionResponse, error)

// AdaptOption configures tool adaptation behavior.
type AdaptOption func(*adaptConfig)

type adaptConfig struct {
	askFn           AskUserFunc
	messagesGetter  MessagesGetter
	activityFn      func(toolCallID string, msg string)
	promptResponder BashPromptResponderProvider
	toolContext     func(context.Context) context.Context
	sideEffectFn    func(string, any)
	permissionCheck perm.PermissionFunc
	executionCWD    func(context.Context) (string, error)
}

// WithExecutionCWD supplies a call-scoped directory captured during authorization.
func WithExecutionCWD(fn func(context.Context) (string, error)) AdaptOption {
	return func(c *adaptConfig) { c.executionCWD = fn }
}

// WithAskUser sets the handler the AskUserQuestion tool uses to ask the user.
func WithAskUser(fn AskUserFunc) AdaptOption {
	return func(c *adaptConfig) { c.askFn = fn }
}

// WithMessagesGetterProvider provides the current parent conversation to tools that
// need it, such as Agent when fork=true.
func WithMessagesGetterProvider(fn MessagesGetter) AdaptOption {
	return func(c *adaptConfig) { c.messagesGetter = fn }
}

// WithToolActivity sets the handler for activity lines emitted by agent-like tools.
func WithToolActivity(fn func(toolCallID string, msg string)) AdaptOption {
	return func(c *adaptConfig) { c.activityFn = fn }
}

// WithBashPromptResponderProvider sets the responder provider for tools that can
// safely handle interactive prompts during execution.
func WithBashPromptResponderProvider(fn BashPromptResponderProvider) AdaptOption {
	return func(c *adaptConfig) { c.promptResponder = fn }
}

// WithToolContext supplies owner-scoped values without replacing cancellation.
func WithToolContext(fn func(context.Context) context.Context) AdaptOption {
	return func(c *adaptConfig) { c.toolContext = fn }
}

// WithSideEffectHandler routes native ToolResult.HookResponse payloads to their
// owning host instead of the default main-agent store. Called synchronously
// before ToolEnd; fn must be concurrency-safe. Call IDs can repeat across hosts.
func WithSideEffectHandler(fn func(toolCallID string, response any)) AdaptOption {
	return func(c *adaptConfig) { c.sideEffectFn = fn }
}

// AdaptTool wraps a legacy Tool as a core.Tool with a dynamic CWD resolver.
func AdaptTool(t Tool, schema core.ToolSchema, cwd func() string, opts ...AdaptOption) core.Tool {
	return adaptTool(t, schema, cwd, adaptationConfig(opts))
}

func adaptationConfig(opts []AdaptOption) adaptConfig {
	var cfg adaptConfig
	for _, o := range opts {
		o(&cfg)
	}
	return cfg
}

func adaptTool(t Tool, schema core.ToolSchema, cwd func() string, cfg adaptConfig) *toolAdapter {
	return &toolAdapter{executionCWD: cfg.executionCWD, toolContext: cfg.toolContext, inner: t, schema: schema, cwd: cwd, askFn: cfg.askFn, messagesGetter: cfg.messagesGetter, activityFn: cfg.activityFn, promptResponder: cfg.promptResponder, sideEffectFn: cfg.sideEffectFn, permissionCheck: cfg.permissionCheck}
}

// AdaptToolRegistry wraps all tools from the global registry as core.Tools.
// The schema list maps tool names to their JSON schemas.
func AdaptToolRegistry(schemas []core.ToolSchema, cwd func() string, opts ...AdaptOption) *core.Tools {
	cfg := adaptationConfig(opts)

	schemaByName := make(map[string]core.ToolSchema, len(schemas))
	for _, s := range schemas {
		if s.Name != "" {
			schemaByName[s.Name] = s
		}
	}

	var adapted []core.Tool
	for name, schema := range schemaByName {
		if t, ok := Get(name); ok {
			adapted = append(adapted, adaptTool(t, schema, cwd, cfg))
		}
	}
	return core.NewTools(adapted...)
}

type shellLabelKey struct{}

// ReportShellLabel enriches the existing SDK partial-result stream with the
// interpreter selected by execution, including commands that produce no output.
func ReportShellLabel(ctx context.Context, label string) {
	if report, ok := ctx.Value(shellLabelKey{}).(func(string)); ok {
		report(label)
	}
}

// toolAdapter wraps a legacy Tool as a core.Tool.
type toolAdapter struct {
	inner           Tool
	schema          core.ToolSchema
	cwd             func() string
	askFn           AskUserFunc
	messagesGetter  MessagesGetter
	activityFn      func(toolCallID string, msg string)
	promptResponder BashPromptResponderProvider
	toolContext     func(context.Context) context.Context
	sideEffectFn    func(string, any)
	permissionCheck perm.PermissionFunc
	executionCWD    func(context.Context) (string, error)
}

func (a *toolAdapter) Schema() core.ToolSchema { return a.schema }

func (a *toolAdapter) Run(ctx context.Context, call ai.ToolCall) (agent.Result, error) {
	if a.toolContext != nil {
		ctx = a.toolContext(ctx)
	}
	input, _ := core.ParseToolInput(call.Input)
	if a.permissionCheck != nil {
		ctx = context.WithValue(ctx, permissionCheckKey{}, a.permissionCheck)
	}
	cwd := ""
	if a.executionCWD != nil {
		var err error
		cwd, err = a.executionCWD(ctx)
		if err != nil {
			return agent.Result{}, err
		}
	} else if a.cwd != nil {
		cwd = a.cwd()
	}
	if a.messagesGetter != nil {
		ctx = WithMessagesGetter(ctx, a.messagesGetter)
	}
	if a.promptResponder != nil {
		ctx = ContextWithBashPromptResponderProvider(ctx, a.promptResponder)
	}
	// Shell output uses the SDK's display-only partial results, not activity
	// strings: the rounded counter must not become the source of row counts.
	if IsShellTool(a.inner.Name()) {
		inherited := BashProgressFromContext(ctx)
		reportCtx := ctx
		var shellLabel string
		ctx = context.WithValue(ctx, shellLabelKey{}, func(label string) {
			shellLabel = label
			agent.Report(reportCtx, agent.Result{Details: toolresult.BashDetails{ShellLabel: label}})
		})
		ctx = ContextWithBashProgress(ctx, func(lines int, bytes int64, tail string) {
			agent.Report(reportCtx, agent.Result{
				Content: ai.TextContent(formatBashProgress(lines, bytes)),
				Details: toolresult.BashDetails{ShellLabel: shellLabel, LineCount: lines, Tail: tail, TailTruncated: bytes > int64(len(tail))},
			})
			if inherited != nil {
				inherited(lines, bytes, tail)
			}
		})
	}
	if IsAgentToolName(a.inner.Name()) {
		if a.activityFn != nil {
			if callID := core.ToolCallIDFromContext(ctx); callID != "" {
				input["_onActivity"] = ActivityFunc(func(msg string) {
					a.activityFn(callID, msg)
				})
			}
		}
		// Forward the interaction channel so foreground subagents can route
		// AskUserQuestion prompts to the user through their spawning turn.
		if a.askFn != nil {
			input["_onQuestion"] = AskQuestionFunc(a.askFn)
		}
	}

	var result toolresult.ToolResult
	if it, ok := a.inner.(InteractiveTool); ok && it.RequiresInteraction() && a.askFn != nil {
		request, err := it.PrepareInteraction(ctx, input, cwd)
		if err != nil {
			return agent.Result{}, err
		}
		qr, ok := request.(*QuestionRequest)
		if !ok {
			return agent.Result{}, fmt.Errorf("unexpected interaction type")
		}
		resp, err := a.askFn(ctx, qr)
		if err != nil {
			return agent.Result{}, err
		}
		result = it.ExecuteWithResponse(ctx, input, resp, cwd)
	} else {
		result = a.inner.Execute(ctx, input, cwd)
	}

	if callID := core.ToolCallIDFromContext(ctx); callID != "" && result.HookResponse != nil {
		if a.sideEffectFn != nil {
			a.sideEffectFn(callID, result.HookResponse)
		} else {
			sideEffects.Store(callID, result.HookResponse)
		}
	}

	// Details ride on the result, where the interface and the transcript
	// recorder both read them off ToolEnd; the model receives text plus any
	// multimodal image attachments.
	text := result.FormatForLLM()
	var content ai.Content
	if text != "" || len(result.Images) == 0 {
		content = append(content, ai.TextBlock(text))
	}
	for _, img := range result.Images {
		content = append(content, ai.ImageBlock(img))
	}
	res := agent.Result{Content: content, Details: result.Details}
	if !result.Success {
		// Keep full output in Content, and use only the reason in error notices.
		if result.Error != "" {
			return res, fmt.Errorf("%s", result.Error)
		}
		return res, fmt.Errorf("%s", text)
	}
	return res, nil
}

// WithPermissionCheck lets tools gate a continuation with the parent's policy.
func WithPermissionCheck(check perm.PermissionFunc) AdaptOption {
	return func(c *adaptConfig) { c.permissionCheck = check }
}

type permissionCheckKey struct{}

// CheckPermission fails closed outside a parent runtime with a permission gate.
func CheckPermission(ctx context.Context, name string, input map[string]any) (bool, string) {
	check, ok := ctx.Value(permissionCheckKey{}).(perm.PermissionFunc)
	if !ok {
		return false, "continuation requires the parent permission gate"
	}
	return check(ctx, name, input)
}

type noImageTool struct {
	inner  core.Tool
	reason string
}

// StripImages wraps a tool so ai.BlockImage outputs are replaced with a concise
// omission notice instead of being sent to the model or persisted.
func StripImages(t core.Tool, reason string) core.Tool {
	if t == nil {
		return nil
	}
	if _, ok := t.(*noImageTool); ok {
		return t
	}
	return &noImageTool{inner: t, reason: reason}
}

func (t *noImageTool) Schema() core.ToolSchema { return t.inner.Schema() }

func (t *noImageTool) Run(ctx context.Context, call ai.ToolCall) (agent.Result, error) {
	res, err := t.inner.Run(ctx, call)
	if !res.Content.Has(ai.BlockImage) {
		return res, err
	}
	filtered := make(ai.Content, 0, len(res.Content))
	omitted := 0
	for _, blk := range res.Content {
		if blk.Type == ai.BlockImage {
			omitted++
			continue
		}
		filtered = append(filtered, blk)
	}
	notice := fmt.Sprintf("[image omitted: %s]", t.reason)
	if omitted > 1 {
		notice = fmt.Sprintf("[%d images omitted: %s]", omitted, t.reason)
	}
	filtered = append(filtered, ai.TextBlock(notice))
	res.Content = filtered
	return res, err
}
