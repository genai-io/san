// Recap: coming back to the terminal after being away, one note on where the
// session stands. San states what it measures itself (what waits on you, plan
// progress, the mission, work in the background); a side request writes the
// rest in a sentence or two: the goal, where the work stands, and the one next
// step.
package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/reflect/recap"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
)

const (
	recapTimeout = 2 * time.Minute

	// recapCacheWindow is how soon into an absence a recap is written ahead,
	// so it reads the conversation from a still-warm prompt cache (Anthropic's
	// default lasts five minutes) instead of paying for all of it on return.
	recapCacheWindow = 4 * time.Minute

	// recapAnnotationPrefix marks a displayed recap in the session record.
	recapAnnotationPrefix = "/recap "
)

// recapState is the recap written for an absence and when it shows.
type recapState struct {
	seq     uint64              // fences results from retired requests
	busy    bool                // a request is in flight
	show    bool                // show the request in flight as soon as it lands
	cancel  context.CancelFunc  // cancels the request in flight
	pending *session.Completion // recording of the request in flight
	ready   recapDraft          // written ahead, not shown yet
	card    *chat.Recap         // live card while the user waits
	timer   *time.Timer         // writes ahead once the cache window comes up
}

// recapDraft is a written recap and the conversation it was written from.
type recapDraft struct {
	owner     *session.Session
	chainLen  int // a longer chain makes the draft stale
	text      string
	recording *session.Completion
}

// ── Focus ───────────────────────────────────────────────────────────────────

// onTerminalFocus receives focus reports from the terminal goroutine.
func (h *Host) onTerminalFocus(focused bool) {
	if h.engine == nil {
		return
	}
	h.engine.Update(func() {
		if focused {
			h.onTerminalReturn()
		} else {
			h.onTerminalBlur()
		}
	})
}

// onTerminalBlur starts the clock on an absence and, when the session has new
// ground to cover, schedules a recap written ahead on a warm cache.
func (h *Host) onTerminalBlur() {
	h.unfocusedSince = time.Now()
	if cfg := h.settings.Recap(); h.shouldAutoRecap(cfg) {
		h.scheduleRecapPrepare(min(cfg.AwayTime(), recapCacheWindow))
	}
}

// onTerminalReturn ends an absence; one long enough gets its recap.
func (h *Host) onTerminalReturn() {
	since := h.unfocusedSince
	h.unfocusedSince = time.Time{}
	h.stopRecapTimer()
	h.recapOnReturn(since)
}

// recapOnReturn recaps an absence that began at since, if it lasted long
// enough and the session is idle. Returning mid-turn skips the automatic
// recap: it must not interrupt tool calls or appear unexpectedly later.
func (h *Host) recapOnReturn(since time.Time) {
	cfg := h.settings.Recap()
	if since.IsZero() || time.Since(since) < cfg.AwayTime() || h.streaming || !h.shouldAutoRecap(cfg) {
		return
	}
	h.deliverRecap()
}

// ── Triggers ────────────────────────────────────────────────────────────────

// handleRecapCommand answers /recap: a recap of the session as it stands,
// regardless of the automatic thresholds.
func (h *Host) handleRecapCommand() {
	if h.buildLLMClient() == nil {
		h.addAnnotation(chat.AnnotationWarning, noProviderMsg)
		return
	}
	if !h.canRecap() {
		h.addAnnotation(chat.AnnotationInfo, "Nothing to recap yet.")
		return
	}
	h.deliverRecap()
}

// prepareRecap runs when the cache window comes up or a turn goes idle while
// the user is away. It writes ahead to use the warm cache but never shows the
// result before the away threshold.
func (h *Host) prepareRecap() {
	if h.unfocusedSince.IsZero() || h.recap.busy || h.recapReady() {
		return
	}
	cfg := h.settings.Recap()
	if !h.shouldAutoRecap(cfg) || !h.sessionQuiet() {
		return
	}
	if wait := min(cfg.AwayTime(), recapCacheWindow) - time.Since(h.unfocusedSince); wait > 0 {
		// New ground appeared mid-absence: write once the window comes up.
		h.scheduleRecapPrepare(wait)
		return
	}
	h.writeRecap()
}

