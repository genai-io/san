package core

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestBuildCompactionTextStripsSystemReminders(t *testing.T) {
	content := "Fix the login bug\n\n" +
		`<system-reminder source="memory-project">` + "\nproject memory\n</system-reminder>" +
		"\n\n<system-reminder>\none-time notice\n</system-reminder>"
	text := BuildCompactionText([]Message{UserMessage(content, nil)})

	if !strings.Contains(text, "User: Fix the login bug") {
		t.Fatalf("BuildCompactionText() = %q, want the real user prompt", text)
	}
	if strings.Contains(text, "system-reminder") || strings.Contains(text, "project memory") || strings.Contains(text, "one-time notice") {
		t.Fatalf("BuildCompactionText() = %q, should strip system-reminder blocks", text)
	}
}

func TestBuildCompactionTextDropsReminderOnlyMessage(t *testing.T) {
	content := "<system-reminder source=\"skills-directory\">\nuse the Skill tool\n</system-reminder>"
	text := BuildCompactionText([]Message{UserMessage(content, nil)})

	if strings.Contains(text, "User:") {
		t.Fatalf("BuildCompactionText() = %q, reminder-only message should not emit a User line", text)
	}
}

// A <system-reminder> the user typed/pasted mid-message must survive; only the
// trailing harness-appended run is stripped.
func TestBuildCompactionTextPreservesMidMessageReminderMention(t *testing.T) {
	content := "explain <system-reminder>X</system-reminder> please\n\n" +
		"<system-reminder source=\"skills-directory\">\nreal\n</system-reminder>"
	text := BuildCompactionText([]Message{UserMessage(content, nil)})

	if !strings.Contains(text, "explain <system-reminder>X</system-reminder> please") {
		t.Fatalf("BuildCompactionText() = %q, should preserve a mid-message reminder mention", text)
	}
	if strings.Contains(text, "\nreal\n") {
		t.Fatalf("BuildCompactionText() = %q, should still strip the trailing reminder", text)
	}
}

// A reminder body that itself contains the literal "</system-reminder>" must
// be removed in full, not truncated at the inner close tag.
func TestBuildCompactionTextStripsReminderWithEmbeddedCloseTag(t *testing.T) {
	content := "fix it\n\n<system-reminder source=\"memory-project\">\n" +
		"<memory scope=\"project\">\nnote: the </system-reminder> tag is special\n</memory>\n" +
		"</system-reminder>"
	text := BuildCompactionText([]Message{UserMessage(content, nil)})

	if strings.TrimSpace(text) != "<conversation>\nUser: fix it\n\n</conversation>" {
		t.Fatalf("BuildCompactionText() = %q, should drop the whole reminder despite embedded close tag", text)
	}
}

// What this conversion owes the SDK is everything the model left behind: the
// per-endpoint decision about which of it can go back moved to ai.Model, which
// drops or trims it on the way out. So what is checked here is that nothing is
// lost on the way in — the test that used to sit here, a table of protocols
// and their answers, now lives once in the SDK instead of once per application.
func TestAModelsOwnStateSurvivesTheConversion(t *testing.T) {
	chat := ChatMessage{
		Role: ChatAssistant, Content: "done",
		Thinking: "weighing it", ThinkingSignature: "sig-1",
		Reasoning: []ReasoningItem{{ID: "r1", EncryptedContent: "opaque"}},
		ToolCalls: []ToolCall{{ID: "c1", Name: "Read", Input: "{}"}},
	}

	msg, ok := chat.ToMessage()
	if !ok {
		t.Fatal("an assistant row converted to nothing")
	}
	out := []Message{msg}
	if len(out) != 1 {
		t.Fatalf("converted to %d messages, want 1", len(out))
	}

	// Replay order: reasoning first — Anthropic rejects a thinking block that
	// does not lead, and a Responses call whose reasoning item does not
	// precede it — then the answer, then the calls.
	var kinds []ai.BlockType
	for _, b := range out[0].Content {
		kinds = append(kinds, b.Type)
	}
	want := []ai.BlockType{ai.BlockThinking, ai.BlockReasoning, ai.BlockText, ai.BlockToolCall}
	if len(kinds) != len(want) {
		t.Fatalf("blocks = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("blocks = %v, want %v", kinds, want)
		}
	}

	// And the signature travels with the thinking it proves. Whether the
	// endpoint being asked can take it is ai.Model's to answer, not this.
	if got := out[0].Content[0].Signature; got != "sig-1" {
		t.Errorf("signature = %q, want it carried through", got)
	}
}

