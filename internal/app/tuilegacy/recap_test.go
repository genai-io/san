package tuilegacy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
)

func newRecapModel(t *testing.T) *model {
	m := fixedComposerModel(80, 40)
	m.features.Agent, m.features.Task = &runtime.Runtime{}, task.NewRunSet()
	m.features.MCP = mcp.NewServerSetForTest(nil)
	m.env.LLMProvider = &autopilotStubProvider{}
	m.env.SessionPermissions = setting.NewSessionPermissions()
	m.env.ApplyModePermissions(t.TempDir())
	for range setting.RecapDefaultTurns {
		addTurn(m)
	}
	return m
}

func recapEligibilityModel(t *testing.T) *model {
	t.Helper()
	m := newRecapModel(t)
	store, err := session.OpenStore(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner, err := store.Create(t.Context(), session.CreateOptions{ID: "recap-eligibility"})
	if err != nil {
		t.Fatal(err)
	}
	m.features.SessionStore, m.features.Session, m.features.sessionID = store, owner, owner.ID()
	m.conv.OnNotice = m.recordNotice
	setRecapTurns(t, owner, setting.RecapDefaultTurns)
	return m
}

func setRecapTurns(t *testing.T, owner *session.Session, count int) {
	t.Helper()
	if err := owner.Append(t.Context(), session.Event{Payload: session.SessionUpdatePayload{
		State: &session.StatePatch{UserTurns: session.SetField(count)},
	}}); err != nil {
		t.Fatal(err)
	}
}

func addTurn(m *model) {
	m.conv.Messages = append(m.conv.Messages,
		core.ChatMessage{Role: core.ChatUser, Content: "Fix it."},
		core.ChatMessage{Role: core.ChatAssistant, Content: "Done."})
}

// A short absence earns nothing; a long one shows the recap written ahead, as
// a notice, without asking the model again.
func TestFocusShowsRecapWrittenAhead(t *testing.T) {
	m := recapEligibilityModel(t)

	n := len(m.conv.Messages)
	m.unfocusedSince = time.Now().Add(-time.Minute)
	if cmd := m.onFocus(); cmd != nil || len(m.conv.Messages) != n {
		t.Fatal("a minute away must not recap")
	}

	m.unfocusedSince = time.Now().Add(-23 * time.Minute)
	m.recap.ready = recapReadyMsg{sessionID: m.sessionID(), owner: m.features.Session, chainLen: m.chainLen(), text: "Now: x\nNext: y"}
	m.onFocus()
	last := m.conv.Messages[len(m.conv.Messages)-1]
	if last.Role != core.ChatNotice || last.Content != "/recap \n\nNow: x\nNext: y" {
		t.Fatalf("recap notice = %q", last.Content)
	}
	if m.recap.busy || m.recap.ready.text != "" {
		t.Fatal("the recap written ahead must be used, not rewritten")
	}

	// The same terminal loses focus again after the work is already done.
	// Neither the warm-cache preparation nor returning eight minutes later
	// should generate a second recap over the same conversation.
	if cmd := m.onBlur(); cmd != nil {
		t.Fatal("scheduled another recap despite no new turns")
	}
	m.unfocusedSince = time.Now().Add(-8 * time.Minute)
	if cmd := m.prepareRecap(); cmd != nil || m.recap.busy {
		t.Fatal("prepared a duplicate recap on the second absence")
	}
	if cmd := m.onFocus(); cmd != nil || len(m.conv.Messages) != n+1 {
		t.Fatal("returning again recapped the same finished work")
	}
}

// A recap landing while the user is away shows at once; otherwise it is held.
func TestRecapWrittenAwayShowsOnArrival(t *testing.T) {
	m := recapEligibilityModel(t)
	msg := recapReadyMsg{sessionID: m.sessionID(), owner: m.features.Session, chainLen: m.chainLen(), text: "Now: x\nNext: y"}

	m.onRecapReady(msg)
	if m.recap.ready.text == "" || m.conv.Messages[len(m.conv.Messages)-1].Role == core.ChatNotice {
		t.Fatal("a recap landing for a present user must be held")
	}

	m.unfocusedSince = time.Now().Add(-5 * time.Minute)
	m.onRecapReady(msg)
	last := m.conv.Messages[len(m.conv.Messages)-1]
	if last.Role != core.ChatNotice || last.Content != "/recap \n\nNow: x\nNext: y" || m.recap.ready.text != "" {
		t.Fatalf("recap written away not shown on arrival: %q", last.Content)
	}
}

// The recap is a persisted notice, not an agent message. After a real
// transcript round trip it still gates the next automatic recap.
func TestRecapCapturedOwnerAnnotation(t *testing.T) {
	for _, superseded := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "superseded"}[superseded], func(t *testing.T) {
			_, owner := autopilotRecordingModel(t)
			m := newRecapModel(t)
			m.features.Session, m.features.sessionID = owner, owner.ID()
			m.conv.OnNotice = m.recordNotice
			r := recapReadyMsg{owner: owner, sessionID: m.sessionID(), chainLen: m.chainLen(), text: "Done; waiting for the user."}
			if superseded {
				m.features.Session = nil
			}
			before := len(m.conv.Messages)
			m.showRecap(r)
			p := owner.Snapshot()
			annotations := 0
			for _, event := range p.Events() {
				if event.Type == session.EventAnnotationAdd {
					annotations++
				}
			}
			if superseded {
				if annotations != 0 || len(m.conv.Messages) != before {
					t.Fatal("superseded recap published an annotation or notice")
				}
			} else if annotations != 1 || len(m.conv.Messages) != before+1 || len(p.Messages()) != 0 {
				t.Fatal("accepted recap must persist exactly one annotation, not an agent message")
			}
		})
	}
}

