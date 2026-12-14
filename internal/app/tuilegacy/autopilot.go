// Autopilot copilot glue: the Mission-dialog responder and the app-side message
// routing that back it. The /autopilot panel itself lives in internal/app/tui/input;
// this file wires the pieces that need the session's LLM provider.
package tuilegacy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"go.uber.org/zap"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/autopilot"
	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type autopilotRequest struct {
	owner    *session.Session
	id       string
	outbox   <-chan core.Event
	snapshot *autopilotSnapshot
	mission  string
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	scope    *session.Completion
	closed   bool
}

type autopilotRequestKey struct{}

func (m *model) prepareAutopilotRequest(parent context.Context, timeout time.Duration) *autopilotRequest {
	ctx, cancel := context.WithTimeout(parent, timeout)
	r := &autopilotRequest{
		owner: m.features.Session, id: m.sessionID(), outbox: m.AgentOutbox(),
		mission: strings.TrimSpace(m.env.AutoPilot.Mission), cancel: cancel,
	}
	if m.autopilot != nil {
		r.snapshot = m.autopilot.Load()
	}
	r.ctx = context.WithValue(ctx, autopilotRequestKey{}, r)
	return r
}

func (m *model) newAutopilotRequest() *autopilotRequest {
	m.cancelAutopilot()
	r := m.prepareAutopilotRequest(context.Background(), 60*time.Second)
	m.autopilotRequest = r
	return r
}

func closeAutopilot(c *session.Completion) {
	if err := c.Close(); err != nil {
		log.Logger().Error("close autopilot recording", zap.Error(err))
	}
}

func (r *autopilotRequest) close() {
	if r == nil {
		return
	}
	r.cancel()
	r.mu.Lock()
	r.closed = true
	c := r.scope
	r.scope = nil
	r.mu.Unlock()
	closeAutopilot(c)
}

func (r *autopilotRequest) attempt() (*session.Completion, error) {
	if r == nil {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, context.Canceled
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	r.scope = r.owner.Completion(session.PurposeAutopilot)
	return r.scope, nil
}

func (r *autopilotRequest) take() *session.Completion {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.scope
	r.scope = nil
	return c
}

func (r *autopilotRequest) belongsTo(m *model) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	return !closed && r.owner == m.features.Session && r.id == m.sessionID() && r.outbox == m.AgentOutbox()
}

func (m *model) currentAutopilot(r *autopilotRequest) bool {
	return m.autopilotRequest == r && r.belongsTo(m)
}

func (m *model) sameRunningMission(r *autopilotRequest) bool {
	cfg := m.env.AutoPilot
	return cfg.MissionState == setting.MissionRunning && r.mission == strings.TrimSpace(cfg.Mission)
}

func (m *model) cancelAutopilot() {
	if r := m.autopilotRequest; r != nil {
		r.close()
		m.autopilotRequest = nil
	}
	m.autopilotDeciding = false
}

// autopilotSnapshot is the immutable snapshot the agent goroutine reads: the live
// judge, resolved config, and coherent workspace facts. All publishers run on
// the UI goroutine; readers never access the mutable environment's workspace.
// rebuildAutopilotJudge swaps it as one unit so the judge and steer gates
// can never skew.
type autopilotSnapshot struct {
	sessionID   string
	userRequest string
	judge       *judge.Judge
	cfg         setting.AutoPilotSettings
	cwd         string
	underGit    bool
}

// rebuildAutopilotJudge builds the autopilot judge from the live session
// config and stores it in the atomic slot. Called at agent build time and again
// whenever the /autopilot panel saves, so a mid-session model / system-prompt
// change takes effect on the running agent without a restart.
func (m *model) rebuildAutopilotJudge() {
	ar := m.env.AutoPilot
	provider, info := m.resolveJudge(ar.Model)
	rev := judge.New(provider, info.ModelID)
	if ar.ThinkingEffort != "" {
		rev.SetThinkingEffort(llm.ResolveThinkingEffortForModel(provider, m.features.LLM.Store(), info, ar.ThinkingEffort))
	}
	rev.SetSteeringInstructions(m.autopilotSteeringInstructions())
	// Publish the judge and the config it resolved from as one snapshot so the
	// agent goroutine (steer gates + judge) never sees a judge/config skew;
	// Clone keeps the snapshot independent of later UI-goroutine edits.
	m.publishAutopilotSnapshot(rev)
}

