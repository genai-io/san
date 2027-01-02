package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	sdkmcp "github.com/genai-io/sdk-go/pkg/agent/mcp"
	"github.com/genai-io/sdk-go/pkg/ai"

	"github.com/genai-io/san/internal/core"
	glog "github.com/genai-io/san/internal/infra/log"
)

// One MCP server, and San's business with it: when a connection is made and
// dropped, and what the /mcp listing shows. The protocol is sdk-go's.

// conn is one live session. The real one is the SDK's; the server set's tests
// supply their own.
type conn interface {
	Tools(ctx context.Context) ([]core.Tool, error)
	Resources(ctx context.Context) ([]sdkmcp.Resource, error)
	ResourceTemplates(ctx context.Context) ([]sdkmcp.ResourceTemplate, error)
	ReadResource(ctx context.Context, uri string) ([]sdkmcp.ResourceContent, error)
	Prompts(ctx context.Context) ([]sdkmcp.Prompt, error)
	GetPrompt(ctx context.Context, name string, args map[string]string) (*sdkmcp.PromptResult, error)
	SupportsSkills() bool
	Skills(ctx context.Context) ([]sdkmcp.Skill, error)
	GetSkill(ctx context.Context, uri string) (*sdkmcp.Skill, error)
	ReadVerifiedResource(ctx context.Context, res sdkmcp.SkillResource) (*sdkmcp.ResourceContent, error)
	ReadSkillInstructions(ctx context.Context, s sdkmcp.Skill) (string, error)
	Alive() bool
	Close() error
}

// Client is one MCP server as San holds it.
type Client struct {
	config ServerConfig

	// dial opens the session. Tests replace it; see conn.
	dial func(ctx context.Context, onToolsChanged func()) (conn, error)

	mu                sync.RWMutex
	session           conn
	tools             []core.Tool
	resources         []MCPResource
	resourceTemplates []MCPResourceTemplate
	prompts           []MCPPrompt
	skills            []MCPSkill

	onToolsChanged func()
}

// NewClient returns a client for one server. Nothing is reached until Connect.
func NewClient(config ServerConfig) *Client {
	return &Client{config: config, dial: dialSDK(config)}
}

// dialSDK opens the real session. Tool names come back unqualified: the
// server set assembles mcp__server__tool, where San has always matched on it.
func dialSDK(config ServerConfig) func(context.Context, func()) (conn, error) {
	return func(ctx context.Context, onToolsChanged func()) (conn, error) {
		resolved, err := ExpandConfigForConnect(config, nil)
		if err != nil {
			return nil, fmt.Errorf("resolving MCP config for %s: %w", config.Name, err)
		}
		server := sdkmcp.Server{
			Command: resolved.Command,
			Dir:     resolved.CWD,
			Args:    resolved.Args,
			Env:     resolved.Env,
			URL:     resolved.URL,
			Headers: resolved.Headers,
			SSE:     resolved.GetType() == TransportSSE,
			// San is full-screen, so this cannot go to the terminal.
			Stderr: serverLog{name: resolved.Name},
			// The SDK hands the callback its own client; San's re-read goes
			// through this one, which is the same session under San's cache.
			OnToolsChanged: func(*sdkmcp.Client) { onToolsChanged() },
		}
		return sdkmcp.Connect(ctx, server)
	}
}

// serverLog is one server's stderr, as a line in San's log.
type serverLog struct{ name string }

func (l serverLog) Write(p []byte) (int, error) {
	if line := strings.TrimRight(string(p), "\n"); line != "" {
		glog.Logger().Debug("mcp server output", zap.String("server", l.name), zap.String("line", line))
	}
	return len(p), nil
}

// Connect opens the session and reads what the server offers. Already
// connected is a no-op, not a second process.
func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	if c.session != nil && c.session.Alive() {
		c.mu.Unlock()
		return nil
	}
	dial := c.dial
	c.mu.Unlock()

	session, err := dial(ctx, c.notifyToolsChanged)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.session = session
	c.mu.Unlock()

	if err := c.refresh(ctx); err != nil {
		_ = c.Disconnect()
		return err
	}
	return nil
}

