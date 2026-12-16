package chat

import (
	"fmt"
	"slices"
	"testing"

	"github.com/genai-io/tui-go/term"
)

func TestComposerHistoryUpDownAndDraftRestore(t *testing.T) {
	suggestions := NewSuggestions()
	c := NewComposer(ComposerOptions{
		Suggestions: suggestions,
		OnChange: func(text string) {
			if text == "/help" {
				suggestions.SetItems([]CommandSuggestion{{Name: "/help"}})
			}
		},
	})
	c.SetHistory([]string{"/help", "second prompt"})

	// Type a draft, recall history up twice, then down back to the draft.
	c.SetText("working draft")

	res := c.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if !res.Handled || !res.Render || c.Text() != "second prompt" {
		t.Fatalf("first Up: res=%+v text=%q, want 'second prompt'", res, c.Text())
	}

	res = c.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if !res.Handled || !res.Render || c.Text() != "/help" {
		t.Fatalf("second Up: res=%+v text=%q, want '/help'", res, c.Text())
	}
	// Recalling a slash command from history must NOT open the suggestions popup
	// and hijack subsequent Up/Down navigation.
	if suggestions.Visible() {
		t.Fatal("recalling /help from history opened suggestions popup")
	}

	// Pressing Up at the oldest entry is a no-op.
	res = c.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if !res.Handled || res.Render || c.Text() != "/help" {
		t.Fatalf("Up at oldest: res=%+v text=%q, want no-op '/help'", res, c.Text())
	}

	// Down advances to newer entry, then restores the stashed draft.
	res = c.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if !res.Handled || !res.Render || c.Text() != "second prompt" {
		t.Fatalf("first Down: res=%+v text=%q, want 'second prompt'", res, c.Text())
	}
	res = c.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if !res.Handled || !res.Render || c.Text() != "working draft" {
		t.Fatalf("second Down: res=%+v text=%q, want 'working draft'", res, c.Text())
	}
	// Down when not navigating is a no-op.
	res = c.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if !res.Handled || res.Render || c.Text() != "working draft" {
		t.Fatalf("Down outside recall: res=%+v text=%q", res, c.Text())
	}
}

func TestComposerHistoryMultilineCursorMovesBeforeRecall(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	c.SetHistory([]string{"older", "line1\nline2"})

	// Recall multi-line entry; cursor starts on line 2.
	c.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if c.Text() != "line1\nline2" {
		t.Fatalf("recalled %q, want multiline entry", c.Text())
	}

	// First Up moves cursor from line 2 to line 1 without leaving the entry.
	res := c.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if !res.Render || c.Text() != "line1\nline2" {
		t.Fatalf("Up from line 2 should move cursor inside entry, got res=%+v text=%q", res, c.Text())
	}

	// Second Up is now at row 0 and recalls "older".
	res = c.HandleKey(term.KeyEvent{Code: term.KeyUp})
	if !res.Render || c.Text() != "older" {
		t.Fatalf("Up from line 0 should recall 'older', got res=%+v text=%q", res, c.Text())
	}

	// Down recalls "line1\nline2" (cursor at last line), then next Down restores "".
	c.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if c.Text() != "line1\nline2" {
		t.Fatalf("Down recalled %q, want 'line1\\nline2'", c.Text())
	}
	c.HandleKey(term.KeyEvent{Code: term.KeyDown})
	if c.Text() != "" {
		t.Fatalf("Down from last line restored %q, want empty draft", c.Text())
	}
}

