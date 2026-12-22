package setting

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/genai-io/san/internal/infra/confdir"
)

// AutoRouteName is the built-in virtual model name backed by settings.auto.
const AutoRouteName = "auto"

// AutoInstructionFilename is the optional Markdown file under ~/.san/ or .san/
// that overrides the default Auto routing instruction.
const AutoInstructionFilename = "autoInstruction.md"

const (
	// DefaultAutoCacheTTL is safely inside 5m ephemeral prompt KV cache windows.
	DefaultAutoCacheTTL = 270 * time.Second
	// DefaultAutoCacheMinTokens is the minimum prefix size before warm-cache
	// stickiness suppresses cost-saving downgrades.
	DefaultAutoCacheMinTokens = 4096
)

// IsAutoModel reports whether ref names the built-in "auto" virtual model.
func IsAutoModel(ref string) bool {
	return strings.EqualFold(strings.TrimSpace(ref), AutoRouteName)
}

// AutoModelEntry configures one model in settings.auto.
// In JSON, an entry with no explicit efforts or note marshals as a compact
// string ("google:vertex/gemini-2.5-flash"), while an entry with efforts or a
// routing note marshals as {"model": "...", "efforts": ["low", "high"], "note": "..."}.
type AutoModelEntry struct {
	Model   string   `json:"model"`
	Efforts []string `json:"efforts,omitempty"`
	Note    string   `json:"note,omitempty"`
}

type autoModelEntryObject struct {
	Model   string   `json:"model"`
	Efforts []string `json:"efforts,omitempty"`
	Note    string   `json:"note,omitempty"`
}

func (e AutoModelEntry) IsZero() bool {
	return strings.TrimSpace(e.Model) == ""
}

func (e AutoModelEntry) Normalized() AutoModelEntry {
	out := AutoModelEntry{
		Model: strings.TrimSpace(e.Model),
		Note:  strings.TrimSpace(e.Note),
	}
	if len(e.Efforts) == 0 {
		return out
	}
	seen := make(map[string]bool, len(e.Efforts))
	efforts := make([]string, 0, len(e.Efforts))
	for _, raw := range e.Efforts {
		eff := strings.ToLower(strings.TrimSpace(raw))
		if eff == "" || seen[eff] {
			continue
		}
		seen[eff] = true
		efforts = append(efforts, eff)
	}
	if len(efforts) > 0 {
		out.Efforts = efforts
	}
	return out
}

func (e AutoModelEntry) Clone() AutoModelEntry {
	out := AutoModelEntry{Model: e.Model, Note: e.Note}
	if len(e.Efforts) > 0 {
		out.Efforts = append([]string(nil), e.Efforts...)
	}
	return out
}

func (e AutoModelEntry) MarshalJSON() ([]byte, error) {
	n := e.Normalized()
	if len(n.Efforts) == 0 && n.Note == "" {
		return json.Marshal(n.Model)
	}
	return json.Marshal(autoModelEntryObject(n))
}

func (e *AutoModelEntry) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*e = AutoModelEntry{}
		return nil
	}
	if trimmed[0] == '"' {
		var model string
		if err := json.Unmarshal(trimmed, &model); err != nil {
			return err
		}
		*e = AutoModelEntry{Model: strings.TrimSpace(model)}
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("auto pool entry must be a string or object")
	}
	var obj autoModelEntryObject
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*e = AutoModelEntry(obj).Normalized()
	return nil
}

func normalizeAutoPool(entries []AutoModelEntry) []AutoModelEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]AutoModelEntry, 0, len(entries))
	seen := make(map[string]int, len(entries))
	for _, entry := range entries {
		n := entry.Normalized()
		if n.IsZero() || IsAutoModel(n.Model) {
			continue
		}
		if idx, exists := seen[n.Model]; exists {
			out[idx] = n
			continue
		}
		seen[n.Model] = len(out)
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneAutoPool(src []AutoModelEntry) []AutoModelEntry {
	if len(src) == 0 {
		return nil
	}
	out := make([]AutoModelEntry, len(src))
	for i, e := range src {
		out[i] = e.Clone()
	}
	return out
}

func mergeAutoPool(base, overlay []AutoModelEntry) []AutoModelEntry {
	if norm := normalizeAutoPool(overlay); len(norm) > 0 {
		return norm
	}
	return normalizeAutoPool(base)
}

// AutoInstructionFilePath returns the autoInstruction.md path for scope.
func AutoInstructionFilePath(scope Scope, cwd string) (string, error) {
	if scope == ScopeProject {
		if cwd == "" {
			var err error
			cwd, err = os.Getwd()
			if err != nil {
				return "", err
			}
		}
		return filepath.Join(confdir.Dir(confdir.RepoRoot(cwd)), AutoInstructionFilename), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(confdir.Dir(home), AutoInstructionFilename), nil
}

// ResolveAutoInstruction returns the effective custom Auto routing instruction
// and its source label. Precedence: trusted project .san/autoInstruction.md >
// user ~/.san/autoInstruction.md > settings.autoInstruction.
func ResolveAutoInstruction(cwd, settingsInst string) (string, string) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if cwd != "" && IsWorkspaceTrusted(cwd) {
		if path, err := AutoInstructionFilePath(ScopeProject, cwd); err == nil {
			if raw, err := os.ReadFile(path); err == nil {
				if text := strings.TrimSpace(string(raw)); text != "" {
					return text, ".san/" + AutoInstructionFilename
				}
			}
		}
	}
	if path, err := AutoInstructionFilePath(ScopeUser, ""); err == nil {
		if raw, err := os.ReadFile(path); err == nil {
			if text := strings.TrimSpace(string(raw)); text != "" {
				return text, "~/.san/" + AutoInstructionFilename
			}
		}
	}
	if text := strings.TrimSpace(settingsInst); text != "" {
		return text, "settings.json"
	}
	return "", ""
}
