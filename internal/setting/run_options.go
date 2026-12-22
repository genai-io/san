package setting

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
	Desk      bool   // join Desk on startup
	NoDesk    bool   // skip Desk auto-join for this session
	DeskAs    string // optional preferred member name in Desk
	DeskHost  bool   // run as the Desk control-room host (san desk)
	Version   string // build version of the running binary, for the background auto-update
}