// refresh re-reads what the server offers, outside the lock so a slow server
// does not block whoever is asking whether this one is connected.
func (c *Client) refresh(ctx context.Context) error {
	session := c.conn()
	if session == nil {
		return fmt.Errorf("not connected")
	}
	tools, err := session.Tools(ctx)
	if err != nil {
		return err
	}
	// A server need not offer resources, prompts, or skills, and saying so is not
	// a failure worth dropping the connection over.
	sdkResources, _ := session.Resources(ctx)
	sdkTemplates, _ := session.ResourceTemplates(ctx)
	sdkPrompts, _ := session.Prompts(ctx)
	var sdkSkills []sdkmcp.Skill
	if session.SupportsSkills() {
		sdkSkills, _ = session.Skills(ctx)
	}

	resources := make([]MCPResource, 0, len(sdkResources))
	for _, r := range sdkResources {
		resources = append(resources, MCPResource{
			URI:         r.URI,
			Name:        r.Name,
			Description: r.Description,
			MimeType:    r.MediaType,
		})
	}
	templates := make([]MCPResourceTemplate, 0, len(sdkTemplates))
	for _, tmpl := range sdkTemplates {
		templates = append(templates, MCPResourceTemplate{
			URITemplate: tmpl.URITemplate,
			Name:        tmpl.Name,
			Description: tmpl.Description,
			MimeType:    tmpl.MediaType,
		})
	}
	prompts := make([]MCPPrompt, 0, len(sdkPrompts))
	for _, p := range sdkPrompts {
		args := make([]MCPPromptArgument, 0, len(p.Arguments))
		for _, a := range p.Arguments {
			args = append(args, MCPPromptArgument{
				Name:        a.Name,
				Description: a.Description,
				Required:    a.Required,
			})
		}
		prompts = append(prompts, MCPPrompt{
			Name:        p.Name,
			Description: p.Description,
			Arguments:   args,
		})
	}

	skills := make([]MCPSkill, 0, len(sdkSkills))
	for _, s := range sdkSkills {
		skills = append(skills, fromSDKSkill(s))
	}

	c.mu.Lock()
	c.tools = tools
	c.resources = resources
	c.resourceTemplates = templates
	c.prompts = prompts
	c.skills = skills
	c.mu.Unlock()
	return nil
}

// Disconnect ends the session; not connected is a no-op.
func (c *Client) Disconnect() error {
	c.mu.Lock()
	session := c.session
	c.session, c.tools = nil, nil
	c.resources, c.resourceTemplates, c.prompts, c.skills = nil, nil, nil, nil
	c.mu.Unlock()

	if session == nil {
		return nil
	}
	return session.Close()
}

// IsConnected reports whether the session is up.
func (c *Client) IsConnected() bool {
	session := c.conn()
	return session != nil && session.Alive()
}

func (c *Client) conn() conn {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session
}

// CachedTools is what the server last said it offers, so the /mcp listing
// and the tool picker never block on one.
func (c *Client) CachedTools() []MCPTool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	out := make([]MCPTool, 0, len(c.tools))
	for _, t := range c.tools {
		schema := t.Schema()
		out = append(out, MCPTool{Name: schema.Name, Description: schema.Description, InputSchema: schema.Definition})
	}
	return out
}

// CachedResources returns the last listed static resources from this server.
func (c *Client) CachedResources() []MCPResource {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.resources) == 0 {
		return nil
	}
	out := make([]MCPResource, len(c.resources))
	copy(out, c.resources)
	return out
}

// CachedResourceTemplates returns the last listed resource URI templates from this server.
func (c *Client) CachedResourceTemplates() []MCPResourceTemplate {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.resourceTemplates) == 0 {
		return nil
	}
	out := make([]MCPResourceTemplate, len(c.resourceTemplates))
	copy(out, c.resourceTemplates)
	return out
}

// CachedPrompts returns the last listed prompt templates from this server.
func (c *Client) CachedPrompts() []MCPPrompt {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.prompts) == 0 {
		return nil
	}
	out := make([]MCPPrompt, len(c.prompts))
	copy(out, c.prompts)
	return out
}

// CachedSkills returns the last listed SEP-2640 skills from this server.
func (c *Client) CachedSkills() []MCPSkill {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.skills) == 0 {
		return nil
	}
	out := make([]MCPSkill, len(c.skills))
	copy(out, c.skills)
	return out
}

