package session

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestInferenceRequestsAndFinish(t *testing.T) {
	ctx := context.Background()
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "inference"})
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("u", ai.RoleUser, "question")}}}); err != nil {
		t.Fatal(err)
	}
	p := s.Snapshot()
	r := conversationRequest(&p, nil)
	zero := 0.0
	r.Temperature = &zero
	r.ToolChoice = ai.ToolChoiceNamed("native")
	r.Effort = ai.EffortHigh
	r.CacheRetention = ai.CacheLong
	r.StopSequences = []string{"stop"}
	r.Schema = &ai.Schema{Name: "answer"}
	r.SamplingParams = map[string]any{"seed": json.Number("9007199254740993")}
	h, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeTurn, TurnID: "turn", Provider: "test", Model: ai.Model{ID: "model"}, Request: r})
	if err != nil {
		t.Fatal(err)
	}
	p = s.Snapshot()
	start := p.event(h.Ref().Seq).Payload.(*InferenceStartPayload)
	if start.Input.Conversation == nil {
		t.Fatal("expected conversation")
	}
	if err = s.Append(ctx, Event{Payload: InstructionsUpdatePayload{Set: map[string]InstructionSection{"new": {Content: "later"}}, Cause: "test"}}); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := s.InferenceRequest(ctx, h.Ref().Seq)
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(r, rebuilt) {
		t.Fatalf("request changed: %#v", rebuilt)
	}
	before := len(p.Events()) + 1
	if err = h.Finish(ctx, &ai.Response{}, nil, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("a", ai.RoleAssistant, "answer")}}}, Event{Payload: AnnotationAddPayload{}}); err == nil {
		t.Fatal("invalid result accepted")
	}
	p = s.Snapshot()
	if len(p.Events()) != before {
		t.Fatal("partial batch")
	}
	if err = h.Finish(ctx, &ai.Response{}, nil); err != nil {
		t.Fatal(err)
	}
	if err = h.Finish(ctx, &ai.Response{}, nil); err == nil {
		t.Fatal("duplicate finish")
	}
	p = s.Snapshot()
	if len(p.Messages()) != 1 {
		t.Fatal("invented output")
	}
	r.System = "adapted"
	h, err = s.StartInference(ctx, InferenceOptions{Purpose: PurposeSuggest, Provider: "test", Model: ai.Model{ID: "model"}, Request: r})
	if err != nil {
		t.Fatal(err)
	}
	p = s.Snapshot()
	if p.event(h.Ref().Seq).Payload.(*InferenceStartPayload).Input.Standalone == "" {
		t.Fatal("expected standalone")
	}
	rebuilt, err = s.InferenceRequest(ctx, h.Ref().Seq)
	if err != nil || rebuilt.System != r.System || !sameJSON(rebuilt.Messages, r.Messages) || !sameJSON(rebuilt.Tools, r.Tools) || !sameJSON(rebuilt.SamplingParams, r.SamplingParams) {
		t.Fatalf("standalone roundtrip: %v", err)
	}
	failure := errors.New(strings.Repeat("界", maxReason))
	if err = h.Finish(ctx, &ai.Response{StopReason: ai.StopReason("length")}, failure); err != nil {
		t.Fatal(err)
	}
	p = s.Snapshot()
	finish := p.data.Events[len(p.data.Events)-1].Payload.(*InferenceFinishPayload)
	if finish.Usage == nil || finish.StopReason != "length" || len(finish.Error.Message) > maxReason || !utf8.ValidString(finish.Error.Message) {
		t.Fatalf("lost failure facts: %+v", finish)
	}
}

func TestInferenceCompactionCapturedPrefix(t *testing.T) {
	ctx := context.Background()
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "compact-inference"})
	if err := s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("old", ai.RoleUser, "old")}}}); err != nil {
		t.Fatal(err)
	}
	p := s.Snapshot()
	extra := []ai.Message{eventText("extra", ai.RoleUser, "temporary")}
	r := conversationRequest(&p, extra)
	h, err := s.StartInference(ctx, InferenceOptions{Purpose: PurposeCompaction, Provider: "test", Model: ai.Model{ID: "model"}, Request: r, Append: extra})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, Event{Payload: MessageAppendPayload{Messages: []ai.Message{eventText("later", ai.RoleUser, "later")}}}); err != nil {
		t.Fatal(err)
	}
	compact := &ContextCompactPayload{Summary: eventText("summary", ai.RoleUser, "summary")}
	if err = h.Finish(ctx, &ai.Response{}, nil, Event{Payload: compact}); err != nil {
		t.Fatal(err)
	}
	if compact.Through != 0 {
		t.Fatal("mutated caller compaction")
	}
	p = s.Snapshot()
	active := p.Messages()
	if len(active) != 2 || active[1].ID != "later" {
		t.Fatalf("lost later append: %+v", active)
	}
	rebuilt, err := s.InferenceRequest(ctx, h.Ref().Seq)
	if err != nil || !sameJSON(rebuilt, r) {
		t.Fatalf("old prefix changed: %v", err)
	}
	for _, m := range p.Messages() {
		if m.ID == "extra" {
			t.Fatal("persisted temporary append")
		}
	}
}

func TestInferenceConcurrentStarts(t *testing.T) {
	s := createTyped(t, cleanStore(t), CreateOptions{ID: "concurrent-inference"})
	var wg sync.WaitGroup
	refs := make(chan uint64, 12)
	for range 12 {
		wg.Go(func() {
			h, err := s.StartInference(context.Background(), InferenceOptions{Purpose: PurposeSuggest, Provider: "test", Model: ai.Model{ID: "model"}, Request: &ai.Request{System: "standalone"}})
			if err != nil {
				t.Error(err)
				return
			}
			refs <- h.Ref().Seq
		})
	}
	wg.Wait()
	close(refs)
	seen := map[uint64]bool{}
	for seq := range refs {
		if seen[seq] {
			t.Fatal("reused reference")
		}
		seen[seq] = true
	}
	if len(seen) != 12 {
		t.Fatal(len(seen))
	}
}

