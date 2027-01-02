package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/sdk-go/pkg/agent"
	sdkmcp "github.com/genai-io/sdk-go/pkg/agent/mcp"
	"github.com/genai-io/sdk-go/pkg/ai"
	"go.uber.org/zap"
)

// PluginServer describes an MCP server contributed by a plugin.
// Fields use primitive types so callers don't need mcp-internal types.
type PluginServer struct {
	Name    string
	Type    string
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
	Scope   string
}

// ServerSet holds configured MCP servers and their live clients.
type ServerSet struct {
	mu                    sync.RWMutex
	connectionLifecycleMu sync.Mutex
	retired               bool // guarded by mu
	clients               map[string]*Client
	configs               map[string]ServerConfig
	disabled              map[string]bool   // servers explicitly disabled by the user
	connecting            map[string]bool   // servers currently being connected (async)
	connectErr            map[string]string // last connection error for servers without a client
	holdersMu             sync.Mutex
	holders               map[string]int // callers holding a server ConnectServers connected
	loader                *ConfigLoader
	cwd                   string

	// newClientForConfig overrides Client creation for tests.
	newClientForConfig func(cfg ServerConfig) *Client

	// PluginServers returns MCP servers contributed by plugins. Injected by
	// the app layer to avoid mcp importing plugin (same-layer dependency).
	PluginServers func() []PluginServer

	// Callback when tool schemas change
	onToolsChanged func()
}

// mcpState is the on-disk format for persisted MCP runtime state.
type mcpState struct {
	Disabled []string `json:"disabled,omitempty"`
}

// defaultServers is the package-level server set; defaultMu guards the pointer
// itself. The ServerSet it points at locks its own contents — what needed
// guarding is the swap, which Initialize performs on the UI goroutine
// (reloadProjectFeatures) while Default() is read elsewhere.
var (
	defaultMu sync.RWMutex
	// Serializes adoption lock ordering; never held during transport I/O.
	clientTransferMu sync.Mutex
	defaultServers   = newEmptyServerSet()
)

// adoptLiveClients moves connections from the outgoing server set into this one
// for every server whose configuration is unchanged, and tears down the rest.
//
// Without it a cwd change replaced the server set with a fresh, zero-client one:
// GetToolSchemas returned nothing, so every mcp__* tool silently vanished from
// the agent for the rest of the session, and the outgoing server set's stdio
// subprocesses were dropped on the floor still running.
//
// The teardown of servers that did NOT survive runs detached: Client.Disconnect
// waits on the child's read loop and exit, up to seven seconds per server, and
// Initialize is called from the UI goroutine.
func (r *ServerSet) adoptLiveClients(old *ServerSet) {
	if old == nil || old == r {
		return
	}

	clientTransferMu.Lock()
	old.connectionLifecycleMu.Lock()
	r.connectionLifecycleMu.Lock()
	old.mu.Lock()
	r.mu.Lock()
	if old.retired || r.retired {
		r.mu.Unlock()
		old.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		old.connectionLifecycleMu.Unlock()
		clientTransferMu.Unlock()
		return
	}
	old.retired = true
	old.onToolsChanged = nil
	adopted := make(map[string]*Client)
	var stale []*Client
	for name, client := range old.clients {
		cfg, stillConfigured := r.configs[name]
		if stillConfigured && reflect.DeepEqual(cfg, old.configs[name]) && client.IsConnected() {
			client.SetOnToolsChanged(r.notifyToolsChanged)
			adopted[name] = client
			continue
		}
		client.SetOnToolsChanged(nil)
		stale = append(stale, client)
	}
	old.clients = make(map[string]*Client)
	maps.Copy(r.clients, adopted)
	r.mu.Unlock()
	old.mu.Unlock()
	r.connectionLifecycleMu.Unlock()
	old.connectionLifecycleMu.Unlock()
	clientTransferMu.Unlock()

	if len(stale) > 0 {
		go func() {
			for _, c := range stale {
				_ = c.Disconnect()
			}
		}()
	}
}

func newEmptyServerSet() *ServerSet {
	return &ServerSet{
		clients:    make(map[string]*Client),
		configs:    make(map[string]ServerConfig),
		disabled:   make(map[string]bool),
		connecting: make(map[string]bool),
		connectErr: make(map[string]string),
	}
}

