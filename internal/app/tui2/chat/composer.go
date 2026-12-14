package chat

import (
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// ComposerOptions configures the interactive chat input Composer.
type ComposerOptions struct {
	Placeholder string
	OnSubmit    func(text string)
	OnChange    func(text string)
	OnInterrupt func()
	OnCycleMode func()
	Suggestions *Suggestions
	Completer   widget.Completer
}

// Composer wraps widget.Editor with San's prompt glyph, upward slash-command
// suggestions navigation, Shift+Tab mode cycling, and Esc turn interruption
// while keeping full IME cursor alignment.
type Composer struct {
	editor      *widget.Editor
	suggestions *Suggestions
	onInterrupt func()
	onCycleMode func()
}

func NewComposer(opts ComposerOptions) *Composer {
	ed := widget.NewEditor(widget.EditorOptions{
		Prompt:      userPromptGlyph,
		Placeholder: opts.Placeholder,
		OnSubmit:    opts.OnSubmit,
		OnChange:    opts.OnChange,
		Completer:   opts.Completer,
	})
	return &Composer{
		editor:      ed,
		suggestions: opts.Suggestions,
		onInterrupt: opts.OnInterrupt,
		onCycleMode: opts.OnCycleMode,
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
				c.editor.SetText(sel.Name)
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
					c.editor.SetText(sel.Name)
				}
			}
		}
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

func (c *Composer) Render(ctx tui.RenderContext, width int) tui.Lines {
	return c.editor.Render(ctx, width)
}