func (m *model) publishAutopilotSnapshot(rev *judge.Judge) {
	next := &autopilotSnapshot{sessionID: m.sessionID(), judge: rev, cfg: m.env.AutoPilot.Clone(), cwd: m.env.CWD, underGit: m.env.IsGit}
	if rt := m.autopilot.Load(); rt != nil && next.sessionID == rt.sessionID {
		next.userRequest = rt.userRequest
	}
	m.autopilot.Store(next)
}

// refreshAutopilotSnapshot republishes the runtime snapshot with the live config
// but the SAME judge — for when a field the agent goroutine reads live from the
// snapshot (mission or workspace recoverability evidence) has
// changed without touching what the judge is built from (model / system prompt /
// steers). Cheaper than rebuildAutopilotJudge, which would rebuild the judge
// and re-read the system-prompt file for nothing.
func (m *model) refreshAutopilotSnapshot() {
	if rt := m.autopilot.Load(); rt != nil {
		m.publishAutopilotSnapshot(rt.judge)
	}
}

// autopilotSteeringInstructions resolves the customizable "how it drives" portion of
// the copilot prompt. An inline SystemPrompt wins, then a readable
// SystemPromptFile, then the built-in steering instructions.
func (m *model) autopilotSteeringInstructions() string {
	ar := m.env.AutoPilot
	if s := strings.TrimSpace(ar.SystemPrompt); s != "" {
		return s
	}
	if ar.SystemPromptFile != "" {
		b, err := os.ReadFile(ar.SystemPromptFile)
		if err != nil {
			log.Logger().Warn("autopilot systemPromptFile unreadable; using built-in system prompt",
				zap.String("file", ar.SystemPromptFile), zap.Error(err))
		} else if strings.TrimSpace(string(b)) != "" {
			return string(b)
		}
	}
	return judge.DefaultSteeringInstructions()
}

// autopilotSystemPrompt adds the immutable control-plane policy around the
// customizable steering instructions. App-side steers use the composed prompt
// directly; judge.Judge performs the same composition in
// SetSteeringInstructions.
func (m *model) autopilotSystemPrompt() string {
	return judge.ComposeSystemPrompt(m.autopilotSteeringInstructions())
}

// liveAutopilotConfig returns the synchronized config snapshot for the agent
// goroutine's steer gates. Zero value until the first rebuildAutopilotJudge
// (which runs at agent build, before the agent goroutine starts).
func (m *model) liveAutopilotConfig() setting.AutoPilotSettings {
	if rt := m.autopilot.Load(); rt != nil {
		return rt.cfg
	}
	return setting.AutoPilotSettings{}
}

// autopilotEngaged reports whether AutoPilot is the active permission posture —
// the precondition every steer shares. Steers are the copilot's actions, so
// none fire unless the copilot is actually driving. Combine with the per-steer
// toggle at each gate: `if !m.autopilotEngaged() || !<steer> { return }`.
// The gates run on the agent goroutine, so this reads the posture.
func (m *model) autopilotEngaged() bool {
	return m.env.SessionPermissions.CurrentMode() == setting.ModeAutoPilot
}

// autopilotHandback reports why the copilot gave control back to the user.
func autopilotHandback(detail string) string {
	note := "over to you"
	if detail != "" {
		note += " · " + detail
	}
	return chat.RenderAutopilotNote(note, true)
}

// autopilotWithoutSessionFields returns the config with its per-session fields
// cleared — the copy written to settings.json as the default for new sessions.
// The mission and the inline system prompt belong to the session that set them:
// both ride the transcript and restore on /resume, so editing either in one
// session must never change the default the next session inherits. New sessions
// fall back to the built-in system prompt; a custom prompt or mission travels to
// another session only via export/import. (SystemPromptFile is left intact — the
// panel never sets it; it is the explicit settings.json hook for a persistent
// custom default.)
func autopilotWithoutSessionFields(cfg setting.AutoPilotSettings) setting.AutoPilotSettings {
	shared := cfg.Clone()
	shared.Mission = ""
	shared.MissionState = ""
	shared.SystemPrompt = ""
	return shared
}

// continuationCount counts AutoPilot's continuations: toward the cap ("2/5"),
// or as "step 2" when uncapped, since a bare "2" reads like a cut-off fraction.
func (m *model) continuationCount() string {
	if m.env.AutoPilot.ContinuationsUnlimited() {
		return fmt.Sprintf("step %d", m.autopilotContinuations)
	}
	return fmt.Sprintf("%d/%d", m.autopilotContinuations, m.env.AutoPilot.ResolvedMaxContinuations())
}

