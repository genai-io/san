package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// EditInfo carries the temp file, server name and scope for editing a single server config.
type EditInfo struct {
	TempFile   string
	ServerName string
	Scope      Scope
}

// PrepareServerEdit extracts a single server's config into a temp file for editing.
// The caller is responsible for calling ApplyServerEdit after the editor closes
// and removing the temp file.
func PrepareServerEdit(reg *ServerSet, name string) (*EditInfo, error) {
	config, ok := reg.Config(name)
	if !ok {
		return nil, fmt.Errorf("server not found: %s\n\nUse /mcp list to see available servers", name)
	}

	scope := config.Scope
	if scope == "" {
		scope = ScopeLocal
	}

	// Strip metadata fields before serializing
	configToEdit := config
	configToEdit.Name = ""
	configToEdit.Scope = ""

	data, err := json.MarshalIndent(configToEdit, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to serialize config: %w", err)
	}

	tmpFile, err := os.CreateTemp("", fmt.Sprintf("mcp-%s-*.json", name))
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}

	if _, writeErr := tmpFile.Write(append(data, '\n')); writeErr != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpFile.Name())
		return nil, fmt.Errorf("failed to write temp file: %w", writeErr)
	}
	_ = tmpFile.Close()

	return &EditInfo{TempFile: tmpFile.Name(), ServerName: name, Scope: scope}, nil
}

// ApplyServerEdit reads the edited temp file and saves the updated config back.
func ApplyServerEdit(reg *ServerSet, info *EditInfo) error {
	defer func() { _ = os.Remove(info.TempFile) }()

	data, err := os.ReadFile(info.TempFile)
	if err != nil {
		return fmt.Errorf("failed to read edited config: %w", err)
	}

	var updated ServerConfig
	if err := json.Unmarshal(data, &updated); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}

	if err := reg.AddServer(info.ServerName, updated, info.Scope); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	return nil
}

// ParseScope converts a string scope name to the MCP scope constant.
func ParseScope(s string) Scope {
	scope, err := ParseScopeStrict(s)
	if err != nil {
		return ScopeLocal
	}
	return scope
}

// ParseScopeStrict validates and converts a scope name to its Scope constant.
func ParseScopeStrict(s string) (Scope, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "user", "global":
		return ScopeUser, nil
	case "project":
		return ScopeProject, nil
	case "local":
		return ScopeLocal, nil
	default:
		return "", fmt.Errorf("invalid scope %q (expected user, project, or local)", s)
	}
}

// ParseTransport validates and converts a transport name.
func ParseTransport(s string) (TransportType, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(TransportSTDIO):
		return TransportSTDIO, nil
	case string(TransportHTTP):
		return TransportHTTP, nil
	case string(TransportSSE):
		return TransportSSE, nil
	default:
		return "", fmt.Errorf("unsupported transport type %q (expected stdio, http, or sse)", s)
	}
}

// ValidateServerName checks that name is a valid MCP server identifier.
func ValidateServerName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("server name is required")
	}
	if strings.Contains(name, "__") {
		return fmt.Errorf("server name %q must use letters, digits, '-' or '_' (no '__')", name)
	}
	for _, r := range name {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isAlpha && !isDigit && r != '-' && r != '_' {
			return fmt.Errorf("server name %q must use letters, digits, '-' or '_' (no '__')", name)
		}
	}
	return nil
}

