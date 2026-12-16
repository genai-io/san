// TUI session resume validation and history restoration.
package tuilegacy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/fs"
)

// resumeDirectory reports whether resuming in the original workspace needs a new execution CWD.
func resumeDirectory(history session.Projection, requested string) (bool, error) {
	initial := history.Identity().InitialCWD
	if saved := history.State().ExecutionCWD; saved != nil {
		err := session.ValidateResumeDirectory(*saved, requested)
		if err != nil && initial != "" && session.ValidateResumeDirectory(initial, requested) == nil {
			return true, nil
		}
		return false, err
	}
	return false, session.ValidateResumeDirectory(initial, requested)
}

// parseResumeTarget splits "<session-id>[@<seq>]" into session ID and
// optional target branch head seq (0 means use the session's persisted head).
func parseResumeTarget(raw string) (string, uint64, error) {
	id, seqText, hasAt := strings.Cut(raw, "@")
	if !hasAt {
		return raw, 0, nil
	}
	seq, err := strconv.ParseUint(seqText, 10, 64)
	if err != nil || seq == 0 {
		return "", 0, fmt.Errorf("invalid branch seq %q in %q", seqText, raw)
	}
	return id, seq, nil
}

func (m *model) loadSessionByID(raw string) error {
	id, targetHead, err := parseResumeTarget(raw)
	if err != nil {
		return err
	}
	if err := m.ensureSessionStore(); err != nil {
		return err
	}
	if err := m.StopAgentRuntime(); err != nil {
		return err
	}
	if m.workerMu != nil {
		m.workerMu.Lock()
		defer m.workerMu.Unlock()
	}
	history, err := m.features.SessionStore.Read(context.Background(), id)
	if err != nil {
		return err
	}
	if targetHead != 0 {
		history, err = history.SnapshotAt(targetHead)
		if err != nil {
			return err
		}
	}
	if _, err := resumeDirectory(history, m.env.CWD); err != nil {
		return err
	}
	// Validate presentation metadata before changing the selected owner too.
	if _, err := m.features.SessionStore.Attrs(context.Background(), id); err != nil {
		return err
	}
	if _, _, err := m.resolveSessionModel(history); err != nil {
		return err
	}
	opened := m.features.Session
	reuse := opened != nil && opened.ID() == id && opened.Err() == nil
	if !reuse {
		if opened != nil && opened.ID() == id {
			if m.features.Hook != nil {
				m.features.Hook.Shutdown()
			}
			if err := opened.Close(); err != nil {
				return err
			}
		}
		opened, err = m.features.SessionStore.Open(context.Background(), id)
		if err != nil {
			return err
		}
	}
	if targetHead != 0 {
		if err := opened.SwitchBranch(context.Background(), targetHead); err != nil {
			if !reuse {
				return errors.Join(err, opened.Close())
			}
			return err
		}
	}
	history = opened.Snapshot()
	resetCWD, err := resumeDirectory(history, m.env.CWD)
	if err == nil {
		_, _, err = m.resolveSessionModel(history)
	}
	if err == nil && resetCWD {
		err = opened.Append(context.Background(), session.Event{Payload: session.SessionUpdatePayload{State: &session.StatePatch{ExecutionCWD: session.SetField(m.env.CWD)}}})
		history = opened.Snapshot()
	}
	if err != nil {
		if !reuse {
			return errors.Join(err, opened.Close())
		}
		return err
	}
	if reuse && m.features.Hook != nil {
		oldHooks := m.features.Hook
		next := oldHooks.ForSession(opened.ID(), m.env.CWD, opened.Path())
		oldHooks.Shutdown()
		m.features.Hook = next
		apphook.Bind(next, m.env.LLMProvider, opened, m.env.GetModelID())
		m.configureAsyncHookCallback()
		m.wireTaskLifecycle(next)
	}
	if err := m.replaceSession(opened); err != nil {
		return err
	}
	fs.ResetFileViews()
	m.env.FileCache.Clear()
	if err := m.restoreHistory(history); err != nil {
		return err
	}
	m.env.ResetContextDisplay()
	m.ReconfigureAgentTool()
	if m.resumeInstructionsChanged(history) {
		m.addResumeNotice("Resumed with updated model instructions.")
	}
	return nil
}

func (m *model) resumeInstructionsChanged(history session.Projection) bool {
	saved := history.Instructions()
	stable := make(map[string]session.InstructionSection, len(saved))
	for _, section := range saved {
		if section.Slot != int(core.SlotEnvironment) {
			stable[section.Name] = section.InstructionSection
		}
	}
	if len(stable) == 0 {
		return false
	}
	for _, section := range m.promptParams().System().Sections() {
		if section.Slot == core.SlotEnvironment {
			continue
		}
		if text := section.Render(); text != "" {
			if stable[section.Name] != (session.InstructionSection{Content: text, Slot: int(section.Slot)}) {
				return true
			}
			delete(stable, section.Name)
		}
	}
	return len(stable) != 0
}

