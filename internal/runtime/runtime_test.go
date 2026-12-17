package runtime

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func stopRuntime(t *testing.T, runtime *Runtime) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := runtime.Stop(ctx); err != nil {
		t.Errorf("stop runtime: %v", err)
	}
}

// stubProvider is a minimal llm.Provider that ends every turn immediately, so a
// Runtime can start without a real backend. What it owns is reaching the
// endpoint; the model behind it is the SDK's test double.
type stubProvider struct{}

func (stubProvider) Client(string, map[string]string) (*ai.Client, error) {
	return aitest.Always(aitest.Replies(ai.Response{StopReason: ai.StopEndTurn})).Client(), nil
}
func (stubProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }
func (stubProvider) Name() string                                        { return "stub" }

// A mid-conversation rebuild reseeds the replacement agent from the outgoing
// one's chain (see ensureAgentRuntime), so Runtime must surface that chain with
// message IDs intact — otherwise the rebuilt agent loses the conversation.
func TestSessionMessagesReturnsLiveChainWithIDs(t *testing.T) {
	sess := &Runtime{}
	seed := []core.Message{
		{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("survey internal/runtime/mail")},
		{ID: "a1", Role: ai.RoleAssistant, Content: ai.TextContent("here is what I found")},
	}
	if err := sess.Start(BuildParams{Provider: stubProvider{}, ModelID: "m"}, seed); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopRuntime(t, sess)

	got := sess.Messages()
	if len(got) != 2 || got[0].ID != "u1" || got[1].ID != "a1" {
		t.Fatalf("Messages() = %+v, want the seeded chain with ids preserved", got)
	}
}

// A cold start has no live agent, so Messages() reports nothing and
// ensureAgentRuntime falls back to the UI conversation for its seed.
func TestSessionMessagesNilWhenInactive(t *testing.T) {
	if got := (&Runtime{}).Messages(); got != nil {
		t.Fatalf("Messages() on an inactive session = %+v, want nil", got)
	}
}

// controlledAgent is a core.Agent whose Run exits only when the test says so.
// ignoreContext models a runner that outlives its cancellation.
type controlledAgent struct {
	inbox         chan core.Inbound
	appended      chan core.Message
	outbox        chan core.Event
	started       chan struct{}
	release       chan struct{}
	ignoreContext bool
	messages      []core.Message
}

func newControlledAgent(ignoreContext bool) *controlledAgent {
	return &controlledAgent{
		inbox:         make(chan core.Inbound, 8),
		appended:      make(chan core.Message, 8),
		outbox:        make(chan core.Event, 8),
		started:       make(chan struct{}),
		release:       make(chan struct{}),
		ignoreContext: ignoreContext,
	}
}

func (a *controlledAgent) ID() string                                     { return "controlled" }
func (a *controlledAgent) System() core.System                            { return nil }
func (a *controlledAgent) Tools() *core.Tools                             { return nil }
func (a *controlledAgent) Inbox() chan<- core.Inbound                     { return a.inbox }
func (a *controlledAgent) Outbox() <-chan core.Event                      { return a.outbox }
func (a *controlledAgent) Messages() []core.Message                       { return a.messages }
func (a *controlledAgent) SetMessages(messages []core.Message)            { a.messages = messages }
func (a *controlledAgent) Append(m core.Message)                          { a.appended <- m }
func (a *controlledAgent) ThinkAct(context.Context) (*core.Result, error) { return nil, nil }
func (a *controlledAgent) Compact(c core.Compaction) bool {
	select {
	case a.inbox <- core.Inbound{Signal: core.SigCompact, Compaction: &c}:
		return true
	default:
		return false
	}
}
func (a *controlledAgent) Run(ctx context.Context) error {
	close(a.started)
	if a.ignoreContext {
		<-a.release
	} else {
		select {
		case <-ctx.Done():
		case <-a.release:
		}
	}
	return nil
}
func (a *controlledAgent) Cancel() *core.TurnFinalization { return nil }

func sessionWithAgents(agents ...*controlledAgent) *Runtime {
	next := 0
	return &Runtime{build: func(BuildParams) (core.Agent, *PermissionGate, error) {
		ag := agents[next]
		next++
		return ag, nil, nil
	}}
}

func TestRuntimeCompactionRejectionRetainsOwnership(t *testing.T) {
	closed := 0
	result := core.Compaction{Summary: "prepared", Close: func() error { closed++; return nil }}
	var runtime Runtime
	if accepted, err := runtime.Compact(result); accepted || err != nil {
		t.Fatal("inactive runtime did not return ownership")
	}
	a := newControlledAgent(false)
	runtime.run = &run{agent: a, stopped: true}
	if accepted, err := runtime.Compact(result); accepted || !errors.Is(err, ErrRuntimeStopped) {
		t.Fatal("stopped runtime looked inactive or accepted compaction")
	}
	runtime.run.stopped = false
	for range cap(a.inbox) {
		a.inbox <- core.Inbound{Signal: core.SigStop}
	}
	if accepted, err := runtime.Compact(result); accepted || err == nil {
		t.Fatal("full mailbox silently lost compaction")
	}
	if closed != 0 {
		t.Fatal("rejected transfer closed caller-owned result")
	}
}

