package setting

import (
	"os"
	"strings"
)

type DeskAutonomy string

const (
	DeskAutonomyManual DeskAutonomy = "manual"
	DeskAutonomyAssist DeskAutonomy = "assist"
	DeskAutonomyAuto   DeskAutonomy = "auto"
)

func ParseDeskAutonomy(raw string) (DeskAutonomy, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "manual":
		return DeskAutonomyManual, true
	case "assist", "assistant":
		return DeskAutonomyAssist, true
	case "auto", "autopilot", "autonomous":
		return DeskAutonomyAuto, true
	default:
		return "", false
	}
}

type DeskTerminalScope string

const (
	DeskTerminalScopeAll     DeskTerminalScope = "all"
	DeskTerminalScopeCurrent DeskTerminalScope = "current"
)

func ParseDeskTerminalScope(raw string) (DeskTerminalScope, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return DeskTerminalScopeAll, true
	case "current", "session":
		return DeskTerminalScopeCurrent, true
	default:
		return "", false
	}
}

type DeskTerminalSettings struct {
	Enabled *bool    `json:"enabled,omitempty"`
	Scope   string   `json:"scope,omitempty"`
	Agents  []string `json:"agents,omitempty"`
}

func (t DeskTerminalSettings) Clone() DeskTerminalSettings {
	t.Enabled = clonePtr(t.Enabled)
	if len(t.Agents) > 0 {
		t.Agents = append([]string(nil), t.Agents...)
	}
	return t
}

func mergeDeskTerminal(base, overlay DeskTerminalSettings) DeskTerminalSettings {
	scope := base.Scope
	if strings.TrimSpace(overlay.Scope) != "" {
		scope = overlay.Scope
	}
	agents := base.Agents
	if len(overlay.Agents) > 0 {
		agents = overlay.Agents
	}
	if len(agents) > 0 {
		agents = append([]string(nil), agents...)
	}
	return DeskTerminalSettings{
		Enabled: coalescePtr(overlay.Enabled, base.Enabled),
		Scope:   scope,
		Agents:  agents,
	}
}

type DeskSettings struct {
	AutoJoin *bool                `json:"autoJoin,omitempty"`
	Autonomy string               `json:"autonomy,omitempty"`
	Terminal DeskTerminalSettings `json:"terminal,omitzero"`
}

func (d DeskSettings) Clone() DeskSettings {
	d.AutoJoin = clonePtr(d.AutoJoin)
	d.Terminal = d.Terminal.Clone()
	return d
}

func mergeDesk(base, overlay DeskSettings) DeskSettings {
	autonomy := base.Autonomy
	if strings.TrimSpace(overlay.Autonomy) != "" {
		autonomy = overlay.Autonomy
	}
	return DeskSettings{
		AutoJoin: coalescePtr(overlay.AutoJoin, base.AutoJoin),
		Autonomy: autonomy,
		Terminal: mergeDeskTerminal(base.Terminal, overlay.Terminal),
	}
}

func (s *Settings) DeskAutoJoin() bool {
	if raw, ok := os.LookupEnv("SAN_DESK"); ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off", "":
			return false
		}
	}
	if s == nil {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil || s.data.Desk.AutoJoin == nil {
		return true
	}
	return *s.data.Desk.AutoJoin
}

func (s *Settings) DeskAutonomy() DeskAutonomy {
	if raw, ok := os.LookupEnv("SAN_DESK_AUTONOMY"); ok {
		if parsed, valid := ParseDeskAutonomy(raw); valid {
			return parsed
		}
	}
	if s == nil {
		return DeskAutonomyManual
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return DeskAutonomyManual
	}
	if parsed, valid := ParseDeskAutonomy(s.data.Desk.Autonomy); valid {
		return parsed
	}
	return DeskAutonomyManual
}

func (s *Settings) DeskTerminalEnabled() bool {
	if raw, ok := os.LookupEnv("SAN_DESK_TERMINAL"); ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off", "":
			return false
		}
	}
	if s == nil {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil || s.data.Desk.Terminal.Enabled == nil {
		return true
	}
	return *s.data.Desk.Terminal.Enabled
}

func (s *Settings) DeskTerminalScope() DeskTerminalScope {
	if raw, ok := os.LookupEnv("SAN_DESK_TERMINAL_SCOPE"); ok {
		if parsed, valid := ParseDeskTerminalScope(raw); valid {
			return parsed
		}
	}
	if s == nil {
		return DeskTerminalScopeAll
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return DeskTerminalScopeAll
	}
	if parsed, valid := ParseDeskTerminalScope(s.data.Desk.Terminal.Scope); valid {
		return parsed
	}
	return DeskTerminalScopeAll
}

func (s *Settings) DeskTerminalAgents() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil || len(s.data.Desk.Terminal.Agents) == 0 {
		return nil
	}
	return append([]string(nil), s.data.Desk.Terminal.Agents...)
}
