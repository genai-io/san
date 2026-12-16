package chat

import "strings"

const maxComposerHistory = 500

// inputHistory manages chronological prompt recall and draft stashing for
// Composer. It is the single source of truth for composer history navigation
// (widget.Editor's internal history is left empty) so workspace reloads,
// background queued-prompt releases, and draft restoration behave consistently.
type inputHistory struct {
	items      []string
	navigating bool
	index      int    // -1 when not navigating or positioned before items[0] after eviction
	draft      string // stashed composer text while navigating
}

func newInputHistory() inputHistory {
	return inputHistory{index: -1}
}

func normalizeHistoryEntry(s string) string {
	if strings.ContainsRune(s, '\r') {
		s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	}
	return strings.TrimSpace(s)
}

// Set replaces the history entries (e.g., on startup or workspace cd).
// If the user is currently previewing an untouched recalled entry, Set returns
// the stashed draft so the composer restores it instead of leaving a stale
// entry from the previous workspace.
func (h *inputHistory) Set(entries []string, currentText string) (restore string, shouldRestore bool) {
	if h.navigating && h.index >= 0 && h.index < len(h.items) && currentText == h.items[h.index] {
		restore, shouldRestore = h.draft, true
	}
	h.ResetNavigation()
	if len(entries) == 0 {
		h.items = nil
		return restore, shouldRestore
	}
	cleaned := make([]string, 0, min(len(entries), maxComposerHistory))
	for _, entry := range entries {
		if norm := normalizeHistoryEntry(entry); norm != "" {
			cleaned = append(cleaned, norm)
		}
	}
	if len(cleaned) > maxComposerHistory {
		cleaned = append([]string(nil), cleaned[len(cleaned)-maxComposerHistory:]...)
	}
	h.items = cleaned
	return restore, shouldRestore
}

// Record appends a directly submitted entry and resets active recall state.
func (h *inputHistory) Record(entry string) {
	h.Append(entry)
	h.ResetNavigation()
}

// Append adds a background-released entry (such as a drained queued prompt)
// without interrupting active recall or discarding the stashed draft.
func (h *inputHistory) Append(entry string) {
	entry = normalizeHistoryEntry(entry)
	if entry == "" {
		return
	}
	if len(h.items) > 0 && h.items[len(h.items)-1] == entry {
		return
	}
	h.items = append(h.items, entry)
	if len(h.items) > maxComposerHistory {
		dropped := len(h.items) - maxComposerHistory
		h.items = append([]string(nil), h.items[dropped:]...)
		if h.navigating {
			h.index = max(-1, h.index-dropped)
		}
	}
}

// Up recalls the previous entry, stashing currentText on initial entry into
// recall mode. Returns false if history is empty or already at the oldest item.
func (h *inputHistory) Up(currentText string) (string, bool) {
	if len(h.items) == 0 {
		return "", false
	}
	if !h.navigating {
		h.navigating = true
		h.draft = currentText
		h.index = len(h.items) - 1
		return h.items[h.index], true
	}
	if h.index <= 0 {
		return "", false
	}
	h.index--
	return h.items[h.index], true
}

// Down advances toward newer history entries, restoring the stashed draft once
// past the newest entry. Returns false when not navigating history.
func (h *inputHistory) Down() (string, bool) {
	if !h.navigating {
		return "", false
	}
	if h.index+1 < len(h.items) {
		h.index++
		return h.items[h.index], true
	}
	draft := h.draft
	h.ResetNavigation()
	return draft, true
}

// ResetNavigation exits recall mode and discards any stashed draft.
func (h *inputHistory) ResetNavigation() {
	h.navigating = false
	h.index = -1
	h.draft = ""
}

// Items returns a defensive copy of stored entries in chronological order.
func (h *inputHistory) Items() []string {
	if len(h.items) == 0 {
		return nil
	}
	return append([]string(nil), h.items...)
}
