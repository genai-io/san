package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/filecache"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func compactMessages() []core.Message {
	msgs := make([]core.Message, core.MinMessagesToCompact)
	for i := range msgs {
		msgs[i] = core.UserMessage("keep this request", nil)
	}
	return msgs
}

func TestCompactRequestHookAndSummary(t *testing.T) {
	driver := aitest.New(aitest.Says("  concise summary  "))
	engine := hook.NewEngine(setting.NewData(), "session", t.TempDir(), "")
	calls := 0
	engine.AddSessionFunctionHook(hook.PreCompact, "", hook.FunctionHook{Callback: func(ctx context.Context, input hook.HookInput) (hook.HookOutput, error) {
		calls++
		if input.Trigger != "manual" || input.CustomInstructions != "focus" {
			t.Fatalf("hook input: %+v", input)
		}
		if driver.Calls() != 0 {
			t.Fatal("summary ran before hook")
		}
		return hook.HookOutput{HookSpecificOutput: &hook.HookSpecificOutput{AdditionalContext: "hook guidance"}}, nil
	}})
	got := (CompactRequest{Ctx: t.Context(), Client: llm.NewClient(headlessProvider{driver}, "fake", 0), Messages: compactMessages(), SummaryFocus: "focus", PromptText: "Keep decisions intact.", PreCompact: engine.Prepare(hook.PreCompact, hook.HookInput{Trigger: "manual", CustomInstructions: "focus"}), Trigger: "manual"}).Run()
	if got.Err != nil || !strings.HasPrefix(got.Summary, "concise summary") || got.OriginalCount != core.MinMessagesToCompact || got.Trigger != "manual" || calls != 1 {
		t.Fatalf("result: %+v, hooks=%d", got, calls)
	}
	request := driver.Last()
	if request.System != "Keep decisions intact." {
		t.Fatalf("unexpected compaction system prompt: %q", request.System)
	}
	if len(request.Messages) != 1 || !strings.Contains(request.Messages[0].Text(), "Focus the summary on: focus\nhook guidance") || !strings.Contains(request.Messages[0].Text(), "keep this request") {
		t.Fatalf("request: %+v", request)
	}
}

func TestCompactRequestHookFailureIsAdvisory(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "block", true: "error"}[fail], func(t *testing.T) {
			driver := aitest.New(aitest.Says("summary"))
			engine := hook.NewEngine(setting.NewData(), "session", t.TempDir(), "")
			engine.AddSessionFunctionHook(hook.PreCompact, "", hook.FunctionHook{Callback: func(context.Context, hook.HookInput) (hook.HookOutput, error) {
				if fail {
					return hook.HookOutput{}, errors.New("hook failed")
				}
				allow := false
				return hook.HookOutput{Continue: &allow, StopReason: "advisory"}, nil
			}})
			result := (CompactRequest{Ctx: t.Context(), Client: llm.NewClient(headlessProvider{driver}, "fake", 0), Messages: compactMessages(), PreCompact: engine.Prepare(hook.PreCompact, hook.HookInput{Trigger: "manual"}), Trigger: "manual"}).Run()
			if result.Err != nil || driver.Calls() != 1 {
				t.Fatalf("result=%+v, calls=%d", result, driver.Calls())
			}
		})
	}
}

func TestCompactRequestCapturesHookAndStopsOnRecordingFailure(t *testing.T) {
	driver := aitest.New(aitest.Says("must not dispatch"))
	engine := hook.NewEngine(setting.NewData(), "original", t.TempDir(), "")
	defer engine.Shutdown()
	engine.AddSessionFunctionHook(hook.PreCompact, "", hook.FunctionHook{Callback: func(_ context.Context, input hook.HookInput) (hook.HookOutput, error) {
		if input.SessionID != "original" {
			t.Error("queued hook retargeted replacement session")
		}
		return hook.HookOutput{}, nil
	}})
	boom := errors.New("hook recording failed")
	original, replacement := 0, 0
	engine.SetCompletionRecorder(func(context.Context, hook.HookFiredAudit) error { original++; return boom })
	req := CompactRequest{Ctx: t.Context(), Client: llm.NewClient(headlessProvider{driver}, "fake", 0), Messages: compactMessages(), PreCompact: engine.Prepare(hook.PreCompact, hook.HookInput{Trigger: "manual"})}
	engine.SetSession("replacement", "")
	engine.SetCompletionRecorder(func(context.Context, hook.HookFiredAudit) error { replacement++; return nil })
	result := req.Run()
	if !errors.Is(result.Err, boom) || driver.Calls() != 0 || original != 1 || replacement != 0 {
		t.Fatalf("result=%+v model calls=%d original=%d replacement=%d", result, driver.Calls(), original, replacement)
	}
}

