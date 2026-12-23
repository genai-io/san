package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// newRecapHost is a host whose session has just earned an automatic recap.
func newRecapHost(t *testing.T) *Host {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 30)
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}
	for range setting.RecapDefaultTurns {
		addRecapTurn(t, h)
	}
	return h
}

// addRecapTurn records one completed user turn.
func addRecapTurn(t *testing.T, h *Host) {
	t.Helper()
	n := h.chainLen()
	user := ai.UserMessage("Fix it.")
	user.ID = fmt.Sprintf("u%d", n)
	if err := h.session.AcceptInput(t.Context(), user, nil); err != nil {
		t.Fatal(err)
	}
	reply := ai.Message{ID: fmt.Sprintf("a%d", n), Role: ai.RoleAssistant, Content: ai.TextContent("Done.")}
	if err := h.session.Append(t.Context(), session.Event{
		Source:  &session.EventRef{Seq: h.session.Head()},
		Payload: session.MessageAppendPayload{Messages: []ai.Message{reply}},
	}); err != nil {
		t.Fatal(err)
	}
	history := h.session.Snapshot()
	turns := 1
	if prior := history.State().UserTurns; prior != nil {
		turns += *prior
	}
	if err := h.session.Append(t.Context(), session.Event{Payload: session.SessionUpdatePayload{
		State: &session.StatePatch{UserTurns: session.SetField(turns)},
	}}); err != nil {
		t.Fatal(err)
	}
}

func draftFor(h *Host, text string) recapDraft {
	return recapDraft{owner: h.session, chainLen: h.chainLen(), text: text}
}

// A short absence earns nothing; a long one shows the recap written ahead
// without asking the model again, and the same work is never recapped twice.
func TestRecapOnReturnShowsDraftWrittenAhead(t *testing.T) {
	h := newRecapHost(t)

	h.unfocusedSince = time.Now().Add(-time.Minute)
	h.recap.ready = draftFor(h, "Now: x. Next: y.")
	h.onTerminalReturn()
	if strings.Contains(ansi.Strip(h.renderExitTranscript()), "Now: x") {
		t.Fatal("a minute away must not recap")
	}

	h.unfocusedSince = time.Now().Add(-23 * time.Minute)
	h.onTerminalReturn()
	if out := ansi.Strip(h.renderExitTranscript()); !strings.Contains(out, "Now: x. Next: y.") {
		t.Fatalf("recap not shown on return:\n%s", out)
	}
	if h.recap.busy || h.recap.ready.text != "" || h.recap.card != nil {
		t.Fatal("the draft written ahead must be shown, not rewritten")
	}
	history := h.session.Snapshot()
	if got := history.UserTurnsSinceAnnotation(recapAnnotationPrefix); got != 0 {
		t.Fatalf("turns since the recorded recap = %d, want 0", got)
	}

	// Another absence over the same finished work earns nothing.
	h.onTerminalBlur()
	if h.recap.timer != nil {
		t.Fatal("scheduled another recap despite no new turns")
	}
	h.unfocusedSince = time.Now().Add(-8 * time.Minute)
	h.prepareRecap()
	if h.recap.busy || h.recap.timer != nil {
		t.Fatal("prepared a duplicate recap on the second absence")
	}
}

// Every unasked recap respects the setting, the turn depth, a draft in the
// composer and a running turn.
func TestAutoRecapGates(t *testing.T) {
	h := newRecapHost(t)
	cfg := setting.RecapSettings{AfterMinutes: 5, Turns: setting.RecapDefaultTurns}
	if !h.shouldAutoRecap(cfg) {
		t.Fatal("a session with enough new turns should earn a recap")
	}
	if h.shouldAutoRecap(setting.RecapSettings{AfterMinutes: -1, Turns: 1}) {
		t.Fatal("afterMinutes -1 must turn automatic recaps off")
	}
	if h.shouldAutoRecap(setting.RecapSettings{AfterMinutes: 5, Turns: setting.RecapDefaultTurns + 1}) {
		t.Fatal("the turn depth must be honored")
	}

	h.view.Composer.SetText("half a thought")
	if h.shouldAutoRecap(cfg) {
		t.Fatal("a draft in the composer must hold the recap back")
	}
	h.view.Composer.SetText("")

	h.runOpts.DeskMode = setting.DeskModeHost
	if h.shouldAutoRecap(cfg) {
		t.Fatal("san desk host must disable automatic recaps")
	}
	h.runOpts.DeskMode = ""

	h.streaming = true
	h.recap.ready = draftFor(h, "Now: x.")
	h.unfocusedSince = time.Now().Add(-time.Hour)
	h.onTerminalReturn()
	if h.recap.ready.text == "" {
		t.Fatal("returning mid-turn must not show the recap")
	}
}