// drivingChanged reports whether an edit touched anything beyond Suggest and
// Recap, the switches that work without AutoPilot mode.
func drivingChanged(before, after setting.AutoPilotSettings) bool {
	probe := before
	probe.Steers.Suggest = after.Steers.Suggest
	probe.RecapAfterMinutes = after.RecapAfterMinutes
	return !probe.Equal(after)
}

// persistAutopilotDefault hot-swaps the running judge from m.env.AutoPilot and
// writes the live config — minus the per-session fields (mission, its state and
// the inline system prompt) — to settings.json as the default for new sessions.
// Those ride the transcript, never settings.json, so stripping them here also
// flushes any a settings file might still carry. Callers set m.env.AutoPilot
// first.
func (m *model) persistAutopilotDefault() {
	m.rebuildAutopilotJudge()
	if err := setting.UpdateAutoPilotAt(autopilotWithoutSessionFields(m.env.AutoPilot), setting.ScopeUser); err != nil {
		log.Logger().Warn("persist autopilot default failed", zap.Error(err))
	}
}

// missionRefinePrompt drives the /autopilot Mission editor's ctrl+r action: it
// rewrites the user's draft into a cleaner mission. This authors mission text
// rather than steering the session, so — unlike the five steers — it runs on its
// own prompt, not the shared steering persona. The reply IS the mission, so the
// prompt forbids any preamble or commentary.
const missionRefinePrompt = `You are helping the user craft the mission for an autonomous coding session — the single directive the autopilot copilot will steer toward.

The draft arrives as a JSON payload with a "draft" field; rewrite only that value into a clearer, more complete, self-contained directive: keep their intent and every specific they included, tighten and structure it, and add nothing they did not ask for. If it is already clear, return it largely unchanged.

Return ONLY the mission text — no preamble, no JSON, no quotes, no commentary. Write it as a direct instruction to the agent: concrete, actionable, a few sentences at most.`

// missionRefine rewrites the mission draft into an improved mission. It runs on
// the configured autopilot model (falling back to the session model). Wired into
// the /autopilot panel via SetMissionRefiner.
func (m *model) missionRefine(draft string) (func(context.Context) (string, error), func() (bool, error)) {
	r := m.newAutopilotRequest()
	provider, modelID := m.resolveJudgeModel(m.env.AutoPilot.Model)
	payload, _ := json.Marshal(struct {
		Draft string `json:"draft"`
	}{Draft: draft})
	return func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				r.cancel()
				return "", err
			}
			stop := context.AfterFunc(ctx, r.cancel)
			defer stop()
			if provider == nil {
				return "", fmt.Errorf("no model connected")
			}
			c, err := r.attempt()
			if err != nil {
				return "", err
			}
			resp, err := aside.Complete(r.ctx, provider, llm.CompletionOptions{
				Model: modelID, SystemPrompt: missionRefinePrompt,
				Messages:  []core.Message{core.UserMessage("Mission draft payload (JSON; rewrite only the draft value):\n"+string(payload), nil)},
				MaxTokens: 600,
			}, c)
			if err == nil {
				err = r.ctx.Err()
			}
			if err != nil {
				closeAutopilot(r.take())
				return "", err
			}
			if err := r.take().Finish(context.Background()); err != nil {
				return "", err
			}
			return strings.TrimSpace(resp.Content.Text()), nil
		}, func() (bool, error) {
			// The panel fences editor generations; cancellation still needs error delivery.
			valid := r.owner == m.features.Session && r.id == m.sessionID()
			err := r.ctx.Err()
			r.close()
			return valid, err
		}
}

// ── Advance mission ────────────────────────────────────────────────────

// autopilotTrigger carries the event's evidence and a turn-end result whose
// idle hooks wait for the decision. Start, resume and recovery have no hooks
// to release on handback.
type autopilotTrigger struct {
	event  autopilot.MissionEvent
	result core.Result
	detail string
}

type autopilotDecisionMsg struct {
	request  *autopilotRequest
	trigger  autopilotTrigger
	decision autopilot.Decision
	err      error
	// deferrals counts re-deliveries while a compaction held the session.
	deferrals int
}

func (m *model) continuationPolicy() autopilot.Continuation {
	return autopilot.Continuation{Config: m.env.AutoPilot, Engaged: m.autopilotEngaged(), Used: m.autopilotContinuations}
}

