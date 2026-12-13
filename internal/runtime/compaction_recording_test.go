package runtime

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

type compactRecordingProvider struct{ driver *aitest.Driver }

func (p compactRecordingProvider) Name() string { return "compact-test" }
func (p compactRecordingProvider) Client(string, map[string]string) (*ai.Client, error) {
	return ai.NewClientWithDriver(p.driver, ai.Model{ID: "model", ContextWindow: 1000, MaxOutput: 64}), nil
}
func (p compactRecordingProvider) ListModels(context.Context) ([]llm.ModelInfo, error) {
	return []llm.ModelInfo{{ID: "model", ContextWindow: 1000, MaxOutput: 64}}, nil
}

type thresholdRecordingProvider struct{ driver *aitest.Driver }

func (p thresholdRecordingProvider) Name() string { return "compaction-threshold-test" }
func (p thresholdRecordingProvider) Client(string, map[string]string) (*ai.Client, error) {
	return ai.NewClientWithDriver(p.driver, ai.Model{ID: "threshold-fixture"}), nil
}
func (p thresholdRecordingProvider) ListModels(context.Context) ([]llm.ModelInfo, error) {
	return []llm.ModelInfo{{ID: "threshold-fixture", ContextWindow: 20_000, MaxOutput: 2_000}}, nil
}

func TestCompactionPreflightThresholdBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy core.CompactionPolicy
		limit  int
	}{
		{"percent first", core.CompactionPolicy{Percent: 50, TokensK: 12}, 10_000},
		{"tokens first", core.CompactionPolicy{Percent: 90, TokensK: 12}, 12_000},
		{"reply reservation first", core.CompactionPolicy{Percent: 95, TokensK: 19}, 18_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, boundary := range []struct {
				name    string
				delta   int
				compact bool
			}{{"below", -1, false}, {"at", 0, true}, {"above", 1, true}} {
				t.Run(boundary.name, func(t *testing.T) {
					t.Setenv("HOME", t.TempDir())
					first, next := core.UserMessage("start", nil), core.UserMessage("continue", nil)
					nextEstimate := (&ai.Request{Messages: []core.Message{next}}).EstimateTokens()
					// Use reported usage, including cached tokens and the previous reply,
					// to put the next measured request exactly at the desired boundary.
					const cached, output = 100, 3
					usage := ai.Usage{Input: tc.limit + boundary.delta - nextEstimate - cached - output, CacheRead: cached, Output: output}
					turns := []aitest.Turn{aitest.Replies(ai.Response{Content: ai.TextContent("ready"), Usage: usage})}
					if boundary.compact {
						turns = append(turns, aitest.Says("handoff"))
					}
					driver := aitest.New(append(turns, aitest.Says("continued"))...)
					compactions := 0
					ag, gate, err := buildAgent(BuildParams{
						Provider: thresholdRecordingProvider{driver}, ModelID: "threshold-fixture", MaxTokens: 2_000,
						CWD: t.TempDir(), CompactionPolicy: func() core.CompactionPolicy { return tc.policy },
						OnEvent: func(event core.Event) {
							if compact, ok := event.(core.Compacted); ok {
								compactions++
								if compact.Trigger != "auto" || !strings.Contains(compact.Summary, "handoff") {
									t.Errorf("unexpected compaction: %+v", compact)
								}
							}
						},
					}, withoutOutbox())
					if err != nil {
						t.Fatal(err)
					}
					defer gate.Close()
					ag.Append(first)
					if _, err := ag.ThinkAct(t.Context()); err != nil {
						t.Fatal(err)
					}
					ag.Append(next)
					result, err := ag.ThinkAct(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					want := 0
					if boundary.compact {
						want = 1
					}
					if compactions != want || driver.Calls() != 2+want || result.Content != "continued" {
						t.Fatalf("compactions=%d, calls=%d, response=%q; want %d compactions, %d calls and continued response", compactions, driver.Calls(), result.Content, want, 2+want)
					}
				})
			}
		})
	}
}

