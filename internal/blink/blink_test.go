package blink

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestShouldBypassIdle(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		hasImages bool
		warm      bool
		want      bool
	}{
		{"empty", "   ", false, false, true},
		{"slash command", "/models", false, false, true},
		{"peer mention", "@api check logs", false, false, true},
		{"image attachment", "what is this?", true, false, true},
		{"code fence", "explain ```go\nfunc main(){}\n```", false, false, true},
		{"multiline paste", "a\nb\nc\nd", false, false, true},
		{"file ref", "check @internal/llm/router_auto.go", false, false, true},
		{"warm short continuation en", "continue", false, true, true},
		{"warm short continuation zh", "改吧。", false, true, true},
		{"cold short word not warm bypass", "continue", false, false, false},
		{"explicit work en", "fix the nil pointer in router", false, false, true},
		{"explicit work zh", "帮我改一下这个接口", false, false, true},
		{"general question en", "What Go version added sync.OnceFunc?", false, false, false},
		{"general question zh", "Go 里的 sync.OnceFunc 是哪个版本加的？", false, true, false},
		{"ambiguous short request", "帮我看看这里", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ShouldBypassIdle(tc.input, tc.hasImages, tc.warm)
			if got != tc.want {
				t.Fatalf("ShouldBypassIdle(%q, img=%v, warm=%v) = %v, want %v", tc.input, tc.hasImages, tc.warm, got, tc.want)
			}
		})
	}
}

func TestStreamParserIdleAndBusy(t *testing.T) {
	t.Run("idle reply streams body after directive", func(t *testing.T) {
		var dir Action
		var streamed strings.Builder
		p := newStreamParser(modeIdle, 3, StreamCallbacks{
			OnDirective: func(a Action, choice int, reason string) { dir = a },
			OnDelta:     func(d string) { streamed.WriteString(d) },
		})
		for _, chunk := range []string{"REP", "LY\n", "Go 1.21 ", "added sync.OnceFunc."} {
			p.Feed(chunk)
		}
		dec := p.Finish()
		if dir != ActionReply || dec.Action != ActionReply || dec.Fallback {
			t.Fatalf("got dir=%q dec=%+v, want reply", dir, dec)
		}
		if streamed.String() != "Go 1.21 added sync.OnceFunc." || dec.Text != "Go 1.21 added sync.OnceFunc." {
			t.Fatalf("streamed=%q text=%q", streamed.String(), dec.Text)
		}
	})

	t.Run("inline reply body preserves newline before second line", func(t *testing.T) {
		var streamed strings.Builder
		p := newStreamParser(modeIdle, 0, StreamCallbacks{
			OnDelta: func(d string) { streamed.WriteString(d) },
		})
		p.Feed("REPLY Go 1.21\nadded sync.OnceFunc.")
		dec := p.Finish()
		want := "Go 1.21\nadded sync.OnceFunc."
		if dec.Action != ActionReply || dec.Text != want || streamed.String() != want {
			t.Fatalf("got dec=%+v streamed=%q, want %q", dec, streamed.String(), want)
		}
	})

	t.Run("idle delegate parses pool choice and reason without streaming", func(t *testing.T) {
		var dir Action
		var dirChoice int
		var dirReason string
		deltas := 0
		p := newStreamParser(modeIdle, 3, StreamCallbacks{
			OnDirective: func(a Action, c int, r string) { dir, dirChoice, dirReason = a, c, r },
			OnDelta:     func(string) { deltas++ },
		})
		p.Feed("DELEGATE 2 complex refactor")
		dec := p.Finish()
		if dir != ActionDelegate || dirChoice != 2 || dirReason != "complex refactor" {
			t.Fatalf("directive = (%q, %d, %q)", dir, dirChoice, dirReason)
		}
		if dec.Action != ActionDelegate || dec.Choice != 2 || dec.Reason != "complex refactor" || deltas != 0 {
			t.Fatalf("dec = %+v, deltas=%d", dec, deltas)
		}
	})

	t.Run("busy interrupt and malformed fallback to steer", func(t *testing.T) {
		p1 := newStreamParser(modeBusy, 0, StreamCallbacks{})
		p1.Feed("INTERRUPT user stopped")
		if dec := p1.Finish(); dec.Action != ActionInterrupt || dec.Fallback {
			t.Fatalf("busy interrupt = %+v", dec)
		}

		p2 := newStreamParser(modeBusy, 0, StreamCallbacks{})
		p2.Feed("CLARIFY\nnot allowed in busy mode")
		if dec := p2.Finish(); dec.Action != ActionSteer || !dec.Fallback {
			t.Fatalf("busy invalid directive should fallback to steer, got %+v", dec)
		}
	})

	t.Run("idle malformed falls back to delegate", func(t *testing.T) {
		p := newStreamParser(modeIdle, 2, StreamCallbacks{})
		p.Feed("Sure, here is the answer without a directive.")
		if dec := p.Finish(); dec.Action != ActionDelegate || !dec.Fallback {
			t.Fatalf("idle malformed should fallback to delegate, got %+v", dec)
		}
	})
}