// autopilotContinueCmd asks the copilot whether to auto-continue the finished
// turn. It returns nil (letting the turn go idle normally) when AutoPilot mode
// is off, the TurnEnd steer is off, the budget is spent, the model is missing,
// or the turn ended in a way the copilot must not drive through.
func (m *model) autopilotContinueCmd(result core.Result) tea.Cmd {
	action, situation := m.continuationPolicy().TurnEnd(result.StopReason)
	switch action {
	case autopilot.Ignore:
		return nil
	case autopilot.Pause:
		m.pauseMission()
		return nil
	case autopilot.BudgetHandback:
		m.pauseMission()
		m.conv.AddNotice(autopilotHandback("")) // spent the budget; the ⎿ N/N above says why
		return nil
	}
	cmd := m.autopilotDecideCmd(autopilotTrigger{event: autopilot.MissionTurnEnd, result: result, detail: situation})
	if cmd == nil {
		m.pauseMission()
	}
	return cmd
}

// autopilotKickCmd starts or resumes an idle mission without an opening turn.
func (m *model) autopilotKickCmd(event autopilot.MissionEvent) tea.Cmd {
	if !m.continuationPolicy().CanKick() || m.autopilotDeciding || m.conv.Stream.Active || m.autopilotInputPending() {
		return nil
	}
	return m.autopilotDecideCmd(autopilotTrigger{event: event})
}

func (m *model) autopilotInputPending() bool {
	return strings.TrimSpace(m.userInput.FullValue()) != "" || len(m.userInput.Images.Pending) != 0 ||
		m.userInput.Queue.Len() != 0 || m.pendingMessages.Len() != 0 || !m.pendingMessages.CanDeliver(false)
}

// autopilotDecideCmd shares inference and validation across lifecycle events.
func (m *model) autopilotDecideCmd(trigger autopilotTrigger) tea.Cmd {
	ar := m.env.AutoPilot
	mission := strings.TrimSpace(ar.Mission)
	if ar.MissionState != setting.MissionRunning || mission == "" {
		return nil
	}
	provider, modelID := m.resolveJudgeModel(ar.Model)
	if provider == nil {
		return nil
	}
	in := autopilot.StepContext{Event: trigger.event, Mission: mission, StopReason: trigger.result.StopReason, Detail: trigger.detail}
	if trigger.event != autopilot.MissionStart {
		in.Observations = recentObservations(m.conv.Messages, 3000)
	}
	systemPrompt := m.autopilotSystemPrompt()
	r := m.newAutopilotRequest()
	m.autopilotDeciding = true
	return func() tea.Msg {
		decision, err := decideNextStep(r.ctx, provider, modelID, systemPrompt, in)
		return autopilotDecisionMsg{request: r, trigger: trigger, decision: decision, err: err}
	}
}

// recentObservations keeps the latest bounded observations, oldest
// first. Tool rows earn less space than messages so one log can't displace them.
func recentObservations(messages []core.ChatMessage, budget int) []judge.Observation {
	const turnCap, toolCap = 600, 300
	var rows []judge.Observation
	for i := len(messages) - 1; i >= 0 && budget > 0; i-- {
		msg := messages[i]
		row := judge.Observation{Text: msg.Content}
		limit := turnCap
		switch {
		case msg.ToolResult != nil:
			result := msg.ToolResult
			row.Source, row.Tool, row.IsError = "tool", clipText(result.ToolName, 80), result.IsError
			row.Text, limit = result.Content.Text(), toolCap
		case msg.Role == core.ChatUser && msg.AutopilotNote != "":
			row.Source = "copilot"
		case msg.Role == core.ChatUser && core.IsCompactSummary(msg.Content):
			row.Source, row.Text = "summary", strings.TrimPrefix(msg.Content, core.CompactSummaryPrefix)
		case msg.Role == core.ChatUser:
			row.Source = "user_role"
		case msg.Role == core.ChatAssistant:
			row.Source = "agent"
		default:
			continue
		}
		text := strings.TrimSpace(row.Text)
		if text == "" && !row.IsError {
			continue
		}
		// Charge metadata too, including a fixed allowance for JSON keys so
		// even a stream of empty errors has a bounded row count.
		budget -= 40 + len(row.Source) + len(row.Tool)
		if budget < 0 {
			break
		}
		row.Text = clipText(text, min(limit, budget))
		row.Truncated = row.Text != text
		if row.Text == "" && !row.IsError {
			break
		}
		rows = append(rows, row)
		budget -= len(row.Text)
	}
	slices.Reverse(rows)
	return rows
}