// NewServerSetForTest creates a server set with pre-loaded configs for testing.
// It does not read from disk.
func NewServerSetForTest(configs map[string]ServerConfig) *ServerSet {
	return &ServerSet{
		clients:    make(map[string]*Client),
		configs:    configs,
		disabled:   make(map[string]bool),
		connecting: make(map[string]bool),
		connectErr: make(map[string]string),
	}
}

type stubConn struct{}

func (stubConn) Tools(context.Context) ([]core.Tool, error)           { return nil, nil }
func (stubConn) Resources(context.Context) ([]sdkmcp.Resource, error) { return nil, nil }
func (stubConn) ResourceTemplates(context.Context) ([]sdkmcp.ResourceTemplate, error) {
	return nil, nil
}
func (stubConn) ReadResource(context.Context, string) ([]sdkmcp.ResourceContent, error) {
	return nil, nil
}
func (stubConn) Prompts(context.Context) ([]sdkmcp.Prompt, error) { return nil, nil }
func (stubConn) GetPrompt(context.Context, string, map[string]string) (*sdkmcp.PromptResult, error) {
	return nil, nil
}
func (stubConn) SupportsSkills() bool                           { return false }
func (stubConn) Skills(context.Context) ([]sdkmcp.Skill, error) { return nil, nil }
func (stubConn) GetSkill(context.Context, string) (*sdkmcp.Skill, error) {
	return nil, nil
}
func (stubConn) ReadVerifiedResource(context.Context, sdkmcp.SkillResource) (*sdkmcp.ResourceContent, error) {
	return nil, nil
}
func (stubConn) ReadSkillInstructions(context.Context, sdkmcp.Skill) (string, error) {
	return "", nil
}
func (stubConn) Alive() bool  { return true }
func (stubConn) Close() error { return nil }

type stubTool struct{ schema core.ToolSchema }

func (s stubTool) Schema() core.ToolSchema { return s.schema }
func (s stubTool) Run(context.Context, ai.ToolCall) (agent.Result, error) {
	return agent.Result{}, nil
}

// NewServerSetForTestWithTools returns a server set with synthetic connected
// servers exposing the provided tools, requiring no network or subprocesses.
func NewServerSetForTestWithTools(serverTools map[string][]MCPTool) *ServerSet {
	configs := make(map[string]ServerConfig, len(serverTools))
	clients := make(map[string]*Client, len(serverTools))
	for name, tools := range serverTools {
		cfg := ServerConfig{Name: name, Command: "stub"}
		configs[name] = cfg
		coreTools := make([]core.Tool, len(tools))
		for i, mt := range tools {
			coreTools[i] = stubTool{schema: core.ToolSchema{
				Name:        mt.Name,
				Description: mt.Description,
				Definition:  mt.InputSchema,
			}}
		}
		clients[name] = &Client{
			config:  cfg,
			session: stubConn{},
			tools:   coreTools,
		}
	}
	return &ServerSet{
		clients:    clients,
		configs:    configs,
		disabled:   make(map[string]bool),
		connecting: make(map[string]bool),
		connectErr: make(map[string]string),
	}
}

// NewServerSet creates a new MCP server set
func NewServerSet(cwd string) (*ServerSet, error) {
	loader := NewConfigLoader(cwd)
	configs, err := loader.LoadAll()
	if err != nil {
		return nil, fmt.Errorf("failed to load MCP configs: %w", err)
	}

	reg := &ServerSet{
		clients:    make(map[string]*Client),
		configs:    configs,
		disabled:   make(map[string]bool),
		connecting: make(map[string]bool),
		connectErr: make(map[string]string),
		loader:     loader,
		cwd:        cwd,
	}
	reg.configs = reg.mergePluginMCPConfigs(configs)
	reg.loadState()
	return reg, nil
}