// ReadSkillInstructions fetches and SHA-256 verifies the primary SKILL.md
// content for s against the manifest pinned at discovery time. Mismatches fail
// closed rather than re-trusting a freshly returned manifest.
func (c *Client) ReadSkillInstructions(ctx context.Context, s MCPSkill) (string, error) {
	session := c.conn()
	if session == nil || !session.Alive() {
		return "", fmt.Errorf("not connected")
	}
	body, err := session.ReadSkillInstructions(ctx, toSDKSkill(s))
	if err != nil {
		if errors.Is(err, sdkmcp.ErrIntegrityMismatch) {
			return "", fmt.Errorf("%w (skill %s changed since discovery; reconnect MCP server %s to accept updates)", err, s.Name, c.config.Name)
		}
		return "", err
	}
	return body, nil
}

// ReadVerifiedSkillResource fetches and verifies one skill manifest resource
// via resources/read, enforcing byte-size and SHA-256 checks.
func (c *Client) ReadVerifiedSkillResource(ctx context.Context, res MCPSkillResource) (*MCPResourceContent, error) {
	session := c.conn()
	if session == nil || !session.Alive() {
		return nil, fmt.Errorf("not connected")
	}
	item, err := session.ReadVerifiedResource(ctx, sdkmcp.SkillResource{
		URI:       res.URI,
		Digest:    res.Digest,
		Size:      res.Size,
		MediaType: res.MimeType,
		Meta:      maps.Clone(res.Meta),
	})
	if err != nil {
		if errors.Is(err, sdkmcp.ErrIntegrityMismatch) {
			return nil, fmt.Errorf("%w (resource %s changed since discovery; reconnect MCP server %s to accept updates)", err, res.URI, c.config.Name)
		}
		return nil, err
	}
	return &MCPResourceContent{
		URI:      item.URI,
		MimeType: item.MediaType,
		Text:     item.Text,
		Blob:     item.Blob,
	}, nil
}

func fromSDKSkill(s sdkmcp.Skill) MCPSkill {
	resources := make([]MCPSkillResource, 0, len(s.Resources))
	for _, r := range s.Resources {
		resources = append(resources, MCPSkillResource{
			URI:      r.URI,
			Digest:   r.Digest,
			Size:     r.Size,
			MimeType: r.MediaType,
			Meta:     maps.Clone(r.Meta),
		})
	}
	return MCPSkill{
		URI:          s.URI,
		Name:         s.DisplayName(),
		Description:  s.Summary(),
		AllowedTools: append([]string(nil), s.Frontmatter.AllowedTools...),
		ArgumentHint: s.Frontmatter.ArgumentHint,
		Resources:    resources,
		Meta:         maps.Clone(s.Meta),
	}
}

func toSDKSkill(s MCPSkill) sdkmcp.Skill {
	resources := make([]sdkmcp.SkillResource, 0, len(s.Resources))
	for _, r := range s.Resources {
		resources = append(resources, sdkmcp.SkillResource{
			URI:       r.URI,
			Digest:    r.Digest,
			Size:      r.Size,
			MediaType: r.MimeType,
			Meta:      maps.Clone(r.Meta),
		})
	}
	return sdkmcp.Skill{
		URI:         s.URI,
		Name:        s.Name,
		Description: s.Description,
		Frontmatter: sdkmcp.SkillFrontmatter{
			Name:         s.Name,
			Description:  s.Description,
			AllowedTools: append([]string(nil), s.AllowedTools...),
			ArgumentHint: s.ArgumentHint,
		},
		Resources: resources,
		Meta:      maps.Clone(s.Meta),
	}
}

// ReadResource reads one resource URI from the connected MCP server.
func (c *Client) ReadResource(ctx context.Context, uri string) ([]MCPResourceContent, error) {
	session := c.conn()
	if session == nil || !session.Alive() {
		return nil, fmt.Errorf("not connected")
	}
	contents, err := session.ReadResource(ctx, uri)
	if err != nil {
		return nil, err
	}
	out := make([]MCPResourceContent, 0, len(contents))
	for _, item := range contents {
		out = append(out, MCPResourceContent{
			URI:      item.URI,
			MimeType: item.MediaType,
			Text:     item.Text,
			Blob:     item.Blob,
		})
	}
	return out, nil
}

