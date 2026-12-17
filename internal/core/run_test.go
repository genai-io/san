package core

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

// A SigCompact applies an in-place compaction (replacing the chain with the
// precomputed summary, recording the manual boundary) and must NOT start a
// turn — otherwise the lone summary would trigger a spurious inference.
func TestSigCompactAppliesInPlaceWithoutStartingTurn(t *testing.T) {
	var captured atomic.Pointer[Compacted]
	llm := aitest.Always(aitest.Hangs())
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(llm)},
		System:    NewSystem(),
		Tools:     NewTools(),
		OnEvent: func(e Event) {
			if c, ok := e.(Compacted); ok {
				captured.Store(&c)
			}
		},
	})
	a := ag.(*agent)
	go func() {
		for range ag.Outbox() {
		}
	}()

	a.SetMessages([]Message{
		UserMessage("hi", nil),
		AssistantMessage("hello", "", nil),
		UserMessage("more", nil),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ag.Run(ctx) }()
	if !ag.Compact(Compaction{Summary: "the summary"}) {
		t.Fatal("compaction rejected")
	}
	waitFor(t, "the compaction to land", func() bool { return captured.Load() != nil })

	if n := llm.Calls(); n != 0 {
		t.Fatalf("SigCompact started %d inferences, want none", n)
	}
	msgs := a.Messages()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text(), "the summary") {
		t.Fatalf("SigCompact should compact in place to the single summary, got %d messages", len(msgs))
	}

	info := captured.Load()
	if info.Trigger != "manual" {
		t.Fatalf("manual compaction trigger = %q, want manual", info.Trigger)
	}
	if info.SummaryMessageID == "" || info.SummaryMessageID != msgs[0].ID {
		t.Fatalf("boundary %q must equal the summary message ID %q", info.SummaryMessageID, msgs[0].ID)
	}
}

// released is a model that says nothing until the caller pushes a release
// signal. The channel is buffered so the test can enqueue signals without
// racing the agent goroutine's read of it.
func released(release <-chan struct{}) aitest.Turn {
	return func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
		return func(yield func(ai.Delta, error) bool) {
			select {
			case <-ctx.Done():
				yield(ai.Delta{}, ctx.Err())
			case <-release:
				for d, err := range aitest.Says("released")(ctx, req) {
					if !yield(d, err) {
						return
					}
				}
			}
		}
	}
}

func TestCancelReturnsToWaitInsteadOfEndingRun(t *testing.T) {
	release := make(chan struct{}, 4)
	llm := aitest.Always(released(release))
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(llm)},
		System:    NewSystem(),
		Tools:     NewTools(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	runDone := make(chan error, 1)
	go func() { runDone <- ag.Run(ctx) }()

	// Drain outbox in the background so emit calls don't block.
	go func() {
		for range ag.Outbox() {
		}
	}()

	// Kick off the first turn, then interrupt while Infer is blocked.
	ag.Append(UserMessage("first", nil))
	// turn is stored at the top of each inner-loop iteration, right
	// before ThinkAct is called — wait until that pointer is published.
	waitFor(t, "agent turn to be stored", func() bool {
		return ag.(*agent).turn.Load() != nil
	})

	done := ag.Cancel().ExecutionDone()

	// Completion observes this ThinkAct only, not mailbox/event drain or an
	// exclusive right to mutate shared agent state.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Cancel done channel did not close")
	}

	// Resume by sending a second message and releasing the LLM. The
	// release channel is buffered so the test never races the agent's
	// read of it. Waiting on turn.Load() instead of sleeping proves the
	// second turn actually entered Infer.
	ag.Append(UserMessage("second", nil))
	waitFor(t, "second turn to enter Infer", func() bool {
		return ag.(*agent).turn.Load() != nil
	})
	release <- struct{}{}

	// Wait for the second turn to drain fully before sending SigStop so
	// the test asserts the resume path actually executed, rather than
	// passing because SigStop preempted a never-started second turn.
	waitFor(t, "second turn to unwind", func() bool {
		return ag.(*agent).turn.Load() == nil
	})

	ag.Inbox() <- Inbound{Signal: SigStop}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned error on shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after SigStop")
	}
}

