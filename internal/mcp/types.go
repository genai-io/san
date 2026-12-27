// Package mcp manages the MCP servers San is configured with and exposes what
// they advertise to the agent loop. Reaching one, and the protocol spoken to it,
// are sdk-go's — see client.go.
package mcp

// TransportType defines the type of MCP transport
type TransportType string

const (
	TransportSTDIO TransportType = "stdio"
	TransportHTTP  TransportType = "http"
	TransportSSE   TransportType = "sse"
)

// Scope defines where the MCP configuration is stored
type Scope string

const (
	ScopeUser    Scope = "user"    // ~/.san/mcp.json (global)
	ScopeProject Scope = "project" // ./.san/mcp.json (team shared)
	ScopeLocal   Scope = "local"   // ./.san/mcp.local.json (personal, git-ignored)
)

// ServerConfig represents an MCP server configuration
type ServerConfig struct {
	// Name is the unique identifier for this server
	Name string `json:"name,omitempty"`

	// Type is the transport type (stdio, http, sse). Default is stdio.
	Type TransportType `json:"type,omitempty"`

	// STDIO transport fields
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`

	// HTTP/SSE transport fields
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`

	// Scope indicates where this config was loaded from
	Scope Scope `json:"-"`
	// CWD is the host-owned subprocess directory, never persisted as configuration.
	CWD string `json:"-"`
}

// GetType returns the transport type, defaulting to stdio if not set
func (c *ServerConfig) GetType() TransportType {
	if c.Type == "" {
		if c.URL != "" {
			return TransportHTTP
		}
		return TransportSTDIO
	}
	return c.Type
}

// MCPConfig represents the mcp.json configuration file format
type MCPConfig struct {
	MCPServers map[string]ServerConfig `json:"mcpServers"`
}

// MCPTool represents a tool exposed by an MCP server
type MCPTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"inputSchema,omitempty"`
}

// ToolResult represents the result of calling an MCP tool
type ToolResult struct {
	Content []ToolResultContent `json:"content,omitempty"`
	IsError bool                `json:"isError,omitempty"`
}

// ToolResultContent represents a content item in a tool result
type ToolResultContent struct {
	Type string `json:"type"` // "text", "image", "resource"
	Text string `json:"text,omitempty"`
	// Additional fields for other content types
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// ServerStatus represents the current status of an MCP server connection
type ServerStatus string

const (
	StatusDisconnected ServerStatus = "disconnected"
	StatusConnecting   ServerStatus = "connecting"
	StatusConnected    ServerStatus = "connected"
	StatusError        ServerStatus = "error"
)

// MCPResource represents a static resource exposed by an MCP server.
type MCPResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// MCPResourceTemplate represents a parameterized resource URI template.
type MCPResourceTemplate struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// MCPResourceContent represents one content block returned by reading an MCP resource.
type MCPResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     []byte `json:"blob,omitempty"`
}

// MCPPromptArgument describes an argument accepted by an MCP prompt.
type MCPPromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// MCPPrompt represents a prompt template exposed by an MCP server.
type MCPPrompt struct {
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Arguments   []MCPPromptArgument `json:"arguments,omitempty"`
}

// MCPPromptMessage represents one rendered message returned by GetPrompt.
type MCPPromptMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// MCPPromptResult represents the rendered prompt returned by GetPrompt.
type MCPPromptResult struct {
	Description string             `json:"description,omitempty"`
	Messages    []MCPPromptMessage `json:"messages,omitempty"`
}

// ServerResource pairs an MCPResource with the owning server name.
type ServerResource struct {
	Server string `json:"server"`
	MCPResource
}

// ServerResourceTemplate pairs an MCPResourceTemplate with the owning server name.
type ServerResourceTemplate struct {
	Server string `json:"server"`
	MCPResourceTemplate
}

// ServerPrompt pairs an MCPPrompt with the owning server name.
type ServerPrompt struct {
	Server string `json:"server"`
	MCPPrompt
}

// MCPSkillResource describes one file in a SEP-2640 skill manifest.
type MCPSkillResource struct {
	URI      string         `json:"uri"`
	Digest   string         `json:"digest,omitempty"`
	Size     int64          `json:"size,omitempty"`
	MimeType string         `json:"mimeType,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// MCPSkill represents a SEP-2640 skill exposed by an MCP server.
type MCPSkill struct {
	URI          string             `json:"uri"`
	Name         string             `json:"name"`
	Description  string             `json:"description,omitempty"`
	AllowedTools []string           `json:"allowedTools,omitempty"`
	ArgumentHint string             `json:"argumentHint,omitempty"`
	Resources    []MCPSkillResource `json:"resources,omitempty"`
	Meta         map[string]any     `json:"_meta,omitempty"`
}

// ServerSkill pairs an MCPSkill with the owning server name.
type ServerSkill struct {
	Server string `json:"server"`
	MCPSkill
}

// Server represents a connected MCP server with its current state
type Server struct {
	Config            ServerConfig          `json:"config"`
	Status            ServerStatus          `json:"status"`
	Error             string                `json:"error,omitempty"`
	Tools             []MCPTool             `json:"tools,omitempty"`
	Resources         []MCPResource         `json:"resources,omitempty"`
	ResourceTemplates []MCPResourceTemplate `json:"resourceTemplates,omitempty"`
	Prompts           []MCPPrompt           `json:"prompts,omitempty"`
	Skills            []MCPSkill            `json:"skills,omitempty"`
	ResourceCount     int                   `json:"resourceCount,omitempty"`
	PromptCount       int                   `json:"promptCount,omitempty"`
	SkillCount        int                   `json:"skillCount,omitempty"`
}
