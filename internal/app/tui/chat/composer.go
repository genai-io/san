package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// ComposerOptions configures the interactive chat input Composer.
type ComposerOptions struct {
	Placeholder       string
	OnSubmit          func(text string)
	OnChange          func(text string)
	OnInterrupt       func()
	OnCycleMode       func()
	OnPopQueuedPrompt func() (string, bool)
	OnScrollToBottom  func()
	Suggestions       *Suggestions
	Completer         widget.Completer
}

// Composer wraps widget.Editor with San's prompt glyph, upward slash-command
// suggestions navigation, Shift+Tab mode cycling, queued-prompt recall, and
// Esc turn interruption while keeping full IME cursor alignment.
type Composer struct {
	editor            *widget.Editor
	suggestions       *Suggestions
	onInterrupt       func()
	onCycleMode       func()
	onPopQueuedPrompt func() (string, bool)
	onScrollToBottom  func()
}

func NewComposer(opts ComposerOptions) *Composer {
	ed := widget.NewEditor(widget.EditorOptions{
		Prompt:          userPromptGlyph,
		Placeholder:     opts.Placeholder,
		MaxVisibleLines: 8,
		OnSubmit:        opts.OnSubmit,
		OnChange:        opts.OnChange,
		Completer:       opts.Completer,
	})
	return &Composer{
		editor:            ed,
		suggestions:       opts.Suggestions,
		onInterrupt:       opts.OnInterrupt,
		onCycleMode:       opts.OnCycleMode,
		onPopQueuedPrompt: opts.OnPopQueuedPrompt,
		onScrollToBottom:  opts.OnScrollToBottom,
	}
}

func (c *Composer) Editor() *widget.Editor { return c.editor }
func (c *Composer) Text() string           { return c.editor.Text() }
func (c *Composer) SetText(s string)       { c.editor.SetText(s) }
func (c *Composer) AddHistory(s string)    { c.editor.AddHistory(s) }
func (c *Composer) Focused() bool          { return c.editor.Focused() }
func (c *Composer) SetFocused(f bool)      { c.editor.SetFocused(f) }
func (c *Composer) Invalidate()            { c.editor.Invalidate() }

func (c *Composer) HandlePaste(e term.PasteEvent) tui.KeyResult {
	return c.editor.HandlePaste(e)
}

func (c *Composer) HandleKey(e term.KeyEvent) tui.KeyResult {
	// When slash-command suggestions are visible, Up/Down navigate candidates,
	// Tab completes, and Esc dismisses them cleanly.
	if c.suggestions != nil && c.suggestions.Visible() {
		switch e.Code {
		case term.KeyUp:
			c.suggestions.Move(-1)
			return tui.KeyResult{Handled: true, Render: true}
		case term.KeyDown:
			c.suggestions.Move(1)
			return tui.KeyResult{Handled: true, Render: true}
		case term.KeyTab:
			if sel, ok := c.suggestions.Selected(); ok {
				text := sel.Name
				if commandExpectsArgs(text) {
					text += " "
				}
				c.editor.SetText(text)
				c.suggestions.Clear()
				return tui.KeyResult{Handled: true, Render: true}
			}
		case term.KeyEscape:
			c.suggestions.Clear()
			return tui.KeyResult{Handled: true, Render: true}
		case term.KeyEnter:
			if !e.Mod.Has(term.ModShift) && !e.Mod.Has(term.ModAlt) {
				if sel, ok := c.suggestions.Selected(); ok {
					c.suggestions.Clear()
					if commandExpectsArgs(sel.Name) && strings.TrimSpace(c.editor.Text()) != sel.Name {
						c.editor.SetText(sel.Name + " ")
						return tui.KeyResult{Handled: true, Render: true}
					}
					c.editor.SetText(sel.Name)
				}
			}
		}
	}
	// Pressing Up on an empty composer recalls the most recently queued prompt
	// so the user can edit or cancel it before the current turn finishes.
	if e.Code == term.KeyUp && c.editor.Text() == "" && c.onPopQueuedPrompt != nil {
		if queued, ok := c.onPopQueuedPrompt(); ok {
			c.editor.SetText(queued)
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	if e.Code == term.KeyEnd && c.editor.Text() == "" && c.onScrollToBottom != nil {
		c.onScrollToBottom()
		return tui.KeyResult{Handled: true, Render: true}
	}
	switch e.String() {
	case "shift+tab":
		if c.onCycleMode != nil {
			c.onCycleMode()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case "esc":
		if c.onInterrupt != nil {
			c.onInterrupt()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return c.editor.HandleKey(e)
}

func commandExpectsArgs(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "/btw", "/goal", "/name", "/loop", "/loop once", "/loop delete",
		"/context limit", "/mcp connect", "/mcp disconnect",
		"/plugin enable", "/plugin disable", "/plugin info",
		"/group join", "/group hold", "/group kick", "/group disband",
		"/flow show":
		return true
	}
	return false
}

func (c *Composer) Render(ctx tui.RenderContext, width int) tui.Lines {
	return c.editor.Render(ctx, width)
}