// clipText caps bytes, including zero-width characters and multiline logs.
func clipText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= limit {
		return s
	}
	const ellipsis = "…"
	if limit < len(ellipsis) {
		return ""
	}
	i := (limit - len(ellipsis)) / 2
	for !utf8.RuneStart(s[i]) {
		i--
	}
	j := len(s) - (limit - len(ellipsis) - i)
	for j < len(s) && !utf8.RuneStart(s[j]) {
		j++
	}
	return s[:i] + ellipsis + s[j:]
}

func decideNextStep(ctx context.Context, provider llm.Provider, modelID, systemPrompt string, in autopilot.StepContext) (autopilot.Decision, error) {
	d, err := autopilotSteer(ctx, autopilotInference{
		provider: provider, model: modelID, system: systemPrompt, user: autopilot.StepPrompt(in),
		maxTokens: 400, schema: autopilot.DecisionSchema,
	}, autopilot.ParseDecision)
	if err == nil {
		err = in.ValidateDecision(d)
	}
	if err != nil {
		return autopilot.Decision{}, err
	}
	return d, nil
}

const (
	// autopilotCompactDeferral spaces the re-delivery of a verdict that landed
	// mid-compaction, and autopilotMaxDeferrals bounds the wait (~30s) so a
	// wedged compaction can't leave the verdict circling forever.
	autopilotCompactDeferral = 1 * time.Second
	autopilotMaxDeferrals    = 30
)

// handleAutopilotDecision applies an answer only to the run that asked for it.
func (m *model) handleAutopilotDecision(msg autopilotDecisionMsg) tea.Cmd {
	r := msg.request
	if !m.currentAutopilot(r) {
		r.close()
		return nil
	}
	sameMission := m.sameRunningMission(r)
	policy := m.continuationPolicy()
	kick := msg.trigger.event == autopilot.MissionStart || msg.trigger.event == autopilot.MissionResume
	ready := sameMission && m.autopilot.Load() == r.snapshot && policy.CanKick() && (kick || policy.Config.Steers.TurnEnd) && !m.autopilotInputPending()
	if err := r.ctx.Err(); err != nil {
		msg.err = err
	}
	// Compaction rewrites history, not the plan. Keep a still-current result
	// briefly instead of racing compaction or leaving a running mission idle.
	if ready && msg.err == nil && !m.conv.Stream.Active && m.conv.Compact.Active && msg.deferrals < autopilotMaxDeferrals {
		msg.deferrals++
		return tea.Tick(autopilotCompactDeferral, func(time.Time) tea.Msg { return msg })
	}
	defer r.close()
	m.autopilotRequest = nil
	m.autopilotDeciding = false
	if m.conv.Stream.Active {
		return nil // a new turn owns the lifecycle
	}
	if !sameMission {
		return m.autopilotStandDown(msg.trigger) // do not mutate a replacement mission
	}
	if !ready || m.conv.Compact.Active {
		m.pauseMission()
		if msg.err != nil {
			m.conv.AddNotice(autopilotHandback(widgets.TruncateText(msg.err.Error(), 120)))
		}
		return m.autopilotStandDown(msg.trigger)
	}
	if msg.err == nil {
		switch msg.decision.Action {
		case autopilot.ContinueMission:
			return m.submitAutopilotInstruction(msg.decision.Instruction, r.take(), msg.trigger)
		case autopilot.CompleteMission, autopilot.PauseMission:
			status := setting.MissionPaused
			if msg.decision.Action == autopilot.CompleteMission {
				status = setting.MissionDone
			}
			progress := session.AutopilotProgress{CompletedTurns: m.autopilotContinuations, Status: string(status)}
			if err := r.take().Finish(context.Background(), session.Event{Payload: session.SessionUpdatePayload{
				State: &session.StatePatch{AutopilotProgress: session.SetField(progress)},
			}}); err != nil {
				msg.err = err
			} else if status == setting.MissionDone {
				m.conv.AddNotice(chat.RenderAutopilotNote("mission complete", false))
				m.finishMission()
				return m.autopilotStandDown(msg.trigger)
			}
		}
	}
	m.pauseMission()
	detail := ""
	if msg.err != nil {
		detail = widgets.TruncateText(msg.err.Error(), 120)
	}
	m.conv.AddNotice(autopilotHandback(detail))
	return m.autopilotStandDown(msg.trigger)
}

