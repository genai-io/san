package tool

import (
	"context"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool/toolresult"
)

const (
	// IconAgent is the display icon for agent tool results.
	IconAgent = "a"
)

// messagesGetterKey is the context key for parent messages getter (used by fork).
type messagesGetterKey struct{}

// agentIDKey carries the broker address of the agent whose tools are running,
// so SendMessage can stamp the sender. Empty for the main conversation.
type agentIDKey struct{}

type messageSourceKey struct{}

type messageSource struct {
	session string
	seq     uint64
}

// WithMessageSource carries trusted native provenance for messages sent by a tool.
// The source comes from the admitted call, never from model-supplied arguments.
func WithMessageSource(ctx context.Context, sessionID string, seq uint64) context.Context {
	return context.WithValue(ctx, messageSourceKey{}, messageSource{sessionID, seq})
}

func MessageSourceFromContext(ctx context.Context) (string, uint64) {
	source, _ := ctx.Value(messageSourceKey{}).(messageSource)
	return source.session, source.seq
}

// WithAgentID marks the context with the running subagent's broker address.
func WithAgentID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, agentIDKey{}, id)
}

// AgentIDFromContext returns the running subagent's broker address, or "" when
// the caller is the main conversation.
func AgentIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(agentIDKey{}).(string); ok {
		return id
	}
	return ""
}

// WithMessagesGetter returns a context carrying a messages getter for fork support.
func WithMessagesGetter(ctx context.Context, getter MessagesGetter) context.Context {
	return context.WithValue(ctx, messagesGetterKey{}, getter)
}

// GetMessagesGetter returns the messages getter from context, if any.
func GetMessagesGetter(ctx context.Context) MessagesGetter {
	if g, ok := ctx.Value(messagesGetterKey{}).(MessagesGetter); ok {
		return g
	}
	return nil
}

// AgentExecutor is the interface for executing agents.
// This allows the Agent tool to be decoupled from the agent package.
type AgentExecutor interface {
	// Run may return an unfinished result alongside an error; callers must
	// preserve its partial content and transcript identity.
	Run(ctx context.Context, req AgentExecRequest) (*AgentExecResult, error)
	RunBackground(req AgentExecRequest) (AgentTaskInfo, error)
	AgentConfig(name string) (AgentConfigInfo, bool)
	ResolveAgentSelection(name string) (AgentConfigInfo, any, bool)
	ParentModelID() string
}

// ActivityFunc is called when the agent reports activity.
type ActivityFunc func(msg string)

// MessagesGetter returns the current parent conversation messages.
// Used by fork to inherit conversation context.
type MessagesGetter func() []core.Message

// AgentExecRequest contains parameters for agent execution.
type AgentExecRequest struct {
	AllowTools          []string // Exact worker tool selection: nil inherits; empty selects none.
	DenyTools           []string // Exact names to subtract from the selection.
	SourceSession       string   // trusted cross-session input origin; never model-facing
	SourceSeq           uint64
	OnIdentity          func(toolresult.AgentIdentity) // display-only; reported before work begins
	ResumeTaskID        string                         // Continue the same task and native child session with Prompt only.
	ResumeAttempt       int                            // Internal approval-time execution fence; not model-facing.
	ParentToolCallID    string                         // internal spawning call correlation; never model-facing
	Flow                *FlowOrigin                    // internal Flow attribution; never model-facing
	ParentTaskID        string                         // scheduler task that owns this run; never model-facing
	Agent               string
	ResolvedAgentConfig any // exact approval-time configuration; never model-facing
	Prompt              string
	Description         string
	Background          bool
	Model               string
	Effort              string
	MaxSteps            int
	Mode                string
	// TaskID is the stable task address for foreground and background runs.
	// The executor registers its inbox only while an execution is active.
	TaskID     string
	OnActivity ActivityFunc
	// ActivityMaxChars bounds tool-call activity strings when positive.
	// Zero uses the default safety cap so width-aware views can truncate to the viewport.
	ActivityMaxChars int
	OnTextDelta      func(string)                             // streamed assistant text for a live view
	OnTextEnd        func(error)                              // finishes or discards this inference's text
	OnToolStart      func(id, call string)                    // one live row per tool call
	OnToolResult     func(id, call, output string, err error) // completes that row by call ID
	OnQuestion       AskQuestionFunc
}

// AgentExecResult contains the result of agent execution.
type AgentExecResult struct {
	SourceMessageSeq  uint64
	Identity          toolresult.AgentIdentity
	AgentID           string
	AgentName         string
	OutputFile        string
	Model             string
	Success           bool
	Content           string
	StepCount         int
	ToolUses          int
	TotalInputTokens  int
	TotalOutputTokens int
	Duration          time.Duration
	Activity          []string
	Error             string
}

// AgentTaskInfo contains info about a background agent task.
type AgentTaskInfo struct {
	Identity   toolresult.AgentIdentity
	TaskID     string
	AgentName  string
	OutputFile string
}

// AgentConfigInfo contains agent configuration for display. It is the single
// projection of an agent definition, shared by the Agent tool (GetAgentConfig)
// and the TUI agent selector.
type AgentConfigInfo struct {
	Name           string
	Description    string
	Color          string
	Model          string
	PermissionMode string
	Tools          []string // nil = all tools
	SourceFile     string
	// Source indicates where the agent definition came from:
	// "user", "project", or a plugin scope. Empty defaults to project.
	Source string
}
