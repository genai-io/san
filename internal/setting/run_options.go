package setting

const (
	DeskModeAuto = ""
	DeskModeJoin = "join"
	DeskModeOff  = "off"
	DeskModeHost = "host"
)

// RunOptions configures the interactive host.
type RunOptions struct {
	Prompt    string // initial prompt for interactive TUI
	Model     string // --model override (model, provider/model, or provider:auth/model)
	PluginDir string
	Persona   string // persona name to activate on startup
	Continue  bool   // resume most recent session
	Resume    bool   // open session selector or resume by ID
	ResumeID  string // specific session ID to resume
	NoSession bool   // run with an ephemeral in-memory session store (no disk writes)
	DeskMode  string // "", "join", "off", or "host"
	DeskAs    string // optional preferred member name in Desk
	Version   string // build version of the running binary, for the background auto-update
}