// TestInterruptBetweenTurnsIsLatched verifies that an interrupt fired between
// two of Run's inner-loop iterations (turn pointer nil) is not dropped — the
// next runOneTurn must see the latch and bail. Driven through runOneTurn
// directly because that window is only a few instructions wide.
func TestInterruptBetweenTurnsIsLatched(t *testing.T) {
	release := make(chan struct{}, 4)
	llm := aitest.Always(released(release))
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(llm)},
		System:    NewSystem(),
		Tools:     NewTools(),
	}).(*agent)
	go func() {
		for range ag.Outbox() {
		}
	}()

	// No turn in flight, so only the latch can carry this interrupt.
	done := ag.Cancel().ExecutionDone()
	select {
	case <-done:
	default:
		t.Fatal("between-turn interrupt should return an already-closed done channel")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err, interrupted := ag.runOneTurn(ctx)
	if !interrupted {
		t.Fatal("runOneTurn ran a turn the latch should have stopped")
	}
	if result != nil || err != nil {
		t.Fatalf("latched turn returned result=%v err=%v, want both nil", result, err)
	}
	if ag.interruptPending.Load() {
		t.Error("latch should be consumed by the runOneTurn that acted on it")
	}
}

// TestIdleInterruptDoesNotEatTheNextMessage pins the other half of the latch
// rule. Cancel latches unconditionally, so an Esc landing while
// the agent sits idle in waitForInput left the latch set with no turn to
// consume it — and the next user message was dropped without inferring.
func TestIdleInterruptDoesNotEatTheNextMessage(t *testing.T) {
	release := make(chan struct{}, 4)
	llm := aitest.Always(released(release))
	release <- struct{}{}
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(llm)},
		System:    NewSystem(),
		Tools:     NewTools(),
	})
	go func() {
		for range ag.Outbox() {
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	runDone := make(chan error, 1)
	go func() { runDone <- ag.Run(ctx) }()

	// Interrupt while the agent is parked in waitForInput.
	<-ag.Cancel().ExecutionDone()

	ag.Append(UserMessage("answer me", nil))

	// The model only replies once its release token is read, so a consumed
	// token proves Infer was reached.
	waitFor(t, "the message after an idle interrupt to reach inference", func() bool {
		return len(release) == 0
	})

	ag.Inbox() <- Inbound{Signal: SigStop}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned error on shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after SigStop")
	}
}