func (m *model) autopilotStandDown(trigger autopilotTrigger) tea.Cmd {
	if trigger.event != autopilot.MissionTurnEnd {
		return nil
	}
	return m.fireIdleHooksCmd(trigger.result)
}

// ── Recovery: keep an unattended run alive across a failed turn ──────────

// autopilotRecoverMsg fires after the recovery backoff, asking the copilot
// whether the run can resume.
type autopilotRecoverMsg struct {
	failure string
	request *autopilotRequest
}

const (
	// autopilotRecoveryBackoff is multiplied by the attempt number, so a run
	// waits out a brief outage (5s, 10s, 15s) instead of burning its attempts in
	// the same second the provider went down.
	autopilotRecoveryBackoff = 5 * time.Second
)

// autopilotRecoverCmd revives an unattended run whose agent session died on an
// error. Without it one provider failure ends a mission with hours of work left:
// the error notice scrolls past with nobody there to read it, and the session
// sits idle until a human comes back. It waits out a growing backoff, then asks
// the copilot — with the failure as evidence — whether to resume, so a genuinely
// fatal error (bad credentials, a hard rejection) still lands as a handback
// rather than a retry loop.
func (m *model) autopilotRecoverCmd(err error) tea.Cmd {
	var admissionErr *ai.AdmissionError
	var recordingErr *llm.RecordingError
	if errors.As(err, &admissionErr) || errors.As(err, &recordingErr) {
		m.pauseMission()
		return nil
	}
	if err == nil || m.autopilotDeciding {
		return nil
	}
	switch m.continuationPolicy().Recovery(m.autopilotRecoveries) {
	case autopilot.Ignore:
		return nil
	case autopilot.Pause:
		m.pauseMission() // out of attempts: nothing drives it now
		return nil
	}
	if m.autopilotInputPending() {
		m.pauseMission()
		return nil
	}
	m.autopilotRecoveries++
	delay := time.Duration(m.autopilotRecoveries) * autopilotRecoveryBackoff
	failure := clipText(err.Error(), 200)
	m.conv.AddNotice(chat.RenderAutopilotNote(fmt.Sprintf("turn failed · reassessing in %s", delay), true))
	r := m.newAutopilotRequest()
	return tea.Tick(delay, func(time.Time) tea.Msg { return autopilotRecoverMsg{failure: failure, request: r} })
}

// handleAutopilotRecover asks the copilot to resume after a failed turn, unless
// the session already moved on during the backoff.
func (m *model) handleAutopilotRecover(msg autopilotRecoverMsg) tea.Cmd {
	if !m.currentAutopilot(msg.request) {
		msg.request.close()
		return nil
	}
	defer msg.request.close()
	switch {
	case m.conv.Stream.Active || m.autopilotDeciding || !m.sameRunningMission(msg.request):
		return nil
	case msg.request.ctx.Err() != nil:
		m.pauseMission()
		m.conv.AddNotice(autopilotHandback(msg.request.ctx.Err().Error()))
		return nil
	case m.autopilot.Load() != msg.request.snapshot || m.conv.Compact.Active || m.autopilotInputPending() ||
		!m.continuationPolicy().CanKick() || !m.env.AutoPilot.Steers.TurnEnd:
		m.pauseMission()
		return nil
	}
	cmd := m.autopilotDecideCmd(autopilotTrigger{event: autopilot.MissionRecovery, detail: msg.failure})
	if cmd == nil {
		m.pauseMission()
	}
	return cmd
}

// ── /goal: state a goal, hand over the wheel ─────────────────────────────

