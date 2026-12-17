package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"

	glog "github.com/genai-io/san/internal/infra/log"
)

// agent is the mailbox that waits for work and the exchange it hands each
// batch to. One file because they are one struct.
//
// The mailbox is the shape the SDK deliberately does not have: how messages
// are batched into exchanges is the application's to decide. Inside an
// exchange — the inference and its retries, the tool batch and its
// parallelism, compaction — is sdkagent.Agent's, and ThinkAct drives it.
//
// Two things an exchange asks for live elsewhere: what the model may call is
// toolset.go, and shortening the conversation is compact.go.
type agent struct {
	id              string
	system          System
	tools           *Tools
	inference       InferenceConfig
	compaction      CompactionConfig
	gate            Gate
	resultFilter    ResultFilter
	inbox           chan Inbound
	outbox          chan Event
	onEvent         func(Event)
	onStepBoundary  func(context.Context)
	batchTerminated bool

	// inner holds the conversation and runs one exchange at a time.
	inner *sdkagent.Agent

	// Request-context display is staged by preInfer and delivered at most once
	// after the provider responds, before showing the first response fragment.
	contextNotice func() Event
	measured      promptMeasure

	// wake tells an idle Run that Append queued something. Messages
	// themselves wait in inner's queue, which lands them at the next step
	// boundary, or opens the next exchange with them.
	wake chan struct{}

	closed atomic.Bool // guards outbox writes after close

	// turnMu serializes publication, cancellation target and the idle latch.
	// Never held across execution, event delivery, or consumer work.
	turnMu        sync.Mutex
	mailboxClosed bool // guarded by turnMu; fences compaction ownership

	// turn remains published until ThinkAct unwinds, so repeated interrupts
	// observe the same execution completion rather than an idle channel.
	turn       atomic.Pointer[turnHandle]
	finalizing atomic.Pointer[turnHandle] // retained through terminal delivery until the next exchange

	// interruptPending latches an interrupt that arrived while Run was
	// between iterations (turn pointer was momentarily nil). The next
	// inner-loop iteration checks the latch and bails back to
	// waitForInput rather than starting a new ThinkAct that the user
	// already asked not to run.
	interruptPending atomic.Bool

	// appended counts every Append, and appendedAtInterrupt is that count
	// when the user last interrupted. Messages up to it wait for the next one
	// rather than restarting the agent; any message after it starts a turn
	// however the interrupted turn's unwinding interleaves with it.
	appended, appendedAtInterrupt atomic.Int64
}

// turnHandle binds cancellation and execution completion to one ThinkAct.
type turnHandle struct {
	cancel       context.CancelFunc
	done         chan struct{}
	finalization *TurnFinalization
}

func (a *agent) ID() string            { return a.id }
func (a *agent) System() System        { return a.system }
func (a *agent) Tools() *Tools         { return a.tools }
func (a *agent) Inbox() chan<- Inbound { return a.inbox }
func (a *agent) Outbox() <-chan Event  { return a.outbox }
func (a *agent) Messages() []Message   { return a.inner.Messages() }
func (a *agent) SetMessages(msgs []Message) {
	a.measured.reset()
	a.inner.SetMessages(msgs)
}

// Append queues a message for the conversation: mid-exchange it enters at the
// next step boundary, otherwise the next exchange opens with it. Safe from any
// goroutine and never blocks.
func (a *agent) Append(msg Message) {
	a.inner.AddMessages(msg)
	a.appended.Add(1)
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *agent) Compact(c Compaction) bool {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	if a.mailboxClosed {
		return false
	}
	select {
	case a.inbox <- Inbound{Signal: SigCompact, Compaction: &c}:
		return true
	default:
		return false
	}
}