func TestBuiltAgentRecordsAutomaticCompaction(t *testing.T) {
	for _, mode := range []string{"accepted", "overflow", "closed", "empty", "provider-error"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			store, err := session.OpenStore(t.Context(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			owner, err := store.Create(t.Context(), session.CreateOptions{ID: "auto-compact"})
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			messages := []core.Message{core.UserMessage("first", nil), core.UserMessage("second", nil), core.UserMessage(strings.Repeat("work ", 2000), nil)}
			for i := range messages {
				messages[i].ID = core.NewMessageID()
			}
			if err := owner.Append(t.Context(), session.Event{Payload: session.MessageAppendPayload{Messages: messages}}); err != nil {
				t.Fatal(err)
			}
			const selected = "Use concise bullet points."
			var policy core.CompactionPolicy
			first := func(ctx context.Context, r *ai.Request) iter.Seq2[ai.Delta, error] {
				if r.System != selected {
					t.Errorf("automatic compaction prompt = %q, want %q", r.System, selected)
				}
				text := "condensed"
				if mode == "empty" {
					text = " "
				}
				var callErr error
				if mode == "provider-error" {
					callErr = errors.New("provider failed")
				}
				if mode == "closed" {
					if err := owner.Close(); err != nil {
						t.Error(err)
					}
				}
				return aitest.Replies(ai.Response{Content: ai.TextContent(text), Usage: ai.Usage{Input: 17, Output: 4}, Err: callErr})(ctx, r)
			}
			const roster = "current group roster"
			follow := func(ctx context.Context, req *ai.Request) iter.Seq2[ai.Delta, error] {
				if mode == "accepted" && (len(req.Messages) != 1 || strings.Count(req.Messages[0].Text(), roster) != 1) {
					t.Error("first request after compact must carry the current context once")
				}
				return aitest.Says("done")(ctx, req)
			}
			steps := []aitest.Turn{first, follow}
			if mode == "overflow" {
				steps = append([]aitest.Turn{aitest.Fails(&ai.Error{Kind: ai.KindContextExceeded, Status: 400, Message: "prompt is too long"})}, steps...)
			}
			driver := aitest.New(steps...)
			boundaries := 0
			ag, gate, err := buildAgent(BuildParams{Provider: compactRecordingProvider{driver}, ModelID: "model", MaxTokens: 64,
				GroupRoster:      func() string { return roster },
				CompactionPolicy: func() core.CompactionPolicy { return policy },
				PermissionRules: func(string, map[string]any) PermDecisionResult {
					return PermDecisionResult{Decision: perm.Reject, By: session.ByConfig}
				},
				CWD: t.TempDir(), Recording: owner, OnEvent: func(event core.Event) {
					if info, ok := event.(core.Compacted); ok {
						boundaries++
						p := owner.Snapshot()
						active := p.ActiveMessages()
						if len(active) != 1 || active[0].ID != info.SummaryMessageID || len(active[0].Content) != 3 ||
							active[0].Content[0].Text != core.FormatCompactSummary(info.Summary) ||
							!strings.Contains(active[0].Content[1].Text, `source="environment"`) ||
							!strings.Contains(active[0].Content[2].Text, roster) {
							t.Error("published compaction before committing the exact summary and its separate reminder")
						}
					}
				}}, withoutOutbox())
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Close()
			policy = core.CompactionPolicy{DisableAuto: mode == "overflow", Prompt: "Bullets", Prompts: map[string]string{"Bullets": selected}}
			ag.SetMessages(messages)
			_, err = ag.ThinkAct(t.Context())
			if mode == "closed" {
				if !errors.Is(err, session.ErrClosed) || driver.Calls() != 1 || len(ag.Messages()) != len(messages) {
					t.Fatalf("failed persistence crossed compaction: err=%v calls=%d", err, driver.Calls())
				}
				return
			}
			if err != nil || driver.Calls() != len(steps) {
				t.Fatalf("err=%v model calls=%d", err, driver.Calls())
			}
			want := 0
			if mode == "accepted" || mode == "overflow" {
				want = 1
			}
			if boundaries != want {
				t.Fatalf("boundaries=%d want=%d", boundaries, want)
			}
			p := owner.Snapshot()
			events := p.Events()
			compactions := 0
			for _, event := range events {
				finish, ok := event.Payload.(*session.InferenceFinishPayload)
				if !ok || event.Source == nil {
					continue
				}
				start, ok := events[event.Source.Seq-1].Payload.(*session.InferenceStartPayload)
				if !ok || start.Purpose != session.PurposeCompaction {
					continue
				}
				compactions++
				if finish.Usage == nil || finish.Usage.Input != 17 || finish.Usage.Output != 4 {
					t.Fatal("compaction lost usage")
				}
			}
			if compactions != 1 {
				t.Fatalf("compaction attempts = %d, want 1", compactions)
			}
			if len(p.Unfinished().Inferences) != 0 {
				t.Fatal("compaction attempt left unfinished")
			}
		})
	}
}

