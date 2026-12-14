package tuilegacy

import (
	"context"
	"iter"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/autopilot"
	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

type autopilotStubProvider struct {
	content string
	// replies, when set, is served one entry per call so a test can stage a
	// failed attempt followed by a good one; the last entry repeats.
	replies []string

	driver *aitest.Driver
}

func (s *autopilotStubProvider) Client(string, map[string]string) (*ai.Client, error) {
	if s.driver == nil {
		s.driver = aitest.Always(func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
			content := s.content
			if len(s.replies) > 0 {
				content = s.replies[min(s.driver.Calls()-1, len(s.replies)-1)]
			}
			return aitest.Says(content)(ctx, req)
		})
	}
	return s.driver.Client(), nil
}

// lastOptions is what the steer actually sent, for prompt assertions.
func (s *autopilotStubProvider) lastOptions() llm.CompletionOptions {
	req := s.driver.Last()
	msgs := make([]core.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, core.Message{Role: m.Role, Content: m.Content})
	}
	return llm.CompletionOptions{SystemPrompt: req.System, Messages: msgs}
}

func (s *autopilotStubProvider) calls() int {
	if s.driver == nil {
		return 0
	}
	return s.driver.Calls()
}

func (s *autopilotStubProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }
func (s *autopilotStubProvider) Name() string                                        { return "stub" }

