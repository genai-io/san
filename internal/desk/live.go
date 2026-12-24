package desk

import (
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genai-io/san/internal/infra/atomicfile"
)

const (
	maxLiveDetailRunes  = 160
	maxLiveArgsBytes    = 1024
	maxLiveSnippetBytes = 240
)

type Live struct {
	TurnSeq   uint64    `json:"turnSeq"`
	Phase     string    `json:"phase"`
	Tool      string    `json:"tool,omitempty"`
	ToolArgs  string    `json:"toolArgs,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	Snippet   string    `json:"snippet,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Recap struct {
	TurnSeq    uint64    `json:"turnSeq"`
	Kind       string    `json:"kind"`
	Summary    string    `json:"summary"`
	RootCause  string    `json:"rootCause,omitempty"`
	NextAction string    `json:"nextAction,omitempty"`
	NextPrompt string    `json:"nextPrompt,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func WriteLive(live Live) error {
	self, ok := Current()
	if !ok {
		return errNotJoined
	}
	live.Phase = sanitizeInlineAttr(live.Phase, 32)
	live.Tool = sanitizeInlineAttr(live.Tool, 64)
	if len(live.ToolArgs) > maxLiveArgsBytes {
		live.ToolArgs = ""
	}
	live.Detail = sanitizeInlineAttr(live.Detail, maxLiveDetailRunes)
	live.Snippet = trimTailBytes(sanitizeInlineAttr(live.Snippet, 0), maxLiveSnippetBytes)
	if live.UpdatedAt.IsZero() {
		live.UpdatedAt = time.Now()
	}
	return atomicfile.WriteJSON(liveFile(self.Name), live, 0o600)
}

func ClearLive() {
	self, ok := Current()
	if !ok {
		return
	}
	_ = os.Remove(liveFile(self.Name))
}

func ReadLive(name string) (*Live, bool) {
	if !ValidName(name) {
		return nil, false
	}
	var live Live
	if err := readJSON(liveFile(name), &live); err != nil {
		return nil, false
	}
	return &live, true
}

func WriteRecap(r Recap) error {
	self, ok := Current()
	if !ok {
		return errNotJoined
	}
	r.Kind = sanitizeInlineAttr(r.Kind, 32)
	r.Summary = strings.TrimSpace(r.Summary)
	r.RootCause = strings.TrimSpace(r.RootCause)
	r.NextAction = strings.TrimSpace(r.NextAction)
	r.NextPrompt = strings.TrimSpace(r.NextPrompt)
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now()
	}
	return atomicfile.WriteJSON(recapFile(self.Name), r, 0o600)
}

func ReadRecap(name string) (*Recap, bool) {
	if !ValidName(name) {
		return nil, false
	}
	var r Recap
	if err := readJSON(recapFile(name), &r); err != nil {
		return nil, false
	}
	return &r, true
}

func trimTailBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return "…" + strings.TrimSpace(s[start:])
}