func TestInferenceRouteMetadataPersistenceAndValidation(t *testing.T) {
	store := cleanStore(t)
	s := createTyped(t, store, CreateOptions{ID: "route-meta"})
	ctx := context.Background()

	// Valid RouteMeta persists on StartInference and replays cleanly.
	h, err := s.StartInference(ctx, InferenceOptions{
		Purpose:  PurposeTurn,
		TurnID:   "t1",
		Provider: "google",
		Model:    ai.Model{ID: "gemini-2.5-pro"},
		Request:  &ai.Request{System: "sys"},
		Route:    &RouteMeta{Name: "auto", Reason: "escalate:errors", Tier: 2},
	})
	if err != nil {
		t.Fatalf("StartInference(route): %v", err)
	}
	if err := h.Finish(ctx, &ai.Response{StopReason: ai.StopReason("end_turn")}, nil); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	// Completion.SetRoute attaches RouteMeta on utility fast completions.
	comp := s.Completion(PurposeFast)
	comp.SetRoute(&RouteMeta{Name: "auto", Reason: "fast-idle"})
	finish, err := comp.Admission()(ctx, "alibaba", ai.Model{ID: "qwen3-omni-flash"}, &ai.Request{System: "fast"})
	if err != nil {
		t.Fatalf("Completion admit: %v", err)
	}
	if err := finish(ctx, &ai.Response{Content: ai.TextContent("REPLY\nQuick answer."), StopReason: ai.StopReason("end_turn")}, nil); err != nil {
		t.Fatalf("Completion finish: %v", err)
	}
	if err := comp.Close(); err != nil {
		t.Fatalf("Completion close: %v", err)
	}

	p, err := store.Read(ctx, "route-meta")
	if err != nil {
		t.Fatalf("store.Read: %v", err)
	}
	var gotTurn, gotFast *RouteMeta
	for _, ev := range p.Events() {
		start, ok := ev.Payload.(*InferenceStartPayload)
		if !ok {
			continue
		}
		if start.Purpose == PurposeTurn {
			gotTurn = start.Route
		}
		if start.Purpose == PurposeFast {
			gotFast = start.Route
		}
	}
	if gotTurn == nil || gotTurn.Name != "auto" || gotTurn.Reason != "escalate:errors" || gotTurn.Tier != 2 {
		t.Fatalf("turn RouteMeta = %+v", gotTurn)
	}
	if gotFast == nil || gotFast.Name != "auto" || gotFast.Reason != "fast-idle" {
		t.Fatalf("fast RouteMeta = %+v", gotFast)
	}

	// Invalid RouteMeta (negative tier, empty name+reason, or oversized strings) fails validation.
	prov, mod := "google", "gemini-2.5-pro"
	badCases := []*RouteMeta{
		{Tier: -1, Name: "auto"},
		{},
		{Name: strings.Repeat("a", 129)},
		{Reason: strings.Repeat("r", maxReason+1)},
	}
	for _, bad := range badCases {
		err := p.validateInferenceStart(InferenceStartPayload{
			Purpose: PurposeFast,
			Request: EventConfig{Provider: &prov, Model: &mod},
			Input:   InferenceInput{Standalone: strings.Repeat("a", 64)},
			Route:   bad,
		})
		if err == nil {
			t.Fatalf("expected validation error for bad RouteMeta %+v", bad)
		}
	}

	// cloneEvent deep-copies InferenceStartPayload.Route so mutating returned events
	// never mutates the projection's internal copy.
	cloned := cloneEvent(p.Events()[1])
	cloned.Payload.(*InferenceStartPayload).Route.Reason = "mutated"
	if got := p.Events()[1].Payload.(*InferenceStartPayload).Route.Reason; got != "escalate:errors" {
		t.Fatalf("cloneEvent shared Route pointer: projection reason = %q", got)
	}

	// Recorder.SetRoute updates and clears route metadata safely (including nil receiver).
	var nilRec *Recorder
	nilRec.SetRoute(&RouteMeta{Name: "auto"})
	rec := NewRecorder(s, "google")
	rec.SetRoute(&RouteMeta{Name: "auto", Reason: "sticky 12k", Tier: 1})
	if rec.route == nil || rec.route.Reason != "sticky 12k" {
		t.Fatalf("Recorder.SetRoute did not store route: %+v", rec.route)
	}
	rec.SetRoute(nil)
	if rec.route != nil {
		t.Fatalf("Recorder.SetRoute(nil) did not clear route: %+v", rec.route)
	}

	// Strict JSON rejects unknown fields inside route while accepting legacy events without route.
	badJSON := `{"seq":2,"type":"inference.start","v":1,"time":1,"payload":{"purpose":"fast","request":{"provider":"google","model":"m"},"input":{"standalone":"` + strings.Repeat("a", 64) + `"},"route":{"name":"auto","extra":1}}}`
	var ev Event
	if err := json.Unmarshal([]byte(badJSON), &ev); err == nil {
		t.Fatal("expected strict JSON to reject unknown field in route")
	}
	legacyJSON := `{"seq":2,"type":"inference.start","v":1,"time":1,"payload":{"purpose":"fast","request":{"provider":"google","model":"m"},"input":{"standalone":"` + strings.Repeat("a", 64) + `"}}}`
	var legacy Event
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("legacy inference.start without route failed to unmarshal: %v", err)
	}
}