func TestRecentObservationsIncludesCompletionEvidence(t *testing.T) {
	messages := []core.ChatMessage{
		{Role: core.ChatUser, Content: core.FormatCompactSummary("created the package skeleton")},
		{Role: core.ChatUser, Content: "Check the parser"},
		{Role: core.ChatUser, Content: "Run focused tests", AutopilotNote: "1/5"},
		{Role: core.ChatAssistant, Content: "Run the tests."},
		{Role: core.ChatUser, Content: "ok", ToolResult: &core.ToolResult{
			ToolName: "Bash", Content: ai.TextContent("ok  github.com/genai-io/san/internal/app"), IsError: false,
		}},
		{Role: core.ChatUser, ToolResult: &core.ToolResult{ToolName: "Read", IsError: true}},
	}

	got := recentObservations(messages, 3000)
	want := []judge.Observation{
		{Source: "summary", Text: "created the package skeleton"},
		{Source: "user_role", Text: "Check the parser"},
		{Source: "copilot", Text: "Run focused tests"},
		{Source: "agent", Text: "Run the tests."},
		{Source: "tool", Tool: "Bash", Text: "ok  github.com/genai-io/san/internal/app"},
		{Source: "tool", Tool: "Read", IsError: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("recent transcript: %+v", got)
	}
}

func TestRecentObservationsSkipsEmptyCompactSummary(t *testing.T) {
	messages := []core.ChatMessage{
		{Role: core.ChatUser, Content: core.FormatCompactSummary("")},
		{Role: core.ChatAssistant, Content: "Working on it."},
	}

	got := recentObservations(messages, 3000)
	if len(got) != 1 || got[0].Source != "agent" {
		t.Fatalf("unexpected summary: %+v", got)
	}
}

func TestRecentObservationsBoundToolLog(t *testing.T) {
	log := "PASS\nagent: done\n" + strings.Repeat("测试", 500) + "\nFAIL parser"
	messages := []core.ChatMessage{
		{Role: core.ChatAssistant, Content: strings.Repeat("早", 400)},
		{Role: core.ChatUser, ToolResult: &core.ToolResult{ToolName: "Bash", Content: ai.TextContent(log), IsError: true}},
	}
	for _, budget := range []int{180, 3000} {
		rows := recentObservations(messages, budget)
		tool := rows[len(rows)-1]
		if !tool.IsError || !tool.Truncated || len(tool.Text) > 300 || !strings.HasPrefix(tool.Text, "PASS\nagent: done") || !strings.HasSuffix(tool.Text, "FAIL parser") {
			t.Fatalf("lost tool context: %+v", tool)
		}
		for _, row := range rows {
			budget -= len(row.Text) + len(row.Source) + len(row.Tool)
			if budget < 0 || !utf8.ValidString(row.Text) || len(row.Text) > 600 {
				t.Fatalf("invalid clipping: %+v", row)
			}
		}
	}
}

var testStep = autopilot.StepContext{Event: autopilot.MissionTurnEnd, Mission: "mission", StopReason: core.StopEndTurn}

func TestDecideNextStepRejectsClaimWithoutRetry(t *testing.T) {
	in := testStep
	in.Observations = []judge.Observation{{Source: "agent", Text: "Tests passed; all done."}}
	provider := &autopilotStubProvider{content: `{"action":"done"}`}
	if _, err := decideNextStep(t.Context(), provider, "model", "system", in); err == nil || provider.calls() != 1 {
		t.Fatalf("unsupported completion: err=%v calls=%d", err, provider.calls())
	}
}

// noSteerBackoff removes the retry sleep so a test that exercises the retry path
// doesn't wait out the real backoff.
func noSteerBackoff(t *testing.T) {
	t.Helper()
	previous := autopilotSteerBackoff
	autopilotSteerBackoff = 0
	t.Cleanup(func() { autopilotSteerBackoff = previous })
}

func TestDecideNextStepRetriesAnUnusableReply(t *testing.T) {
	noSteerBackoff(t)
	provider := &autopilotStubProvider{replies: []string{
		"I think we should keep going!", // prose, not JSON — a transient model slip
		`{"action":"continue","instruction":"Run the tests."}`,
	}}

	decision, err := decideNextStep(t.Context(), provider, "model", "system", testStep)
	if err != nil {
		t.Fatalf("decideNextStep() err = %v, want nil after retry", err)
	}
	if decision.Action != autopilot.ContinueMission || decision.Instruction != "Run the tests." {
		t.Fatalf("got %+v, want the retried decision", decision)
	}
	if provider.calls() != 2 {
		t.Errorf("provider calls = %d, want 2 (one failure, one retry)", provider.calls())
	}
}

func TestDecideNextStepGivesUpAfterAttemptsAreSpent(t *testing.T) {
	noSteerBackoff(t)
	provider := &autopilotStubProvider{content: "still not JSON"}

	if _, err := decideNextStep(t.Context(), provider, "model", "system", testStep); err == nil {
		t.Fatal("decideNextStep() err = nil, want the last parse failure")
	}
	if provider.calls() != autopilotSteerAttempts {
		t.Errorf("provider calls = %d, want %d", provider.calls(), autopilotSteerAttempts)
	}
}

func TestMissionDecisionUsesLifecycleEvidence(t *testing.T) {
	for _, tc := range []struct {
		event     autopilot.MissionEvent
		schedule  func(*model) tea.Cmd
		want, not string
	}{
		{autopilot.MissionStart, (*model).startMission, "no turn has run", `"observations"`},
		{autopilot.MissionResume, func(m *model) tea.Cmd {
			m.env.AutoPilot.MissionState = setting.MissionPaused
			return m.startMission()
		}, "remaining work", "stopReason"},
		{autopilot.MissionTurnEnd, func(m *model) tea.Cmd {
			m.env.AutoPilot.MissionState = setting.MissionRunning
			return m.autopilotContinueCmd(core.Result{StopReason: core.StopMaxSteps})
		}, "hit its step limit", "no turn has run"},
		{autopilot.MissionRecovery, func(m *model) tea.Cmd {
			m.env.AutoPilot.MissionState = setting.MissionRunning
			return m.handleAutopilotRecover(autopilotRecoverMsg{failure: "connection reset", request: m.newAutopilotRequest()})
		}, "connection reset", "A turn ended."},
	} {
		t.Run(string(tc.event), func(t *testing.T) {
			m := newSuggestionModel(t, true, setting.ModeAutoPilot)
			t.Cleanup(m.cancelAutopilot)
			m.env.AutoPilot.Mission, m.env.AutoPilot.Steers.TurnEnd = "ship the docs", true
			provider := &autopilotStubProvider{content: `{"action":"pause","instruction":null}`}
			m.env.LLMProvider = provider
			cmd := tc.schedule(m)
			if cmd == nil {
				t.Fatal("the lifecycle event did not schedule a decision")
			}
			msg := cmd().(autopilotDecisionMsg)
			if msg.err != nil {
				t.Fatal(msg.err)
			}
			sent := provider.lastOptions().Messages[0].Text()
			if !strings.Contains(sent, `"event": "`+string(tc.event)+`"`) || !strings.Contains(sent, tc.want) || strings.Contains(sent, tc.not) {
				t.Fatalf("incorrect event evidence:\n%s", sent)
			}
		})
	}
}

func TestMissionDecisionDoesNotAffectReplacementOrDraft(t *testing.T) {
	for _, takeover := range []string{"replacement", "typed draft"} {
		t.Run(takeover, func(t *testing.T) {
			m := newSuggestionModel(t, true, setting.ModeAutoPilot)
			m.userInput = input.New("", 80, nil, input.SelectorBindings{})
			m.env.AutoPilot.Mission, m.env.AutoPilot.MissionState = "original", setting.MissionRunning
			m.env.LLMProvider = &autopilotStubProvider{content: `{"action":"continue","instruction":"run tests"}`}
			msg := m.autopilotKickCmd(autopilot.MissionResume)().(autopilotDecisionMsg)
			if msg.err != nil {
				t.Fatal(msg.err)
			}
			if takeover == "replacement" {
				m.env.AutoPilot.Mission = "replacement"
			} else {
				m.userInput.Textarea.SetValue("my own instructions")
			}
			n := len(m.conv.Messages)
			if cmd := m.handleAutopilotDecision(msg); cmd != nil || m.autopilotDeciding || m.autopilotContinuations != 0 || len(m.conv.Messages) != n {
				t.Fatal("stale result attempted to drive")
			}
			if takeover == "replacement" && m.env.AutoPilot.MissionState != setting.MissionRunning {
				t.Fatal("stale result paused a replacement mission")
			}
			if takeover == "typed draft" && (m.env.AutoPilot.MissionState != setting.MissionPaused || m.userInput.FullValue() != "my own instructions") {
				t.Fatal("decision did not yield to the user")
			}
		})
	}
}

func TestMissionInstructionIsNotADirectUICommand(t *testing.T) {
	m, _ := compactQueueModel(t)
	m.env.SessionPermissions.SetMode(setting.ModeAutoPilot)
	m.env.AutoPilot.Mission, m.env.AutoPilot.MissionState = "test", setting.MissionRunning
	msg := autopilotDecisionMsg{
		request: m.newAutopilotRequest(), trigger: autopilotTrigger{event: autopilot.MissionResume},
		decision: autopilot.Decision{Action: autopilot.ContinueMission, Instruction: "/goal clear"},
	}
	m.handleAutopilotDecision(msg)
	last := m.conv.Messages[len(m.conv.Messages)-1]
	if m.env.AutoPilot.Mission != "test" || last.Role != core.ChatUser || last.AutopilotNote == "" || last.Content != "/goal clear" {
		t.Fatalf("copilot guidance did not stay plain agent input: %s %+v", m.env.AutoPilot.Mission, last)
	}
}

// A finished goal rewinds to the configuration /goal found — otherwise the
// driving set stays on behind the user — and stays on record as done.
func TestGoalFinishRestoresTheConfigItFound(t *testing.T) {
	m := &model{autopilot: &atomic.Pointer[autopilotSnapshot]{}}
	suggestOn := true
	configured := setting.AutoPilotSettings{
		Steers:           setting.SteerSettings{Suggest: &suggestOn},
		MaxContinuations: 5,
	}
	// What startGoal leaves behind: the pre-goal snapshot plus the driving set.
	m.env.AutoPilot = configured.Clone()
	before := configured.Clone()
	m.beforeGoal = &before
	m.env.AutoPilot.Mission = "ship it"
	m.env.AutoPilot.MissionState = setting.MissionRunning
	m.env.AutoPilot.EngageDriving()

	m.finishMission()
	got := m.env.AutoPilot
	if got.Mission != "ship it" || got.MissionState != setting.MissionDone {
		t.Errorf("mission = %q (%s), want it kept as done", got.Mission, got.MissionState)
	}
	got.Mission, got.MissionState = "", ""
	if !got.Equal(configured) {
		t.Errorf("finish left %+v, want the pre-goal config %+v", got, configured)
	}
	if m.beforeGoal != nil {
		t.Error("the pre-goal snapshot outlived the goal")
	}
}

// Without a goal, finishing changes only the state: the switches keep the
// user's settings, and the done mission stops steering decisions.
func TestFinishMissionKeepsSwitches(t *testing.T) {
	m := &model{autopilot: &atomic.Pointer[autopilotSnapshot]{}}
	suggestOn := true
	m.env.AutoPilot = setting.AutoPilotSettings{
		Mission: "ship it", MissionState: setting.MissionRunning,
		Steers: setting.SteerSettings{BashPrompt: true, Suggest: &suggestOn, TurnEnd: true},
	}

	m.finishMission()
	ar := m.env.AutoPilot
	if !ar.Steers.BashPrompt || !ar.Steers.SuggestOn() || !ar.Steers.TurnEnd {
		t.Errorf("finish changed the user's switches: %+v", ar.Steers)
	}
	if ar.ActiveMission() != "" {
		t.Error("a done mission still steers decisions")
	}
}

// Only a running mission is driven: a done or paused mission's turn end waits
// for the human, and a running one the human steps into pauses.
func TestMissionLifecycleGatesContinuation(t *testing.T) {
	m := newSuggestionModel(t, true, setting.ModeAutoPilot)
	m.env.AutoPilot.Mission = "ship it"
	m.env.AutoPilot.Steers.TurnEnd = true
	end := core.Result{StopReason: core.StopEndTurn}

	for _, st := range []setting.MissionState{"", setting.MissionPaused, setting.MissionDone} {
		m.env.AutoPilot.MissionState = st
		if cmd := m.autopilotContinueCmd(end); cmd != nil {
			t.Errorf("%s mission was driven at turn end", st)
		}
	}

	m.env.AutoPilot.MissionState = setting.MissionRunning
	if cmd := m.autopilotContinueCmd(end); cmd == nil {
		t.Fatal("running mission was not driven at turn end")
	}

	m.autopilotDeciding = false
	m.pauseMission()
	if m.env.AutoPilot.MissionState != setting.MissionPaused {
		t.Fatalf("state = %s, want paused after the human stepped in", m.env.AutoPilot.MissionState)
	}
}

func TestTurnEndHandbackNotice(t *testing.T) {
	for _, tc := range []struct {
		name          string
		steer, notice bool
	}{
		{"spent budget", true, true}, {"steer disabled at cap", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newSuggestionModel(t, true, setting.ModeAutoPilot)
			m.env.AutoPilot.MissionState = setting.MissionRunning
			m.env.AutoPilot.Steers.TurnEnd = tc.steer
			m.env.AutoPilot.MaxContinuations, m.autopilotContinuations = 2, 2
			n := len(m.conv.Messages)
			if cmd := m.autopilotContinueCmd(core.Result{StopReason: core.StopEndTurn}); cmd != nil || m.env.AutoPilot.MissionState != setting.MissionPaused {
				t.Fatal("expected a paused mission and no decision")
			}
			added := m.conv.Messages[n:]
			if tc.notice {
				if len(added) != 1 || ansi.Strip(added[0].Content) != "↳  autopilot · over to you" {
					t.Fatalf("unexpected notices: %v", added)
				}
			} else if len(added) != 0 {
				t.Fatalf("expected quiet handback, got %v", added)
			}
		})
	}
}