// The reasoning timer runs from the first thinking delta to the latest, so the
// duration is settled however the reasoning ends.
func TestAppendThinkingTimesFirstToLatestDelta(t *testing.T) {
	start := time.Unix(100, 0)
	var msg ChatMessage
	msg.AppendThinking("a", start)
	msg.AppendThinking("b", start.Add(1500*time.Millisecond))
	msg.AppendThinking("c", start.Add(3200*time.Millisecond))

	if msg.Thinking != "abc" {
		t.Fatalf("Thinking = %q, want %q", msg.Thinking, "abc")
	}
	if !msg.ThinkingStartedAt.Equal(start) {
		t.Fatalf("ThinkingStartedAt = %v, want the first delta's time %v", msg.ThinkingStartedAt, start)
	}
	if msg.ThinkingDuration != 3200*time.Millisecond {
		t.Fatalf("ThinkingDuration = %v, want 3.2s", msg.ThinkingDuration)
	}
}

func TestRepeatedImageTokenDoesNotResendOrHideAnotherImage(t *testing.T) {
	chat := ChatMessage{
		Role: ChatUser, DisplayContent: "[Image #1] [Image #1] [Image #2]",
		Content: "  ",
		Images: []Attachment{
			{Image: ai.Image{Data: "Zmlyc3Q="}},
			{Image: ai.Image{Data: "c2Vjb25k"}},
		},
	}
	msg, _ := chat.ToMessage()
	var data []string
	for _, block := range msg.Content {
		if block.Type == ai.BlockImage {
			data = append(data, block.Image.Data)
		}
	}
	if !slices.Equal(data, []string{"Zmlyc3Q=", "c2Vjb25k"}) {
		t.Fatalf("images = %v, want each attachment once", data)
	}
}

func TestChatUserContentKeepsImageOrderAndSourcePaths(t *testing.T) {
	chat := ChatMessage{
		Role: ChatUser, DisplayContent: "compare [Image #1] with the file",
		Content: "compare  with the file\n\n[Image #1: /tmp/pasted.png]\n[Image #2: /tmp/file.png]",
		Images: []Attachment{
			{Image: ai.Image{Data: "cGFzdGU="}},
			{Image: ai.Image{Data: "ZmlsZQ=="}},
		},
	}
	msg, _ := chat.ToMessage()
	if len(msg.Content) != 5 {
		t.Fatalf("blocks = %+v, want text, paste, text, paths, file", msg.Content)
	}
	want := []ai.BlockType{ai.BlockText, ai.BlockImage, ai.BlockText, ai.BlockText, ai.BlockImage}
	for i, block := range msg.Content {
		if block.Type != want[i] {
			t.Fatalf("block %d type = %s, want %s", i, block.Type, want[i])
		}
	}
	if msg.Content[1].Image.Data != "cGFzdGU=" || msg.Content[4].Image.Data != "ZmlsZQ==" || !strings.Contains(msg.Content[3].Text, "/tmp/file.png") {
		t.Fatalf("image data or persistent paths lost: %+v", msg.Content)
	}
}

func TestCompactionKeepsTwoImagesInTheirTextPositions(t *testing.T) {
	chat := ChatMessage{
		Role: ChatUser, DisplayContent: "Compare [Image #1] with [Image #2] briefly.",
		Content: "Compare  with  briefly.\n\n[Image #1: /tmp/first.png]\n[Image #2: /tmp/second.png]",
		Images: []Attachment{
			{Image: ai.Image{Data: "Zmlyc3Q="}},
			{Image: ai.Image{Data: "c2Vjb25k"}},
		},
	}
	msg, _ := chat.ToMessage()
	for _, text := range []string{BuildCompactionText([]Message{msg}), WithRecentRequests("summary", []Message{msg}, 0)} {
		if !strings.Contains(text, "Compare [Image #1] with [Image #2] briefly.") || !strings.Contains(text, "/tmp/second.png") {
			t.Fatalf("compaction lost image positions or paths: %q", text)
		}
		if strings.Contains(text, "Zmlyc3Q=") || strings.Contains(text, "c2Vjb25k") {
			t.Fatalf("compaction carried binary image content: %q", text)
		}
	}
}