// Reload reloads configurations from disk.
// Clients whose server config no longer exists are disconnected to avoid
// orphaned connections.
func (r *ServerSet) Reload() error {
	configs, err := r.loader.LoadAll()
	if err != nil {
		return err
	}
	configs = r.mergePluginMCPConfigs(configs)

	r.mu.Lock()
	var stale []*Client
	// Only removed configs disconnect; changed configs keep their connections.
	for name, client := range r.clients {
		if _, ok := configs[name]; !ok {
			stale = append(stale, client)
			delete(r.clients, name)
			delete(r.connecting, name)
			delete(r.connectErr, name)
		}
	}
	r.configs = configs
	r.mu.Unlock()
	for _, client := range stale {
		_ = client.Disconnect()
	}
	return nil
}

func (r *ServerSet) mergePluginMCPConfigs(configs map[string]ServerConfig) map[string]ServerConfig {
	merged := make(map[string]ServerConfig, len(configs))
	maps.Copy(merged, configs)
	if r.PluginServers == nil {
		return merged
	}
	for _, srv := range r.PluginServers() {
		merged[srv.Name] = ServerConfig{
			Name:    srv.Name,
			Type:    TransportType(srv.Type),
			Command: srv.Command,
			Args:    append([]string(nil), srv.Args...),
			Env:     maps.Clone(srv.Env),
			URL:     srv.URL,
			Headers: maps.Clone(srv.Headers),
			Scope:   Scope(srv.Scope),
		}
	}
	return merged
}

// AddServer adds a new server configuration
func (r *ServerSet) AddServer(name string, config ServerConfig, scope Scope) error {
	if err := r.loader.SaveServer(name, config, scope); err != nil {
		return err
	}

	r.mu.Lock()
	config.Name = name
	config.Scope = scope
	r.configs[name] = config
	r.mu.Unlock()

	return nil
}