func TestCompactRequestFailures(t *testing.T) {
	for _, mode := range []string{"short", "empty", "truncated", "toolcall", "provider", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			boom := errors.New("summary unavailable")
			response := ai.Response{Content: ai.TextContent("  "), StopReason: ai.StopEndTurn}
			switch mode {
			case "provider":
				response.Err = boom
			case "truncated":
				response = ai.Response{Content: ai.TextContent("half written briefing"), StopReason: ai.StopMaxTokens}
			case "toolcall":
				response = ai.Response{Content: []ai.Block{ai.TextBlock("let me read"), ai.ToolCallBlock(ai.ToolCall{ID: "1", Name: "Read", Input: `{}`})}, StopReason: ai.StopToolUse}
			}
			driver := aitest.New(aitest.Replies(response))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			msgs := compactMessages()
			if mode == "short" {
				msgs = nil
			}
			if mode == "cancelled" {
				cancel()
			}
			result := (CompactRequest{Ctx: ctx, Client: llm.NewClient(headlessProvider{driver}, "fake", 0), Messages: msgs}).Run()
			if result.Err == nil || result.Summary != "" {
				t.Fatalf("result: %+v", result)
			}
			switch mode {
			case "short":
				if !errors.Is(result.Err, ErrNothingToCompact) || driver.Calls() != 0 {
					t.Fatalf("short: %+v, calls=%d", result, driver.Calls())
				}
			case "provider":
				if !errors.Is(result.Err, boom) {
					t.Fatal(result.Err)
				}
			case "cancelled":
				if !errors.Is(result.Err, context.Canceled) {
					t.Fatal(result.Err)
				}
			}
		})
	}
}

type compactHooks struct {
	hook.Handler
	scheduled func(hook.EventType, hook.HookInput)
}

func (h compactHooks) ExecuteAsync(event hook.EventType, input hook.HookInput) {
	h.scheduled(event, input)
}

func TestPostCompactReseedsContext(t *testing.T) {
	for _, trigger := range []string{"manual", "auto", ""} {
		t.Run(trigger, func(t *testing.T) {
			r := reminder.NewQueue()
			memory := "old memory"
			r.Register("memory", func() string { return memory })
			r.PrepareInput(core.UserMessage("first", nil))
			r.Enqueue("obsolete notice")
			files := filecache.New()
			path := filepath.Join(t.TempDir(), "recent.go")
			if err := os.WriteFile(path, []byte("recent contents"), 0o600); err != nil {
				t.Fatal(err)
			}
			files.Touch(path)
			var order []string
			hooks := compactHooks{scheduled: func(event hook.EventType, input hook.HookInput) {
				if event != hook.PostCompact || input.Trigger == "" {
					t.Fatalf("hook: %s %+v", event, input)
				}
				order = append(order, "hook")
			}}
			count := PostCompact(core.Compacted{Trigger: trigger}, hooks, r, files, func() {
				order = append(order, "memory")
				if !r.Prepared() {
					t.Fatal("reset before memory refresh")
				}
				memory = "fresh memory"
			})
			if !reflect.DeepEqual(order, []string{"hook", "memory"}) || r.Prepared() {
				t.Fatalf("order=%v, prepared=%v", order, r.Prepared())
			}
			next := r.PrepareInput(core.UserMessage("next", nil)).Text()
			if !strings.Contains(next, "fresh memory") || strings.Contains(next, "obsolete notice") {
				t.Fatalf("next: %s", next)
			}
			if (count == 1) != (trigger == "manual") || strings.Contains(next, "recent contents") != (trigger == "manual") {
				t.Fatalf("restored=%d, next=%s", count, next)
			}
			if again := r.PrepareInput(core.UserMessage("again", nil)).Text(); again != "again" {
				t.Fatalf("repeated: %s", again)
			}
		})
	}
}

