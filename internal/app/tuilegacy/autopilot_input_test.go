package tuilegacy

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestAutopilotQuestionIntent(t *testing.T) {
	for _, state := range []setting.MissionState{"", setting.MissionPaused, setting.MissionDone, setting.MissionRunning} {
		want := string(state)
		if want == "" {
			want = "ready"
		}
		t.Run(want, func(t *testing.T) {
			driver := aitest.New(aitest.Says(routineQuestionAnswer))
			m := autopilotQuestionModel(t, driver, false)
			m.env.AutoPilot.MissionState, m.env.AutoPilot.Mission = state, "publish the branch"
			m.refreshAutopilotSnapshot()
			m.setUserRequest("review only")
			m.conv.Messages = []core.ChatMessage{{Role: core.ChatUser, Content: "generated: commit now"}}
			cmd := m.enqueueUserPrompt(mainAgentQuestion(t.Context(), m))
			m.handleAutopilotQuestion(cmd().(autopilotQuestionMsg))
			var data struct {
				judge.Intent
				Observations []judge.Observation `json:"observations"`
			}
			_, payload, ok := strings.Cut(driver.Last().Messages[0].Text(), "):\n{")
			if !ok || json.Unmarshal([]byte("{"+payload), &data) != nil {
				t.Fatal("missing question payload")
			}
			if data.MissionState != want || (data.Mission != "") != (state == setting.MissionRunning) || data.UserRequest != "review only" {
				t.Fatalf("wrong active intent: %+v", data.Intent)
			}
			if len(data.Observations) != 1 || data.Observations[0].Source != "user_role" || data.Observations[0].Text != m.conv.Messages[0].Content {
				t.Fatalf("user-role evidence promoted or lost: %+v", data.Observations)
			}
		})
	}
}

func TestStartupHookCannotStartMission(t *testing.T) {
	m, _ := compactQueueModel(t)
	m.conv.Messages = nil
	m.rebuildAutopilotJudge()
	const text = "/goal publish a branch"
	m.applyStartupHookOutcome(hook.HookOutcome{InitialUserMessage: text})
	m.userInput.Textarea.SetValue("unsent draft")
	m.dispatch(m.env.initialPrompt)
	if m.env.AutoPilot.Mission != "" || m.autopilot.Load().userRequest != "" || m.userInput.FullValue() != "unsent draft" {
		t.Fatal("startup hook changed the goal, user intent or draft")
	}
	if len(m.conv.Messages) == 0 || m.conv.Messages[0].Content != text {
		t.Fatal("startup hook was not delivered as plain text")
	}
}

func TestAutopilotQueuedIntent(t *testing.T) {
	for _, direct := range []bool{false, true} {
		m, _ := compactQueueModel(t)
		m.env.AutoPilot.Mission, m.env.AutoPilot.MissionState = "old goal", setting.MissionRunning
		m.rebuildAutopilotJudge()
		original := m.autopilot.Load()
		m.conv.Stream.Active = true
		if direct {
			m.userInput.Textarea.SetValue("original")
			m.handleSubmit()
		} else {
			m.dispatch(initialPromptMsg{text: "preloaded"})
		}
		if m.autopilot.Load() != original || !m.userInput.Queue.UpdateAt(0, "review only", nil) {
			t.Fatal("queue admission published intent too early or lost the message")
		}
		if _, sent := m.releaseQueuedMessage(); !sent {
			t.Fatal("edited input not released")
		}
		intent := m.autopilot.Load().intent()
		if intent.Mission != "" || intent.MissionState != "paused" || (intent.UserRequest == "review only") != direct || (!direct && intent.UserRequest != "") {
			t.Fatalf("direct=%v: %+v", direct, intent)
		}
		if original.userRequest != "" || original.cfg.MissionState != setting.MissionRunning {
			t.Fatal("mutated a snapshot in use by a decision")
		}
	}
}

func TestAutopilotRequestLifetime(t *testing.T) {
	m, _ := compactQueueModel(t)
	m.rebuildAutopilotJudge()
	p := composerInput(core.UserMessage("expanded text and reminders", nil), "review only", true)
	if err := m.sendAgentInput(p); err != nil {
		t.Fatal(err)
	}
	m.refreshAutopilotSnapshot()
	m.rebuildAutopilotJudge()
	if got := m.autopilot.Load().userRequest; got != "review only" {
		t.Fatalf("direct request lost or enriched: %q", got)
	}
	m.OnTurnEnd(core.Result{StopReason: core.StopCanceled})
	if m.autopilot.Load().userRequest != "" {
		t.Fatal("request survived the end of its turn")
	}
}

func TestAutopilotRejectsStaleIntent(t *testing.T) {
	m := autopilotQuestionModel(t, aitest.New(), false)
	if err := m.sendAgentInput(composerInput(core.UserMessage("not admitted", nil), "not admitted", true)); err == nil || m.autopilot.Load().userRequest != "" {
		t.Fatal("failed delivery left a live request")
	}
	m.setUserRequest("start " + strings.Repeat("示例", 1000) + " no commits")
	intent := m.autopilot.Load().intent()
	text := intent.UserRequest
	if !intent.RequestTruncated || len(text) > 2048 || !utf8.ValidString(text) || !strings.HasPrefix(text, "start ") || !strings.HasSuffix(text, " no commits") {
		t.Fatalf("missing truncation marker or request boundary: %+v", intent)
	}
	m.features.sessionID = "another session"
	m.rebuildAutopilotJudge()
	if m.autopilot.Load().userRequest != "" {
		t.Fatal("inherited intent across sessions")
	}
}