func (m *model) resolveSessionModel(history session.Projection) (llm.Provider, *llm.CurrentModelInfo, error) {
	config := history.Config()
	provider := m.env.LLMProvider
	info := &llm.CurrentModelInfo{}
	if m.env.CurrentModel != nil {
		*info = *m.env.CurrentModel
	}
	var store *llm.Store
	if m.features.LLM != nil {
		store = m.features.LLM.Store()
	}
	if saved := config.Provider; saved != nil && *saved != "" {
		savedPID, savedAuth := llm.ParseProviderKey(*saved)
		if savedAuth == "" && store != nil {
			savedAuth = store.ConnectionAuthMethod(savedPID)
		}
		curMatches := false
		if provider != nil {
			curPID, curAuth := llm.ParseProviderKey(provider.Name())
			if curAuth == "" && store != nil {
				curAuth = store.ConnectionAuthMethod(curPID)
			}
			curMatches = curPID == savedPID && (savedAuth == "" || curAuth == "" || curAuth == savedAuth)
		}
		if !curMatches {
			if m.features.LLM == nil {
				return nil, nil, fmt.Errorf("cannot resume provider %q without connection settings", *saved)
			}
			var resolved llm.Provider
			var err error
			if savedAuth != "" && store != nil && store.IsConnected(savedPID, savedAuth) {
				resolved, err = llm.GetProvider(context.Background(), savedPID, savedAuth)
			}
			if resolved == nil {
				resolved, err = llm.NewProviderPool(store).Resolve(context.Background(), savedPID)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("cannot resume provider %q: %w", *saved, err)
			}
			provider = resolved
		}
	}
	if provider != nil {
		pid, auth := llm.ParseProviderKey(provider.Name())
		if auth == "" && store != nil {
			auth = store.ConnectionAuthMethod(pid)
		}
		if auth != "" || info.Provider != pid {
			info.AuthMethod = auth
		}
		info.Provider = pid
	}
	if saved := config.Model; saved != nil {
		info.ModelID = *saved
	}
	return provider, info, nil
}

func (m *model) restoreHistory(history session.Projection) error {
	provider, info, err := m.resolveSessionModel(history)
	if err != nil {
		return err
	}
	attrs, err := m.features.SessionStore.Attrs(context.Background(), history.SessionID())
	if err != nil {
		return err
	}
	m.env.LLMProvider, m.env.CurrentModel = provider, info
	if m.features.LLM != nil {
		m.features.LLM.SetProvider(provider)
		m.features.LLM.SetCurrentModel(info)
	}
	apphook.Bind(m.features.Hook, provider, m.features.Session, info.ModelID)
	m.resetRecap()
	m.conv.Messages = m.features.SessionStore.ChatRows(history)
	m.earlyNotices = nil
	active := history.Messages()
	m.features.Agent.SetMessages(active)
	m.features.Reminder.RestoreHistory(active)
	m.conv.CommittedCount = 0
	m.env.SessionName = attrs.Title
	state, config := history.State(), history.Config()
	if m.env.SessionName == "" && state.Title != nil {
		m.env.SessionName = *state.Title
	}
	m.setTrackerStorageDir("")
	m.initTaskStorage(history.SessionID())
	m.features.Tracker.Reset()
	if state.Todos != nil {
		m.features.Tracker.Import(*state.Todos)
	}
	m.beforeGoal = nil
	m.env.AutoPilot = autopilotWithoutSessionFields(m.features.Setting.Snapshot().AutoPilot)
	if config.AutopilotPolicy != nil {
		m.env.AutoPilot = config.AutopilotPolicy.Settings.Clone()
	}
	m.autopilotContinuations = 0
	if state.AutopilotProgress != nil {
		m.autopilotContinuations = state.AutopilotProgress.CompletedTurns
		m.env.AutoPilot.MissionState = setting.MissionState(state.AutopilotProgress.Status)
	}
	if m.env.AutoPilot.MissionState == setting.MissionRunning {
		m.env.AutoPilot.MissionState = setting.MissionPaused
	}
	m.rebuildAutopilotJudge()
	if generation := config.GenerationOptions; generation != nil {
		m.env.ThinkingEffort = string(generation.Effort)
	}
	membershipJSON := ""
	if hint := state.GroupHint; hint != nil {
		data, _ := json.Marshal(membership{Group: hint.GroupID, Name: hint.MemberID})
		membershipJSON = string(data)
	}
	savedMode := ""
	if config.Mode != nil {
		savedMode = *config.Mode
	}
	if mode := resumeOperationMode(savedMode, m.env.OperationMode); mode != m.env.OperationMode {
		m.env.OperationMode = mode
		m.applyOperationMode()
	}
	m.rejoinGroup(membershipJSON)
	unfinished := history.Unfinished()
	if len(unfinished.Inferences) > 0 {
		m.addResumeNotice(fmt.Sprintf("Resumed with %d unfinished model call(s); no response was committed and no call was retried.", len(unfinished.Inferences)))
	}
	for _, call := range unfinished.NeverRan {
		m.addResumeNotice("Tool call " + call + " did not pass its permission gate; it was not run.")
	}
	for _, call := range unfinished.Unknown {
		m.addResumeNotice("Tool call " + call + " was allowed but has no committed completion; its outcome is unknown and it was not retried.")
	}
	return nil
}

// Resume status is presentation only, not a durable annotation or model input.
func (m *model) addResumeNotice(text string) {
	m.conv.Messages = append(m.conv.Messages, core.ChatMessage{Role: core.ChatNotice, Content: text})
}