func TestPersistedRecapDoesNotRepeatOnReturn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := session.OpenStore(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	opened, err := store.Create(context.Background(), session.CreateOptions{ID: "recap-test"})
	if err != nil {
		t.Fatal(err)
	}
	provider := &autopilotStubProvider{content: "Done."}
	for range setting.RecapDefaultTurns {
		user := core.UserMessage("Fix it.", nil)
		user.ID = core.NewMessageID()
		if err := opened.Append(t.Context(), session.Event{Payload: session.MessageAppendPayload{Messages: []core.Message{user}}}); err != nil {
			t.Fatal(err)
		}
		scope := opened.Completion(session.PurposeBtw)
		if _, err := llm.Complete(t.Context(), provider, llm.CompletionOptions{Model: "recap-fixture", Messages: []core.Message{user}, Admission: scope.Admission()}); err != nil {
			t.Fatal(err)
		}
		assistant := core.AssistantMessage("Done.", "", nil)
		assistant.ID = core.NewMessageID()
		if err := scope.FinishMessage(t.Context(), assistant); err != nil {
			t.Fatal(err)
		}
	}
	m := newRecapModel(t)
	m.features.Session, m.features.sessionID = opened, opened.ID()
	m.conv.OnNotice = m.recordNotice
	setRecapTurns(t, opened, setting.RecapDefaultTurns)
	m.conv.Messages = store.ChatRows(opened.Snapshot())
	recording := opened.Completion(session.PurposeRecap)
	if _, err := llm.Complete(t.Context(), provider, llm.CompletionOptions{Model: "recap-fixture", Messages: []core.Message{core.UserMessage("Recap the work.", nil)}, Admission: recording.Admission()}); err != nil {
		t.Fatal(err)
	}
	m.showRecap(recapReadyMsg{owner: opened, recording: recording, sessionID: opened.ID(), chainLen: m.chainLen(), text: "Done; waiting for the user."})
	m.conv.AddNotice("A distinct notice.")
	m.conv.AddNotice("A distinct notice.")
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		history, err := store.Read(context.Background(), "recap-test")
		if err != nil {
			t.Fatal(err)
		}
		m.resetRecap()
		m.conv.Messages = store.ChatRows(history)
		recaps, distinct := 0, 0
		for _, row := range m.conv.Messages {
			if row.Role == core.ChatNotice && strings.HasPrefix(row.Content, "/recap ") {
				recaps++
			}
			if row.Role == core.ChatNotice && row.Content == "A distinct notice." {
				distinct++
			}
		}
		if recaps != 1 || distinct != 2 {
			t.Fatalf("restored notices: recaps=%d distinct=%d", recaps, distinct)
		}
	}
	if cmd := m.onBlur(); cmd != nil {
		t.Fatal("scheduled another recap despite no new turns")
	}
	m.unfocusedSince = time.Now().Add(-8 * time.Minute)
	if cmd := m.prepareRecap(); cmd != nil || m.recap.busy {
		t.Fatal("prepared a recap over restored finished work")
	}
	if cmd := m.onFocus(); cmd != nil || m.recap.busy {
		t.Fatal("recapped again after resuming the session")
	}
}