func TestAutoCompactionKeepsRecentTurnsAndDisablesCacheWrites(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := session.OpenStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner, err := store.Create(t.Context(), session.CreateOptions{ID: "keep-recent"})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	// Append older messages in one event, then a recent user turn in its own
	// event so the cut point aligns with a recorded event sequence.
	older := []core.Message{
		core.UserMessage(strings.Repeat("older work ", 600), nil),
		core.UserMessage("older follow-up 1", nil),
		core.UserMessage("older follow-up 2", nil),
	}
	recent := []core.Message{
		core.UserMessage("latest user question", nil),
	}
	for i := range older {
		older[i].ID = core.NewMessageID()
	}
	for i := range recent {
		recent[i].ID = core.NewMessageID()
	}
	if err := owner.Append(t.Context(), session.Event{Payload: session.MessageAppendPayload{Messages: older}}); err != nil {
		t.Fatal(err)
	}
	if err := owner.Append(t.Context(), session.Event{Payload: session.MessageAppendPayload{Messages: recent}}); err != nil {
		t.Fatal(err)
	}

	var compactCache ai.CacheRetention
	var compactPrompt string
	var nextMessages []ai.Message
	driver := aitest.New(
		func(ctx context.Context, r *ai.Request) iter.Seq2[ai.Delta, error] {
			compactCache = r.CacheRetention
			compactPrompt = r.Messages[0].Text()
			return aitest.Replies(ai.Response{Content: ai.TextContent("condensed older turns")})(ctx, r)
		},
		func(ctx context.Context, r *ai.Request) iter.Seq2[ai.Delta, error] {
			nextMessages = r.Messages
			return aitest.Says("continued")(ctx, r)
		},
	)
	ag, gate, err := buildAgent(BuildParams{
		Provider: compactRecordingProvider{driver}, ModelID: "model", MaxTokens: 64,
		CompactionPolicy: func() core.CompactionPolicy { return core.CompactionPolicy{TokensK: 1} },
		PermissionRules: func(string, map[string]any) PermDecisionResult {
			return PermDecisionResult{Decision: perm.Reject, By: session.ByConfig}
		},
		CWD: t.TempDir(), Recording: owner,
	}, withoutOutbox())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()

	ag.SetMessages(append(older, recent...))
	if _, err := ag.ThinkAct(t.Context()); err != nil {
		t.Fatal(err)
	}

	if compactCache != ai.CacheNone {
		t.Fatalf("compaction CacheRetention = %q, want %q", compactCache, ai.CacheNone)
	}
	if strings.Contains(compactPrompt, "latest user question") {
		t.Fatalf("compaction prompt should exclude kept recent turn: %q", compactPrompt)
	}
	if len(nextMessages) != 2 || !strings.Contains(nextMessages[0].Text(), "condensed older turns") ||
		nextMessages[1].Text() != "latest user question" {
		t.Fatalf("post-compaction request lost kept turns: %+v", nextMessages)
	}
	// Reloaded session projection must match the live conversation: summary + kept turn + new reply.
	snap := owner.Snapshot()
	active := snap.ActiveMessages()
	if len(active) < 2 || !strings.Contains(active[0].Text(), "condensed older turns") ||
		active[1].Text() != "latest user question" {
		t.Fatalf("session projection active messages diverged from live kept turns: %+v", active)
	}
}