func TestComposerSetHistoryRestoresUntouchedRecallAndKeepsEdited(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	c.SetHistory([]string{"ws-a-1"})

	// Case 1: untouched recalled preview restores stashed draft on workspace swap.
	c.SetText("my draft")
	c.HistoryUp()
	if c.Text() != "ws-a-1" {
		t.Fatalf("recalled %q", c.Text())
	}
	c.SetHistory([]string{"ws-b-1"})
	if c.Text() != "my draft" {
		t.Fatalf("workspace switch should restore stashed draft, got %q", c.Text())
	}
	c.HistoryUp()
	if c.Text() != "ws-b-1" {
		t.Fatalf("recall after workspace switch = %q, want 'ws-b-1'", c.Text())
	}

	// Case 2: user-edited recalled text is preserved on workspace swap.
	c.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: '!'})
	if c.Text() != "ws-b-1!" {
		t.Fatalf("edited text = %q", c.Text())
	}
	c.SetHistory([]string{"ws-c-1"})
	if c.Text() != "ws-b-1!" {
		t.Fatalf("edited recall was overwritten on workspace switch: got %q", c.Text())
	}
}

func TestComposerAppendHistoryPreservesNavigationAcrossTruncation(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	seed := make([]string, maxComposerHistory)
	for i := range seed {
		seed[i] = fmt.Sprintf("item-%03d", i)
	}
	c.SetHistory(seed)

	// Start browsing at the newest entry while holding a draft.
	c.SetText("in-progress")
	c.HistoryUp()
	if c.Text() != "item-499" {
		t.Fatalf("recalled %q, want item-499", c.Text())
	}

	// Background release appends item-500, evicting item-000; recall index must
	// shift cleanly so Down moves to item-500 and then restores "in-progress".
	c.AppendHistory("item-500")
	if got := c.History(); len(got) != maxComposerHistory || got[0] != "item-001" || got[len(got)-1] != "item-500" {
		t.Fatalf("history after eviction: len=%d first=%q last=%q", len(got), got[0], got[len(got)-1])
	}

	c.HistoryDown()
	if c.Text() != "item-500" {
		t.Fatalf("Down after background Append = %q, want item-500", c.Text())
	}
	c.HistoryDown()
	if c.Text() != "in-progress" {
		t.Fatalf("Down past newest = %q, want stashed draft 'in-progress'", c.Text())
	}
}

func TestComposerRecordHistoryDeduplicatesConsecutiveEntries(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	c.RecordHistory("first")
	c.RecordHistory("first")
	c.RecordHistory("second")
	c.RecordHistory("first")
	if got := c.History(); !slices.Equal(got, []string{"first", "second", "first"}) {
		t.Fatalf("History() = %q, want [first second first]", got)
	}
}

func TestComposerAppendHistoryEvictingOldestDoesNotSkipNextEntry(t *testing.T) {
	c := NewComposer(ComposerOptions{})
	seed := make([]string, maxComposerHistory)
	for i := range seed {
		seed[i] = fmt.Sprintf("item-%03d", i)
	}
	c.SetHistory(seed)

	// Navigate all the way back to the oldest entry while holding a draft.
	c.SetText("my draft")
	for range maxComposerHistory {
		if !c.HistoryUp() {
			t.Fatal("expected HistoryUp to succeed until oldest entry")
		}
	}
	if c.Text() != "item-000" {
		t.Fatalf("at oldest: got %q, want item-000", c.Text())
	}

	// Background release appends item-500, evicting item-000.
	c.AppendHistory("item-500")

	// Up remains a no-op; first Down must visit item-001 (not skip to item-002).
	if c.HistoryUp() {
		t.Fatalf("expected HistoryUp after oldest eviction to be a no-op, got %q", c.Text())
	}
	if !c.HistoryDown() || c.Text() != "item-001" {
		t.Fatalf("first Down after oldest eviction = %q, want item-001", c.Text())
	}

	// Stepping Down through the remaining entries reaches item-500 and then restores the draft.
	for i := 2; i <= maxComposerHistory; i++ {
		if !c.HistoryDown() {
			t.Fatalf("Down at step %d unexpectedly returned false", i)
		}
	}
	if c.Text() != "item-500" {
		t.Fatalf("newest entry = %q, want item-500", c.Text())
	}
	if !c.HistoryDown() || c.Text() != "my draft" {
		t.Fatalf("final Down = %q, want stashed draft 'my draft'", c.Text())
	}
}