// Work that arrives while the user is away can still earn a recap even when
// there was nothing new to recap at blur time.
func TestRecapBecomesDueWhileAway(t *testing.T) {
	m := recapEligibilityModel(t)
	m.showRecap(recapReadyMsg{text: "Done."})
	if cmd := m.onBlur(); cmd != nil {
		t.Fatal("scheduled a recap over completed work")
	}
	m.unfocusedSince = time.Now().Add(-8 * time.Minute)
	setRecapTurns(t, m.features.Session, 2*setting.RecapDefaultTurns)
	if cmd := m.prepareRecap(); cmd == nil || !m.recap.busy {
		t.Fatal("new work while away did not prepare a recap")
	}
}

// A recap written for another session, or one that failed, never lands.
func TestRecapForAnotherSessionIsDropped(t *testing.T) {
	m := newRecapModel(t)
	n := len(m.conv.Messages)
	m.recap.busy, m.recap.show = true, true
	m.onRecapReady(recapReadyMsg{sessionID: "elsewhere", text: "Now: x"})
	if m.recap.busy || len(m.conv.Messages) != n {
		t.Fatal("another session's recap landed here")
	}
}

// The facts are San's own, most urgent first; the mission is the goal only
// while AutoPilot drives it.
func TestRecapFacts(t *testing.T) {
	m := newRecapModel(t)
	a := m.features.Tracker.Create("one", "", "", nil)
	m.features.Tracker.Create("two", "", "", nil)
	if err := m.features.Tracker.Update(a.ID, todo.WithStatus(todo.StatusCompleted)); err != nil {
		t.Fatal(err)
	}
	if got := m.recapFacts(); got != "plan 1/2" {
		t.Fatalf("facts = %q", got)
	}
	m.env.AutoPilot.Mission = "ship it\nwith notes"
	if m.recapGoal() != "" {
		t.Fatal("a mission AutoPilot does not drive is not the goal")
	}
}

func TestDrivingChanged(t *testing.T) {
	on := false
	before := setting.AutoPilotSettings{}
	if drivingChanged(before, setting.AutoPilotSettings{RecapAfterMinutes: 10, Steers: setting.SteerSettings{Suggest: &on}}) {
		t.Error("Suggest and Recap work without AutoPilot mode")
	}
	if !drivingChanged(before, setting.AutoPilotSettings{Steers: setting.SteerSettings{TurnEnd: true}}) {
		t.Error("Continue only works while driving")
	}
}

// Returning while a turn is still using tools skips the automatic recap,
// even if one was written ahead. Finishing the turn does not resurrect it;
// a later absence while idle can earn a new one.
func TestRecapSkipsRunningTurn(t *testing.T) {
	native, owner := autopilotRecordingModel(t)
	m := newRecapModel(t)
	snapshot := owner.Snapshot()
	m.env.CWD = snapshot.Identity().InitialCWD
	m.features.SessionStore, m.features.Session, m.features.sessionID = native.features.SessionStore, owner, owner.ID()
	setRecapTurns(t, owner, setting.RecapDefaultTurns)
	m.conv.Stream.Active = true

	m.unfocusedSince = time.Now().Add(-5 * time.Minute)
	if cmd := m.prepareRecap(); cmd != nil || m.recap.busy {
		t.Fatal("a recap was written ahead while the session works")
	}
	m.recap.ready = recapReadyMsg{owner: owner, sessionID: m.sessionID(), chainLen: m.chainLen(), text: "Next step"}
	n := len(m.conv.Messages)
	if cmd := m.onFocus(); cmd != nil || m.recap.busy || m.recap.show || len(m.conv.Messages) != n {
		t.Fatal("coming back during a running turn must skip the recap")
	}
	m.conv.Stream.Active = false
	m.pendingStopHook = &pendingStopHook{session: owner, outbox: m.AgentOutbox()}
	m.handleStopHookResult(stopHookResultMsg{pending: m.pendingStopHook, Result: core.Result{StopReason: core.StopEndTurn}})
	if len(m.conv.Messages) != n {
		t.Fatal("finishing the turn must not show the skipped recap")
	}
	m.unfocusedSince = time.Now().Add(-5 * time.Minute)
	m.onFocus()
	if got := m.conv.Messages[len(m.conv.Messages)-1]; got.Role != core.ChatNotice || got.Content != "/recap \n\nNext step" {
		t.Fatalf("a later idle return should still show a recap: %q", got.Content)
	}
}