// UpdateServer saves an updated server configuration, cleaning up the old name
// or old scope file when renamed or moved across scopes, and tearing down any
// stale client session so List() immediately reflects the new config.
func (r *ServerSet) UpdateServer(oldName string, oldScope Scope, newName string, config ServerConfig, newScope Scope) error {
	if err := r.loader.SaveServer(newName, config, newScope); err != nil {
		return err
	}

	if oldName != "" && oldName != newName {
		if err := r.loader.RemoveServerFromAll(oldName); err != nil {
			return err
		}
	} else if oldScope != "" && oldScope != newScope {
		if err := r.loader.RemoveServer(newName, oldScope); err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	var stale []*Client
	r.mu.Lock()
	if oldName != "" && oldName != newName {
		if client, ok := r.clients[oldName]; ok {
			stale = append(stale, client)
			delete(r.clients, oldName)
		}
		delete(r.configs, oldName)
		delete(r.connecting, oldName)
		delete(r.connectErr, oldName)
		if r.disabled[oldName] {
			delete(r.disabled, oldName)
			r.disabled[newName] = true
		}
	}
	if client, ok := r.clients[newName]; ok {
		stale = append(stale, client)
		delete(r.clients, newName)
	}
	delete(r.connectErr, newName)
	config.Name = newName
	config.Scope = newScope
	r.configs[newName] = config
	r.mu.Unlock()

	for _, client := range stale {
		closeInBackground(newName, client)
	}
	return nil
}

// RemoveServer removes a server configuration
func (r *ServerSet) RemoveServer(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Extract the client for async teardown (same pattern as Disconnect —
	// Client.Disconnect can block for up to seven seconds on a wedged server).
	var oldClient *Client
	if client, ok := r.clients[name]; ok {
		oldClient = client
		delete(r.clients, name)
	}

	// Remove from all configs
	if err := r.loader.RemoveServerFromAll(name); err != nil {
		return err
	}

	delete(r.configs, name)
	delete(r.connecting, name)
	delete(r.connectErr, name)

	if oldClient != nil {
		closeInBackground(name, oldClient)
	}
	return nil
}

// Connect connects to an MCP server and keeps the connection persistent until
// an explicit disconnect, even if an Agent definition originally created it.
// Network I/O runs outside connectionLifecycleMu so TUI operations are not
// blocked during a slow or remote connection.
func (r *ServerSet) Connect(ctx context.Context, serverName string) error {
	r.connectionLifecycleMu.Lock()

	// Fast path: already connected — just mark as retained.
	r.mu.Lock()
	if r.retired {
		r.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		return fmt.Errorf("MCP server set retired: cannot connect to %s", serverName)
	}
	config, ok := r.configs[serverName]
	if !ok {
		r.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		return fmt.Errorf("server not found: %s", serverName)
	}
	if client, ok := r.clients[serverName]; ok && client.IsConnected() {
		r.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		return nil
	}
	factory := r.newClientForConfig
	r.mu.Unlock()

	client := NewClient(config)
	if factory != nil {
		client = factory(config)
	}

	// Release lock before I/O so disconnect and other lifecycle operations
	// are not blocked during a slow connection handshake. The last writer
	// to r.clients wins.
	r.connectionLifecycleMu.Unlock()
	if err := client.Connect(ctx); err != nil {
		return fmt.Errorf("failed to connect to %s: %w", serverName, err)
	}
	client.SetOnToolsChanged(r.notifyToolsChanged)
	r.connectionLifecycleMu.Lock()

	r.mu.Lock()
	if r.retired {
		r.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		client.SetOnToolsChanged(nil)
		_ = client.Disconnect()
		return fmt.Errorf("MCP server set retired while connecting to %s", serverName)
	}
	if _, stillConfigured := r.configs[serverName]; !stillConfigured {
		r.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		client.SetOnToolsChanged(nil)
		closeInBackground(serverName, client)
		return fmt.Errorf("MCP server %s was removed while connecting", serverName)
	}
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		r.connectionLifecycleMu.Unlock()
		client.SetOnToolsChanged(nil)
		closeInBackground(serverName, client)
		return fmt.Errorf("failed to connect to %s: %w", serverName, err)
	}
	r.clients[serverName] = client
	r.mu.Unlock()
	r.connectionLifecycleMu.Unlock()

	r.notifyToolsChanged()
	return nil
}

// Disconnect drops a server from the server set. The server is gone from the
// server set's point of view when this returns; the transport teardown runs in
// the background.
//
// Detached because Client.Disconnect waits on the child's read loop and then
// its exit — up to seven seconds for a wedged server — and this is called from
// the UI goroutine (the /mcp panel, /mcp disconnect). Doing it
// inline froze the UI for that whole time, and doing it under r.mu froze the
// agent goroutine with it, since CallTool takes the read lock.
func (r *ServerSet) Disconnect(name string) {
	r.mu.Lock()
	client, ok := r.clients[name]
	if ok {
		delete(r.clients, name)
	}
	r.mu.Unlock()
	if !ok {
		return
	}

	closeInBackground(name, client)
	r.notifyToolsChanged()
}

// closeInBackground tears a client down off the caller's goroutine, reporting
// a failure to the log — the caller cannot act on it, and waiting for it is
// what froze the UI.
func closeInBackground(name string, client *Client) {
	go func() {
		if err := client.Disconnect(); err != nil {
			log.Logger().Warn("mcp: disconnect failed",
				zap.String("server", name), zap.Error(err))
		}
	}()
}

// Client returns a client by name
func (r *ServerSet) Client(name string) (*Client, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	client, ok := r.clients[name]
	return client, ok
}

// Config returns a server config by name
func (r *ServerSet) Config(name string) (ServerConfig, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	config, ok := r.configs[name]
	return config, ok
}

// HasConfiguredServers reports whether at least one MCP server is configured.
func (r *ServerSet) HasConfiguredServers() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.configs) > 0
}

// List returns all configured servers with their current status
func (r *ServerSet) List() []Server {
	r.mu.RLock()
	defer r.mu.RUnlock()

	servers := make([]Server, 0, len(r.configs))
	for name, config := range r.configs {
		server := Server{
			Config: config,
			Status: StatusDisconnected,
		}

		if client, ok := r.clients[name]; ok {
			server = client.ToServer()
		} else if r.connecting[name] {
			server.Status = StatusConnecting
		} else if errMsg, ok := r.connectErr[name]; ok {
			server.Status = StatusError
			server.Error = errMsg
		}

		servers = append(servers, server)
	}

	return servers
}

// emptySchema is the default empty JSON schema for tools without input schema
var emptySchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{},
}

