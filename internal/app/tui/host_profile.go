package tui

import "strings"

// runtimeProfile declares which Host features, UI chrome, background loops,
// and slash commands are active for the current operating role.
type runtimeProfile struct {
	GhostSuggestions  bool
	AutoRecap         bool
	AutoMemory        bool
	AutoSkill         bool
	AutopilotMission  bool
	GitBar            bool
	ScreenModeToggle  bool
	FileAtSuggest     bool
	PeerGroupMember   bool
	ValidateResumeCWD bool
	DeskSessionStore  bool

	disabledCommands map[string]string
}

var (
	defaultRuntimeProfile = runtimeProfile{
		GhostSuggestions:  true,
		AutoRecap:         true,
		AutoMemory:        true,
		AutoSkill:         true,
		AutopilotMission:  true,
		GitBar:            true,
		ScreenModeToggle:  true,
		FileAtSuggest:     true,
		PeerGroupMember:   true,
		ValidateResumeCWD: true,
	}

	deskRuntimeProfile = runtimeProfile{
		DeskSessionStore: true,
		disabledCommands: map[string]string{
			"recap":      "Recap is disabled in san desk — use /brief for a live overview of all sessions.",
			"group":      "/group is for peer sessions — in san desk, use /link and /unlink to orchestrate groups.",
			"goal":       "/goal is for single-session missions — in san desk, use /autonomy and DeskWatch to coordinate sessions.",
			"autopilot":  "/autopilot mission config is disabled in san desk — use /autonomy manual|assist|auto.",
			"memory":     "Project auto-memory is disabled in san desk because Desk spans multiple repositories.",
			"reflect":    "Background reflection (auto-memory, auto-skill, auto-recap) is disabled in san desk.",
			"reflection": "Background reflection (auto-memory, auto-skill, auto-recap) is disabled in san desk.",
			"init":       "/init is for single-repository coding sessions, not san desk.",
			"mode":       "san desk stays in fullscreen mode for the sticky DeskBar and page switching.",
		},
	}
)

func (h *Host) activeProfile() *runtimeProfile {
	if h != nil && h.isDeskHost() {
		return &deskRuntimeProfile
	}
	return &defaultRuntimeProfile
}

func (p *runtimeProfile) commandDisabled(name string) bool {
	if p == nil || len(p.disabledCommands) == 0 {
		return false
	}
	_, disabled := p.disabledCommands[normalizeSlashCommandName(name)]
	return disabled
}

func (p *runtimeProfile) disabledCommandReason(name string) string {
	if p == nil || len(p.disabledCommands) == 0 {
		return ""
	}
	return p.disabledCommands[normalizeSlashCommandName(name)]
}

func normalizeSlashCommandName(name string) string {
	name = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(name), "/"))
	if head, _, ok := strings.Cut(name, " "); ok {
		name = head
	}
	return name
}
