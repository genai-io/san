package auto

import (
	"context"
	"errors"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
)

const (
	DefaultIdleTimeout = 5 * time.Second
	DefaultBusyTimeout = 6 * time.Second
	defaultMaxTokens   = 512
)

// TextBackend implements Backend over a low-latency text llm.Client.
type TextBackend struct {
	Client      *llm.Client
	Session     *session.Session
	IdleTimeout time.Duration
	BusyTimeout time.Duration
	MaxTokens   int
}

func (b *TextBackend) DecideIdle(ctx context.Context, req IdleRequest, cb StreamCallbacks) (Decision, error) {
	timeout := b.IdleTimeout
	if timeout <= 0 {
		timeout = DefaultIdleTimeout
	}
	sysPrompt, userPrompt := BuildIdlePrompts(req)
	maxPool := 0
	if req.AutoPlan != nil {
		maxPool = len(req.AutoPlan.Candidates)
	}
	return b.run(ctx, modeIdle, maxPool, timeout, sysPrompt, userPrompt, cb)
}

func (b *TextBackend) DecideBusy(ctx context.Context, req BusyRequest, cb StreamCallbacks) (Decision, error) {
	timeout := b.BusyTimeout
	if timeout <= 0 {
		timeout = DefaultBusyTimeout
	}
	sysPrompt, userPrompt := BuildBusyPrompts(req)
	return b.run(ctx, modeBusy, 0, timeout, sysPrompt, userPrompt, cb)
}

func (b *TextBackend) run(ctx context.Context, mode streamMode, maxPool int, timeout time.Duration, sysPrompt, userPrompt string, cb StreamCallbacks) (Decision, error) {
	start := time.Now()
	fallbackAction := ActionDelegate
	if mode == modeBusy {
		fallbackAction = ActionSteer
	}
	if b == nil || b.Client == nil {
		return Decision{Action: fallbackAction, Reason: "fallback", Elapsed: time.Since(start), Fallback: true}, errors.New("auto: no fast client configured")
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxTokens := b.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}

	var recording *session.Completion
	var admission []llm.CompletionAdmission
	if b.Session != nil {
		recording = b.Session.Completion(session.PurposeFast)
		if adm := recording.Admission(); adm != nil {
			admission = append(admission, adm)
		}
	}
	handedOff := false
	defer func() {
		if recording != nil && !handedOff {
			_ = recording.Close()
		}
	}()

	parser := newStreamParser(mode, maxPool, cb)
	_, err := b.Client.StreamCompleteUncached(
		callCtx,
		sysPrompt,
		[]core.Message{core.UserMessage(userPrompt, nil)},
		maxTokens,
		parser.Feed,
		admission...,
	)
	if err != nil {
		return Decision{
			Action:   fallbackAction,
			Reason:   "fallback",
			Elapsed:  time.Since(start),
			ModelID:  b.Client.ModelID(),
			Fallback: true,
		}, err
	}

	dec := parser.Finish()
	dec.Elapsed = time.Since(start)
	dec.ModelID = b.Client.ModelID()
	if recording != nil && !dec.Fallback && (dec.Action == ActionReply || dec.Action == ActionClarify) {
		dec.Recording = recording
		handedOff = true
	}
	return dec, nil
}
