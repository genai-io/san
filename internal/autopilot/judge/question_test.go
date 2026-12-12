package judge

import (
	"reflect"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool"
)

func TestAnswerAgentQuestionValidatesAllSelections(t *testing.T) {
	prompt := &tool.QuestionRequest{Questions: []tool.Question{
		{Question: "Include tests?", Options: []tool.QuestionOption{{Label: "Yes"}, {Label: "No"}}},
		{Question: "What to include?", MultiSelect: true, Options: []tool.QuestionOption{{Label: "Yes"}, {Label: "Docs"}}},
	}}
	const first = `{"questionId":"q1","optionIds":["q1-o2"]}`
	const second = `{"questionId":"q2","optionIds":["q2-o1","q2-o2"]}`
	answer := func(selections string) string { return `{"action":"answer","answers":[` + selections + `]}` }
	for _, tc := range []struct {
		name, reply string
		want        map[int][]string
		invalid     bool
	}{
		{"multi and single selection", answer(second + "," + first), map[int][]string{0: {"No"}, 1: {"Yes", "Docs"}}, false},
		{"defer", `{"action":"defer","answers":[]}`, nil, false},
		{"labels aren't IDs", answer(`{"questionId":"q1","optionIds":["No"]},` + second), nil, true},
		{"cross-question option", answer(`{"questionId":"q1","optionIds":["q2-o1"]},` + second), nil, true},
		{"partial answer", answer(first), nil, true},
		{"repeated question", answer(first + "," + first), nil, true},
		{"extra answer", answer(first + "," + second + "," + second), nil, true},
		{"multi-select repeated option", answer(first + `,{"questionId":"q2","optionIds":["q2-o1","q2-o1"]}`), nil, true},
		{"single-select extra option", answer(`{"questionId":"q1","optionIds":["q1-o1","q1-o2"]},` + second), nil, true},
		{"unknown extra choice", answer(first + `,{"questionId":"q2","optionIds":["q2-o1","q2-o3"]}`), nil, true},
		{"duplicate reply key", answer(`{"questionId":"q1","questionId":"q1","optionIds":["q1-o1"]},` + second), nil, true},
		{"defer with selections", `{"action":"defer","answers":[` + first + `]}`, nil, true},
		{"null answers", `{"action":"defer","answers":null}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &stubProvider{content: tc.reply}
			got, err := New(provider, "model").AnswerAgentQuestion(t.Context(), prompt, Intent{UserRequest: "update the docs"}, []Observation{{Source: "agent", Text: "earlier evidence"}}, nil)
			if (err != nil) != tc.invalid || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("AnswerAgentQuestion = %v, %v; want %v, error=%t", got, err, tc.want, tc.invalid)
			}
			sent := provider.driver.Last().Messages[0].Text()
			if !strings.Contains(sent, `"id": "q1-o2"`) || !strings.Contains(sent, `"id": "q2-o2"`) {
				t.Fatalf("the offered options are missing IDs: %s", sent)
			}
		})
	}
}