func TestSessionStopWaitsForExactRunBeforeRestart(t *testing.T) {
	first := newControlledAgent(true)
	second := newControlledAgent(false)
	sess := sessionWithAgents(first, second)
	t.Cleanup(func() {
		select {
		case <-first.release:
		default:
			close(first.release)
		}
		stopRuntime(t, sess)
	})
	if err := sess.Start(BuildParams{}, nil); err != nil {
		t.Fatalf("Start first: %v", err)
	}
	<-first.started
	original := sess.run

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := sess.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop error = %v, want deadline exceeded", err)
	}
	if !sess.Active() || sess.run != original {
		t.Fatal("timed-out stop cleared or replaced a runner that is still alive")
	}
	if err := sess.Start(BuildParams{}, nil); err == nil {
		t.Fatal("Start succeeded before the previous runner exited")
	}

	close(first.release)
	stopRuntime(t, sess) // returns once the released runner has retired
	if sess.Active() {
		t.Fatal("session remained active after its runner exited")
	}
	if err := sess.Start(BuildParams{}, nil); err != nil {
		t.Fatalf("Start second after first exited: %v", err)
	}
	<-second.started
	stopRuntime(t, sess)
}

func TestResetDeadlinePreservesRunAndHistory(t *testing.T) {
	ag := newControlledAgent(true)
	sess := sessionWithAgents(ag)
	seed := []core.Message{core.UserMessage("retained history", nil)}
	if err := sess.Start(BuildParams{}, seed); err != nil {
		t.Fatal(err)
	}
	defer stopRuntime(t, sess)
	defer close(ag.release)
	original := sess.run
	outbox := sess.Outbox()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := sess.Reset(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Reset error = %v, want deadline exceeded", err)
	}
	if sess.run != original || sess.Outbox() != outbox || !reflect.DeepEqual(sess.Messages(), seed) {
		t.Fatal("failed reset changed the exact run, outbox, or history")
	}
	if err := sess.Start(BuildParams{}, nil); err == nil {
		t.Fatal("reset failure allowed a successor to overlap")
	}
}

func TestResetAfterStopDiscardsHistory(t *testing.T) {
	sess := &Runtime{}
	sess.SetMessages([]core.Message{core.UserMessage("old history", nil)})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := sess.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sess.Messages()) != 0 || sess.Outbox() != nil {
		t.Fatal("successful reset retained conversation state")
	}
}

func TestSessionSendPreservesMessageIdentity(t *testing.T) {
	ag := newControlledAgent(false)
	sess := sessionWithAgents(ag)
	if err := sess.Start(BuildParams{}, nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-ag.started

	want := core.Message{ID: "ui-message-1", Role: ai.RoleUser, Content: ai.TextContent("hello")}
	if err := sess.Send(want); err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := <-ag.appended
	if got.ID != want.ID || got.Text() != want.Text() {
		t.Fatalf("delivered message = %+v, want ID %q and content %q", got, want.ID, want.Text())
	}
	stopRuntime(t, sess)
}

func TestSessionUnexpectedExitClearsLifecycle(t *testing.T) {
	ag := newControlledAgent(true)
	sess := sessionWithAgents(ag)
	if err := sess.Start(BuildParams{}, nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-ag.started
	close(ag.release)
	stopRuntime(t, sess)
	if sess.Active() {
		t.Fatal("session remained active after its runner exited")
	}
	if sess.Outbox() != ag.outbox {
		t.Fatal("runtime discarded the channel before its final events could drain")
	}
	if err := sess.Send(core.Message{}); !errors.Is(err, ErrRuntimeInactive) {
		t.Fatalf("Send after exit error = %v, want ErrRuntimeInactive", err)
	}
	sess.SetMessages(nil)
	if sess.Outbox() != nil {
		t.Fatal("replacing the conversation retained the retired outbox")
	}
}

// A side request sent while no agent runs must carry the tools exactly as a
// running agent sends them, or the prompt cache misses.
func TestToolSchemasMatchTheBuiltAgent(t *testing.T) {
	p := BuildParams{Provider: stubProvider{}, ModelID: "m", DisabledTools: map[string]bool{"Bash": true}}
	sess := &Runtime{}
	if err := sess.Start(p, nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopRuntime(t, sess)
	if got, want := p.ToolSchemas(), sess.Tools().Schemas(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolSchemas() differs from the built agent's tools:\n got %v\nwant %v", got, want)
	}
}

func TestSetThinkingEffortUpdatesLiveClient(t *testing.T) {
	p := BuildParams{Provider: stubProvider{}, ModelID: "m", ThinkingEffort: "low"}
	sess := &Runtime{}
	if err := sess.Start(p, nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopRuntime(t, sess)
	if got := sess.run.client.ThinkingEffort(); got != "low" {
		t.Fatalf("initial ThinkingEffort = %q, want low", got)
	}
	sess.SetThinkingEffort("high")
	if got := sess.run.client.ThinkingEffort(); got != "high" {
		t.Fatalf("updated ThinkingEffort = %q, want high", got)
	}
}

func (a *controlledAgent) Pending() int { return len(a.appended) }

func (a *controlledAgent) SetMaxSteps(int) {}