// ParseKeyValues parses key=value or key:value pairs.
func ParseKeyValues(items []string, sep string) map[string]string {
	if len(items) == 0 {
		return nil
	}
	result := make(map[string]string, len(items))
	for _, item := range items {
		if key, value, ok := strings.Cut(item, sep); ok {
			result[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return result
}

// ParseEnvPairs validates and parses KEY=value environment variable entries.
func ParseEnvPairs(items []string) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	result := make(map[string]string, len(items))
	for _, raw := range items {
		k, v, err := ParseEnvEntry(raw)
		if err != nil {
			return nil, err
		}
		result[k] = v
	}
	return result, nil
}

// ParseEnvEntry validates and parses a single KEY=value environment variable entry
// without echoing raw secret values in error messages.
func ParseEnvEntry(raw string) (string, string, error) {
	key, val, ok := strings.Cut(raw, "=")
	if !ok {
		return "", "", fmt.Errorf("invalid env entry (expected KEY=value)")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", fmt.Errorf("invalid env entry (key is required, expected KEY=value)")
	}
	if !isValidEnvKey(key) {
		return "", "", fmt.Errorf("invalid env key %q (must not contain whitespace)", key)
	}
	return key, strings.TrimSuffix(val, "\r"), nil
}

// ParseHeaderPairs validates and parses "Key: Value" HTTP header entries.
func ParseHeaderPairs(items []string) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	result := make(map[string]string, len(items))
	for _, raw := range items {
		k, v, err := ParseHeaderEntry(raw)
		if err != nil {
			return nil, err
		}
		result[k] = v
	}
	return result, nil
}

// ParseHeaderEntry validates and parses a single "Key: Value" HTTP header entry
// without echoing raw secret values in error messages.
func ParseHeaderEntry(raw string) (string, string, error) {
	key, val, ok := strings.Cut(raw, ":")
	if !ok {
		return "", "", fmt.Errorf("invalid header entry (expected Key: Value)")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", fmt.Errorf("invalid header entry (header name is required, expected Key: Value)")
	}
	if !isValidHeaderKey(key) {
		return "", "", fmt.Errorf("invalid header name %q", key)
	}
	val = strings.TrimSpace(val)
	if strings.ContainsAny(val, "\r\n") {
		return "", "", fmt.Errorf("invalid header %q (value must not contain newlines)", key)
	}
	return key, val, nil
}

// ValidateServerConfig validates a ServerConfig (e.g., from add-json).
func ValidateServerConfig(cfg ServerConfig) error {
	transport := cfg.GetType()
	if _, err := ParseTransport(string(transport)); err != nil {
		return err
	}
	switch transport {
	case TransportSTDIO:
		if strings.TrimSpace(cfg.Command) == "" {
			return fmt.Errorf("stdio server requires a non-empty command")
		}
		for k := range cfg.Env {
			if strings.TrimSpace(k) == "" || !isValidEnvKey(k) {
				return fmt.Errorf("invalid env key %q", k)
			}
		}
	case TransportHTTP, TransportSSE:
		url := strings.TrimSpace(cfg.URL)
		if url == "" {
			return fmt.Errorf("%s server requires a URL", transport)
		}
		if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			return fmt.Errorf("URL must start with http:// or https://")
		}
		for k, v := range cfg.Headers {
			if strings.TrimSpace(k) == "" || !isValidHeaderKey(k) {
				return fmt.Errorf("invalid header name %q", k)
			}
			if strings.ContainsAny(v, "\r\n") {
				return fmt.Errorf("invalid header %q (value must not contain newlines)", k)
			}
		}
	}
	return nil
}

func isValidEnvKey(key string) bool {
	for _, r := range key {
		if r <= 0x20 || r == 0x7f || r == '=' {
			return false
		}
	}
	return true
}

func isValidHeaderKey(key string) bool {
	for _, r := range key {
		if r <= 0x20 || r >= 0x7f || r == ':' {
			return false
		}
	}
	return true
}

// AddSpec holds a parsed and validated server add request.
type AddSpec struct {
	Name   string
	Config ServerConfig
	Scope  Scope
}

// BuildAddConfig validates and constructs a ServerConfig from parsed add parameters.
func BuildAddConfig(name, transportRaw, scopeRaw string, cmdArgs []string, url string, envItems, headerItems []string) (AddSpec, error) {
	name = strings.TrimSpace(name)
	if err := ValidateServerName(name); err != nil {
		return AddSpec{}, err
	}
	transport, err := ParseTransport(transportRaw)
	if err != nil {
		return AddSpec{}, err
	}
	scope, err := ParseScopeStrict(scopeRaw)
	if err != nil {
		return AddSpec{}, err
	}

	cfg := ServerConfig{
		Name: name,
		Type: transport,
	}

	switch transport {
	case TransportSTDIO:
		if len(headerItems) > 0 {
			return AddSpec{}, fmt.Errorf("--header is only supported for http and sse transports")
		}
		if len(cmdArgs) == 0 || strings.TrimSpace(cmdArgs[0]) == "" {
			return AddSpec{}, fmt.Errorf("stdio transport requires a command (e.g. -- npx -y @modelcontextprotocol/server-filesystem .)")
		}
		cfg.Command = cmdArgs[0]
		if len(cmdArgs) > 1 {
			cfg.Args = append([]string(nil), cmdArgs[1:]...)
		}
		env, err := ParseEnvPairs(envItems)
		if err != nil {
			return AddSpec{}, err
		}
		cfg.Env = env

	case TransportHTTP, TransportSSE:
		if len(envItems) > 0 {
			return AddSpec{}, fmt.Errorf("--env is only supported for stdio transport")
		}
		url = strings.TrimSpace(url)
		if url == "" {
			return AddSpec{}, fmt.Errorf("%s transport requires a URL (e.g. https://example.com/mcp)", transport)
		}
		if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			return AddSpec{}, fmt.Errorf("URL must start with http:// or https://")
		}
		cfg.URL = url
		headers, err := ParseHeaderPairs(headerItems)
		if err != nil {
			return AddSpec{}, err
		}
		cfg.Headers = headers
	}

	return AddSpec{
		Name:   name,
		Config: cfg,
		Scope:  scope,
	}, nil
}