// An unasked recap needs new ground: a few turns since the last one. /recap
// is always answered. The recap notice, not transient state, keeps this true
// after restoring a session too.
func TestRecapWaitsForNewTurns(t *testing.T) {
	m := recapEligibilityModel(t)
	m.showRecap(recapReadyMsg{text: "Done; waiting for the user."})
	setRecapTurns(t, m.features.Session, setting.RecapDefaultTurns+1)
	m.unfocusedSince = time.Now().Add(-10 * time.Minute)
	if cmd := m.onFocus(); cmd != nil {
		t.Fatal("recapped again after a single turn")
	}
	if cmd := m.recapNow(); cmd == nil {
		t.Fatal("/recap was held back by the turn count")
	}
}

func TestRecapUsesConfiguredThresholds(t *testing.T) {
	m := recapEligibilityModel(t)
	m.features.Setting = setting.New(&setting.Data{Recap: setting.RecapSettings{
		AfterMinutes: 10, Turns: 4,
	}})
	if cmd := m.onBlur(); cmd != nil {
		t.Fatal("scheduled automatic recap below the first-turn threshold")
	}
	setRecapTurns(t, m.features.Session, 4)
	if cmd := m.onBlur(); cmd == nil {
		t.Fatal("did not schedule automatic recap at the first-turn threshold")
	}

	m.unfocusedSince = time.Now().Add(-5 * time.Minute)
	ready := recapReadyMsg{sessionID: m.sessionID(), owner: m.features.Session, chainLen: m.chainLen(), text: "Next step."}
	m.onRecapReady(ready)
	if !m.recapReady() {
		t.Fatal("warm-cache recap was shown before the configured absence elapsed")
	}
	if cmd := m.onFocus(); cmd != nil || !m.recapReady() {
		t.Fatal("a short absence must leave the recap unshown")
	}
	m.unfocusedSince = time.Now().Add(-11 * time.Minute)
	m.onFocus()
	if last := m.conv.Messages[len(m.conv.Messages)-1]; last.Role != core.ChatNotice || !strings.HasPrefix(last.Content, "/recap ") {
		t.Fatal("an eligible return did not show the cached recap")
	}

	setRecapTurns(t, m.features.Session, 7)
	if cmd := m.onBlur(); cmd != nil {
		t.Fatal("scheduled another recap before four new turns")
	}
	setRecapTurns(t, m.features.Session, 8)
	if cmd := m.onBlur(); cmd == nil {
		t.Fatal("four new turns should earn another recap on the next long absence")
	}
}

func TestRecapManualWorksWithAutomaticDisabled(t *testing.T) {
	m := newRecapModel(t)
	m.features.Setting = setting.New(&setting.Data{Recap: setting.RecapSettings{AfterMinutes: -1}})
	if cmd := m.onBlur(); cmd != nil {
		t.Fatal("scheduled a disabled automatic recap")
	}
	m.unfocusedSince = time.Now().Add(-time.Hour)
	if cmd := m.prepareRecap(); cmd != nil {
		t.Fatal("prepared a disabled automatic recap")
	}
	if cmd := m.onFocus(); cmd != nil {
		t.Fatal("started a disabled automatic recap on return")
	}
	if cmd := m.recapNow(); cmd == nil || !m.recap.show {
		t.Fatal("/recap must work when automatic recaps are disabled")
	}
}

// A draft keeps an unasked recap away, but not one asked for: /recap runs
// while its own text is still in the composer.
func TestRecapDraftGatesOnlyUnaskedRecaps(t *testing.T) {
	m := newRecapModel(t)
	m.userInput.Textarea.SetValue("/recap")

	m.unfocusedSince = time.Now().Add(-10 * time.Minute)
	if cmd := m.onFocus(); cmd != nil {
		t.Fatal("a draft did not keep the unasked recap away")
	}
	if cmd := m.recapNow(); cmd == nil || !m.recap.show {
		t.Fatal("/recap did nothing with its own text in the composer")
	}
}

// Nobody reads ghost text in an unfocused terminal: the hint is skipped while
// away and fetched once on return.
func TestSuggestWaitsForFocus(t *testing.T) {
	m := newRecapModel(t)
	m.conv.Messages = append(m.conv.Messages, core.ChatMessage{Role: core.ChatAssistant, Content: "Also done."})

	m.unfocusedSince = time.Now()
	if cmd := m.startPromptSuggestion(); cmd != nil || !m.suggestOwed {
		t.Fatal("a hint was fetched for an unfocused terminal")
	}
	if m.onFocus(); m.suggestOwed {
		t.Fatal("the hint skipped while away was not fetched on return")
	}
}
