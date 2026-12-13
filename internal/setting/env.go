// Package env provides a single place to define environment variables that are
// exported to child processes (Bash tool, hooks, MCP servers, etc.).
//
// Every SAN_* variable is also emitted as a CLAUDE_* alias (so Claude Code
// plugins work unmodified).
package setting

import (
	"os"
)

const (
	prefix      = "SAN_"
	aliasPrefix = "CLAUDE_" // Claude Code compatibility alias
)

// aliasPrefixes are the extra prefixes emitted alongside the canonical SAN_
// variant. CLAUDE_ keeps Claude Code plugins working.
var aliasPrefixes = []string{aliasPrefix}

// EnvPair creates env entries for a single key=value, returning the canonical
// SAN_ variant plus the CLAUDE_ alias.
//
//	EnvPair("PROJECT_DIR", "/tmp") →
//	  ["SAN_PROJECT_DIR=/tmp", "CLAUDE_PROJECT_DIR=/tmp"]
func EnvPair(key, value string) []string {
	out := make([]string, 0, 1+len(aliasPrefixes))
	out = append(out, prefix+key+"="+value)
	for _, a := range aliasPrefixes {
		out = append(out, a+key+"="+value)
	}
	return out
}

// EnvPairs creates env entries for multiple key=value pairs.
func EnvPairs(kvs ...string) []string {
	if len(kvs)%2 != 0 {
		panic("config.EnvPairs: odd number of arguments")
	}
	out := make([]string, 0, len(kvs)/2*(1+len(aliasPrefixes)))
	for i := 0; i < len(kvs); i += 2 {
		out = append(out, EnvPair(kvs[i], kvs[i+1])...)
	}
	return out
}

// RuntimeEnv returns the session-scoped runtime metadata exported to child
// shell processes (SAN_SESSION_ID, SAN_PROVIDER, SAN_MODEL, SAN_TRANSCRIPT_PATH
// plus their CLAUDE_* aliases). Empty values are omitted.
func RuntimeEnv(sessionID, provider, model, transcriptPath string) []string {
	var out []string
	if sessionID != "" {
		out = append(out, EnvPair("SESSION_ID", sessionID)...)
	}
	if provider != "" {
		out = append(out, EnvPair("PROVIDER", provider)...)
	}
	if model != "" {
		out = append(out, EnvPair("MODEL", model)...)
	}
	if transcriptPath != "" {
		out = append(out, EnvPair("TRANSCRIPT_PATH", transcriptPath)...)
	}
	return out
}

// Getenv reads the canonical SAN_<suffix> variable.
func Getenv(suffix string) string {
	return os.Getenv(prefix + suffix)
}