func TestRecordManualCompactionReplayAndFailure(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved", true: "closed"}[closed], func(t *testing.T) {
			fixture := mainSessionFixture(t)
			store, opened := fixture.Store, fixture.Session
			messages := compactMessages()
			for i := range messages {
				messages[i].ID = core.NewMessageID()
			}
			if err := opened.Append(t.Context(), session.Event{Payload: session.MessageAppendPayload{Messages: messages}}); err != nil {
				t.Fatal(err)
			}
			driver := aitest.New(aitest.Says("summary"))
			completion := opened.Completion(session.PurposeCompaction)
			result := (CompactRequest{Ctx: t.Context(), Client: llm.NewClient(headlessProvider{driver}, "fake", 0), Messages: messages, Completion: completion}).Run()
			if result.Err != nil {
				t.Fatal(result.Err)
			}
			if closed {
				if err := opened.Close(); err != nil {
					t.Fatal(err)
				}
			}
			summary, info, err := RecordManualCompaction(opened, result)
			if closed {
				if !errors.Is(err, session.ErrClosed) {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil || summary.ID == "" || info.SummaryMessageID != summary.ID || info.Trigger != "manual" {
				t.Fatalf("info=%+v err=%v", info, err)
			}
			if err := opened.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.Open(t.Context(), opened.ID())
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			history := reopened.Snapshot()
			active := history.Messages()
			if len(active) != 1 || active[0].ID != summary.ID || active[0].Text() != core.FormatCompactSummary(result.Summary) {
				t.Fatalf("active=%+v", active)
			}
			if len(history.AllMessages()) != len(messages)+1 {
				t.Fatal("compaction discarded full history")
			}
		})
	}
}

func TestManualCompactionIncrementalAndPersistsTrackedFiles(t *testing.T) {
	fixture := mainSessionFixture(t)
	opened := fixture.Session

	// Round 1: initial conversation reads a.go and edits b.go.
	msgs1 := []core.Message{
		core.UserMessage("fix b.go", nil),
		core.AssistantMessage("checking", "", []core.ToolCall{
			{ID: "t1", Name: "Read", Input: `{"file_path":"a.go"}`},
			{ID: "t2", Name: "Edit", Input: `{"file_path":"b.go"}`},
		}),
		core.ToolResultMessage(core.ToolResult{ToolCallID: "t1", ToolName: "Read", Content: ai.TextContent("ok")}),
	}
	for i := range msgs1 {
		msgs1[i].ID = core.NewMessageID()
	}
	if err := opened.AcceptInput(t.Context(), msgs1[0], nil); err != nil {
		t.Fatal(err)
	}
	if err := opened.Append(t.Context(), session.Event{
		Source:  &session.EventRef{Seq: opened.Head()},
		Payload: session.MessageAppendPayload{Messages: msgs1[1:]},
	}); err != nil {
		t.Fatal(err)
	}

	driver := aitest.New(aitest.Says("summary 1"), aitest.Says("summary 2"))
	client := llm.NewClient(headlessProvider{driver}, "fake", 0)
	res1 := (CompactRequest{Ctx: t.Context(), Client: client, Messages: msgs1, Completion: opened.Completion(session.PurposeCompaction), Trigger: "manual"}).Run()
	if res1.Err != nil {
		t.Fatalf("round 1 failed: %v", res1.Err)
	}
	if driver.Last().System != system.CompactPrompt() {
		t.Fatalf("round 1 used wrong prompt: %q", driver.Last().System)
	}
	if !strings.Contains(res1.Summary, "<read-files>\na.go\n</read-files>") || !strings.Contains(res1.Summary, "<modified-files>\nb.go\n</modified-files>") {
		t.Fatalf("round 1 summary missing tracked file tags:\n%s", res1.Summary)
	}
	sumMsg1, _, err := RecordManualCompaction(opened, res1)
	if err != nil {
		t.Fatalf("record round 1: %v", err)
	}
	snap1 := opened.Snapshot()
	if prev := snap1.LastCompactionDetails(); prev == nil || !reflect.DeepEqual(prev.ReadFiles, []string{"a.go"}) || !reflect.DeepEqual(prev.ModifiedFiles, []string{"b.go"}) {
		t.Fatalf("round 1 LastCompactionDetails = %+v", prev)
	}

	// Round 2: incremental update edits a.go (moving it from read to modified) and reads c.go.
	msgs2 := []core.Message{
		sumMsg1,
		core.UserMessage("also edit a.go", nil),
		core.AssistantMessage("editing", "", []core.ToolCall{
			{ID: "t3", Name: "Edit", Input: `{"file_path":"a.go"}`},
			{ID: "t4", Name: "Read", Input: `{"file_path":"c.go"}`},
		}),
	}
	res2 := (CompactRequest{Ctx: t.Context(), Client: client, Messages: msgs2, Completion: opened.Completion(session.PurposeCompaction), Trigger: "manual"}).Run()
	if res2.Err != nil {
		t.Fatalf("round 2 failed: %v", res2.Err)
	}
	if driver.Last().System != system.CompactUpdatePrompt() {
		t.Fatalf("round 2 should use CompactUpdatePrompt, got %q", driver.Last().System)
	}
	if !strings.Contains(driver.Last().Messages[0].Text(), "<previous-summary>\nsummary 1\n</previous-summary>") {
		t.Fatalf("round 2 request missing clean <previous-summary>:\n%s", driver.Last().Messages[0].Text())
	}
	if _, _, err := RecordManualCompaction(opened, res2); err != nil {
		t.Fatalf("record round 2: %v", err)
	}
	snap2 := opened.Snapshot()
	if prev := snap2.LastCompactionDetails(); prev == nil || !reflect.DeepEqual(prev.ReadFiles, []string{"c.go"}) || !reflect.DeepEqual(prev.ModifiedFiles, []string{"a.go", "b.go"}) {
		t.Fatalf("round 2 LastCompactionDetails = %+v", prev)
	}
}

