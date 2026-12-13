// Package env provides a single place to define environment variables that are
// exported to child processes (Bash tool, hooks, MCP servers, etc.).
//
// Every SAN_* variable is also emitted as a CLAUDE_* alias (so Claude Code
// plugins work unmodified).
package setting

import (
	"os"
	"path/filepath"

	"github.com/genai-io/san/internal/infra/confdir"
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

// RuntimeEnvMeta holds session and workspace metadata exported to child shell
// processes as SAN_* variables (plus CLAUDE_* aliases).
type RuntimeEnvMeta struct {
	SessionID      string
	Provider       string
	Model          string
	TranscriptPath string
	ProjectDir     string
	ConfigDir      string
	SkillsDir      string
}

// UserEnvDirs returns the user-level config and skills directories
// (~/.san and ~/.san/skills), or empty strings if the home directory is unavailable.
func UserEnvDirs() (configDir, skillsDir string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", ""
	}
	configDir = confdir.Dir(home)
	return configDir, filepath.Join(configDir, "skills")
}

// RuntimeEnv returns the session, workspace, and skill metadata exported to
// child shell processes (SAN_SESSION_ID, SAN_PROVIDER, SAN_MODEL,
// SAN_TRANSCRIPT_PATH, SAN_PROJECT_DIR, SAN_CONFIG_DIR, SAN_SKILLS_DIR plus
// their CLAUDE_* aliases). Empty values are omitted.
func RuntimeEnv(meta RuntimeEnvMeta) []string {
	var out []string
	if meta.SessionID != "" {
		out = append(out, EnvPair("SESSION_ID", meta.SessionID)...)
	}
	if meta.Provider != "" {
		out = append(out, EnvPair("PROVIDER", meta.Provider)...)
	}
	if meta.Model != "" {
		out = append(out, EnvPair("MODEL", meta.Model)...)
	}
	if meta.TranscriptPath != "" {
		out = append(out, EnvPair("TRANSCRIPT_PATH", meta.TranscriptPath)...)
	}
	if meta.ProjectDir != "" {
		out = append(out, EnvPair("PROJECT_DIR", meta.ProjectDir)...)
	}
	if meta.ConfigDir != "" {
		out = append(out, EnvPair("CONFIG_DIR", meta.ConfigDir)...)
	}
	if meta.SkillsDir != "" {
		out = append(out, EnvPair("SKILLS_DIR", meta.SkillsDir)...)
	}
	return out
}

// Getenv reads the canonical SAN_<suffix> variable.
func Getenv(suffix string) string {
	return os.Getenv(prefix + suffix)
}