// A draft written before the conversation moved is never shown.
func TestRecapDraftGoesStale(t *testing.T) {
	h := newRecapHost(t)
	h.recap.ready = draftFor(h, "Now: x.")
	if !h.recapReady() {
		t.Fatal("a fresh draft should be ready")
	}
	addRecapTurn(t, h)
	if h.recapReady() {
		t.Fatal("a draft must go stale once the conversation moves")
	}
}

// New ground that appears mid-absence waits for the cache window instead of
// being written at once or dropped.
func TestPrepareRecapWaitsForCacheWindow(t *testing.T) {
	h := newRecapHost(t)
	h.unfocusedSince = time.Now().Add(-time.Minute)
	h.prepareRecap()
	if h.recap.busy || h.recap.timer == nil {
		t.Fatal("expected a scheduled write ahead, not an immediate one")
	}
	h.onTerminalReturn()
	if h.recap.timer != nil {
		t.Fatal("returning must cancel the scheduled write ahead")
	}
}

// Results from a retired request are dropped.
func TestResetRecapFencesRetiredRequests(t *testing.T) {
	h := newRecapHost(t)
	h.recap.seq, h.recap.busy, h.recap.show = 4, true, true
	h.openRecapCard()
	h.resetRecap()
	if h.recap.busy || h.recap.card != nil || h.recap.seq != 5 {
		t.Fatalf("reset left recap state behind: %+v", h.recap)
	}
	h.onRecapWritten(4, draftFor(h, "Now: stale."), "Now: stale.", nil)
	if strings.Contains(ansi.Strip(h.renderExitTranscript()), "stale") {
		t.Fatal("a retired request must not show")
	}
}

func TestReportFocusKeepsArrivalOrder(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []bool
	}{
		{"\x1b[O\x1b[I", []bool{false, true}},
		{"\x1b[Ia\x1b[O", []bool{true, false}},
		{"plain\x1b[", nil},
		{"\x1b[A", nil},
	} {
		var got []bool
		reportFocus([]byte(tc.in), func(f bool) { got = append(got, f) })
		if !slices.Equal(got, tc.want) {
			t.Errorf("reportFocus(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestRecapCardSettlesInPlace(t *testing.T) {
	render := func(r *chat.Recap) string {
		return ansi.Strip(strings.Join(r.Render(tui.RenderContext{}, 60), "\n"))
	}
	card := chat.NewRecap()
	if !strings.Contains(render(card), "Recapping") || !card.Tick() {
		t.Fatalf("pending card should breathe:\n%s", render(card))
	}
	card.Settle("plan 2/3", "Now: x. Next: y.")
	out := render(card)
	if !strings.Contains(out, "Now: x. Next: y.") || !strings.Contains(out, "plan 2/3") || card.Tick() {
		t.Fatalf("settled card = %q", out)
	}
}

// deliverRecap must not strand a live breathing card if no LLM client can be built.
func TestDeliverRecapClosesCardWhenClientUnavailable(t *testing.T) {
	h := newRecapHost(t)
	h.provider = nil
	h.deliverRecap()
	if h.recap.show || h.recap.card != nil || h.recap.busy {
		t.Fatalf("expected recap card and state cleared when client unavailable: %+v", h.recap)
	}
	if strings.Contains(ansi.Strip(h.renderExitTranscript()), "Recapping") {
		t.Fatal("orphan recapping card remained in transcript")
	}
}

// Session replacement must retire recap recordings before closing the previous session.
func TestSessionResetClosesRecapRecordingBeforeOwnerClose(t *testing.T) {
	admitDraft := func(t *testing.T, h *Host) *session.Completion {
		t.Helper()
		comp := h.session.Completion(session.PurposeRecap)
		finish, err := comp.Admission()(t.Context(), "fake", ai.Model{ID: "fake-model"}, &ai.Request{})
		if err != nil {
			t.Fatalf("admit recap completion: %v", err)
		}
		if err := finish(t.Context(), &ai.Response{Content: ai.TextContent("Now: x.")}, nil); err != nil {
			t.Fatalf("finish recap attempt: %v", err)
		}
		h.recap.ready = recapDraft{owner: h.session, chainLen: h.chainLen(), text: "Now: x.", recording: comp}
		return comp
	}

	h := newRecapHost(t)
	comp := admitDraft(t, h)
	h.resetConversation()
	if err := comp.Close(); err != nil {
		t.Fatalf("resetConversation closed owner before retiring recap recording: %v", err)
	}

	h2 := newRecapHost(t)
	comp2 := admitDraft(t, h2)
	h2.forkCurrentSession()
	if err := comp2.Close(); err != nil {
		t.Fatalf("forkCurrentSession closed owner before retiring recap recording: %v", err)
	}
}