func (a *agent) Run(ctx context.Context) (runErr error) {
	ctx, runDone := context.WithCancel(ctx)
	defer runDone() // also releases receipts on SigStop or inbox closure
	a.emit(ctx, AgentStarted{})

	defer func() {
		a.turnMu.Lock()
		a.mailboxClosed = true
		var discarded []Compaction
	drain:
		for {
			select {
			case in, ok := <-a.inbox:
				if !ok {
					break drain
				}
				if in.Compaction != nil {
					discarded = append(discarded, *in.Compaction)
				}
			default:
				break drain
			}
		}
		a.turnMu.Unlock()
		for _, c := range discarded {
			runErr = errors.Join(runErr, c.close())
		}
		// StopEvent must be delivered even on context cancellation,
		// so use emitFinal which bypasses ctx.Done().
		a.emitFinal(AgentStopped{Err: runErr})
		a.closed.Store(true)

		if a.outbox != nil {
			close(a.outbox)
		}
	}()

	for {
		glog.Logger().Sugar().Debugf("agent.Run: waitForInput blocking...")
		if err := a.waitForInput(ctx); err != nil {
			if err == errStopped {
				return nil
			}
			runErr = err
			return err
		}
		glog.Logger().Sugar().Debugf("agent.Run: waitForInput received message")

		// A fresh message supersedes a latched interrupt: an Esc that landed
		// while the agent sat idle here had no turn to stop, and keeping the
		// latch made runOneTurn swallow this message.
		a.turnMu.Lock()
		if a.appended.Load() > a.appendedAtInterrupt.Load() {
			a.interruptPending.Store(false)
		}
		a.turnMu.Unlock()

		// An exchange ends only with nothing queued, so another is owed only
		// for a message that arrived after it had ended.
		for a.inner.Pending() > 0 {
			glog.Logger().Sugar().Debugf("agent.Run: starting ThinkAct")
			result, err, interrupted := a.runOneTurn(ctx)
			if interrupted {
				glog.Logger().Sugar().Debugf("agent.Run: interrupt latched, resuming wait")
				break
			}

			// A failed turn (StopError) is an agent stop, not a turn boundary:
			// emitting TurnEnded would fire OnTurnEnd on top of OnAgentStop.
			// Cancellation still emits (OnTurnEnd guards StopCanceled).
			if result != nil && result.StopReason != StopError {
				glog.Logger().Sugar().Debugf("agent.Run: ThinkAct done, emitting TurnEnded")
				a.emit(ctx, TurnEnded{Result: *result})
			}
			if err != nil {
				glog.Logger().Sugar().Debugf("agent.Run: ThinkAct error: %v", err)
				if err == errStopped {
					return nil
				}
				// Turn-only interrupt: parent ctx still alive, the turn's ctx
				// was cancelled by Cancel. Just bail back to
				// waitForInput — ai.Repair strips any orphaned tool_use blocks
				// left in the conversation.
				var persistenceErr *compactionError
				if ctx.Err() == nil && errors.Is(err, context.Canceled) && !errors.As(err, &persistenceErr) && (result == nil || result.StopReason != StopError) {
					glog.Logger().Sugar().Debugf("agent.Run: turn interrupted by user, resuming wait")
					// The next fresh input clears the latch under turnMu.
					break
				}
				runErr = err
				return err
			}
		}
	}
}

// runOneTurn checks the idle interrupt latch and publishes the next turn under
// turnMu. Deferred cleanup signals execution completion even if ThinkAct panics.
func (a *agent) runOneTurn(ctx context.Context) (*Result, error, bool) {
	a.turnMu.Lock()
	if a.interruptPending.Swap(false) {
		a.turnMu.Unlock()
		return nil, nil, true
	}
	turnCtx, turnCancel := context.WithCancel(ctx)
	h := &turnHandle{cancel: turnCancel, done: make(chan struct{})}
	h.finalization = newTurnFinalization(ctx, h.done)
	a.finalizing.Store(h)
	a.turn.Store(h)
	a.turnMu.Unlock()
	defer func() {
		a.turnMu.Lock()
		a.turn.Store(nil)
		turnCancel()
		close(h.done)
		a.turnMu.Unlock()
	}()

	result, err := a.ThinkAct(turnCtx)
	// The SDK classifies a rejected output admission as StopError even when
	// cancellation alone interrupted the prepublication write. Preserve its
	// actual error and unpublished output, but let the mailbox's real cancelled
	// terminal consumer finish cleanup. Never unwrap joins or hide write errors.
	if result != nil && result.StopReason == StopError && turnCtx.Err() == context.Canceled {
		cancelled := err == context.Canceled // SDK output precheck, before admission.
		if admission, ok := err.(*sdkagent.AdmissionError); ok && admission.Boundary == "output" && admission.Err == context.Canceled {
			cancelled = true
		}
		if cancelled {
			result.StopReason = StopCanceled
		}
	}
	if result != nil && result.StopReason != StopError {
		result.Finalization = h.finalization
	} else {
		h.finalization.Acknowledge(errors.Join(errors.New("turn ended without terminal event"), err))
	}
	return result, err, false
}

