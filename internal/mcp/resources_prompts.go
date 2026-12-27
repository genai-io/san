package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	// Host-level MCP resource tools (aligned with MCP's application-controlled
	// resource model and Claude Code's ListMcpResources / ReadMcpResource).
	ToolListMcpResources = "ListMcpResources"
	ToolReadMcpResource  = "ReadMcpResource"
)

// IsMCPResourceTool reports whether name is one of San's host-level MCP
// resource tools.
func IsMCPResourceTool(name string) bool {
	return name == ToolListMcpResources || name == ToolReadMcpResource
}

// Resources returns all static resources across connected MCP servers.
func (r *ServerSet) Resources() []ServerResource {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var out []ServerResource
	for serverName, client := range r.clients {
		if !client.IsConnected() {
			continue
		}
		for _, res := range client.CachedResources() {
			out = append(out, ServerResource{Server: serverName, MCPResource: res})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].URI < out[j].URI
	})
	return out
}

// ResourceTemplates returns all URI templates across connected MCP servers.
func (r *ServerSet) ResourceTemplates() []ServerResourceTemplate {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var out []ServerResourceTemplate
	for serverName, client := range r.clients {
		if !client.IsConnected() {
			continue
		}
		for _, tmpl := range client.CachedResourceTemplates() {
			out = append(out, ServerResourceTemplate{Server: serverName, MCPResourceTemplate: tmpl})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].URITemplate < out[j].URITemplate
	})
	return out
}

// HasResources reports whether any connected MCP server advertises static
// resources, resource URI templates, or SEP-2640 skill reference resources.
func (r *ServerSet) HasResources() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, client := range r.clients {
		if !client.IsConnected() {
			continue
		}
		if len(client.CachedResources()) > 0 || len(client.CachedResourceTemplates()) > 0 || hasSkillReferenceResources(client.CachedSkills()) {
			return true
		}
	}
	return false
}

func hasSkillReferenceResources(skills []MCPSkill) bool {
	for _, sk := range skills {
		for _, res := range sk.Resources {
			if res.URI != "" && res.URI != sk.URI {
				return true
			}
		}
	}
	return false
}

// lookupSkillResource returns the manifest entry if uri belongs to a cached
// SEP-2640 skill on serverName, so ReadMcpResource verifies its SHA-256 digest.
func (r *ServerSet) lookupSkillResource(serverName, uri string) (MCPSkillResource, bool) {
	client, ok := r.Client(serverName)
	if !ok {
		return MCPSkillResource{}, false
	}
	for _, sk := range client.CachedSkills() {
		for _, res := range sk.Resources {
			if res.URI == uri {
				return res, true
			}
		}
	}
	return MCPSkillResource{}, false
}

// ReadVerifiedSkillResource fetches and verifies one skill manifest resource
// from the named connected MCP server.
func (r *ServerSet) ReadVerifiedSkillResource(ctx context.Context, serverName string, res MCPSkillResource) (*MCPResourceContent, error) {
	client, ok := r.Client(serverName)
	if !ok {
		return nil, fmt.Errorf("MCP server not connected: %s", serverName)
	}
	return client.ReadVerifiedSkillResource(ctx, res)
}

// ReadResource reads a resource URI from a specific connected MCP server.
func (r *ServerSet) ReadResource(ctx context.Context, serverName, uri string) ([]MCPResourceContent, error) {
	client, ok := r.Client(serverName)
	if !ok {
		return nil, fmt.Errorf("MCP server not connected: %s", serverName)
	}
	return client.ReadResource(ctx, uri)
}