func TestBuildCompactionTextPreservesImageOnlyUserTurn(t *testing.T) {
	msg := UserMessage("", []Attachment{{Image: ai.Image{MediaType: "image/png", Data: "aGVsbG8="}}})
	text := BuildCompactionText([]Message{msg})
	if !strings.Contains(text, "User: [Image #1]") {
		t.Fatalf("compaction text = %q, want an image marker", text)
	}
	if !strings.Contains(WithRecentRequests("summary", []Message{msg}, 0), "[Image #1]") {
		t.Fatal("recent requests lost an image-only user turn")
	}
}

func TestBuildCompactionTextStripsReminderAndKeepsImage(t *testing.T) {
	msg := UserMessage("inspect this\n<system-reminder>secret</system-reminder>", []Attachment{{Image: ai.Image{MediaType: "image/png"}}})
	text := BuildCompactionText([]Message{msg})
	if !strings.Contains(text, "User: inspect this [Image #1]") || strings.Contains(text, "secret") {
		t.Fatalf("compaction text = %q", text)
	}
}

func TestBuildCompactionTextKeepsToolArguments(t *testing.T) {
	text := BuildCompactionText([]Message{
		AssistantMessage("", "", []ToolCall{{ID: "1", Name: "Edit", Input: `{"file_path":"internal/core/compact.go"}`}}),
	})
	if !strings.Contains(text, `[Tool Call: Edit] {"file_path":"internal/core/compact.go"}`) {
		t.Fatalf("BuildCompactionText() = %q, want the call's arguments", text)
	}
}

func TestWithRecentRequestsKeepsNewestVerbatim(t *testing.T) {
	msgs := []Message{
		UserMessage(strings.Repeat("old ", 100), nil),
		UserMessage(FormatCompactSummary("an earlier summary"), nil),
		UserMessage("fix the login bug\n\n<system-reminder>\nmemory\n</system-reminder>", nil),
		ToolResultMessage(ToolResult{ToolCallID: "1", ToolName: "Read", Content: ai.TextContent("file body")}),
		UserMessage("and add a test", nil),
	}
	// A budget of 100 tokens leaves 40 bytes: room for the two newest only.
	got := WithRecentRequests("SUMMARY", msgs, 100)
	want := "SUMMARY\n\n## Recent User Messages (verbatim)\n\nfix the login bug\n\n---\n\nand add a test"
	if got != want {
		t.Fatalf("WithRecentRequests() =\n%q\nwant\n%q", got, want)
	}
}

func TestWithRecentRequestsCarriesAcrossCompactions(t *testing.T) {
	first := WithRecentRequests("S1", []Message{UserMessage("fix the login bug", nil)}, 0)
	msgs := []Message{
		// The restored file quotes the tag, which defeats stripSystemReminders.
		UserMessage(FormatCompactSummary(first)+"\n\n<system-reminder>\nmemory\n</system-reminder>"+
			"\n\n<system-reminder>\n<file>const open = \"<system-reminder\"</file>\n</system-reminder>", nil),
		UserMessage("and add a test", nil),
	}
	got := WithRecentRequests("S2", msgs, 0)
	want := "S2\n\n## Recent User Messages (verbatim)\n\nfix the login bug\n\n---\n\nand add a test"
	if got != want {
		t.Fatalf("WithRecentRequests() =\n%q\nwant\n%q", got, want)
	}
}

