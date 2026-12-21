package hook

import (
	"context"
	"errors"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// Bind captures the native owner; child engines must not reuse a
// parent's completion recorder or model-completion closure.
func Bind(engine *hook.Engine, provider llm.Provider, owner *session.Session, model string, router ...*llm.Router) {
	if engine == nil {
		return
	}
	var mr *llm.Router
	if len(router) > 0 {
		mr = router[0]
	}
	engine.SetAuditCallback(nil)
	engine.SetLLMCompleter(nil, model)
	engine.SetRecordedLLMCompleter(Completer(provider, model, owner, mr), model)
	engine.SetCompletionRecorder(session.NewRecorder(owner, "").RecordHook)
}

// ForChild derives a hook engine in the child session's execution directory.
func ForChild(parent *hook.Engine, owner *session.Session) *hook.Engine {
	projection := owner.Snapshot()
	return parent.ForSession(owner.ID(), projection.ExecutionCWD(), owner.Path())
}

// BindChild supplies the executor's initial binding, model switch and shutdown.
func BindChild(engine *hook.Engine, provider llm.Provider, owner *session.Session, model string, router ...*llm.Router) (hook.Handler, func(llm.Provider, string), func()) {
	bind := func(p llm.Provider, m string) { Bind(engine, p, owner, m, router...) }
	bind(provider, model)
	return engine, bind, engine.Shutdown
}

// Completer runs hook model calls as recorded completions of owner.
// When router is provided, hook models route through settings.models["hook"]
// and support provider:auth/model overrides.
func Completer(p llm.Provider, defaultModel string, owner *session.Session, router *llm.Router) hook.RecordedLLMCompleter {
	if p == nil && router == nil {
		return nil
	}
	return func(ctx context.Context, systemPrompt, userMessage, model string) (hook.LLMCompletion, error) {
		scope := owner.Completion(session.PurposeHook)
		targetProvider := p
		targetModel := model
		targetEffort := ""
		if router != nil {
			var override setting.ModelConfig
			if trimmed := strings.TrimSpace(model); trimmed != "" && trimmed != defaultModel {
				override.Model = trimmed
			}
			resolved, err := router.Route(ctx, llm.RouteRequest{
				Slot:     setting.SlotHook,
				Override: override,
				Fallback: llm.ResolvedModel{Provider: p, ModelID: defaultModel},
			})
			if err != nil {
				return hook.LLMCompletion{Finish: scope.FinishHook}, err
			}
			targetProvider = resolved.Provider
			targetModel = resolved.ModelID
			targetEffort = resolved.ThinkingEffort
		}
		c := llm.NewClient(targetProvider, targetModel, 0)
		if targetEffort != "" {
			c.SetThinkingEffort(targetEffort)
		}
		resp, err := c.Complete(ctx, systemPrompt, []core.Message{core.UserMessage(userMessage, nil)}, nil, 4096, scope.Admission())
		result := hook.LLMCompletion{Text: resp.Content.Text(), Finish: scope.FinishHook}
		var admission *ai.AdmissionError
		var recording *llm.RecordingError
		if errors.As(err, &admission) || errors.As(err, &recording) {
			err = &hook.RecordingError{Err: err}
		}
		return result, err
	}
}