// ParseAddCommand parses CLI/TUI "add" arguments:
//
//	<name> [-s scope] [-e KEY=value]... -- <command> [args...]
//	<name> -t http|sse [-s scope] [-H "Key: Value"]... <url>
func ParseAddCommand(tokens []string) (AddSpec, error) {
	transport := string(TransportSTDIO)
	scope := string(ScopeLocal)
	var envItems, headerItems []string
	var positional, afterDash []string
	sawDash := false

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			sawDash = true
			afterDash = tokens[i+1:]
			break
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			flag, inlineVal, hasInline := strings.Cut(tok, "=")
			nextVal := func(name string) (string, error) {
				if hasInline {
					return inlineVal, nil
				}
				if i+1 >= len(tokens) {
					return "", fmt.Errorf("flag %s requires a value", name)
				}
				i++
				return tokens[i], nil
			}
			switch flag {
			case "-t", "--transport":
				v, err := nextVal(flag)
				if err != nil {
					return AddSpec{}, err
				}
				transport = v
			case "-s", "--scope":
				v, err := nextVal(flag)
				if err != nil {
					return AddSpec{}, err
				}
				scope = v
			case "-e", "--env":
				v, err := nextVal(flag)
				if err != nil {
					return AddSpec{}, err
				}
				envItems = append(envItems, v)
			case "-H", "--header":
				v, err := nextVal(flag)
				if err != nil {
					return AddSpec{}, err
				}
				headerItems = append(headerItems, v)
			default:
				return AddSpec{}, fmt.Errorf("unknown flag %q", flag)
			}
			continue
		}
		positional = append(positional, tok)
	}

	if len(positional) == 0 {
		return AddSpec{}, fmt.Errorf("usage: add <name> [-t stdio|http|sse] [-s project|local|user] [-e KEY=value] [-H \"Key: Value\"] [-- <cmd> [args...] | <url>]")
	}

	name := positional[0]
	rest := positional[1:]
	if t, err := ParseTransport(transport); err == nil && (t == TransportHTTP || t == TransportSSE) {
		if sawDash {
			return AddSpec{}, fmt.Errorf("%s transport expects a URL, not '-- <command>'", t)
		}
		if len(rest) > 1 {
			return AddSpec{}, fmt.Errorf("unexpected extra arguments: %s", strings.Join(rest[1:], " "))
		}
		url := ""
		if len(rest) == 1 {
			url = rest[0]
		}
		return BuildAddConfig(name, transport, scope, nil, url, envItems, headerItems)
	}

	var cmdArgs []string
	if sawDash {
		if len(rest) > 0 {
			return AddSpec{}, fmt.Errorf("unexpected arguments before '--': %s", strings.Join(rest, " "))
		}
		cmdArgs = afterDash
	} else {
		cmdArgs = rest
	}
	return BuildAddConfig(name, transport, scope, cmdArgs, "", envItems, headerItems)
}

// SplitShellArgs splits a shell-style argument string supporting single quotes,
// double quotes, and backslash escapes outside single quotes.
func SplitShellArgs(raw string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	escaped := false
	inToken := false
	for _, r := range raw {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			inToken = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		switch r {
		case '"', '\'':
			quote = r
			inToken = true
		case ' ', '\t':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if escaped {
		cur.WriteRune('\\')
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

// FormatCommandArgs formats a command and arguments so they round-trip through SplitShellArgs.
func FormatCommandArgs(command string, args []string) string {
	parts := make([]string, 0, 1+len(args))
	if command != "" {
		parts = append(parts, quoteShellArg(command))
	}
	for _, a := range args {
		parts = append(parts, quoteShellArg(a))
	}
	return strings.Join(parts, " ")
}

func quoteShellArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"'\\") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}