// ToolSchemas returns core.ToolSchema schemas for all connected MCP servers
func (r *ServerSet) ToolSchemas() []core.ToolSchema {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var tools []core.ToolSchema
	for serverName, client := range r.clients {
		if !client.IsConnected() {
			continue
		}

		for _, mcpTool := range client.CachedTools() {
			tools = append(tools, core.ToolSchema{
				Name:        fmt.Sprintf("mcp__%s__%s", serverName, mcpTool.Name),
				Description: mcpTool.Description,
				Definition:  schemaOrEmpty(mcpTool.InputSchema),
			})
		}
	}

	return tools
}

// schemaOrEmpty is a tool's input schema, or the empty one for a tool that
// states none.
func schemaOrEmpty(def any) any {
	if def == nil {
		return emptySchema
	}
	return def
}

// CallTool calls a tool on an MCP server
// The tool name should be in the format: mcp__<server>__<tool>
func (r *ServerSet) CallTool(ctx context.Context, fullName string, arguments map[string]any) (*ToolResult, error) {
	serverName, toolName, ok := parseMCPToolName(fullName)
	if !ok {
		return nil, fmt.Errorf("invalid MCP tool name: %s", fullName)
	}

	client, ok := r.Client(serverName)
	if !ok {
		return nil, fmt.Errorf("MCP server not connected: %s", serverName)
	}

	return client.CallTool(ctx, toolName, arguments)
}

// SetOnToolsChanged sets a callback for when tools change
func (r *ServerSet) SetOnToolsChanged(callback func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.retired {
		r.onToolsChanged = callback
	}
}

// notifyToolsChanged calls the tools changed callback if set
func (r *ServerSet) notifyToolsChanged() {
	r.mu.RLock()
	callback := r.onToolsChanged
	r.mu.RUnlock()
	if callback != nil {
		callback()
	}
}

// parseMCPToolName parses a tool name in the format mcp__<server>__<tool>
func parseMCPToolName(name string) (serverName, toolName string, ok bool) {
	rest, found := strings.CutPrefix(name, "mcp__")
	if !found {
		return "", "", false
	}

	serverName, toolName, ok = strings.Cut(rest, "__")
	if !ok || serverName == "" || toolName == "" {
		return "", "", false
	}

	return serverName, toolName, true
}

// IsMCPTool returns true if the tool name is an MCP tool
func IsMCPTool(name string) bool {
	_, _, ok := parseMCPToolName(name)
	return ok
}

// SetConnecting marks or unmarks a server as currently connecting.
// On failure, call SetConnectError to store the error; List() will report StatusError.
func (r *ServerSet) SetConnecting(name string, val bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if val {
		r.connecting[name] = true
		delete(r.connectErr, name)
	} else {
		delete(r.connecting, name)
	}
}

// SetConnectError stores a connection error for a server that failed to connect.
func (r *ServerSet) SetConnectError(name string, errMsg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if errMsg != "" {
		r.connectErr[name] = errMsg
	} else {
		delete(r.connectErr, name)
	}
}

// IsDisabled returns whether a server has been explicitly disabled by the user.
func (r *ServerSet) IsDisabled(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.disabled[name]
}

// SetDisabled sets the disabled state for a server and persists it.
func (r *ServerSet) SetDisabled(name string, disabled bool) {
	r.mu.Lock()
	if disabled {
		r.disabled[name] = true
	} else {
		delete(r.disabled, name)
	}
	r.mu.Unlock()
	r.saveState()
}

// statePath returns the path to the state file.
func (r *ServerSet) statePath() string {
	if r.loader != nil {
		return filepath.Join(r.loader.ProjectDir(), "mcp-state.json")
	}
	return ""
}

// loadState loads persisted disabled state from disk.
func (r *ServerSet) loadState() {
	path := r.statePath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var state mcpState
	if err := json.Unmarshal(data, &state); err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range state.Disabled {
		r.disabled[name] = true
	}
}

// saveState persists disabled state to disk.
func (r *ServerSet) saveState() {
	path := r.statePath()
	if path == "" {
		return
	}
	r.mu.RLock()
	var state mcpState
	for name := range r.disabled {
		state.Disabled = append(state.Disabled, name)
	}
	r.mu.RUnlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = atomicfile.WriteJSON(path, state, 0o644)
}
