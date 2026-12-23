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
	case "manual", "silent", "passive", "off":
		return DeskAutonomyManual, true
	case "assist", "assisted", "advisor":
		return DeskAutonomyAssist, true
	case "auto", "orchestrator":
		return DeskAutonomyAuto, true
	default:
		return "", false
	}
}

type DeskSettings struct {
	AutoJoin *bool  `json:"autoJoin,omitempty"`
	Autonomy string `json:"autonomy,omitempty"`
}

func (d DeskSettings) Clone() DeskSettings {
	d.AutoJoin = clonePtr(d.AutoJoin)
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
