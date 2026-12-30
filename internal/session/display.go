package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ChatRows converts native messages for display, never for persistence.
func ChatRows(messages []core.Message) []core.ChatMessage {
	return chatRows(messages, false)
}

func chatRows(messages []core.Message, detach bool) []core.ChatMessage {
	if len(messages) == 0 {
		return nil
	}
	rows := make([]core.ChatMessage, 0, len(messages))
	for _, msg := range messages {
		if detach {
			msg.Content = msg.Content.Clone()
		}
		for _, row := range core.ChatRowsOf(msg) {
			if row.Role == core.ChatUser && row.ToolResult == nil {
				var display strings.Builder
				imageCount := 0
				for _, block := range msg.Content {
					if block.Type == ai.BlockImage {
						imageCount++
					}
				}
				image := 0
				for _, block := range msg.Content {
					switch block.Type {
					case ai.BlockText:
						if !imageSourceNote(block.Text, imageCount) {
							display.WriteString(harnessInjectedRe.ReplaceAllString(block.Text, ""))
						}
					case ai.BlockImage:
						image++
						fmt.Fprintf(&display, "[Image #%d]", image)
					}
				}
				row.DisplayContent = strings.TrimRight(display.String(), "\n")
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// imageSourceNote recognizes model-only source metadata, not user prose.
func imageSourceNote(text string, imageCount int) bool {
	if imageCount == 0 {
		return false
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) == imageCount+1 && strings.HasPrefix(lines[0], "[Attached image(s) —") {
		lines = lines[1:]
	}
	if len(lines) != imageCount {
		return false
	}
	for i, line := range lines {
		if !strings.HasPrefix(line, fmt.Sprintf("[Image #%d: ", i+1)) || !strings.HasSuffix(line, "]") {
			return false
		}
	}
	return true
}

// ChatRows renders full persisted history, including compacted messages,
// display-only facts, and hydrated tool-result blobs. It does not acquire a
// writer or change the projection.
func (s *Store) ChatRows(projection Projection) []core.ChatMessage {
	return s.chatRows(projection, true)
}

// ChatRowsPreview renders persisted history without reading persisted
// tool-result blobs from disk, keeping oversized tool outputs bounded to their
// stored previews.
func (s *Store) ChatRowsPreview(projection Projection) []core.ChatMessage {
	return s.chatRows(projection, false)
}

// AssistantMessageCount counts assistant messages on the branch without cloning history.
func (p *Projection) AssistantMessageCount() int {
	n := 0
	for i := range p.data.Messages {
		if p.data.Messages[i].Role == ai.RoleAssistant {
			n++
		}
	}
	return n
}

// LastAssistantText returns the most recent non-empty assistant reply text
// without cloning the full conversation history.
func (p *Projection) LastAssistantText() string {
	for i := len(p.data.Messages) - 1; i >= 0; i-- {
		if p.data.Messages[i].Role != ai.RoleAssistant {
			continue
		}
		if text := core.LastAssistantChatContent(chatRows(p.data.Messages[i:i+1], false)); text != "" {
			return text
		}
	}
	return ""
}

// RecentChatRows projects only the trailing maxMessages native messages for
// display without cloning earlier history or reading persisted tool blobs.
func (p *Projection) RecentChatRows(maxMessages int) []core.ChatMessage {
	msgs := p.data.Messages
	if maxMessages > 0 && len(msgs) > maxMessages {
		msgs = msgs[len(msgs)-maxMessages:]
	}
	return chatRows(msgs, true)
}

func (s *Store) chatRows(projection Projection, hydrate bool) []core.ChatMessage {
	// Detach mutable content without serializing immutable text and image data.
	rows := chatRows(projection.data.Messages, true)
	annotationCount := 0
	after := make(map[string][]core.ChatMessage)
	details := make(map[string][]byte)
	var memoryUpdates map[uint64]bool
	last := ""
	visit := func(event Event) {
		switch p := event.Payload.(type) {
		case *MessageAppendPayload:
			last = p.Messages[len(p.Messages)-1].ID
		case *ContextCompactPayload:
			last = p.Summary.ID
		case *BranchSummarizePayload:
			last = p.Summary.ID
		case *InferenceStartPayload:
			if p.Purpose == PurposeMemoryUpdate {
				if memoryUpdates == nil {
					memoryUpdates = make(map[uint64]bool)
				}
				memoryUpdates[event.Seq] = true
			}
		case *AnnotationAddPayload:
			annotationCount++
			anchor := p.AfterMessage
			if anchor == "" {
				anchor = last
			}
			updated := event.Source != nil && (event.Source.Session == "" || event.Source.Session == projection.SessionID()) && memoryUpdates[event.Source.Seq]
			after[anchor] = append(after[anchor], core.ChatMessage{Role: core.ChatAnnotation, Content: p.Text, AgentAnnotation: p.ByAgent, AutoMemoryUpdated: updated})
		case *ToolFinishPayload:
			details[p.CallID] = slices.Clone(p.Details)
		}
	}
	if len(projection.data.BranchSeqs) > 0 {
		for _, seq := range projection.data.BranchSeqs {
			if ev := projection.event(seq); ev != nil {
				visit(*ev)
			}
		}
	} else {
		for _, ev := range projection.data.Events {
			visit(ev)
		}
	}
	for i := range rows {
		result := rows[i].ToolResult
		if result == nil {
			continue
		}
		rows[i].ToolDetails = displayToolDetails(details[result.ToolCallID])
		if hydrate {
			s.hydrateToolResult(projection.SessionID(), result, nil)
		}
	}
	if annotationCount == 0 && rows != nil {
		return rows
	}
	out := make([]core.ChatMessage, 0, len(rows)+annotationCount)
	out = append(out, after[""]...)
	for i, row := range rows {
		out = append(out, row)
		if i+1 == len(rows) || rows[i+1].ID != row.ID {
			out = append(out, after[row.ID]...)
		}
	}
	return out
}

func (s *Store) hydrateToolResult(sessionID string, result *core.ToolResult, cache map[string]string) {
	if result == nil || ValidateStorageID(sessionID) != nil {
		return
	}
	const markerPrefix = "\n\n[Full output persisted to "
	for j := range result.Content {
		block := &result.Content[j]
		if block.Type != ai.BlockText {
			continue
		}
		idx := strings.LastIndex(block.Text, markerPrefix)
		if idx < 0 {
			continue
		}
		suffix := block.Text[idx+len(markerPrefix):]
		// Resolve only inside this session, never by following an arbitrary
		// path or another session's directory from the marker.
		id := persistedToolResultID(suffix, result.ToolCallID)
		if id == "" {
			continue
		}
		if cache != nil {
			if cached, ok := cache[id]; ok {
				block.Text = cached
				continue
			}
		}
		if data, err := os.ReadFile(filepath.Join(s.toolResultsDir(sessionID), id)); err == nil {
			text := string(data)
			if cache != nil {
				cache[id] = text
			}
			block.Text = text
		}
	}
}

func persistedToolResultID(markerSuffix, callID string) string {
	// Legacy relative marker: blobs/tool-result/<origin-session>/<call-id>]
	if rest, legacy := strings.CutPrefix(markerSuffix, "blobs/tool-result/"); legacy {
		origin, after, ok := strings.Cut(rest, "/")
		if !ok || ValidateStorageID(origin) != nil {
			return ""
		}
		id, _, ok := strings.Cut(after, "]")
		if !ok || ValidateStorageID(id) != nil {
			return ""
		}
		return id
	}
	// Current absolute-path marker: <path> — use Read to inspect]
	if !strings.Contains(markerSuffix, " — use Read to inspect]") || ValidateStorageID(callID) != nil {
		return ""
	}
	return callID
}

func (s *Store) toolResultsDir(id string) string {
	return filepath.Join(s.sessionDir(id), "blobs", "tool-result")
}

// ToolResultPath returns the absolute on-disk path where a persisted tool
// result is stored, or "" if either identifier is invalid.
func (s *Store) ToolResultPath(sessionID, callID string) string {
	if ValidateStorageID(sessionID) != nil || ValidateStorageID(callID) != nil {
		return ""
	}
	return filepath.Join(s.toolResultsDir(sessionID), callID)
}

// ImagesDir publishes the current session if needed and returns its image directory.
func (s *Session) ImagesDir(ctx context.Context) (string, error) {
	if err := s.Save(ctx); err != nil {
		return "", err
	}
	return s.store.ImagesDir(s.ID()), nil
}

// ImagesDir holds pasted image files alongside the session's other assets.
// Invalid identifiers return no path.
func (s *Store) ImagesDir(id string) string {
	if ValidateStorageID(id) != nil {
		return ""
	}
	return filepath.Join(s.sessionDir(id), "blobs", "images")
}

// PersistToolResult saves the complete body referenced by a tool result preview.
func (s *Store) PersistToolResult(sessionID, callID, content string) error {
	if err := s.checkID(context.Background(), sessionID); err != nil {
		return err
	}
	if s.isMemory() {
		return os.ErrNotExist
	}
	if err := ValidateStorageID(callID); err != nil {
		return err
	}
	if _, err := os.Stat(s.eventsPath(sessionID)); err != nil {
		return err
	}
	dir := s.toolResultsDir(sessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, callID), []byte(content), 0o600)
}