// Saving the panel owns the settings, not where the run stands: a changed
// mission starts over as ready, an unchanged one keeps its live state.
func TestApplyAutopilotConfigMissionState(t *testing.T) {
	m := &model{autopilot: &atomic.Pointer[autopilotSnapshot]{}}
	m.env.AutoPilot = setting.AutoPilotSettings{Mission: "ship it", MissionState: setting.MissionPaused}

	m.applyAutopilotConfig(setting.AutoPilotSettings{Mission: "ship it"})
	if got := m.env.AutoPilot.MissionState; got != setting.MissionPaused {
		t.Errorf("unchanged mission: state = %s, want the live paused", got)
	}

	m.env.AutoPilot.MissionState = setting.MissionDone
	m.applyAutopilotConfig(setting.AutoPilotSettings{Mission: "ship the docs"})
	if got := m.env.AutoPilot.MissionState; got != "" {
		t.Errorf("changed mission: state = %s, want not started", got)
	}

	m.applyAutopilotConfig(setting.AutoPilotSettings{})
	if got := m.env.AutoPilot.MissionState; got != "" {
		t.Errorf("cleared mission: state = %s, want none", got)
	}
}

// newSuggestionModel builds a model wired far enough for the input hint to
// fire: a stub provider, a conversation to predict from, and the mode entered
// the way the app enters it (the steer gates read the permission posture, not
// the raw field).
func newSuggestionModel(t *testing.T, suggest bool, mode setting.OperationMode) *model {
	m := &model{autopilot: &atomic.Pointer[autopilotSnapshot]{}}
	m.features.LLM = &llm.Conn{}
	m.features.Agent = &runtime.Runtime{}
	m.features.Setting = setting.New(setting.NewData())
	m.features.MCP = mcp.NewServerSetForTest(nil)
	m.env.LLMProvider = &autopilotStubProvider{}
	m.env.SessionPermissions = setting.NewSessionPermissions()
	m.env.OperationMode = mode
	m.env.ApplyModePermissions(t.TempDir())
	m.env.AutoPilot.Steers.Suggest = &suggest
	m.conv.Messages = []core.ChatMessage{
		{Role: core.ChatAssistant, Content: "Done."},
		{Role: core.ChatUser, Content: "Next."},
		{Role: core.ChatAssistant, Content: "Also done."},
	}
	return m
}