// A message queued during a turn the user then interrupts must not restart the
// agent on its own: Esc stops everything, and the message rides with the next
// one instead.
func TestInterruptHoldsMessagesQueuedDuringTheTurn(t *testing.T) {
	release := make(chan struct{}, 4)
	llm := aitest.Always(released(release))
	ag := NewAgent(Config{ID: "test", Inference: InferenceConfig{ResolveClient: testClient(llm)}, System: NewSystem(), Tools: NewTools()})
	go func() {
		for range ag.Outbox() {
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { _ = ag.Run(ctx) }()

	ag.Append(UserMessage("first", nil))
	waitFor(t, "the first inference to start", func() bool { return llm.Calls() == 1 })
	ag.Append(UserMessage("queued mid-turn", nil))
	<-ag.Cancel().ExecutionDone()

	time.Sleep(100 * time.Millisecond)
	if n := llm.Calls(); n != 1 {
		t.Fatalf("inferences after the interrupt = %d, want 1: the agent restarted itself", n)
	}

	release <- struct{}{}
	ag.Append(UserMessage("next", nil))
	waitFor(t, "the next message to reach inference", func() bool { return llm.Calls() == 2 })
	var said []string
	for _, m := range llm.Last().Messages {
		said = append(said, m.Text())
	}
	if got := strings.Join(said, "|"); !strings.Contains(got, "queued mid-turn|next") {
		t.Fatalf("the next inference carried %q, want the queued message ahead of the next one", got)
	}
}

func TestCompactRecordsSummaryAppendAndBoundary(t *testing.T) {
	var captured []Event
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(aitest.Always(aitest.Hangs()))},
		System:    NewSystem(),
		Tools:     NewTools(),
		Compaction: CompactionConfig{
			Summarize: func(_ context.Context, _ []Message) (Compaction, error) {
				return Compaction{Summary: "the summary"}, nil
			},
		},
		OnEvent: func(e Event) { captured = append(captured, e) },
	})
	a := ag.(*agent)

	// Drain the outbox so the blocking CompactEvent emit doesn't stall.
	go func() {
		for range ag.Outbox() {
		}
	}()

	a.SetMessages([]Message{
		UserMessage("hi", nil),
		AssistantMessage("hello", "", nil),
		UserMessage("tell me more", nil),
	})

	shorter, err := a.shorten(context.Background(), a.Messages(), "auto")
	if err != nil || shorter == nil {
		t.Fatalf("shorten() gave nothing: %v", err)
	}
	a.SetMessages(shorter)

	var summaryAppend *Message
	var info *Compacted
	for _, e := range captured {
		switch ev := e.(type) {
		case sdkagent.MessageAdded:
			m := ev.Message
			summaryAppend = &m
		case Compacted:
			c := ev
			info = &c
		}
	}

	if summaryAppend == nil {
		t.Fatal("compact did not announce the summary message")
	}
	if summaryAppend.ID == "" {
		t.Fatal("summary message must carry a stable ID")
	}
	if info == nil {
		t.Fatal("compact did not announce itself")
	}
	if info.SummaryMessageID != summaryAppend.ID {
		t.Fatalf("SummaryMessageID %q must equal the appended summary ID %q", info.SummaryMessageID, summaryAppend.ID)
	}

	msgs := a.Messages()
	if len(msgs) != 1 || msgs[0].ID != summaryAppend.ID {
		t.Fatalf("post-compact chain must be the single summary, got %d messages", len(msgs))
	}
	if !strings.Contains(msgs[0].Text(), "the summary") {
		t.Fatalf("summary content missing from chain: %q", msgs[0].Text())
	}
}

// Auto-compaction must announce its start (with the pre-compaction message
// count) before the blocking summarization call, so the UI can show progress
// instead of appearing frozen, and that start must precede the OnCompact.
func TestCompactEmitsStartBeforeBoundary(t *testing.T) {
	var captured []Event
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(aitest.Always(talks("done")))},
		System:    NewSystem(),
		Tools:     NewTools(),
		MaxSteps:  1,
		// One token of room, so the first boundary is already over budget and
		// the hook fires on the exchange below.
		Compaction: CompactionConfig{
			Budget: func() int { return 1 },
			Summarize: func(_ context.Context, _ []Message) (Compaction, error) {
				return Compaction{Summary: "the summary"}, nil
			},
		},
		OnEvent: func(e Event) { captured = append(captured, e) },
	})
	a := ag.(*agent)

	go func() {
		for range ag.Outbox() {
		}
	}()

	a.SetMessages([]Message{
		UserMessage("hi", nil),
		AssistantMessage("hello", "", nil),
		UserMessage("tell me more", nil),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := a.ThinkAct(ctx); err != nil {
		t.Fatalf("ThinkAct: %v", err)
	}

	startIdx, compactIdx := -1, -1
	for i, e := range captured {
		switch e.(type) {
		case sdkagent.CompactionStart:
			if startIdx < 0 {
				startIdx = i
			}
		case Compacted:
			if compactIdx < 0 {
				compactIdx = i
			}
		}
	}

	if startIdx < 0 {
		t.Fatal("compaction did not announce its start")
	}
	if compactIdx < 0 {
		t.Fatal("compaction did not record its boundary")
	}
	if startIdx > compactIdx {
		t.Fatalf("the start (idx %d) must precede the boundary (idx %d)", startIdx, compactIdx)
	}
}

// The #338 regression — measuring the uncached delta instead of the whole
// prompt, so auto-compaction never fired — is gone by construction:
// PreStepContext.Tokens is the whole prompt, measured fresh at every
// boundary, tool schemas included. There is no remembered figure to get
// wrong and nothing here left to assert.

// Nothing to clear any more: the size is measured fresh at each boundary,
// so a just-shortened conversation cannot still read as full.

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", what)
}

