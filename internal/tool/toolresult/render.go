package toolresult

import (
	"strings"
	"time"

	"github.com/genai-io/sdk-go/pkg/ai"
)

// FileChangeDetails describes an applied Edit or Write for UI rendering.
type FileChangeDetails struct {
	Path               string
	EditCount          int  // number of replacements (Edit only; 0 for Write)
	IsNewFile          bool // Write created the file rather than overwriting it
	AddedLines         int
	RemovedLines       int
	UnifiedDiff        string
	TruncatedDiffLines int // diff lines dropped by the storage cap (0 = complete)
}

// LastLines is the end of s, at most n lines; only that end is scanned, as an
// output may run to thousands.
func LastLines(s string, n int) string {
	if n <= 0 {
		return ""
	}
	end := strings.TrimSuffix(s, "\n")
	start := len(end)
	for range n {
		i := strings.LastIndexByte(end[:start], '\n')
		if i < 0 {
			return s
		}
		start = i
	}
	return s[start+1:]
}

// BashDetails is display metadata kept apart from the model-facing text, which
// may be cut short and lists stderr after stdout: the process error, the
// output's real line count, and — for a failure or a short output — its last
// lines as they interleaved, which the row keeps.
// A command started in the background has no output yet, only its task ID.
type BashDetails struct {
	ShellLabel    string `json:"shellLabel,omitempty"`
	Error         string `json:"error"`
	LineCount     int    `json:"lineCount"`
	Tail          string `json:"tail,omitempty"`
	TailTruncated bool   `json:"tailTruncated,omitempty"`
	TaskID        string `json:"taskId,omitempty"`
}

// AgentIdentity is display-only correlation for a running child agent.
type AgentIdentity struct {
	ID        string
	Name      string
	CallID    string
	SessionID string
}

// AgentDetails keeps display metadata out of the parent model's result text.
type AgentDetails struct {
	// Response is worker prose without routing metadata; nil marks older results.
	Response     *string
	Identity     AgentIdentity
	Model        string
	ToolUses     int
	InputTokens  int
	OutputTokens int
	Duration     time.Duration
	Activity     []string
	Error        string
	Stopped      bool
	TaskID       string // set only for a background launch
}

// ImageGenDetails describes a completed GenerateImage call for rich UI rendering.
type ImageGenDetails struct {
	Path           string   `json:"path,omitempty"`
	DisplayPath    string   `json:"displayPath,omitempty"`
	Width          int      `json:"width,omitempty"`
	Height         int      `json:"height,omitempty"`
	Bytes          int64    `json:"bytes,omitempty"`
	MediaType      string   `json:"mediaType,omitempty"`
	Model          string   `json:"model,omitempty"`
	AspectRatio    string   `json:"aspectRatio,omitempty"`
	Size           string   `json:"size,omitempty"`
	Prompt         string   `json:"prompt,omitempty"`
	RevisedPrompt  string   `json:"revisedPrompt,omitempty"`
	ReferencePaths []string `json:"referencePaths,omitempty"`
	Count          int      `json:"count,omitempty"`
}

// SendMessage receipt prefixes identify outcomes in live and saved results.
const (
	SendMessageQueuedPrefix  = "Message accepted and queued for "
	SendMessageResumedPrefix = "Message accepted; agent "
)

type ToolResult struct {
	Success      bool
	Output       string
	Error        string
	Images       []ai.Image
	HookResponse any
	Details      any
}

func NewErrorResult(errorMsg string) ToolResult {
	return ToolResult{
		Success: false,
		Error:   errorMsg,
	}
}

// LineNumberFormat is the "line number, tab, content" shape of Read output.
// Edit's mismatch diagnostics echo file lines in the same format, so the two
// must stay one definition.
const LineNumberFormat = "%6d\t%s\n"

func (r ToolResult) FormatForLLM() string {
	if !r.Success {
		if r.Output != "" {
			return r.Output + "\nError: " + r.Error
		}
		return "Error: " + r.Error
	}
	return r.Output
}