func (h *Host) scheduleRecapPrepare(after time.Duration) {
	h.stopRecapTimer()
	eng := h.engine
	if eng == nil {
		return
	}
	since := h.unfocusedSince
	seq := h.recap.seq
	h.recap.timer = time.AfterFunc(after, func() {
		eng.Update(func() {
			if seq == h.recap.seq && h.unfocusedSince.Equal(since) {
				h.prepareRecap()
			}
		})
	})
}

func (h *Host) stopRecapTimer() {
	if h.recap.timer != nil {
		h.recap.timer.Stop()
		h.recap.timer = nil
	}
}

// ── Gates ───────────────────────────────────────────────────────────────────

// canRecap reports whether there is a conversation to recap.
func (h *Host) canRecap() bool {
	return h.provider != nil && h.currentModel != nil && !h.compacting && h.assistantReplyCount() > 0
}

// shouldAutoRecap gates every unasked recap: the feature is on, the session
// has new ground to cover and the user is not already typing. New ground is
// read from the recorded recap notice rather than process-local state, so a
// resumed session does not recap the same completed work again.
func (h *Host) shouldAutoRecap(cfg setting.RecapSettings) bool {
	if !h.activeProfile().AutoRecap || cfg.AfterMinutes < 0 || h.session == nil || !h.canRecap() || h.hasDraft() {
		return false
	}
	history := h.session.Snapshot()
	return history.UserTurnsSinceAnnotation(recapAnnotationPrefix) >= cfg.Turns
}

// hasDraft reports a draft in the composer: the user is already back in the
// conversation, so an unasked recap would only interrupt.
func (h *Host) hasDraft() bool {
	return h.view != nil && h.view.Composer != nil && strings.TrimSpace(h.view.Composer.Text()) != ""
}

// sessionQuiet reports whether the conversation is holding still: no turn at
// work, unless it waits on the user.
func (h *Host) sessionQuiet() bool { return !h.streaming || h.waitingOn() != "" }

// recapReady reports a draft the conversation has not moved past.
func (h *Host) recapReady() bool {
	return h.recap.ready.text != "" && h.recapCurrent(h.recap.ready)
}

// recapCurrent reports whether d was written from the conversation as it stands.
func (h *Host) recapCurrent(d recapDraft) bool {
	return d.owner == h.session && (d.owner == nil || d.owner.Err() == nil) && d.chainLen == h.chainLen()
}

// chainLen is the length of the agent's chain: what a recap is written from.
func (h *Host) chainLen() int { return len(h.activeMessages()) }

// ── Writing & showing ───────────────────────────────────────────────────────

// deliverRecap shows the draft written ahead when the conversation has not
// moved since, else writes one now behind a live card. Writing now is no
// dearer than ahead: a conversation that moved has just warmed the cache.
func (h *Host) deliverRecap() {
	if h.recapReady() {
		h.showRecap(h.recap.ready)
		return
	}
	h.clearRecapDraft()
	h.recap.show = true
	h.openRecapCard()
	if !h.recap.busy {
		h.writeRecap()
	}
}

func (h *Host) writeRecap() {
	resolved, rerr := h.routeSlot(setting.SlotReflectRecap)
	var client *llm.Client
	if rerr == nil {
		client = resolved.Client(h.store, 0)
	}
	eng := h.engine
	if client == nil || eng == nil {
		if rerr != nil && h.recap.show {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Recap model unavailable: %v", rerr))
		}
		h.recap.show = false
		h.closeRecapCard()
		return
	}
	h.clearRecapDraft()
	system, tools := h.asidePrefix()
	msgs := h.activeMessages()
	owner := h.session
	snap := aside.NewSnapshot(aside.SnapshotOptions{
		Client:   client,
		System:   system,
		Tools:    tools,
		Messages: msgs,
		Owner:    owner,
		Purpose:  session.PurposeRecap,
	}, recap.Instructions(h.recapFacts(), h.recapGoal()))

	ctx, cancel := context.WithTimeout(context.Background(), recapTimeout)
	h.recap.seq++
	h.recap.busy, h.recap.cancel, h.recap.pending = true, cancel, snap.Recording()
	seq := h.recap.seq
	draft := recapDraft{owner: owner, chainLen: len(msgs), recording: snap.Recording()}
	go func() {
		defer cancel()
		text, err := recap.Generate(ctx, snap.Complete)
		eng.Update(func() { h.onRecapWritten(seq, draft, text, err) })
	}()
}