// startGoal turns a stated goal into a running mission. It is the one-line form
// of the /autopilot panel: the goal becomes the mission, the steers that let the
// copilot drive come on, and the continuation cap is lifted — a goal ends when
// it is met, not when a counter runs out. Deliberately session-scoped: unlike
// saving the panel, it does not rewrite the user's saved defaults, because
// stating a goal is something you do for this session, not a config edit.
//
// Permission is left exactly as configured. It defaults on, and an explicit
// off is a safety choice the copilot has no business overriding just because
// the human named a goal.
func (m *model) startGoal(goal string) tea.Cmd {
	// Remember what the session looked like before the goal took over, so
	// standing it down puts the user's own configuration back rather than
	// leaving the driving set switched on behind them. A second /goal keeps the
	// first snapshot — that is still the pre-goal state.
	if m.beforeGoal == nil {
		before := m.env.AutoPilot.Clone()
		m.beforeGoal = &before
	}
	m.cancelAutopilot() // even the same goal starts a new run
	m.env.AutoPilot.Mission = goal
	m.env.AutoPilot.MissionState = setting.MissionRunning
	m.autopilotContinuations, m.autopilotRecoveries = 0, 0
	m.env.AutoPilot.EngageDriving()
	// The judge is built from the model and steering prompt, neither of which a
	// goal touches — republishing the snapshot is enough.
	m.refreshAutopilotSnapshot()
	m.enterAutoPilotMode()

	// Mid-turn, the running turn owns the session; the TurnEnd steer picks the
	// goal up when it lands. The /goal echo already carries the acknowledgement.
	if m.conv.Stream.Active {
		return nil
	}
	cmd := m.autopilotKickCmd(autopilot.MissionStart)
	if cmd == nil {
		m.pauseMission()
	}
	return cmd
}

// clearGoal drops the goal at the human's request: the configuration /goal
// found comes back and the mission is gone, not merely finished.
func (m *model) clearGoal() {
	if strings.TrimSpace(m.env.AutoPilot.Mission) == "" {
		m.conv.AddNotice("No goal set.")
		return
	}
	m.endMission("", "")
	m.conv.AddNotice(chat.RenderAutopilotNote("goal cleared", true))
}

// finishMission marks the mission done: it stays on record but is never driven
// again, so a finished mission cannot restart itself on the next turn. The
// switches keep the user's settings — the state, not a wind-down of steers,
// is what stops the run. A goal-driven run also rewinds to the configuration
// /goal found, since /goal switched steers on wholesale.
func (m *model) finishMission() {
	m.endMission(m.env.AutoPilot.Mission, setting.MissionDone)
}

// endMission closes out a run, restoring any configuration /goal replaced.
func (m *model) endMission(mission string, state setting.MissionState) {
	if m.beforeGoal != nil {
		m.env.AutoPilot = *m.beforeGoal
		m.beforeGoal = nil
	}
	m.env.AutoPilot.Mission, m.env.AutoPilot.MissionState = mission, state
	m.rebuildAutopilotJudge()
}

// pauseMission hands a running mission back to the human: it resumes only when
// they accept the resume offer.
func (m *model) pauseMission() {
	if m.env.AutoPilot.MissionState == setting.MissionRunning {
		m.env.AutoPilot.MissionState = setting.MissionPaused
		m.refreshAutopilotSnapshot()
	}
}

// missionOfferVisible reports whether the idle composer offers to start a
// ready mission or resume a paused one.
func (m *model) missionOfferVisible() bool {
	ar := m.env.AutoPilot
	if ar.MissionState != "" && ar.MissionState != setting.MissionPaused {
		return false
	}
	return strings.TrimSpace(ar.Mission) != "" && m.autopilotEngaged() && !m.autopilotOfferDismissed &&
		!m.conv.Stream.Active && !m.autopilotDeciding && m.userInput.Textarea.Value() == ""
}

// applyAutopilotConfig takes a saved panel config. Where the mission's run
// stands is the session's, not the panel's (a run may have moved on while the
// panel was open): a changed mission starts over, an unchanged one keeps its live
// state.
func (m *model) applyAutopilotConfig(cfg setting.AutoPilotSettings) {
	live := m.env.AutoPilot
	cfg = cfg.Clone()
	cfg.MissionState = live.MissionState
	if strings.TrimSpace(cfg.Mission) != strings.TrimSpace(live.Mission) {
		cfg.MissionState = "" // not started
		m.autopilotContinuations = 0
		m.beforeGoal = nil // the goal it guarded is gone
	}
	m.env.AutoPilot = cfg
	m.autopilotOfferDismissed = false
}

