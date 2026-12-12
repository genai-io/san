package autopilot

import (
	"testing"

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
