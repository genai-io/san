package tui

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestUnexpectedStopReasonDisplaysNotice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cases := []struct {
		name       string
		result     core.Result
		wantSubstr string
	}{
		{
			name:       "refusal",
			result:     core.Result{StopReason: core.StopRefused},
			wantSubstr: "Response declined by the model.",
		},
		{
			name:       "max_tokens",
			result:     core.Result{StopReason: core.StopTruncated},
			wantSubstr: "Response reached the output token limit.",
		},
		{
			name:       "max_steps",
			result:     core.Result{StopReason: core.StopMaxSteps},
			wantSubstr: "Stopped after reaching the step limit.",
		},
		{
			name:       "stop_sequence",
			result:     core.Result{StopReason: core.StopSequence},
			wantSubstr: "Stopped at a configured stop sequence.",
		},
		{
			name:       "hook_terminated_with_detail",
			result:     core.Result{StopReason: core.StopHook, StopDetail: "blocked by policy"},
			wantSubstr: "Stopped by hook · blocked by policy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, ht := newTestHost(t, 100, 24)
			h.hooks = nil
			h.streaming = true

			h.applyOutboxEvent(core.TurnEnded{Result: tc.result})
			h.Engine().RequestRender()
			h.Engine().RenderNow()

			screen := strings.Join(ht.ScreenLines(), "\n")
			if !strings.Contains(screen, tc.wantSubstr) {
				t.Fatalf("expected screen to contain %q, got:\n%s", tc.wantSubstr, screen)
			}
		})
	}
}

func TestEmptyPostToolTurnDisplaysInfoNotice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 100, 24)
	h.hooks = nil
	h.streaming = true

	h.applyOutboxEvent(core.TurnEnded{Result: core.Result{
		StopReason: core.StopEndTurn,
		Steps:      2,
		ToolUses:   1,
		Content:    "",
	}})
	h.Engine().RequestRender()
	h.Engine().RenderNow()

	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "Completed tool calls with no text reply.") {
		t.Fatalf("expected empty post-tool turn notice, got:\n%s", screen)
	}
}

func TestNormalEndTurnAndCanceledDoNotDisplayStopNotice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Run("normal post-tool answer", func(t *testing.T) {
		h, ht := newTestHost(t, 100, 24)
		h.hooks = nil
		h.streaming = true

		h.applyOutboxEvent(core.TurnEnded{Result: core.Result{
			StopReason: core.StopEndTurn,
			Steps:      2,
			ToolUses:   1,
			Content:    "Done.",
		}})
		h.Engine().RequestRender()
		h.Engine().RenderNow()

		screen := strings.Join(ht.ScreenLines(), "\n")
		if strings.Contains(screen, "Stopped") || strings.Contains(screen, "no text reply") {
			t.Fatalf("unexpected stop notice on normal turn:\n%s", screen)
		}
	})

	t.Run("canceled turn", func(t *testing.T) {
		h, ht := newTestHost(t, 100, 24)
		h.hooks = nil
		h.streaming = true

		h.applyOutboxEvent(core.TurnEnded{Result: core.Result{
			StopReason: core.StopCanceled,
			ToolUses:   1,
		}})
		h.Engine().RequestRender()
		h.Engine().RenderNow()

		screen := strings.Join(ht.ScreenLines(), "\n")
		if strings.Contains(screen, "Stopped") || strings.Contains(screen, "no text reply") {
			t.Fatalf("unexpected stop notice on canceled turn:\n%s", screen)
		}
	})
}