// The rule that used to live in the loop — a batch runs in parallel only if
// every call in it is read-only, or every one spawns an agent — is now a
// property each tool declares. What is checked here is the translation: a tool
// that may touch shared state comes back marked, and one that only looks comes
// back as it went in.
func TestToolParallelEligibility(t *testing.T) {
	tools := []Tool{
		namedTool("Read"), namedTool("WebFetch"), namedTool("WebSearch"), namedTool("LSP"),
		namedTool("Agent"), namedTool("SendMessage"),
		namedTool("Edit"), namedTool("Bash"), namedTool("Write"),
	}
	ag := NewAgent(Config{
		ID: "test", Inference: InferenceConfig{ResolveClient: testClient(aitest.Always(aitest.Hangs()))},
		System: NewSystem(), Tools: NewTools(tools...),
	}).(*agent)

	unmarked := map[string]bool{}
	for _, t := range ag.offered() {
		// Every tool is wrapped once to carry the call's ID; a marked one is
		// wrapped again by Sequential, so it is no longer that inner wrapper.
		_, plain := t.(withCallID)
		unmarked[t.Schema().Name] = plain
	}

	for _, name := range []string{"Read", "WebFetch", "WebSearch", "LSP", "Agent", "SendMessage"} {
		if !unmarked[name] {
			t.Errorf("%s was marked sequential; want parallel eligible", name)
		}
	}
	for _, name := range []string{"Edit", "Bash", "Write"} {
		if unmarked[name] {
			t.Errorf("%s was not marked sequential; want sequential", name)
		}
	}
}

type stubTool struct{ name string }

func namedTool(name string) Tool { return stubTool{name: name} }

func (s stubTool) Schema() ToolSchema { return ToolSchema{Name: s.name} }
func (s stubTool) Run(context.Context, ai.ToolCall) (sdkagent.Result, error) {
	return sdkagent.TextResult("ok"), nil
}

// ai.IsContextExceeded is the SDK's, and the table of provider phrasings
// with it.

// cancelOnRunTool counts its executions and how many ran on an already-dead
// ctx — a tool that works before consulting ctx, which nothing forbids.
type cancelOnRunTool struct {
	name      string
	ran       *atomic.Int32
	ranOnDead *atomic.Int32
	onRun     func()
}

func (c cancelOnRunTool) Schema() ToolSchema {
	return ToolSchema{Name: c.name, Description: "records its execution"}
}

func (c cancelOnRunTool) Run(ctx context.Context, _ ai.ToolCall) (sdkagent.Result, error) {
	c.ran.Add(1)
	if ctx.Err() != nil {
		c.ranOnDead.Add(1)
	}
	if c.onRun != nil {
		c.onRun()
	}
	return sdkagent.TextResult("ok"), nil
}

// A cancel landing mid-batch must stop the rest of the batch, not just the
// call it interrupted.
func TestCancelDuringToolBatchStopsTheRemainingCalls(t *testing.T) {
	var ran, ranOnDead atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ag := NewAgent(Config{
		ID: "test",
		Inference: InferenceConfig{ResolveClient: testClient(aitest.Always(aitest.Asks(
			ToolCall{ID: "c1", Name: "first", Input: "{}"},
			ToolCall{ID: "c2", Name: "second", Input: "{}"},
			ToolCall{ID: "c3", Name: "third", Input: "{}"},
		)))},
		System: NewSystem(),
		Tools: NewTools(
			cancelOnRunTool{name: "first", ran: &ran, ranOnDead: &ranOnDead, onRun: cancel},
			cancelOnRunTool{name: "second", ran: &ran, ranOnDead: &ranOnDead},
			cancelOnRunTool{name: "third", ran: &ran, ranOnDead: &ranOnDead},
		),
	}).(*agent)
	go func() {
		for range ag.Outbox() {
		}
	}()
	ag.Append(Message{Role: ai.RoleUser, Content: ai.TextContent("go")})

	result, err := ag.ThinkAct(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ThinkAct err = %v, want context.Canceled", err)
	}
	if result.StopReason != StopCanceled {
		t.Fatalf("StopReason = %q, want %q", result.StopReason, StopCanceled)
	}
	if n := ranOnDead.Load(); n != 0 {
		t.Errorf("%d of %d tool calls executed after the turn was cancelled", n, ran.Load())
	}
}