// Prompts returns all prompt templates across connected MCP servers.
// Per the MCP specification, prompts are user-controlled slash commands
// (surfaced as /mcp__<server>__<prompt>) rather than model-called tools.
func (r *ServerSet) Prompts() []ServerPrompt {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var out []ServerPrompt
	for serverName, client := range r.clients {
		if !client.IsConnected() {
			continue
		}
		for _, p := range client.CachedPrompts() {
			out = append(out, ServerPrompt{Server: serverName, MCPPrompt: p})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// LookupPrompt finds a prompt metadata entry by server and prompt name.
func (r *ServerSet) LookupPrompt(serverName, promptName string) (ServerPrompt, bool) {
	for _, p := range r.Prompts() {
		if p.Server == serverName && p.Name == promptName {
			return p, true
		}
	}
	return ServerPrompt{}, false
}

// GetPrompt resolves a prompt template on a connected MCP server.
func (r *ServerSet) GetPrompt(ctx context.Context, serverName, name string, args map[string]string) (*MCPPromptResult, error) {
	client, ok := r.Client(serverName)
	if !ok {
		return nil, fmt.Errorf("MCP server not connected: %s", serverName)
	}
	return client.GetPrompt(ctx, name, args)
}

// Skills returns all SEP-2640 skills advertised across connected MCP servers.
func (r *ServerSet) Skills() []ServerSkill {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var out []ServerSkill
	for serverName, client := range r.clients {
		if !client.IsConnected() {
			continue
		}
		for _, s := range client.CachedSkills() {
			out = append(out, ServerSkill{Server: serverName, MCPSkill: s})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ReadSkillInstructions fetches and verifies one SEP-2640 skill's primary
// SKILL.md content from the named connected MCP server.
func (r *ServerSet) ReadSkillInstructions(ctx context.Context, serverName string, s MCPSkill) (string, error) {
	client, ok := r.Client(serverName)
	if !ok {
		return "", fmt.Errorf("MCP server not connected: %s", serverName)
	}
	return client.ReadSkillInstructions(ctx, s)
}

// FormatPromptCommand formats a connected MCP prompt as a slash-command name
// matching Claude Code's `mcp__<server>__<prompt>` convention.
func FormatPromptCommand(serverName, promptName string) string {
	return fmt.Sprintf("mcp__%s__%s", serverName, promptName)
}

// ParsePromptCommand parses a slash-command name of the form `mcp__<server>__<prompt>`.
func ParsePromptCommand(cmdName string) (serverName, promptName string, ok bool) {
	return parseMCPToolName(cmdName)
}

// RenderPromptMessages formats a resolved MCPPromptResult into text ready for
// submission to an agent turn.
func RenderPromptMessages(res *MCPPromptResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, m := range res.Messages {
		text := strings.TrimSpace(m.Content)
		if text == "" {
			continue
		}
		if len(res.Messages) > 1 && m.Role != "" {
			parts = append(parts, fmt.Sprintf("[%s]\n%s", m.Role, text))
		} else {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ResourceTools returns San's host-level ListMcpResources and ReadMcpResource
// tools when at least one connected MCP server advertises resources or
// resource templates. Otherwise it returns nil (zero context overhead).
func ResourceTools(servers *ServerSet) []core.Tool {
	if servers == nil || !servers.HasResources() {
		return nil
	}
	return []core.Tool{
		&listMcpResourcesTool{servers: servers},
		&readMcpResourceTool{servers: servers},
	}
}

type listMcpResourcesTool struct {
	servers *ServerSet
}

func (t *listMcpResourcesTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name:        ToolListMcpResources,
		Description: "List available MCP resources and URI templates from connected MCP servers.",
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server": map[string]any{
					"type":        "string",
					"description": "Optional MCP server name to filter by.",
				},
			},
		},
	}
}

func (t *listMcpResourcesTool) Run(_ context.Context, call ai.ToolCall) (agent.Result, error) {
	input, _ := core.ParseToolInput(call.Input)
	filter := stringArg(input, "server")

	var resources []ServerResource
	for _, res := range t.servers.Resources() {
		if filter == "" || res.Server == filter {
			resources = append(resources, res)
		}
	}
	var templates []ServerResourceTemplate
	for _, tmpl := range t.servers.ResourceTemplates() {
		if filter == "" || tmpl.Server == filter {
			templates = append(templates, tmpl)
		}
	}
	payload, _ := json.MarshalIndent(map[string]any{
		"resources":         resources,
		"resourceTemplates": templates,
	}, "", "  ")
	return agent.TextResult(string(payload)), nil
}

type readMcpResourceTool struct {
	servers *ServerSet
}

func (t *readMcpResourceTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name:        ToolReadMcpResource,
		Description: "Read an MCP resource by URI from a connected MCP server.",
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server": map[string]any{
					"type":        "string",
					"description": "Connected MCP server name.",
				},
				"uri": map[string]any{
					"type":        "string",
					"description": "Resource URI to read (e.g. onto://schema or onto://source/...).",
				},
			},
			"required": []string{"server", "uri"},
		},
	}
}

func (t *readMcpResourceTool) Run(ctx context.Context, call ai.ToolCall) (agent.Result, error) {
	input, _ := core.ParseToolInput(call.Input)
	server := stringArg(input, "server")
	uri := stringArg(input, "uri")
	if server == "" || uri == "" {
		return agent.TextResult("server and uri are required"), fmt.Errorf("server and uri are required")
	}

	var (
		contents []MCPResourceContent
		err      error
	)
	if skillRes, ok := t.servers.lookupSkillResource(server, uri); ok {
		item, vErr := t.servers.ReadVerifiedSkillResource(ctx, server, skillRes)
		if vErr != nil {
			return agent.Result{}, vErr
		}
		if item != nil {
			contents = []MCPResourceContent{*item}
		}
	} else {
		contents, err = t.servers.ReadResource(ctx, server, uri)
		if err != nil {
			return agent.Result{}, err
		}
	}

	out := make([]ToolResultContent, 0, len(contents))
	for _, c := range contents {
		if c.Text != "" {
			out = append(out, ToolResultContent{Type: "text", Text: c.Text, MimeType: c.MimeType})
		} else if len(c.Blob) > 0 {
			if strings.HasPrefix(strings.ToLower(c.MimeType), "image/") {
				out = append(out, ToolResultContent{
					Type:     "image",
					Data:     base64.StdEncoding.EncodeToString(c.Blob),
					MimeType: c.MimeType,
				})
			} else {
				out = append(out, ToolResultContent{
					Type:     "text",
					Text:     fmt.Sprintf("[binary resource %s (%s, %d bytes)]", c.URI, c.MimeType, len(c.Blob)),
					MimeType: c.MimeType,
				})
			}
		}
	}
	return agent.Result{Content: buildAgentContent(out)}, nil
}

func stringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