// startMission accepts the offer: an unstarted mission starts a fresh run, a paused
// one picks up where it stopped (with a fresh budget only if it ran out).
func (m *model) startMission() tea.Cmd {
	if cfg := m.env.AutoPilot; cfg.MissionState != "" && cfg.MissionState != setting.MissionPaused {
		return nil
	}
	used, resuming := m.continuationPolicy().StartBudget()
	m.autopilotContinuations = used
	m.env.AutoPilot.MissionState = setting.MissionRunning
	m.refreshAutopilotSnapshot()
	event := autopilot.MissionStart
	if resuming {
		event = autopilot.MissionResume
	}
	cmd := m.autopilotKickCmd(event)
	if cmd == nil {
		// Nothing could open it (no model, or a decision already in flight):
		// leave it waiting rather than running with nothing driving it.
		m.pauseMission()
		return nil
	}
	if resuming {
		m.conv.AddNotice(chat.RenderAutopilotNote("mission resumed", false))
	} else {
		m.conv.AddNotice(chat.RenderAutopilotNote("mission started", false))
	}
	return cmd
}

// autopilotInference is one steer's LLM round trip: the prompt pair, the reply
// budget, and where to send it.
type autopilotInference struct {
	provider  llm.Provider
	model     string
	system    string
	user      string
	maxTokens int
	schema    *ai.Schema
	recording *session.Completion
}

const (
	// autopilotSteerAttempts is how many times a steer inference is tried before
	// the copilot gives up on it. An unattended run is only as long-lived as its
	// steers: a network blip or a model that answered in prose instead of JSON
	// would otherwise end a mission that had hours of work left.
	autopilotSteerAttempts = 3
)

// autopilotSteerBackoff spaces the retries, multiplied by the attempt number.
// Short — all attempts share the caller's one 60s budget. A var so tests can
// exercise the retry path without sleeping through it.
var autopilotSteerBackoff = 2 * time.Second

// autopilotSteer runs a steer inference and parses its reply, retrying the whole
// round trip. Transport failure and an unparseable answer are retried alike:
// both are transient at this layer, and the parse is where a well-behaved model
// occasionally slips. A transport error that will not fix itself (bad
// credentials, an unknown model) returns at once rather than spending the
// attempts on it. Returns the last error once the attempts are spent.
func autopilotSteer[T any](ctx context.Context, call autopilotInference, parse func(string) (T, error)) (T, error) {
	var zero T
	var err error
	for attempt := 1; ; attempt++ {
		var content string
		var retryFloor time.Duration
		r, _ := ctx.Value(autopilotRequestKey{}).(*autopilotRequest)
		call.recording, err = r.attempt()
		if err != nil {
			return zero, err
		}
		if content, err = autopilotComplete(ctx, call); err == nil {
			var out T
			if out, err = parse(content); err == nil {
				return out, nil
			}
		} else {
			var recordingErr *llm.RecordingError
			var admissionErr *ai.AdmissionError
			if errors.As(err, &recordingErr) || errors.As(err, &admissionErr) || !ai.IsRetryable(err) {
				if r != nil {
					if closeErr := r.take().Close(); closeErr != nil {
						err = errors.Join(err, &llm.RecordingError{Err: closeErr})
					}
				}
				return zero, err
			}
			retryFloor = ai.RetryAfter(err)
		}
		if closeErr := call.recording.Close(); closeErr != nil {
			return zero, &llm.RecordingError{Err: closeErr}
		}
		if r != nil {
			r.take()
		}
		if attempt >= autopilotSteerAttempts {
			return zero, err
		}
		if waitErr := autopilotSteerWait(ctx, attempt, retryFloor); waitErr != nil {
			return zero, err
		}
	}
}

// autopilotSteerWait spaces two steer attempts. A provider that said when to
// come back gets the shared agent backoff, which floors the wait at its hint;
// otherwise — a model that answered unusably, a failure with no hint — a short
// flat pause is enough, and keeps the delay predictable.
func autopilotSteerWait(ctx context.Context, attempt int, retryFloor time.Duration) error {
	if retryFloor > 0 {
		return core.BackoffSleep(ctx, attempt, retryFloor)
	}
	delay := time.Duration(attempt) * autopilotSteerBackoff
	if delay <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

// autopilotComplete runs one single-user-message completion and returns the
// trimmed reply — the shared shape of the copilot's steer inferences.
func autopilotComplete(ctx context.Context, call autopilotInference) (string, error) {
	resp, err := aside.Complete(ctx, call.provider, llm.CompletionOptions{
		Model:        call.model,
		SystemPrompt: call.system,
		Messages:     []core.Message{core.UserMessage(call.user, nil)},
		MaxTokens:    call.maxTokens,
		Schema:       call.schema,
	}, call.recording)
	if err != nil {
		return "", err
	}
	return judge.OutputText(ctx, resp)
}