// A message appended while a tool runs — a background task finishing — must
// reach the very next inference of the same turn, not wait for the turn to end.
func TestAppendMidTurnReachesTheNextStep(t *testing.T) {
	var ran, ranOnDead atomic.Int32
	driver := aitest.New(aitest.Asks(ToolCall{ID: "c1", Name: "work", Input: "{}"}), aitest.Says("done"))
	var ag Agent
	ag = NewAgent(Config{
		ID: "test", Inference: InferenceConfig{ResolveClient: testClient(driver)}, System: NewSystem(),
		Tools: NewTools(cancelOnRunTool{name: "work", ran: &ran, ranOnDead: &ranOnDead, onRun: func() {
			ag.Append(UserMessage("<task-notification>finished</task-notification>", nil))
		}}),
	})
	go func() {
		for range ag.Outbox() {
		}
	}()
	ag.Append(UserMessage("go", nil))

	if _, err := ag.ThinkAct(context.Background()); err != nil {
		t.Fatalf("ThinkAct: %v", err)
	}
	if n := driver.Calls(); n != 2 {
		t.Fatalf("inferences = %d, want 2", n)
	}
	msgs := driver.Last().Messages
	if got := msgs[len(msgs)-1].Text(); !strings.Contains(got, "finished") {
		t.Fatalf("second inference ended with %q, want the notification", got)
	}
}

// --- what the application keeps saying about every call ---

// The reasoning rung and the output cap are the application's, not the
// client's: a person changes the rung mid-session and it has to be on the next
// call. Without this the /model picker, its shortcut and its stored value were
// all decoration — nothing put them on the wire.
func TestStreamInferSendsTheApplicationsCallSettings(t *testing.T) {
	driver := aitest.Always(aitest.Says("ok"))
	effort := ai.EffortLow
	ag := NewAgent(Config{
		ID: "test",
		Inference: InferenceConfig{
			ResolveClient: testClient(driver),
			Options:       func() []ai.Option { return []ai.Option{ai.WithMaxTokens(1234), ai.WithEffort(effort)} },
		},
		System: NewSystem(),
		Tools:  NewTools(),
	}).(*agent)
	go func() {
		for range ag.Outbox() {
		}
	}()
	ag.Append(Message{Role: ai.RoleUser, Content: ai.TextContent("go")})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := ag.ThinkAct(ctx); err != nil {
		t.Fatalf("ThinkAct: %v", err)
	}
	if driver.Last().MaxTokens != 1234 {
		t.Errorf("MaxTokens = %d, want 1234", driver.Last().MaxTokens)
	}
	if driver.Last().Effort != ai.EffortLow {
		t.Errorf("Effort = %q, want low", driver.Last().Effort)
	}

	// Asked for again on the next call, so a mid-session change lands.
	effort = ai.EffortHigh
	ag.Append(Message{Role: ai.RoleUser, Content: ai.TextContent("again")})
	if _, err := ag.ThinkAct(ctx); err != nil {
		t.Fatalf("ThinkAct: %v", err)
	}
	if driver.Last().Effort != ai.EffortHigh {
		t.Errorf("Effort after the change = %q, want high", driver.Last().Effort)
	}
}

