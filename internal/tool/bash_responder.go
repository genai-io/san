package tool

import "context"

// BashPromptResponder handles credential prompts using human input only.
// Secrets must go directly to the process, never to logs, recordings, or an LLM.
type BashPromptResponder interface {
	RequestSecret(ctx context.Context, prompt string) (secret string, ok bool)
}

// BashHumanPromptResponder optionally supplies free-text answers from a person.
type BashHumanPromptResponder interface {
	RequestAnswer(ctx context.Context, command, prompt string) (input string, ok bool)
}

// BashPromptChoice is an explicit yes/no decision. Its zero value means skip.
type BashPromptChoice string

const (
	BashPromptYes BashPromptChoice = "yes"
	BashPromptNo  BashPromptChoice = "no"
)

// BashPrompt describes one yes/no prompt within a command. Signals
// contain only allowlisted categories, never excerpts from preceding output.
type BashPrompt struct {
	Text    string
	Index   int // 1-based, including earlier human or secret prompts
	Signals []string
}

// BashPromptChooser optionally decides recognized yes/no prompts in Autopilot.
type BashPromptChooser interface {
	Choose(ctx context.Context, command string, prompt BashPrompt) BashPromptChoice
}

// BashPromptResponderProvider returns the responder for a specific tool execution.
// Returning nil leaves the tool on its non-interactive path.
type BashPromptResponderProvider func(context.Context) BashPromptResponder

type promptResponderProviderKey struct{}

// ContextWithBashPromptResponderProvider stores a per-execution prompt responder provider
// in ctx for tools that know how to use interactive prompts.
func ContextWithBashPromptResponderProvider(ctx context.Context, fn BashPromptResponderProvider) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, promptResponderProviderKey{}, fn)
}

// BashPromptResponderFromContext resolves the current prompt responder, if any.
func BashPromptResponderFromContext(ctx context.Context) BashPromptResponder {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(promptResponderProviderKey{}).(BashPromptResponderProvider)
	if fn == nil {
		return nil
	}
	return fn(ctx)
}
