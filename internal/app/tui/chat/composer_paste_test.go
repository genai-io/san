package chat

import (
	"testing"

	"github.com/genai-io/tui-go/term"
)

func TestComposerPasteImageShortcutsAndFallbacks(t *testing.T) {
	imageCalls := 0
	hasImage := true
	var pastedPaths []string

	c := NewComposer(ComposerOptions{
		OnPasteImage: func() bool {
			imageCalls++
			return hasImage
		},
		OnPasteText: func(text string) bool {
			pastedPaths = append(pastedPaths, text)
			return text == `"/tmp/shot.png"`
		},
	})

	for _, ev := range []term.KeyEvent{
		{Code: term.KeyRune, Rune: 'v', Mod: term.ModCtrl},
		{Code: term.KeyRune, Rune: 'v', Mod: term.ModAlt},
		{Code: term.KeyRune, Rune: 'V', Mod: term.ModAlt},
	} {
		if !c.HandleKey(ev) {
			t.Fatalf("expected %s to trigger image paste", ev.String())
		}
	}
	if imageCalls != 3 {
		t.Fatalf("OnPasteImage called %d times, want 3", imageCalls)
	}

	// Empty bracketed paste falls back to clipboard image read.
	if !c.HandlePaste(term.PasteEvent{Text: ""}) || imageCalls != 4 {
		t.Fatalf("expected empty paste event to invoke OnPasteImage (calls=%d)", imageCalls)
	}

	// Pasted image path is intercepted before inserting raw text.
	if !c.HandlePaste(term.PasteEvent{Text: `"/tmp/shot.png"`}) {
		t.Fatal("expected pasted image path to be intercepted")
	}
	if c.Text() != "" {
		t.Fatalf("expected composer text empty after intercepted image path, got %q", c.Text())
	}

	// Ordinary text paste still inserts into the editor.
	if !c.HandlePaste(term.PasteEvent{Text: "hello world"}) || c.Text() != "hello world" {
		t.Fatalf("expected plain text paste in editor, got %q", c.Text())
	}

	// Alt+V (including uppercase with Caps Lock) with no clipboard image is swallowed without inserting text.
	hasImage = false
	for _, ev := range []term.KeyEvent{
		{Code: term.KeyRune, Rune: 'v', Mod: term.ModAlt},
		{Code: term.KeyRune, Rune: 'V', Mod: term.ModAlt},
	} {
		if !c.HandleKey(ev) {
			t.Fatalf("expected %s to be consumed even when clipboard has no image", ev.String())
		}
	}
	if c.Text() != "hello world" {
		t.Fatalf("Alt+V leaked text into composer: %q", c.Text())
	}
}