func (h *Host) onRecapWritten(seq uint64, d recapDraft, text string, err error) {
	if seq != h.recap.seq {
		closeRecording(d.recording)
		return
	}
	show := h.recap.show
	h.recap.busy, h.recap.show, h.recap.cancel, h.recap.pending = false, false, nil, nil
	if !h.recapCurrent(d) {
		closeRecording(d.recording)
		h.closeRecapCard()
		return
	}
	if err != nil || text == "" {
		closeRecording(d.recording)
		log.Logger().Debug("recap not written", zap.Error(err))
		h.closeRecapCard()
		if show {
			msg := "Couldn't write a recap."
			if err != nil {
				msg = "Couldn't write a recap: " + err.Error()
			}
			h.addAnnotation(chat.AnnotationWarning, msg)
		}
		return
	}
	d.text = text
	h.exportDeskRecap("recap", text, "", "", "")
	if show {
		h.showRecap(d)
		return
	}
	h.recap.ready = d
	// A turn that finished while the user is still away may already be due.
	if cfg := h.settings.Recap(); !h.unfocusedSince.IsZero() && time.Since(h.unfocusedSince) >= cfg.AwayTime() &&
		h.sessionQuiet() && h.shouldAutoRecap(cfg) {
		h.showRecap(d)
	}
}

// showRecap records the recap as a notice the agent never sees and settles
// the card. The facts are measured now, not when the text was written.
func (h *Host) showRecap(d recapDraft) {
	if h.recap.ready.recording == d.recording {
		h.recap.ready = recapDraft{}
	} else {
		h.clearRecapDraft()
	}
	if !h.recapCurrent(d) {
		closeRecording(d.recording)
		h.closeRecapCard()
		return
	}
	facts := h.recapFacts()
	notice := chat.RecapAnnotation(facts, d.text)
	var err error
	switch {
	case d.recording != nil:
		err = aside.FinishChange(context.Background(), d.recording, notice, nil)
	case d.owner != nil:
		err = d.owner.Append(context.Background(), session.Event{Payload: session.AnnotationAddPayload{Text: notice}})
	}
	if err != nil {
		log.Logger().Error("record recap notice", zap.Error(err))
		h.closeRecapCard()
		return
	}
	h.settleRecapCard(facts, d.text)
}

// clearRecapDraft resolves an unshown draft against its recording.
func (h *Host) clearRecapDraft() {
	closeRecording(h.recap.ready.recording)
	h.recap.ready = recapDraft{}
}

// resetRecap retires drafted and in-flight work before its owner is replaced.
func (h *Host) resetRecap() {
	h.stopRecapTimer()
	if h.recap.cancel != nil {
		h.recap.cancel()
	}
	closeRecording(h.recap.pending)
	h.clearRecapDraft()
	h.closeRecapCard()
	h.recap = recapState{seq: h.recap.seq + 1}
}

func closeRecording(c *session.Completion) {
	if err := c.Close(); err != nil {
		log.Logger().Error("close recap recording", zap.Error(err))
	}
}

func (h *Host) runDeskRecapDiagnostic(req *desk.RecapControl) {
	if req == nil || h.isDeskHost() || h.streaming || h.recap.busy || !h.canRecap() {
		return
	}
	if req.TurnSeq != 0 && req.TurnSeq != h.dsk.turnSeq {
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "manual"
	}
	if kind != "manual" && h.dsk.lastRecapTurn == h.dsk.turnSeq && h.dsk.lastRecapKind == kind {
		return
	}
	resolved, rerr := h.routeSlot(setting.SlotReflectRecap)
	var client *llm.Client
	if rerr == nil {
		client = resolved.Client(h.store, 0)
	}
	eng := h.engine
	if client == nil || eng == nil {
		return
	}
	system, tools := h.asidePrefix()
	msgs := h.activeMessages()
	owner := h.session
	snap := aside.NewSnapshot(aside.SnapshotOptions{
		Client:   client,
		System:   system,
		Tools:    tools,
		Messages: msgs,
		Owner:    owner,
		Purpose:  session.PurposeRecap,
	}, recap.DiagnosticInstructions(h.recapFacts(), h.recapGoal(), kind))

	ctx, cancel := context.WithTimeout(context.Background(), recapTimeout)
	h.recap.seq++
	seq := h.recap.seq
	turnSeq := h.dsk.turnSeq
	h.recap.busy, h.recap.cancel, h.recap.pending = true, cancel, snap.Recording()
	draft := recapDraft{owner: owner, chainLen: len(msgs), recording: snap.Recording()}
	go func() {
		defer cancel()
		text, err := recap.Generate(ctx, snap.Complete)
		eng.Update(func() {
			if seq != h.recap.seq {
				closeRecording(draft.recording)
				return
			}
			h.recap.busy, h.recap.cancel, h.recap.pending = false, nil, nil
			closeRecording(draft.recording)
			if err != nil || text == "" || !h.recapCurrent(draft) || turnSeq != h.dsk.turnSeq {
				return
			}
			diag, ok := recap.ParseDiagnostic(text)
			if !ok {
				diag = recap.Diagnostic{Summary: strings.TrimSpace(text)}
			}
			h.exportDeskRecap(kind, diag.Summary, diag.RootCause, diag.NextAction, diag.NextPrompt)
			if diag.Summary != "" {
				h.clearRecapDraft()
				h.recap.ready = recapDraft{owner: owner, chainLen: draft.chainLen, text: diag.Summary}
			}
		})
	}()
}

