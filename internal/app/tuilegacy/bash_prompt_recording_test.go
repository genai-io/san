package tuilegacy

import (
	"context"
	"errors"
	"iter"
	"reflect"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestBashPromptRecording(t *testing.T) {
	for _, mode := range []string{"answer", "skip", "invalid", "provider-error", "cancelled", "closed-admission", "closed-finish", "stale-session", "changed-snapshot", "changed-mode", "disabled-steer"} {
		t.Run(mode, func(t *testing.T) {
			m, owner := autopilotRecordingModel(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := setting.AutoPilotSettings{Steers: setting.SteerSettings{BashPrompt: mode != "disabled-steer"}}
			driver := aitest.New(func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
				text := `{"choice":"yes"}`
				var callErr error
				switch mode {
				case "skip":
					text = `{"choice":"skip"}`
				case "changed-snapshot":
					rt := *m.autopilot.Load()
					m.autopilot.Store(&rt)
				case "changed-mode":
					m.env.SessionPermissions.SetMode(setting.ModeNormal)
				case "invalid":
					text = "invalid reply"
				case "provider-error":
					callErr = errors.New("provider failed")
				case "cancelled":
					cancel()
				case "closed-finish":
					if err := owner.Close(); err != nil {
						t.Error(err)
					}
				}
				return aitest.Replies(ai.Response{Content: ai.TextContent(text), Usage: ai.Usage{Input: 17, Output: 4}, Err: callErr})(ctx, req)
			})
			provider := &compactHTTPProvider{client: ai.NewClientWithDriver(driver, ai.Model{ID: "resolved-judge", API: ai.APIOpenAIChat})}
			m.autopilot.Store(&autopilotSnapshot{judge: judge.New(provider, "alias"), sessionID: owner.ID(), cfg: cfg})
			responder := bashPromptResponder{model: m, recording: owner, sessionID: owner.ID()}
			if mode == "closed-admission" {
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "stale-session" {
				m.autopilot.Store(&autopilotSnapshot{judge: judge.New(provider, "alias"), sessionID: "replacement"})
			}
			want := tool.BashPromptChoice("")
			if mode == "answer" {
				want = tool.BashPromptYes
			}
			prompt := tool.BashPrompt{Text: "Continue? [Y/n]", Index: 2, Signals: []string{"install_dependencies"}}
			if got := responder.Choose(ctx, "apt-get install foo", prompt); got != want {
				t.Fatalf("prompt choice = %q, want %q", got, want)
			}
			if mode == "closed-admission" || mode == "stale-session" || mode == "disabled-steer" {
				if driver.Calls() != 0 {
					t.Fatal("prompt dispatched after rejection")
				}
				return
			}
			if mode == "answer" {
				messages := driver.Last().Messages
				text := messages[len(messages)-1].Content.Text()
				if !strings.Contains(text, `"promptIndex": 2`) || !strings.Contains(text, "install_dependencies") {
					t.Error("judge request missing normalized prompt context")
				}
			}
			if mode == "closed-finish" {
				return
			}
			snapshot := owner.Snapshot()
			events := snapshot.Events()
			if len(events) != 3 || len(snapshot.Messages()) != 0 || len(snapshot.Unfinished().Inferences) != 0 {
				t.Fatalf("invented prompt output or lost accounting: %+v", events)
			}
			start := events[1].Payload.(*session.InferenceStartPayload)
			if start.Purpose != session.PurposeAutopilot || start.Input.Standalone == "" || *start.Request.Model != "resolved-judge" {
				t.Fatalf("wrong prompt inference: %+v", start)
			}
			if mode != "cancelled" {
				rebuilt, err := owner.InferenceRequest(t.Context(), events[1].Seq)
				if err != nil || !reflect.DeepEqual(rebuilt, driver.Last()) {
					t.Fatalf("prompt request did not round trip: %v", err)
				}
				finish := events[2].Payload.(*session.InferenceFinishPayload)
				if finish.Usage.Input != 17 || finish.Usage.Output != 4 {
					t.Fatalf("lost prompt usage: %+v", finish)
				}
			}
		})
	}
}
