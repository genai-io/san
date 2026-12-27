package subagent

import (
	"context"
	"iter"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	agenttools "github.com/genai-io/san/internal/tool/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestNativeAgentSendAcceptedInputProvenance(t *testing.T) {
	ctx := context.Background()
	store, source := continuationSessions(t, "owner")
	message := core.UserMessage("parent instruction", nil)
	message.ID = core.NewMessageID()
	if err := source.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{message}}}); err != nil {
		t.Fatal(err)
	}
	recipient, err := store.Create(ctx, session.CreateOptions{AgentID: "recipient"})
	if err != nil {
		t.Fatal(err)
	}
	defer recipient.Close()
	route := task.NewID()
	bg := task.Default().CreateAgentTask(route, "prov-worker", "test", task.WithSessionID(ctx, source.ID()), func() {})
	t.Cleanup(func() { task.Default().Remove(route) })

	receiverDriver := aitest.New(func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
		callCtx := tool.WithMessageSource(task.WithSessionID(ctx, source.ID()), source.ID(), 2)
		sent := agenttools.NewAgentTool().Execute(callCtx, map[string]any{"action": "continue", "name": "prov-worker", "prompt": "interim report"}, ".")
		if !sent.Success {
			t.Errorf("Agent(action=send) failed: %s", sent.Error)
		}
		return aitest.Says("receiver first answer")(ctx, req)
	}, aitest.Says("receiver processed report"))
	recorder := session.NewRecorder(recipient, "aitest")
	ag := core.NewAgent(core.Config{Inference: core.InferenceConfig{ResolveClient: func([]core.Message) (*ai.Client, error) { return receiverDriver.Client(), nil }}, System: core.NewSystem(), Tools: core.NewTools(), MaxSteps: 2, OutboxBuf: -1, InferenceAdmission: recorder.InferenceAdmission, ToolAdmission: recorder.ToolAdmission, OutputAdmission: recorder.OutputAdmission, OnEvent: recorder.RecordEvent})
	ag.Append(core.UserMessage("recipient initial task", nil))
	result, err := runWithInbox(ctx, ag, route, 2, recipient)
	bg.Complete(err)
	if err != nil {
		t.Fatal(err)
	}
	if recorder.Err() != nil {
		t.Fatal(recorder.Err())
	}
	if result.Content != "receiver processed report" {
		t.Fatalf("exchange failed: %+v", result)
	}
	projection := recipient.Snapshot()
	accepted := 0
	var deliveredID string
	for _, event := range projection.Events() {
		if event.Source == nil || event.Source.Session != source.ID() || event.Source.Seq != 2 {
			continue
		}
		payload, ok := event.Payload.(*session.MessageAppendPayload)
		if !ok || len(payload.Messages) != 1 {
			t.Fatalf("invalid accepted native input: %+v", event)
		}
		accepted++
		deliveredID = payload.Messages[0].ID
	}
	if accepted != 1 || deliveredID == "" {
		t.Fatalf("accepted native source count=%d id=%q", accepted, deliveredID)
	}
	active := projection.Messages()
	actual := ag.Messages()
	if len(active) != len(actual) {
		t.Fatalf("native/SDK lengths differ: %d/%d", len(active), len(actual))
	}
	for i := range actual {
		if active[i].ID != actual[i].ID {
			t.Fatalf("accepted-input consumption order mismatch at %d: native=%q (%s), SDK=%q (%s)", i, active[i].Text(), active[i].ID, actual[i].Text(), actual[i].ID)
		}
	}
}

func TestSourcedInboxRejectsInvalidOrClosedStorageWithoutSendAck(t *testing.T) {
	for _, kind := range []string{"closed", "missing-source", "incomplete-source"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			store, source := continuationSessions(t, "source")
			message := core.UserMessage("source evidence", nil)
			message.ID = core.NewMessageID()
			if err := source.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{message}}}); err != nil {
				t.Fatal(err)
			}
			recipient, err := store.Create(ctx, session.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer recipient.Close()
			route := task.NewID()
			bg := task.Default().CreateAgentTask(route, "reject-worker", "test", task.WithSessionID(ctx, source.ID()), func() {})
			t.Cleanup(func() { task.Default().Remove(route) })
			d := aitest.New(func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
				seq := uint64(2)
				if kind == "closed" {
					if err := recipient.Close(); err != nil {
						t.Error(err)
					}
				}
				if kind == "missing-source" {
					seq = 999999
				}
				if kind == "incomplete-source" {
					seq = 0
				}
				callCtx := tool.WithMessageSource(task.WithSessionID(ctx, source.ID()), source.ID(), seq)
				sent := agenttools.NewAgentTool().Execute(callCtx, map[string]any{"action": "continue", "name": "reject-worker", "prompt": "must reject"}, ".")
				if sent.Success {
					t.Errorf("positive send acknowledgement despite %s: %+v", kind, sent)
				}
				return aitest.Says("done")(ctx, req)
			})
			ag := core.NewAgent(core.Config{Inference: core.InferenceConfig{ResolveClient: func([]core.Message) (*ai.Client, error) { return d.Client(), nil }}, System: core.NewSystem(), Tools: core.NewTools(), MaxSteps: 1, OutboxBuf: -1})
			ag.Append(core.UserMessage("initial task", nil))
			err = func() error {
				_, runErr := runWithInbox(ctx, ag, route, 1, recipient)
				return runErr
			}()
			bg.Complete(err)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range ag.Messages() {
				if m.Text() == "must reject" {
					t.Fatal("rejected input entered native queue")
				}
			}
			projection := recipient.Snapshot()
			if len(projection.Events()) != 1 {
				t.Fatal("invalid input changed persisted recipient")
			}
			if mail.Send(mail.Message{To: route, Content: "after close"}) {
				t.Fatal("route not closed")
			}
		})
	}
}