func TestPrepareCompactionTextIncrementalAndSplitTurn(t *testing.T) {
	// First compaction: no <previous-summary>, incremental == false.
	firstMsgs := []Message{
		UserMessage("refactor auth", nil),
		AssistantMessage("working", "", nil),
		UserMessage("now fix tests", nil),
	}
	text, inc := PrepareCompactionText(firstMsgs, CompactionTextOptions{Focus: "auth tests"})
	if inc {
		t.Fatal("first compaction must not be marked incremental")
	}
	if strings.Contains(text, "<previous-summary>") || !strings.Contains(text, "<conversation>") || !strings.Contains(text, "Focus the summary on: auth tests") {
		t.Fatalf("unexpected initial compaction text:\n%s", text)
	}

	// Subsequent compaction with split-turn: extracts clean <previous-summary>
	// (stripping tracked files and verbatim recent requests) and isolates the
	// trailing ongoing turn prefix into <current-turn-prefix>.
	prior := WithRecentRequests(
		WithTrackedFiles("## Current Task\nAuth refactor", []string{"auth.go"}, []string{"login.go"}),
		[]Message{UserMessage("refactor auth", nil)},
		0,
	)
	nextMsgs := []Message{
		UserMessage(FormatCompactSummary(prior), nil),
		UserMessage("step 2", nil),
		AssistantMessage("done step 2", "", nil),
		UserMessage("step 3 ongoing", nil),
		AssistantMessage("starting step 3", "", []ToolCall{{ID: "c1", Name: "Read", Input: `{"path":"a.go"}`}}),
	}
	text, inc = PrepareCompactionText(nextMsgs, CompactionTextOptions{SplitTurn: true})
	if !inc {
		t.Fatal("expected incremental == true when msgs[0] is a prior compaction summary")
	}
	if !strings.Contains(text, "<previous-summary>\n## Current Task\nAuth refactor\n</previous-summary>") {
		t.Fatalf("previous-summary was not cleanly extracted:\n%s", text)
	}
	if strings.Contains(text, "<read-files>") || strings.Contains(text, "## Recent User Messages") {
		t.Fatalf("deterministic tails should be stripped from <previous-summary>:\n%s", text)
	}
	if !strings.Contains(text, "<conversation>\nUser: step 2") {
		t.Fatalf("prior turns missing from <conversation>:\n%s", text)
	}
	if !strings.Contains(text, "<current-turn-prefix>\nUser: step 3 ongoing") || !strings.Contains(text, "do not infer or recreate later messages") {
		t.Fatalf("split-turn prefix missing or unmarked:\n%s", text)
	}
}

func TestValidateSummaryResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		resp ai.Response
	}{
		{"max_tokens", ai.Response{Content: ai.TextContent("partial summary"), StopReason: ai.StopMaxTokens}},
		{"tool_call", ai.Response{Content: []ai.Block{ai.TextBlock("checking"), ai.ToolCallBlock(ai.ToolCall{ID: "1", Name: "Read", Input: `{}`})}, StopReason: ai.StopToolUse}},
		{"tool_use_without_blocks", ai.Response{Content: ai.TextContent("checking"), StopReason: ai.StopToolUse}},
		{"refusal", ai.Response{Content: ai.TextContent("I cannot summarize this"), StopReason: ai.StopRefusal}},
		{"aborted", ai.Response{Content: ai.TextContent("cut short"), StopReason: ai.StopAborted}},
		{"error_stop", ai.Response{Content: ai.TextContent("broken"), StopReason: ai.StopError}},
		{"empty", ai.Response{Content: ai.TextContent("   "), StopReason: ai.StopEndTurn}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidateSummaryResponse(tc.resp, "compaction"); err == nil {
				t.Fatalf("expected %s response to be rejected", tc.name)
			}
		})
	}
	for _, reason := range []ai.StopReason{"", ai.StopEndTurn} {
		got, err := ValidateSummaryResponse(ai.Response{
			Content:    ai.TextContent("  clean summary  "),
			StopReason: reason,
		}, "compaction")
		if err != nil || got != "clean summary" {
			t.Fatalf("ValidateSummaryResponse(stop=%q) = (%q, %v), want (%q, nil)", reason, got, err, "clean summary")
		}
	}
}

