package tuilegacy

import (
	"context"
	"errors"
	"time"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool"
)

type bashPromptResponder struct {
	model     *model
	bridge    *chat.AgentToUI
	recording *session.Session
	sessionID string
}

// Choose decides only while the originating Autopilot snapshot is current.
func (r bashPromptResponder) Choose(ctx context.Context, command string, prompt tool.BashPrompt) tool.BashPromptChoice {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rt := r.model.autopilot.Load()
	current := func() bool {
		return ctx.Err() == nil && rt != nil && rt.judge != nil && rt.sessionID == r.sessionID &&
			rt.cfg.Steers.BashPrompt && r.model.autopilotEngaged() && r.model.autopilot.Load() == rt
	}
	if !current() {
		return ""
	}
	scope := r.recording.Completion(session.PurposeAutopilot)
	reply, err := aside.Decide(ctx, scope, func(ctx context.Context, admission llm.CompletionAdmission) (tool.BashPromptChoice, error) {
		return rt.judge.AnswerShellPrompt(ctx, rt.intent(), command, prompt, admission)
	})
	var recordErr *llm.RecordingError
	if errors.As(err, &recordErr) {
		log.Logger().Error("failed to record Bash prompt decision")
	}
	if err != nil || !current() {
		return ""
	}
	switch reply {
	case tool.BashPromptYes, tool.BashPromptNo:
		return reply
	default:
		return ""
	}
}

func (r bashPromptResponder) RequestSecret(ctx context.Context, prompt string) (string, bool) {
	secret, ok, err := r.bridge.RequestSecret(ctx, prompt)
	if err != nil {
		log.Logger().Debug("secret prompt failed")
		return "", false
	}
	return secret, ok
}