// Cancel cancels the captured exchange without ending Run. Between turns it
// latches cancellation for the next inner-loop iteration and captures any receipt
// still awaiting terminal handling. Nil means no unfinished exchange was captured.
func (a *agent) Cancel() *TurnFinalization {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	a.appendedAtInterrupt.Store(a.appended.Load())
	a.interruptPending.Store(true)
	if h := a.turn.Load(); h != nil {
		h.cancel()
		return h.finalization
	}
	if h := a.finalizing.Load(); h != nil {
		select {
		case <-h.finalization.handled:
		default:
			return h.finalization
		}
	}
	return nil
}

var errStopped = errors.New("stopped")

const OutputLimitResumePrompt = "Your response was truncated due to output token limits. Resume directly from where you left off. Do not repeat any content."

func IsOutputLimitResumePrompt(text string) bool {
	return strings.TrimSpace(text) == OutputLimitResumePrompt
}

// waitForInput blocks until a queued message is owed an exchange. Signals are
// handled on the way: SigCompact compacts in place without starting a turn, so
// a manual /compact while idle spends no inference on the lone summary.
func (a *agent) waitForInput(ctx context.Context) error {
	for {
		select {
		case <-a.wake:
			// A wake for a message an exchange already took, or one the
			// user interrupted, is stale.
			if a.inner.Pending() > 0 && a.appended.Load() > a.appendedAtInterrupt.Load() {
				return nil
			}
		case in, ok := <-a.inbox:
			if !ok || in.Signal == SigStop {
				return errStopped
			}
			if in.Signal == SigCompact && in.Compaction != nil {
				if err := a.applyCompaction(ctx, *in.Compaction, len(a.Messages()), "manual"); err != nil {
					return err
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// emit sends an event to the outbox for external observation.
// No-op when outbox is nil (subagent direct path).
// Blocks if outbox is full (backpressure). Skips if outbox is closed or ctx is cancelled.
func (a *agent) emit(ctx context.Context, event Event) {
	if a.onEvent != nil {
		a.onEvent(event)
	}
	if a.outbox == nil || a.closed.Load() {
		return
	}
	select {
	case a.outbox <- event:
	case <-ctx.Done():
	}
}

// emitTelemetry delivers a fire-and-forget event: synchronously to onEvent,
// non-blocking to the outbox (dropped if full). Used for events whose
// consumers tolerate misses (system changes, hot-path tracing) and which can
// fire from goroutines without a useful ctx (e.g. system observer callbacks).
func (a *agent) emitTelemetry(event Event) {
	if a.onEvent != nil {
		a.onEvent(event)
	}
	if a.outbox == nil || a.closed.Load() {
		return
	}
	select {
	case a.outbox <- event:
	default:
	}
}

// emitFinal sends a critical event that must be delivered even on ctx cancellation.
// Used for StopEvent — consumers rely on it for cleanup/session saving.
// No-op when outbox is nil. Blocks up to 5 seconds; logs a warning if delivery fails.
func (a *agent) emitFinal(event Event) {
	if a.onEvent != nil {
		a.onEvent(event)
	}
	if a.outbox == nil || a.closed.Load() {
		return
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case a.outbox <- event:
	case <-timer.C:
		log.Printf("core/agent: failed to deliver %T (outbox full for 5s)", event)
	}
}

// ThinkAct runs one exchange and reports what it produced. The Result is
// folded out of the event stream rather than tracked alongside it, so what an
// observer sees and what this returns cannot disagree about one turn.
func (a *agent) ThinkAct(ctx context.Context) (*Result, error) {
	// The prompt and the toolset are read afresh every exchange: both are
	// registries the application mutates while the agent runs.
	a.inner.SetSystem(a.system.Prompt())
	a.inner.SetTools(a.offered()...)

	out := &Result{}
	var turnErr error

	for event, err := range a.inner.Run(ctx) {
		if err != nil {
			// Outside a turn — ErrBusy today, which means two callers drove
			// one conversation and the second must not silently do nothing.
			return nil, err
		}
		a.fold(ctx, event, out)
		if end, ok := event.(sdkagent.TurnEnd); ok {
			turnErr = end.Err
		}
	}

	out.Messages = a.Messages()
	return out, turnErr
}

// fold puts the loop's event on the outbox, as it arrived, and folds it into
// the outcome.
func (a *agent) fold(ctx context.Context, event sdkagent.Event, out *Result) {
	switch e := event.(type) {
	case sdkagent.InferenceStart:
		a.batchTerminated = false
	case sdkagent.InferenceUpdate:
		a.emitContextNotice(ctx)
	case sdkagent.InferenceEnd:
		if e.Err == nil {
			a.emitContextNotice(ctx)
		}
		a.contextNotice = nil
		if e.Err == nil && e.Response != nil {
			out.Steps++
			out.Usage.Add(e.Response.Usage)
		}

	case sdkagent.ToolStart:
		out.ToolUses++

	case sdkagent.ToolEnd:
		if e.Result.Terminate {
			a.batchTerminated = true
		}

	case sdkagent.TurnEnd:
		out.Content = e.Message.Text()
		out.StopReason = e.StopReason
		if e.Err != nil {
			out.StopDetail = e.Err.Error()
		}
	}
	a.emit(ctx, event)
	if added, ok := event.(sdkagent.MessageAdded); ok && len(added.Message.ToolResults()) > 0 && !a.batchTerminated && a.onStepBoundary != nil && ctx.Err() == nil {
		a.onStepBoundary(ctx)
	}
}

func (a *agent) emitContextNotice(ctx context.Context) {
	if notice := a.contextNotice; notice != nil {
		a.contextNotice = nil
		if ctx.Err() == nil {
			if event := notice(); event != nil {
				a.emit(ctx, event)
			}
		}
	}
}

// hooks is where San gets between the SDK's loop and the model: which client
// answers this turn and what options ride with it, whether a tool may run at
// all and what its result is reported as, and — in compact.go, since the
// answer is the same one /compact gives — when the conversation has grown past
// what can be sent.
//
// The two the application may not have are handed over as they are. A nil
// field is a hook the loop does not call; wrapping one to check for nil would
// install a hook that always passes, which is a call per tool to learn there
// was nothing to ask.
func (a *agent) hooks() sdkagent.Hook {
	gate := a.gate
	if gate != nil && a.onStepBoundary != nil {
		base := gate
		gate = func(ctx context.Context, c sdkagent.PreToolContext) (sdkagent.Decision, error) {
			d, err := base(ctx, c)
			if err == nil && d.Terminate {
				a.batchTerminated = true
			}
			return d, err
		}
	}
	return sdkagent.Hook{
		PreInfer:     a.preInfer,
		PostInfer:    a.postInfer,
		PreTool:      gate,
		PostTool:     a.resultFilter,
		PreStep:      a.preStep,
		OnInferError: a.onInferError,
	}
}

// preInfer points the call at the client this turn's messages ask for, and
// layers on whatever options the application wants with it.
//
// The client is asked for per call rather than held on the agent because one
// vendor's headers depend on what the turn sends — an interactive endpoint
// bills a user-initiated turn differently from an agent-initiated one.
func (a *agent) preInfer(_ context.Context, inf *sdkagent.Inference) error {
	// A cwd or other system-section change between tools must reach the next
	// inference in this exchange, not only the next ThinkAct call.
	inf.System = a.system.Prompt()
	inference := a.inference
	if inference.AdaptMessages != nil {
		inf.Messages = inference.AdaptMessages(inf.Messages)
	}
	client, err := inference.ResolveClient(inf.Messages)
	if err != nil {
		return fmt.Errorf("reaching the model: %w", err)
	}
	inf.Client = client
	if inference.AppendContext != nil {
		inf.Messages, a.contextNotice = inference.AppendContext(inf.Messages, inf.LastErr != nil)
	}
	if inference.Options != nil {
		inf.Options = append(inf.Options, inference.Options()...)
	}
	a.measured.sending(len(inf.Messages))
	return nil
}

// postInfer records what the provider counted for the call just made.
func (a *agent) postInfer(_ context.Context, resp *ai.Response) error {
	a.measured.answered(resp.Usage)
	return nil
}

func (a *agent) Pending() int { return a.inner.Pending() }

func (a *agent) SetMaxSteps(n int) { sdkagent.WithMaxSteps(n)(a.inner) }