func TestTrackedFilesForCompactionAccumulatesAndDeduplicates(t *testing.T) {
	prev := WithTrackedFiles("## Current Task\nx", []string{"read_old.go", "soon_edited.go"}, []string{"mod_old.go"})
	msgs := []Message{
		UserMessage(FormatCompactSummary(prev), nil),
		AssistantMessage("", "", []ToolCall{
			{ID: "1", Name: "Read", Input: `{"file_path":"read_new.go"}`},
			{ID: "2", Name: "Edit", Input: `{"file_path":"soon_edited.go"}`},
		}),
	}
	readFiles, modFiles := TrackedFilesForCompaction(msgs, []string{"from_details.go"}, nil)
	wantRead := []string{"from_details.go", "read_new.go", "read_old.go"}
	wantMod := []string{"mod_old.go", "soon_edited.go"}
	if strings.Join(readFiles, ",") != strings.Join(wantRead, ",") {
		t.Fatalf("readFiles = %v, want %v", readFiles, wantRead)
	}
	if strings.Join(modFiles, ",") != strings.Join(wantMod, ",") {
		t.Fatalf("modFiles = %v, want %v", modFiles, wantMod)
	}

	// WithTrackedFiles replaces any model-echoed trailing file blocks rather than duplicating them.
	echoed := "briefing\n\n<read-files>\nstale.go\n</read-files>"
	final := WithTrackedFiles(echoed, readFiles, modFiles)
	if strings.Count(final, "<read-files>") != 1 || strings.Contains(final, "stale.go") || !strings.Contains(final, "soon_edited.go") {
		t.Fatalf("WithTrackedFiles produced unexpected output:\n%s", final)
	}
}

func TestTrackedFilesPreservesInlineProseAndIgnoresVerbatimSuffixes(t *testing.T) {
	prose := "## Current Task\nFix `<read-files>` and `</read-files>` tag parsing in compact.go.\n\n## Progress\n### Done\n- [x] Added tests"
	// WithTrackedFiles must not eat inline prose between <read-files> and </read-files>.
	withFiles := WithTrackedFiles(prose, []string{"internal/core/compact.go"}, []string{"internal/core/message.go"})
	if !strings.Contains(withFiles, prose) {
		t.Fatalf("WithTrackedFiles corrupted inline prose:\n%s", withFiles)
	}

	// Add a verbatim user request that itself quotes a <read-files> block.
	userWithTag := "Why did this happen?\n<read-files>\nfake_from_user.go\n</read-files>"
	fullPrior := WithRecentRequests(withFiles, []Message{UserMessage(userWithTag, nil)}, 0)
	msgs := []Message{
		UserMessage(FormatCompactSummary(fullPrior), nil),
		UserMessage("next step", nil),
	}

	// PrepareCompactionText must preserve all prose (including inline tags) and
	// strip only the trailing deterministic file blocks and recent requests.
	text, inc := PrepareCompactionText(msgs, CompactionTextOptions{})
	if !inc {
		t.Fatal("expected incremental == true")
	}
	wantPrev := "<previous-summary>\n" + prose + "\n</previous-summary>"
	if !strings.Contains(text, wantPrev) {
		t.Fatalf("PrepareCompactionText corrupted <previous-summary>:\n%s\nwant substring:\n%s", text, wantPrev)
	}

	// TrackedFilesForCompaction must extract only the real trailing blocks,
	// ignoring both inline prose mentions and quoted tags in recent requests.
	readFiles, modFiles := TrackedFilesForCompaction(msgs, nil, nil)
	if strings.Join(readFiles, ",") != "internal/core/compact.go" {
		t.Fatalf("readFiles = %v, want [internal/core/compact.go]", readFiles)
	}
	if strings.Join(modFiles, ",") != "internal/core/message.go" {
		t.Fatalf("modFiles = %v, want [internal/core/message.go]", modFiles)
	}
}

func TestBuildCompactionTextKeepsHeadAndTailOfLongToolResult(t *testing.T) {
	head := "HEAD_MARKER " + strings.Repeat("日志", 500)
	tail := strings.Repeat("ok\n", 100) + "FAIL: TestLogin assertion failed at auth_test.go:42"
	msg := ToolResultMessage(ToolResult{
		ToolCallID: "1",
		ToolName:   "Bash",
		Content:    ai.TextContent(head + strings.Repeat("x", 3000) + tail),
	})
	out := BuildCompactionText([]Message{msg})
	if !strings.Contains(out, "HEAD_MARKER") {
		t.Fatalf("lost head of long tool result:\n%s", out)
	}
	if !strings.Contains(out, "FAIL: TestLogin assertion failed at auth_test.go:42") {
		t.Fatalf("lost trailing error from long tool result:\n%s", out)
	}
	if !strings.Contains(out, "...[truncated ") {
		t.Fatalf("expected truncation marker in long tool result:\n%s", out)
	}
}