func TestManualCompactionActivePathPersistsDetailsAndInheritsLegacyDetails(t *testing.T) {
	fixture := mainSessionFixture(t)
	opened := fixture.Session

	// Seed a legacy compaction whose summary text has no <read-files> tag, only
	// persisted CompactDetails on the context.compact event.
	legacySummary := core.UserMessage(core.FormatCompactSummary("legacy briefing"), nil)
	legacySummary.ID = core.NewMessageID()
	seedComp := opened.Completion(session.PurposeCompaction)
	seedDriver := aitest.New(aitest.Says("seed"))
	seedClient := llm.NewClient(headlessProvider{seedDriver}, "fake", 0)
	if _, err := seedClient.CompleteUncached(t.Context(), "s", []core.Message{core.UserMessage("hi", nil)}, nil, 0, seedComp.Admission()); err != nil {
		t.Fatal(err)
	}
	if err := seedComp.Compaction("legacy briefing", session.CompactionOptions{
		Details: &session.CompactDetails{ReadFiles: []string{"legacy_read.go"}, ModifiedFiles: []string{"legacy_mod.go"}},
	}).Finish(t.Context(), legacySummary); err != nil {
		t.Fatal(err)
	}

	msgs := []core.Message{
		legacySummary,
		core.UserMessage("read new.go", nil),
		core.AssistantMessage("reading", "", []core.ToolCall{{ID: "t1", Name: "Read", Input: `{"file_path":"new.go"}`}}),
	}
	driver := aitest.New(aitest.Says("updated briefing"))
	client := llm.NewClient(headlessProvider{driver}, "fake", 0)
	res := (CompactRequest{
		Ctx:        t.Context(),
		Client:     client,
		Messages:   msgs,
		Completion: opened.Completion(session.PurposeCompaction),
		Trigger:    "manual",
	}).Run()
	if res.Err != nil {
		t.Fatalf("compact failed: %v", res.Err)
	}
	// Active-agent callers commit via res.Compaction() rather than RecordManualCompaction.
	sumMsg := core.UserMessage(core.FormatCompactSummary(res.Summary), nil)
	sumMsg.ID = core.NewMessageID()
	if err := res.Compaction().Finish(t.Context(), sumMsg); err != nil {
		t.Fatalf("res.Compaction().Finish: %v", err)
	}

	snap := opened.Snapshot()
	prev := snap.LastCompactionDetails()
	if prev == nil || !reflect.DeepEqual(prev.ReadFiles, []string{"legacy_read.go", "new.go"}) || !reflect.DeepEqual(prev.ModifiedFiles, []string{"legacy_mod.go"}) {
		t.Fatalf("LastCompactionDetails = %+v, want legacy + new tracked files", prev)
	}
	// Verify TokensBefore was persisted on the context.compact event as well.
	events := snap.Events()
	var lastCompact *session.ContextCompactPayload
	for _, ev := range events {
		if ev.Type == session.EventContextCompact {
			if p, ok := ev.Payload.(*session.ContextCompactPayload); ok {
				lastCompact = p
			}
		}
	}
	if lastCompact == nil || lastCompact.TokensBefore <= 0 {
		t.Fatalf("expected TokensBefore > 0 on context.compact, got %+v", lastCompact)
	}

	// PostCompact must tolerate a nil refreshMemory callback (used by tui host).
	PostCompact(core.Compacted{Trigger: "manual"}, nil, reminder.NewQueue(), nil, nil)
}

func TestBuildParamsRecallTargetOverride(t *testing.T) {
	mainProv := headlessProvider{aitest.New()}
	recallProv := headlessProvider{aitest.New()}
	params := BuildParams{
		Provider: mainProv,
		ModelID:  "main-model",
		RecallTarget: &llm.ResolvedModel{
			Provider:       recallProv,
			ModelID:        "recall-model",
			ThinkingEffort: "low",
		},
	}
	rec := params.MemoryRecaller()
	if rec.Provider != recallProv || rec.Model != "recall-model" || rec.Effort != "low" {
		t.Fatalf("MemoryRecaller() = (%v, %q, %q), want recall override", rec.Provider, rec.Model, rec.Effort)
	}
}