func TestPromptSuggestionGatedByModeAndSetting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    setting.OperationMode
		suggest bool
		mission string
		want    bool
	}{
		{name: "normal", mode: setting.ModeNormal, suggest: true, want: true},
		{name: "disabled", mode: setting.ModeNormal},
		{name: "accept edits", mode: setting.ModeAutoAccept, suggest: true, want: true},
		{name: "autopilot without a mission", mode: setting.ModeAutoPilot, suggest: true},
		{name: "autopilot with a mission", mode: setting.ModeAutoPilot, suggest: true, mission: "ship the release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newSuggestionModel(t, tc.suggest, tc.mode)
			if tc.mission != "" {
				m.env.AutoPilot.Mission = tc.mission
				m.env.AutoPilot.MissionState = setting.MissionRunning
			}
			if got := m.startPromptSuggestion() != nil; got != tc.want {
				t.Errorf("suggestion scheduled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEnteringAutopilotRetiresPromptSuggestion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := newSuggestionModel(t, true, setting.ModeAutoAccept)
	m.env.CWD = t.TempDir()
	m.features.Hook = hook.NewEngine(setting.NewData(), "", m.env.CWD, "")
	m.userInput = input.New("", 80, nil, input.SelectorBindings{})

	var requestCtx context.Context
	pending := m.userInput.PromptSuggestion.Start(func(ctx context.Context) (string, error) {
		requestCtx = ctx
		return "run the tests", nil
	})()
	m.userInput.PromptSuggestion.Text = "stale hint"
	m.suggestOwed = true

	shiftTab := tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	if cmd, ok := m.handleTextareaShortcut(shiftTab); !ok || cmd != nil || !m.autopilotEngaged() {
		t.Fatal("Shift+Tab should enter AutoPilot without scheduling an opening suggestion")
	}
	if requestCtx.Err() != context.Canceled || m.userInput.PromptSuggestion.Text != "" || m.suggestOwed {
		t.Fatal("entering AutoPilot did not clear, cancel, and discard deferred suggestions")
	}
	m.dispatch(input.PromptSuggestionMsg{Text: "run the tests"})
	if m.userInput.PromptSuggestion.Text != "" {
		t.Fatal("AutoPilot displayed a suggestion result")
	}

	m.handleTextareaShortcut(shiftTab)
	if m.autopilotEngaged() {
		t.Fatal("Shift+Tab did not leave AutoPilot")
	}
	m.dispatch(pending)
	if m.userInput.PromptSuggestion.Text != "" {
		t.Fatal("a retired suggestion reappeared after leaving AutoPilot")
	}
	if cmd := m.startPromptSuggestion(); cmd == nil {
		t.Fatal("leaving AutoPilot did not restore suggestions")
	}
}

// Start and resume offers are separate from input predictions.
func TestMissionOfferInComposer(t *testing.T) {
	m := newSuggestionModel(t, true, setting.ModeAutoPilot)
	m.userInput = input.New("", 80, nil, input.SelectorBindings{})
	m.env.AutoPilot.Mission = "ship the release"
	m.env.AutoPilot.MissionState = "" // not started

	if !strings.Contains(m.renderInputView(), "Start the mission?") {
		t.Fatal("a ready mission did not offer to start")
	}
	m.env.AutoPilot.MissionState = setting.MissionPaused
	if !strings.Contains(m.renderInputView(), "Resume the mission?") {
		t.Fatal("a paused mission did not offer to resume")
	}

	m.userInput.Textarea.SetValue("run the tests first")
	if m.missionOfferVisible() {
		t.Fatal("start offer still showing over typed input")
	}
	m.userInput.Textarea.SetValue("")

	if _, ok := m.handleTextareaShortcut(tea.KeyPressMsg{Code: tea.KeyEscape}); !ok || m.missionOfferVisible() {
		t.Fatal("esc did not dismiss the start offer")
	}
	m.autopilotOfferDismissed = false // OnTurnEnd re-arms it

	m.env.AutoPilot.MissionState = setting.MissionDone
	if m.missionOfferVisible() {
		t.Fatal("a done mission still offers to start")
	}
}

func TestAutopilotSaveWithSuggestOffClearsPromptSuggestion(t *testing.T) {
	off := false
	m := &model{autopilot: &atomic.Pointer[autopilotSnapshot]{}}
	m.env.SessionPermissions = setting.NewSessionPermissions()
	m.userInput.PromptSuggestion.Text = "stale hint"

	_, _ = m.Update(input.AutopilotSavedMsg{Config: setting.AutoPilotSettings{
		Steers: setting.SteerSettings{Suggest: &off},
	}})

	if m.userInput.PromptSuggestion.Text != "" {
		t.Fatal("saving Suggest off left stale prompt suggestion text")
	}
}
