package mcp

import (
	"fmt"
	"maps"
	"os"
	"strings"
)

// ExpandConfigForConnect returns a copy of cfg with ${VAR} and ${VAR:-default}
// references resolved against lookupEnv (defaults to os.LookupEnv). Saved
// mcp.json files keep their symbolic references intact.
func ExpandConfigForConnect(cfg ServerConfig, lookupEnv func(string) (string, bool)) (ServerConfig, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	out := cfg
	out.Args = append([]string(nil), cfg.Args...)
	out.Env = maps.Clone(cfg.Env)
	out.Headers = maps.Clone(cfg.Headers)

	var err error
	if out.Command, err = expandEnvRef(out.Command, lookupEnv); err != nil {
		return ServerConfig{}, fmt.Errorf("command: %w", err)
	}
	for i, arg := range out.Args {
		if out.Args[i], err = expandEnvRef(arg, lookupEnv); err != nil {
			return ServerConfig{}, fmt.Errorf("args[%d]: %w", i, err)
		}
	}
	for k, v := range out.Env {
		if out.Env[k], err = expandEnvRef(v, lookupEnv); err != nil {
			return ServerConfig{}, fmt.Errorf("env %s: %w", k, err)
		}
	}
	if out.URL, err = expandEnvRef(out.URL, lookupEnv); err != nil {
		return ServerConfig{}, fmt.Errorf("url: %w", err)
	}
	for k, v := range out.Headers {
		if out.Headers[k], err = expandEnvRef(v, lookupEnv); err != nil {
			return ServerConfig{}, fmt.Errorf("header %s: %w", k, err)
		}
	}
	return out, nil
}

// expandEnvRef resolves ${VAR} and ${VAR:-default} placeholders while leaving
// bare $ characters untouched.
func expandEnvRef(s string, lookupEnv func(string) (string, bool)) (string, error) {
	if !strings.Contains(s, "${") {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+1 < len(s) && s[i] == '$' && s[i+1] == '{' {
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				b.WriteString(s[i:])
				break
			}
			expr := s[i+2 : i+2+end]
			name, fallback, hasFallback := strings.Cut(expr, ":-")
			if isEnvRefName(name) {
				if val, ok := lookupEnv(name); ok && (!hasFallback || val != "") {
					b.WriteString(val)
				} else if hasFallback {
					b.WriteString(fallback)
				} else {
					return "", fmt.Errorf("environment variable %s is not set", name)
				}
				i += 2 + end + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), nil
}

func isEnvRefName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}
