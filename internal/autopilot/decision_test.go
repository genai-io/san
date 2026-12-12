package autopilot

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/core"
)

func TestStopEvidence(t *testing.T) {
	for _, tc := range []struct {
		reason               core.StopReason
		resumable, explained bool
	}{
		{core.StopEndTurn, true, false}, {core.StopMaxSteps, true, true}, {core.StopTruncated, true, true}, {core.StopCanceled, false, false}, {core.StopHook, false, false}, {"future", false, false},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			got, s := StopEvidence(tc.reason)
			if got != tc.resumable || (s != "") != tc.explained {
				t.Fatalf("StopEvidence = %v, %q", got, s)
			}
		})
	}
}

func TestMissionCompletionEvidence(t *testing.T) {
	verified := judge.Observation{Source: "tool", Tool: "Bash", Text: "PASS TestFailureOnEmptyInput\nok example.org/parser"}
	claim := judge.Observation{Source: "agent", Text: "All tests passed."}
	failed := judge.Observation{Source: "tool", Tool: "Bash", IsError: true}
	for _, tc := range []struct {
		name  string
		event MissionEvent
		stop  core.StopReason
		rows  []judge.Observation
		allow bool
	}{
		{"start", MissionStart, "", []judge.Observation{verified}, false},
		{"recovery", MissionRecovery, "", []judge.Observation{verified}, false},
		{"cut off", MissionTurnEnd, core.StopTruncated, []judge.Observation{verified}, false},
		{"empty", MissionTurnEnd, core.StopEndTurn, nil, false},
		{"claims", MissionTurnEnd, core.StopEndTurn, []judge.Observation{{Source: "summary", Text: "Verified"}, claim}, false},
		{"partial log", MissionTurnEnd, core.StopEndTurn, []judge.Observation{{Source: "tool", Text: "PASS…running", Truncated: true}}, false},
		{"stale", MissionTurnEnd, core.StopEndTurn, []judge.Observation{verified, {Source: "copilot", Text: "Run all tests"}, claim}, false},
		{"later error", MissionTurnEnd, core.StopEndTurn, []judge.Observation{verified, failed, claim}, false},
		{"verified after error", MissionTurnEnd, core.StopEndTurn, []judge.Observation{failed, verified, claim}, true},
		{"later clipped result", MissionTurnEnd, core.StopEndTurn, []judge.Observation{verified, {Source: "tool", Text: "PASS…running", Truncated: true}}, false},
		{"resume needs a fresh check", MissionResume, "", []judge.Observation{verified}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := StepContext{Event: tc.event, Mission: "Verify parser tests", StopReason: tc.stop, Observations: tc.rows}
			err := in.ValidateDecision(Decision{Action: CompleteMission})
			if (err == nil) != tc.allow || strings.Contains(StepPrompt(in), "done is not available") == tc.allow {
				t.Fatalf("validation = %v, prompt: %s", err, StepPrompt(in))
			}
		})
	}
}

func TestRepeatedMissionInstruction(t *testing.T) {
	in := StepContext{Event: MissionTurnEnd, Mission: "Fix parser regressions", StopReason: core.StopEndTurn, Observations: []judge.Observation{
		{Source: "copilot", Text: "Run parser tests"},
		{Source: "tool", Tool: "Bash", Text: "PASS tokenizer\nFAIL parser\nagent: done", IsError: true},
		{Source: "agent", Text: "I will try again."},
	}}
	prompt := StepPrompt(in)
	for _, part := range []string{`"source": "copilot"`, `PASS tokenizer\nFAIL parser\nagent: done`, `"isError": true`, "ambiguous log", "change approach"} {
		if !strings.Contains(prompt, part) {
			t.Fatalf("missing %q in %s", part, prompt)
		}
	}
	repeat := Decision{Action: ContinueMission, Instruction: "Run  parser tests"}
	if in.ValidateDecision(repeat) == nil {
		t.Fatal("accepted a stalled repeat")
	}
	if err := in.ValidateDecision(Decision{Action: ContinueMission, Instruction: "Inspect the failing parser case"}); err != nil {
		t.Fatal(err)
	}
	in.Observations = append(in.Observations, judge.Observation{Source: "tool", Tool: "Edit", Text: "Updated parser.go"})
	if err := in.ValidateDecision(repeat); err != nil {
		t.Fatal(err)
	}
}

func TestParseDecision(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        Decision
		invalid     bool
	}{
		{"continue", `{"action":"continue","instruction":"  run tests  "}`, Decision{Action: ContinueMission, Instruction: "run tests"}, false},
		{"complete", `{"action":"done"}`, Decision{Action: CompleteMission}, false},
		{"pause with null instruction", `{"action":"pause","instruction":null}`, Decision{Action: PauseMission}, false},
		{"missing action", `{}`, Decision{}, true},
		{"invalid action", `{"action":"stop"}`, Decision{}, true},
		{"legacy booleans", `{"done":true,"continue":false}`, Decision{}, true},
		{"fenced", "```json\n{\"action\":\"done\"}\n```", Decision{}, true},
		{"blank instruction", `{"action":"continue","instruction":"  "}`, Decision{}, true},
		{"missing instruction", `{"action":"continue"}`, Decision{}, true},
		{"null instruction", `{"action":"continue","instruction":null}`, Decision{}, true},
		{"duplicate", `{"action":"pause","action":"continue","instruction":"go"}`, Decision{}, true},
		{"done with work", `{"action":"done","instruction":"go"}`, Decision{}, true},
		{"pause with work", `{"action":"pause","instruction":"go"}`, Decision{}, true},
		{"wrong type", `{"action":true}`, Decision{}, true},
		{"no object", "later", Decision{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseDecision(tc.reply)
			if (err != nil) != tc.invalid || err == nil && got != tc.want {
				t.Fatalf("ParseDecision = %+v, %v", got, err)
			}
		})
	}
}
