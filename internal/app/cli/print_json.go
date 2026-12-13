package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

// PrintFormat selects the output encoding for non-interactive print mode.
type PrintFormat string

const (
	PrintFormatText PrintFormat = "text"
	PrintFormatJSON PrintFormat = "json"
)

// ParsePrintFormat validates a --output value, defaulting empty to text.
func ParsePrintFormat(raw string) (PrintFormat, error) {
	switch PrintFormat(raw) {
	case "", PrintFormatText:
		return PrintFormatText, nil
	case PrintFormatJSON:
		return PrintFormatJSON, nil
	default:
		return "", fmt.Errorf("unsupported --output format %q (use text or json)", raw)
	}
}

type jsonEvent struct {
	Type       string     `json:"type"`
	SessionID  string     `json:"session_id,omitempty"`
	Text       string     `json:"text,omitempty"`
	ID         string     `json:"id,omitempty"`
	Name       string     `json:"name,omitempty"`
	Input      string     `json:"input,omitempty"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	IsError    bool       `json:"is_error,omitempty"`
	Content    string     `json:"content,omitempty"`
	StopReason string     `json:"stop_reason,omitempty"`
	Steps      int        `json:"steps,omitempty"`
	ToolUses   int        `json:"tool_uses,omitempty"`
	Usage      *jsonUsage `json:"usage,omitempty"`
}

type jsonUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read,omitempty"`
	CacheWrite int `json:"cache_write,omitempty"`
}

type jsonStream struct {
	mu  sync.Mutex
	enc *json.Encoder
	err error
}

func newJSONStream(w io.Writer) *jsonStream {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return &jsonStream{enc: enc}
}

func (s *jsonStream) emit(ev jsonEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return
	}
	s.err = s.enc.Encode(ev)
}

func (s *jsonStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func runPrintJSON(ctx context.Context, params runtime.BuildParams, message core.Message, out io.Writer) error {
	stream := newJSONStream(out)
	prevOnEvent := params.OnEvent
	params.OnEvent = func(ev core.Event) {
		switch e := ev.(type) {
		case sdkagent.ToolStart:
			stream.emit(jsonEvent{Type: "tool_start", ID: e.ID, Name: e.Name, Input: e.Args})
		case sdkagent.ToolEnd:
			var errMsg string
			isErr := e.Err != nil
			if isErr {
				errMsg = e.Err.Error()
			}
			stream.emit(jsonEvent{
				Type:    "tool_end",
				ID:      e.ID,
				Name:    e.Name,
				Output:  e.Result.Content.Text(),
				Error:   errMsg,
				IsError: isErr,
			})
		}
		if prevOnEvent != nil {
			prevOnEvent(ev)
		}
	}
	sessionID, res, err := runRecordedPrintWithID(ctx, params, message, func(text string) {
		stream.emit(jsonEvent{Type: "text_delta", Text: text})
	})
	if err != nil {
		return errors.Join(err, stream.Err())
	}
	if res != nil {
		var usage *jsonUsage
		if res.Usage.Input > 0 || res.Usage.Output > 0 || res.Usage.CacheRead > 0 || res.Usage.CacheWrite > 0 {
			usage = &jsonUsage{
				Input:      res.Usage.Input,
				Output:     res.Usage.Output,
				CacheRead:  res.Usage.CacheRead,
				CacheWrite: res.Usage.CacheWrite,
			}
		}
		stream.emit(jsonEvent{
			Type:       "result",
			SessionID:  sessionID,
			Content:    res.Content,
			StopReason: string(res.StopReason),
			Steps:      res.Steps,
			ToolUses:   res.ToolUses,
			Usage:      usage,
		})
	}
	return stream.Err()
}