func TestResumeHidesOutputLimitResumePrompts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 100, 24)

	ctx := t.Context()
	sess, err := h.sessions.Create(ctx, session.CreateOptions{InitialCWD: h.cwd})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	appendUser := func(msg ai.Message) {
		t.Helper()
		msg.ID = core.NewMessageID()
		if err := sess.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{msg}}}); err != nil {
			t.Fatalf("Append user message: %v", err)
		}
	}
	appendAssistant := func(turnID string, content ai.Content, stop ai.StopReason) {
		t.Helper()
		snap := sess.Snapshot()
		inf, err := sess.StartInference(ctx, session.InferenceOptions{
			Purpose:  session.PurposeTurn,
			TurnID:   turnID,
			Provider: "test",
			Model:    ai.Model{ID: "test-model"},
			Request:  &ai.Request{Messages: snap.Messages()},
		})
		if err != nil {
			t.Fatalf("StartInference: %v", err)
		}
		msg := ai.Message{ID: core.NewMessageID(), Role: ai.RoleAssistant, Content: content}
		if err := inf.Finish(ctx, &ai.Response{Content: content, StopReason: stop}, nil,
			session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{msg}}},
		); err != nil {
			t.Fatalf("Finish: %v", err)
		}
	}

	appendUser(core.UserMessage("run preview", nil))
	appendAssistant("turn-1", ai.Content{
		ai.ToolCallBlock(ai.ToolCall{ID: "call-1", Name: "Bash", Input: `{"command":"echo ok"}`}),
	}, ai.StopToolUse)
	appendUser(ai.ToolResultsMessage(ai.ToolResult{ToolCallID: "call-1", ToolName: "Bash", Content: ai.TextContent("ok")}))
	appendUser(core.UserMessage(core.OutputLimitResumePrompt, nil))
	appendAssistant("turn-1", ai.TextContent("Preview summary ready."), ai.StopEndTurn)

	h.session = sess
	h.rebuildTranscriptFromSession()
	h.Engine().RequestRender()
	h.Engine().RenderNow()

	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "run preview") || !strings.Contains(screen, "Preview summary ready.") {
		t.Fatalf("expected user request and final summary on resume:\n%s", screen)
	}
	if strings.Contains(screen, core.OutputLimitResumePrompt) {
		t.Fatalf("output-limit resume prompt must be hidden on resume:\n%s", screen)
	}

	preview := loadSessionPreview(h.sessions, sess.ID())
	for _, turn := range preview.Turns {
		if strings.Contains(turn.Text, "output token limits") {
			t.Fatalf("session preview leaked auto-resume prompt: %+v", turn)
		}
	}

	snap := sess.Snapshot()
	for _, item := range buildTreeOverlayItems(snap.Tree(), overlay.TreeFilterAll) {
		if strings.Contains(item.Preview, "output token limits") {
			t.Fatalf("session tree leaked auto-resume prompt: %+v", item)
		}
	}
	for _, obs := range h.recentObservations(3000) {
		if strings.Contains(obs.Text, "output token limits") {
			t.Fatalf("autopilot observations leaked auto-resume prompt: %+v", obs)
		}
	}
}

func TestStopNoticeDisplaysImmediatelyWithHooksAndQueuedFollowUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Run("with non-nil hooks engine", func(t *testing.T) {
		h, ht := newTestHost(t, 100, 24)
		if h.hooks == nil {
			t.Fatal("expected test host to initialize hooks engine")
		}
		h.streaming = true
		h.applyOutboxEvent(core.TurnEnded{Result: core.Result{
			StopReason: core.StopRefused,
		}})
		h.Engine().RequestRender()
		h.Engine().RenderNow()

		screen := strings.Join(ht.ScreenLines(), "\n")
		if !strings.Contains(screen, "Response declined by the model.") {
			t.Fatalf("expected immediate stop notice with hooks active, got:\n%s", screen)
		}
	})

	t.Run("with queued follow-up prompt", func(t *testing.T) {
		h, ht := newTestHost(t, 100, 24)
		h.hooks = nil
		h.streaming = true
		h.pendingQueue.push("next queued prompt", nil)

		h.applyOutboxEvent(core.TurnEnded{Result: core.Result{
			StopReason: core.StopMaxSteps,
		}})
		h.dismissOverlay()
		h.Engine().RequestRender()
		h.Engine().RenderNow()

		screen := strings.Join(ht.ScreenLines(), "\n")
		if !strings.Contains(screen, "Stopped after reaching the step limit.") {
			t.Fatalf("expected stop notice even when draining queued prompt, got:\n%s", screen)
		}
	})
}

func TestStaleOutboxCloseDoesNotFinishNewTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 24)

	stale := make(chan core.Event)
	current := make(chan core.Event)
	h.activeOutbox = current

	h.streaming = true
	h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 1})

	h.applyOutboxBatch(stale, nil, true)
	if !h.streaming || h.activeAssistant == nil {
		t.Fatalf("stale outbox close prematurely finished active streaming turn: streaming=%v activeAssistant=%v", h.streaming, h.activeAssistant)
	}

	h.applyOutboxBatch(current, nil, true)
	if h.streaming || h.activeAssistant != nil {
		t.Fatalf("current outbox close did not finish streaming turn: streaming=%v activeAssistant=%v", h.streaming, h.activeAssistant)
	}
}
