package tuilegacy

import (
	"strings"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/setting"
)

// intent never promotes a saved goal or user-role history to a live request.
func (rt *autopilotSnapshot) intent() judge.Intent {
	const requestBudget = 2048
	intent := judge.Intent{UserRequest: clipText(rt.userRequest, requestBudget), RequestTruncated: len(rt.userRequest) > requestBudget}
	if text := strings.TrimSpace(rt.cfg.Mission); text != "" {
		intent.MissionState = string(rt.cfg.MissionState)
		switch rt.cfg.MissionState {
		case setting.MissionRunning:
			intent.Mission = text
		case "":
			intent.MissionState = "ready"
		}
	}
	return intent
}

// Publish before SendInput: the agent can request a decision immediately.
// A notification within a turn must not replace the user's constraints.
func (m *model) sendAgentInput(p pendingMessage) error {
	if m.autopilot == nil {
		return m.features.Agent.SendInput(p)
	}
	previous := m.autopilot.Load()
	if p.UserRequest != "" && !p.Synthetic && p.Source == nil {
		m.setUserRequest(strings.TrimSpace(p.UserRequest))
	} else if !m.conv.Stream.Active || p.FromUser {
		m.setUserRequest("")
	}
	if err := m.features.Agent.SendInput(p); err != nil {
		if m.conv.Stream.Active && previous != nil && previous.sessionID == m.sessionID() {
			m.setUserRequest(previous.userRequest)
		} else {
			m.setUserRequest("")
		}
		return err
	}
	return nil
}

func (m *model) setUserRequest(text string) {
	if m.autopilot == nil {
		return
	}
	rt := m.autopilot.Load()
	if rt != nil && rt.sessionID == m.sessionID() && text != rt.userRequest {
		next := *rt
		next.userRequest = text
		m.autopilot.Store(&next)
	}
}
