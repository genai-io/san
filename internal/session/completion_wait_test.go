package session

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestCompletionDiscardAndWait(t *testing.T) {
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "join-compaction"})
	unfinishedCount := func() int { p := s.Snapshot(); return len(p.Unfinished().Inferences) }
	c := s.Completion(PurposeCompaction)
	finish, err := c.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.DiscardAndWait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	if unfinishedCount() != 1 {
		t.Fatal("invented terminal event before provider returned")
	}
	if _, err := c.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{}); err == nil {
		t.Fatal("admitted retry during retirement")
	}
	done := make(chan error, 1)
	go func() { done <- c.DiscardAndWait(t.Context()) }()
	if err := finish(context.Background(), &ai.Response{Usage: ai.Usage{Input: 9}}, context.Canceled); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if unfinishedCount() != 0 {
		t.Fatal("joined before terminal write")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCompletionDiscardAndWaitUnstartedAndAccepted(t *testing.T) {
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "join-terminal"})
	eventCount := func() int { p := s.Snapshot(); return len(p.Events()) }
	unstarted := s.Completion(PurposeCompaction)
	if err := unstarted.DiscardAndWait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := unstarted.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{}); err == nil {
		t.Fatal("retired unstarted command admitted")
	}
	c := s.Completion(PurposeCompaction)
	finish, err := c.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(t.Context(), &ai.Response{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(t.Context(), Event{Payload: AnnotationAddPayload{Text: "accepted"}}); err != nil {
		t.Fatal(err)
	}
	before := eventCount()
	if err := c.DiscardAndWait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if eventCount() != before {
		t.Fatal("changed accepted terminal result")
	}
}

func TestSessionDiscardCompletions(t *testing.T) {
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "discard-all"})
	c1 := s.Completion(PurposeSuggest)
	c2 := s.Completion(PurposeMemoryUpdate)
	finish1, err := c1.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{})
	if err != nil {
		t.Fatal(err)
	}
	finish2, err := c2.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.DiscardCompletions(t.Context()) }()
	if err := finish1(context.Background(), nil, context.Canceled); err != nil {
		t.Fatal(err)
	}
	if err := finish2(context.Background(), nil, context.Canceled); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("DiscardCompletions: %v", err)
	}
	late := s.Completion(PurposeSuggest)
	if _, err := late.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("late admission after DiscardCompletions = %v, want ErrClosed", err)
	}
	if err := late.Close(); !errors.Is(err, ErrClosed) {
		t.Fatalf("late Close after failed admission = %v, want ErrClosed", err)
	}
	if remaining := s.inflight.count(); remaining != 0 {
		t.Fatalf("tracked completions remaining = %d, want 0", remaining)
	}
	p := s.Snapshot()
	if u := p.Unfinished(); len(u.Inferences) != 0 {
		t.Fatalf("expected all completions closed, got %+v", u)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCompletionUntrackedOnFinishError(t *testing.T) {
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "untrack-error"})
	c := s.Completion(PurposeSuggest)
	finish, err := c.Admission()(t.Context(), "test", ai.Model{ID: "model"}, &ai.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(context.Background(), &ai.Response{StopReason: ai.StopEndTurn}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(context.Background(), Event{}); err == nil {
		t.Fatal("expected Finish with nil payload to fail")
	}
	if remaining := s.inflight.count(); remaining != 0 {
		t.Fatalf("failed completion still tracked: %d", remaining)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUnfinishedOnResumeFiltersStaleAndBackgroundHelpers(t *testing.T) {
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "resume-filter"})
	ctx := t.Context()

	// Turn 1: interrupted tool call and unclosed turn inference.
	u1 := ai.UserMessage("turn 1")
	u1.ID = "u1"
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{u1}}}); err != nil {
		t.Fatal(err)
	}
	inf1, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeTurn, TurnID: "t1", Provider: "test", Model: ai.Model{ID: "m"}, Request: &ai.Request{Messages: []ai.Message{u1}}})
	if err != nil {
		t.Fatal(err)
	}
	ref1 := inf1.Ref()
	a1 := ai.Message{ID: "a1", Role: ai.RoleAssistant, Content: ai.Content{
		ai.ToolCallBlock(ai.ToolCall{ID: "old-unknown", Name: "Bash", Input: `{}`}),
		ai.ToolCallBlock(ai.ToolCall{ID: "old-never", Name: "Read", Input: `{}`}),
	}}
	if err := s.Append(ctx,
		Event{Source: &ref1, Payload: MessageAppendPayload{Messages: []ai.Message{a1}}},
		Event{Payload: PermissionDecidePayload{CallID: "old-unknown", Decision: "allow", By: ByPolicy}},
	); err != nil {
		t.Fatal(err)
	}
	// While Turn 1 is at the tail (even with an unconsumed queued user input), all three must surface.
	queued := ai.UserMessage("queued")
	queued.ID = "q1"
	if err := s.AcceptInput(ctx, queued, nil); err != nil {
		t.Fatal(err)
	}
	pTail := s.Snapshot()
	gotTail := pTail.UnfinishedOnResume()
	if !reflect.DeepEqual(gotTail.Inferences, []uint64{ref1.Seq}) ||
		!reflect.DeepEqual(gotTail.NeverRan, []string{"old-never"}) ||
		!reflect.DeepEqual(gotTail.Unknown, []string{"old-unknown"}) {
		t.Fatalf("tail UnfinishedOnResume = %+v, want inf=%d never=[old-never] unknown=[old-unknown]", gotTail, ref1.Seq)
	}

	// Turn 2 completes cleanly; then a background suggest call is stranded.
	u2 := ai.UserMessage("turn 2")
	u2.ID = "u2"
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{u2}}}); err != nil {
		t.Fatal(err)
	}
	inf2, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeTurn, TurnID: "t2", Provider: "test", Model: ai.Model{ID: "m"}, Request: &ai.Request{Messages: []ai.Message{u2}}})
	if err != nil {
		t.Fatal(err)
	}
	a2 := ai.Message{ID: "a2", Role: ai.RoleAssistant, Content: ai.TextContent("all done")}
	if err := inf2.Finish(ctx, &ai.Response{StopReason: ai.StopEndTurn}, nil, Event{Payload: MessageAppendPayload{Messages: []ai.Message{a2}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeSuggest, Provider: "test", Model: ai.Model{ID: "m"}, Request: &ai.Request{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeBtw, Provider: "test", Model: ai.Model{ID: "m"}, Request: &ai.Request{}}); err != nil {
		t.Fatal(err)
	}

	// Full audit Unfinished() still retains the historical items; UnfinishedOnResume() stays quiet.
	pDone := s.Snapshot()
	if audit := pDone.Unfinished(); len(audit.Inferences) != 3 || len(audit.Unknown) != 1 || len(audit.NeverRan) != 1 {
		t.Fatalf("audit Unfinished = %+v", audit)
	}
	if resume := pDone.UnfinishedOnResume(); len(resume.Inferences)+len(resume.NeverRan)+len(resume.Unknown) != 0 {
		t.Fatalf("UnfinishedOnResume after completed turn + background suggest = %+v, want empty", resume)
	}

	// A new interrupted foreground turn after Turn 2 must still be reported.
	inf3, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeTurn, TurnID: "t3", Provider: "test", Model: ai.Model{ID: "m"}, Request: &ai.Request{Messages: []ai.Message{u2}}})
	if err != nil {
		t.Fatal(err)
	}
	pInt := s.Snapshot()
	if resume := pInt.UnfinishedOnResume(); !reflect.DeepEqual(resume.Inferences, []uint64{inf3.Ref().Seq}) || len(resume.NeverRan) != 0 || len(resume.Unknown) != 0 {
		t.Fatalf("UnfinishedOnResume with new interrupted turn = %+v, want only seq %d", resume, inf3.Ref().Seq)
	}
}