// GetPrompt resolves a prompt template on the connected MCP server.
func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (*MCPPromptResult, error) {
	session := c.conn()
	if session == nil || !session.Alive() {
		return nil, fmt.Errorf("not connected")
	}
	res, err := session.GetPrompt(ctx, name, args)
	if err != nil {
		return nil, err
	}
	msgs := make([]MCPPromptMessage, 0, len(res.Messages))
	for _, m := range res.Messages {
		msgs = append(msgs, MCPPromptMessage{
			Role:    string(m.Role),
			Content: m.Content.Text(),
		})
	}
	return &MCPPromptResult{
		Description: res.Description,
		Messages:    msgs,
	}, nil
}

// CallTool runs one of this server's tools, by the server's own name for it.
func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]any) (*ToolResult, error) {
	tool, ok := c.tool(name)
	if !ok {
		if !c.IsConnected() {
			return nil, fmt.Errorf("not connected")
		}
		return nil, fmt.Errorf("MCP server %s does not offer %s", c.config.Name, name)
	}

	input, err := json.Marshal(arguments)
	if err != nil {
		return nil, err
	}

	// A tool that failed is not a failed call: the model is told what the
	// server said, so it can correct itself.
	result, runErr := tool.Run(ctx, ai.ToolCall{Name: name, Input: string(input)})
	out := &ToolResult{Content: toolResultContent(result.Content), IsError: runErr != nil}
	if runErr != nil && len(out.Content) == 0 {
		out.Content = []ToolResultContent{{Type: "text", Text: runErr.Error()}}
	}
	return out, nil
}

func (c *Client) tool(name string) (core.Tool, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, t := range c.tools {
		if t.Schema().Name == name {
			return t, true
		}
	}
	return nil, false
}

// toolResultContent is what the server returned, in the shape San draws. A
// block it cannot draw is named rather than dropped.
func toolResultContent(content ai.Content) []ToolResultContent {
	out := make([]ToolResultContent, 0, len(content))
	for _, b := range content {
		switch b.Type {
		case ai.BlockText:
			out = append(out, ToolResultContent{Type: "text", Text: b.Text})
		case ai.BlockImage:
			if b.Image != nil {
				out = append(out, ToolResultContent{Type: "image", Data: b.Image.Data, MimeType: b.Image.MediaType})
			}
		default:
			out = append(out, ToolResultContent{Type: "text", Text: fmt.Sprintf("(%s)", b.Type)})
		}
	}
	return out
}

// SetOnToolsChanged installs the callback for a tool list that changed. Before
// or after Connect both work.
func (c *Client) SetOnToolsChanged(callback func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onToolsChanged = callback
}

// toolsChangedTimeout bounds the re-read a change notification triggers: a
// server that announces a change and then stops answering leaks a goroutine.
const toolsChangedTimeout = 30 * time.Second

// notifyToolsChanged re-reads the tools, then tells whoever asked — otherwise
// every consumer asks again at once. A failed re-read tells no one, leaving the
// last good list in place.
func (c *Client) notifyToolsChanged() {
	ctx, cancel := context.WithTimeout(context.Background(), toolsChangedTimeout)
	defer cancel()
	if err := c.refresh(ctx); err != nil {
		return
	}
	c.mu.RLock()
	callback := c.onToolsChanged
	c.mu.RUnlock()
	if callback != nil {
		callback()
	}
}

// ToServer is this server as /mcp shows it.
func (c *Client) ToServer() Server {
	c.mu.RLock()
	status := c.statusLocked()
	c.mu.RUnlock()

	resources := c.CachedResources()
	templates := c.CachedResourceTemplates()
	prompts := c.CachedPrompts()
	skills := c.CachedSkills()

	return Server{
		Config:            c.config,
		Status:            status,
		Tools:             c.CachedTools(),
		Resources:         resources,
		ResourceTemplates: templates,
		Prompts:           prompts,
		Skills:            skills,
		ResourceCount:     len(resources) + len(templates),
		PromptCount:       len(prompts),
		SkillCount:        len(skills),
	}
}

// statusLocked separates a client that never connected from one whose session
// has died, which is worth a reconnect.
func (c *Client) statusLocked() ServerStatus {
	switch {
	case c.session == nil:
		return StatusDisconnected
	case c.session.Alive():
		return StatusConnected
	}
	return StatusError
}
