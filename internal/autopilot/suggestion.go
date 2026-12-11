package autopilot

// SuggestionPrompt predicts the user's next input.
func SuggestionPrompt() string {
	return `<system-reminder>Suggestion mode: predict what the user will type next in this session. You are a separate, one-off note: the main work is not interrupted, and you cannot use tools.
Predict what THEY would type, not what you think they should do: would they think "I was just about to type that"? Be specific: "run the tests" beats "continue".
Never suggest evaluations ("looks good"), questions, your own voice ("Let me…"), new ideas they didn't ask about, or more than one sentence.
Reply with nothing if the next step isn't obvious, or right after an error or a misunderstanding: let them assess it.
Reply with ONLY the suggestion, 2-12 words in the user's language and style: no quotes, no explanation.
</system-reminder>`
}