// Which client answers is a per-turn question — Copilot's headers depend on
// what the turn sends — so the loop asks with the conversation in hand.
func TestStreamInferAsksForAClientPerTurn(t *testing.T) {
	driver := aitest.Always(aitest.Says("ok"))
	client := ai.NewClientWithDriver(driver, ai.Model{ID: "stub", API: "stub"})
	var asked [][]Message
	ag := NewAgent(Config{
		ID: "test",
		Inference: InferenceConfig{
			ResolveClient: func(msgs []Message) (*ai.Client, error) {
				asked = append(asked, msgs)
				return client, nil
			},
		},
		System: NewSystem(),
		Tools:  NewTools(),
	}).(*agent)
	go func() {
		for range ag.Outbox() {
		}
	}()
	ag.Append(Message{Role: ai.RoleUser, Content: ai.TextContent("go")})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := ag.ThinkAct(ctx); err != nil {
		t.Fatalf("ThinkAct: %v", err)
	}
	if len(asked) != 1 || len(asked[0]) != 1 || asked[0][0].Text() != "go" {
		t.Fatalf("client asked with %v, want this turn's conversation", asked)
	}
}

// A turn that cannot reach the endpoint at all is the turn's failure, not the
// build's: it is reported like any other inference failure.
func TestStreamInferReportsAnUnconfiguredModel(t *testing.T) {
	ag := NewAgent(Config{
		ID: "test",
		Inference: InferenceConfig{
			ResolveClient: func([]Message) (*ai.Client, error) { return nil, errors.New("no provider") },
		},
		System: NewSystem(),
		Tools:  NewTools(),
	}).(*agent)
	go func() {
		for range ag.Outbox() {
		}
	}()
	ag.Append(Message{Role: ai.RoleUser, Content: ai.TextContent("go")})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err := ag.ThinkAct(ctx)
	if err == nil {
		t.Fatal("ThinkAct returned nil error for an unconfigured model")
	}
	if result == nil || result.StopReason != StopError {
		t.Fatalf("result = %+v, want a turn reported as StopError", result)
	}
}

// Only a failed inference is StopError, because Run reads that one to mean the
// agent died and skips the TurnEnded — so anything else equal to it would
// leave the interface waiting on a boundary that never comes. Nothing maps
// onto these any more, which is the point: the check is that San's words are
// distinct values of the SDK's, not a transcription of them.
func TestOnlyAFailedInferenceIsAnError(t *testing.T) {
	for _, r := range []StopReason{
		StopEndTurn, StopTruncated, StopRefused, StopSequence,
		StopMaxSteps, StopCanceled, StopHook,
	} {
		if r == StopError {
			t.Errorf("%q equals StopError, which Run reads as the agent dying", r)
		}
		if r == "" {
			t.Error("a stop reason with no value would read as a turn that never ended")
		}
	}
	if StopTruncated != sdkagent.StopMaxTokens || StopHook != sdkagent.StopTerminated {
		t.Error("San's words must be the SDK's values, not a copy of them")
	}
}

