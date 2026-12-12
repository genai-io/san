package judge

// Intent is set by the host, never inferred from user-role transcript entries.
// Only running missions carry goal text. Neither field is a permission grant.
type Intent struct {
	MissionState     string `json:"missionState,omitempty"`
	Mission          string `json:"mission,omitempty"`
	UserRequest      string `json:"userRequest,omitempty"`
	RequestTruncated bool   `json:"requestTruncated,omitempty"`
}

// Observation preserves message boundaries even when tool output spans lines.
// Source describes provenance, not authority.
type Observation struct {
	Source    string `json:"source"`
	Tool      string `json:"tool,omitempty"`
	Text      string `json:"text"`
	IsError   bool   `json:"isError,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}