func TestFormatReminderBounds(t *testing.T) {
	rem := FormatReminder([]Exchange{
		{Question: "q1", Answer: "a1", Action: ActionReply},
		{Question: "q2", Answer: "a2", Action: ActionReply},
		{Question: "q3", Answer: "a3", Action: ActionClarify},
	})
	if strings.Contains(rem, "q1") {
		t.Fatalf("expected only last 2 exchanges, got: %s", rem)
	}
	if !strings.Contains(rem, "q2") || !strings.Contains(rem, "q3") {
		t.Fatalf("missing recent exchanges: %s", rem)
	}
}

func TestBuildIdlePromptsIncludesSwitchInstruction(t *testing.T) {
	sys, _ := BuildIdlePrompts(IdleRequest{
		Input:             "Explain Go slices",
		SwitchInstruction: "Keep conceptual questions on Fast model; escalate refactors to System 2.",
	})
	if !strings.Contains(sys, "System 1 → System 2 switching instruction:") || !strings.Contains(sys, "Keep conceptual questions on Fast model") {
		t.Fatalf("missing switch instruction in idle system prompt:\n%s", sys)
	}
}

type fakeStreamDriver struct {
	chunks []string
	err    error
}

func (d *fakeStreamDriver) Stream(_ context.Context, _ *ai.Request) iter.Seq2[ai.Delta, error] {
	return func(yield func(ai.Delta, error) bool) {
		if d.err != nil {
			yield(ai.Delta{}, d.err)
			return
		}
		for _, ch := range d.chunks {
			if !yield(ai.Delta{Block: ai.TextBlock(ch)}, nil) {
				return
			}
		}
		yield(ai.Delta{EndBlock: true, StopReason: ai.StopEndTurn}, nil)
	}
}

func (d *fakeStreamDriver) Name() string                               { return "fake" }
func (d *fakeStreamDriver) Models(context.Context) ([]ai.Model, error) { return nil, nil }

type fakeProvider struct {
	driver ai.Driver
}

func (p *fakeProvider) Name() string { return "fake" }
func (p *fakeProvider) Client(modelID string, _ map[string]string) (*ai.Client, error) {
	return ai.NewClientWithDriver(p.driver, ai.Model{ID: modelID}), nil
}
func (p *fakeProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }

func TestTextBackendDecideIdleAndErrorFallback(t *testing.T) {
	t.Run("streaming reply", func(t *testing.T) {
		client := llm.NewClient(&fakeProvider{driver: &fakeStreamDriver{
			chunks: []string{"REPLY\n", "Quick ", "answer."},
		}}, "fast-1", 512)
		backend := &TextBackend{Client: client}

		var gotDir Action
		var streamed strings.Builder
		dec, err := backend.DecideIdle(context.Background(), IdleRequest{
			Input: "What is Go?",
			AutoPlan: &llm.AutoPoolPlan{
				Candidates: []llm.AutoPoolCandidateInfo{
					{Index: 1, Model: "fast-1"},
					{Index: 2, Model: "pro-1"},
				},
			},
		}, StreamCallbacks{
			OnDirective: func(a Action, _ int, _ string) { gotDir = a },
			OnDelta:     func(s string) { streamed.WriteString(s) },
		})
		if err != nil {
			t.Fatalf("DecideIdle err: %v", err)
		}
		if gotDir != ActionReply || dec.Action != ActionReply || dec.Text != "Quick answer." || streamed.String() != "Quick answer." {
			t.Fatalf("unexpected result: dir=%q dec=%+v streamed=%q", gotDir, dec, streamed.String())
		}
	})

	t.Run("error falls back safely", func(t *testing.T) {
		client := llm.NewClient(&fakeProvider{driver: &fakeStreamDriver{
			err: errors.New("network down"),
		}}, "fast-1", 512)
		backend := &TextBackend{Client: client}

		dec, err := backend.DecideBusy(context.Background(), BusyRequest{Input: "also add tests"}, StreamCallbacks{})
		if err == nil {
			t.Fatal("expected error")
		}
		if dec.Action != ActionSteer || !dec.Fallback {
			t.Fatalf("expected busy fallback to steer, got %+v", dec)
		}
	})
}
