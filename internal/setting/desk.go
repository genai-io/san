package setting

import (
	"os"
	"strings"
)

type DeskSettings struct {
	AutoJoin *bool `json:"autoJoin,omitempty"`
}

func (d DeskSettings) Clone() DeskSettings {
	d.AutoJoin = clonePtr(d.AutoJoin)
	return d
}

func mergeDesk(base, overlay DeskSettings) DeskSettings {
	return DeskSettings{
		AutoJoin: coalescePtr(overlay.AutoJoin, base.AutoJoin),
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