// ── Card ────────────────────────────────────────────────────────────────────

func (h *Host) openRecapCard() {
	if h.recap.card != nil || h.view == nil {
		return
	}
	h.recap.card = chat.NewRecap()
	h.addRecapComponent(h.recap.card)
}

func (h *Host) settleRecapCard(facts, body string) {
	if h.recap.card == nil {
		h.addRecapComponent(chat.NewRecapSettled(facts, body))
		return
	}
	h.recap.card.Settle(facts, body)
	h.recap.card = nil
	h.requestRender()
}

func (h *Host) closeRecapCard() {
	if h.recap.card == nil {
		return
	}
	if h.view != nil {
		h.view.Document.Remove(h.recap.card)
	}
	h.recap.card = nil
	h.requestRender()
}

func (h *Host) addRecapComponent(c *chat.Recap) {
	if h.view == nil {
		return
	}
	h.view.Document.Append(c)
	if h.view.Transcript.PinnedBottom() {
		h.view.Transcript.ScrollToBottom()
	}
	h.requestRender()
}

func (h *Host) requestRender() {
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

// ── Facts ───────────────────────────────────────────────────────────────────

// drivenMission is the live mission while AutoPilot drives, else "".
func (h *Host) drivenMission() string {
	if !h.autopilotEngaged() {
		return ""
	}
	return strings.TrimSpace(h.autoPilot.ActiveMission())
}

// recapGoal is the first line of the mission AutoPilot drives; "" leaves the
// goal to the model.
func (h *Host) recapGoal() string {
	line, _, _ := strings.Cut(h.drivenMission(), "\n")
	return strings.TrimSpace(line)
}

// recapFacts is what San knows without asking the model, most urgent first:
// what waits on the user, the plan's progress, the mission and the work
// running in the background.
func (h *Host) recapFacts() string {
	var facts []string
	if needed := h.waitingOn(); needed != "" {
		facts = append(facts, needed+" needed")
	}
	if h.tracker != nil {
		if done, plans := chat.PlanProgress(h.tracker.List()); plans > 0 {
			facts = append(facts, "plan "+strconv.Itoa(done)+"/"+strconv.Itoa(plans))
		}
	}
	if h.drivenMission() != "" {
		state := string(h.autoPilot.MissionState)
		if state == "" {
			state = "ready"
		}
		mission := "mission " + state
		if h.autoPilot.MissionState == setting.MissionRunning && h.autoPilot.Steers.TurnEnd {
			mission += " " + h.continuationCount()
		}
		facts = append(facts, mission)
	}
	if h.tasks != nil {
		if n := len(h.tasks.ListRunning()); n > 0 {
			facts = append(facts, strconv.Itoa(n)+" in background")
		}
	}
	return strings.Join(facts, " · ")
}

// waitingOn names what an open prompt waits for from the user, "" when
// nothing does.
func (h *Host) waitingOn() string {
	if h.view == nil || h.view.Prompt == nil {
		return ""
	}
	switch h.view.Prompt.Current().(type) {
	case *overlay.Approval:
		return "approval"
	case *overlay.Question:
		return "answer"
	case *overlay.SecretPrompt:
		return "input"
	}
	return ""
}