// A summarizer that produces nothing still closes the span it opened. This is
// the case that matters: OnCompact never fires, so if the close came from
// there, a consumer that drew a progress line on the start would be left
// holding it — and on the OnInferError path there is no next inference to fall
// through to, because a prompt that is still too long ends the turn.
func TestAFailedShorteningStillClosesTheSpan(t *testing.T) {
	var captured []Event
	ag := NewAgent(Config{
		ID:        "test",
		Inference: InferenceConfig{ResolveClient: testClient(aitest.Always(talks("done")))},
		System:    NewSystem(),
		Tools:     NewTools(),
		MaxSteps:  1,
		Compaction: CompactionConfig{
			Budget: func() int { return 1 },
			Summarize: func(_ context.Context, _ []Message) (Compaction, error) {
				return Compaction{}, errors.New("the summarizer is down")
			},
		},
		OnEvent: func(e Event) { captured = append(captured, e) },
	})
	a := ag.(*agent)

	go func() {
		for range ag.Outbox() {
		}
	}()

	a.SetMessages([]Message{
		UserMessage("hi", nil),
		AssistantMessage("hello", "", nil),
		UserMessage("tell me more", nil),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := a.ThinkAct(ctx); err != nil {
		t.Fatalf("ThinkAct: %v", err)
	}

	start, end := -1, -1
	for i, e := range captured {
		switch e.(type) {
		case sdkagent.CompactionStart:
			if start < 0 {
				start = i
			}
		case sdkagent.CompactionEnd:
			end = i
		case Compacted:
			t.Error("a summarizer that produced nothing announced a compaction")
		}
	}
	if start < 0 {
		t.Fatal("the hook announced nothing, so there is no span to test")
	}
	if end < start {
		t.Error("the span opened and was never closed")
	}
}

func TestOnStepRespectsMaxStepsAndTerminationVotes(t *testing.T) {
	noop := sdkagent.ToolFunc("noop", "does nothing", func(context.Context, struct{}) (sdkagent.Result, error) {
		return sdkagent.TextResult("ok"), nil
	})

	t.Run("skips at maxSteps", func(t *testing.T) {
		calls := 0
		ag := NewAgent(Config{
			ID: "test",
			Inference: InferenceConfig{
				ResolveClient: testClient(aitest.New(
					aitest.Asks(ai.ToolCall{ID: "c1", Name: "noop", Input: `{}`}),
					aitest.Says("unreachable"),
				)),
			},
			System:   NewSystem(),
			Tools:    NewTools(noop),
			MaxSteps: 1,
			OnStep: func(context.Context) {
				calls++
			},
		})
		go func() {
			for range ag.Outbox() {
			}
		}()
		ag.Append(UserMessage("go", nil))
		res, err := ag.ThinkAct(context.Background())
		if err != nil {
			t.Fatalf("ThinkAct: %v", err)
		}
		if res.StopReason != StopMaxSteps {
			t.Fatalf("StopReason = %q, want %q", res.StopReason, StopMaxSteps)
		}
		if calls != 0 {
			t.Fatalf("OnStep called %d times at maxSteps, want 0", calls)
		}
	})

	t.Run("skips on ResultFilter termination", func(t *testing.T) {
		calls := 0
		ag := NewAgent(Config{
			ID: "test",
			Inference: InferenceConfig{
				ResolveClient: testClient(aitest.New(
					aitest.Asks(ai.ToolCall{ID: "c1", Name: "noop", Input: `{}`}),
					aitest.Says("unreachable"),
				)),
			},
			System: NewSystem(),
			Tools:  NewTools(noop),
			ResultFilter: func(_ context.Context, c sdkagent.PostToolContext) (*sdkagent.Result, error) {
				r := c.Result
				r.Terminate = true
				return &r, nil
			},
			OnStep: func(context.Context) {
				calls++
			},
		})
		go func() {
			for range ag.Outbox() {
			}
		}()
		ag.Append(UserMessage("go", nil))
		res, err := ag.ThinkAct(context.Background())
		if err != nil {
			t.Fatalf("ThinkAct: %v", err)
		}
		if res.StopReason != StopHook {
			t.Fatalf("StopReason = %q, want %q", res.StopReason, StopHook)
		}
		if calls != 0 {
			t.Fatalf("OnStep called %d times on terminated batch, want 0", calls)
		}
	})

	t.Run("runs on partial batch termination", func(t *testing.T) {
		termTool := sdkagent.ToolFunc("stop_one", "votes terminate", func(context.Context, struct{}) (sdkagent.Result, error) {
			return sdkagent.Result{Content: ai.TextContent("stop"), Terminate: true}, nil
		})
		calls := 0
		ag := NewAgent(Config{
			ID: "test",
			Inference: InferenceConfig{
				ResolveClient: testClient(aitest.New(
					aitest.Asks(
						ai.ToolCall{ID: "c1", Name: "stop_one", Input: `{}`},
						ai.ToolCall{ID: "c2", Name: "noop", Input: `{}`},
					),
					aitest.Says("continued"),
				)),
			},
			System: NewSystem(),
			Tools:  NewTools(noop, termTool),
			OnStep: func(context.Context) {
				calls++
			},
		})
		go func() {
			for range ag.Outbox() {
			}
		}()
		ag.Append(UserMessage("go", nil))
		res, err := ag.ThinkAct(context.Background())
		if err != nil {
			t.Fatalf("ThinkAct: %v", err)
		}
		if res.StopReason != StopEndTurn {
			t.Fatalf("StopReason = %q, want %q", res.StopReason, StopEndTurn)
		}
		if calls != 1 {
			t.Fatalf("OnStep called %d times on partial-terminate batch, want 1", calls)
		}
	})
}
