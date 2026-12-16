package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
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
	OnPasteImage      func() bool
	OnAcceptMission   func() bool
	Suggestions       *Suggestions
	Completer         widget.Completer
}

// Composer wraps widget.Editor with San's prompt glyph, upward slash-command
// suggestions navigation, Shift+Tab mode cycling, queued-prompt recall, image
// clipboard paste, ghost prompt suggestions, and Esc turn interruption while
// keeping full IME cursor alignment.
type Composer struct {
	editor            *widget.Editor
	suggestions       *Suggestions
	history           inputHistory
	onInterrupt       func()
	onCycleMode       func()
	onPopQueuedPrompt func() (string, bool)
	onScrollToBottom  func()
	onPasteImage      func() bool
	onAcceptMission   func() bool
	ghostSuggestion   string
	missionOffer      string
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
		history:           newInputHistory(),
		onInterrupt:       opts.OnInterrupt,
		onCycleMode:       opts.OnCycleMode,
		onPopQueuedPrompt: opts.OnPopQueuedPrompt,
		onScrollToBottom:  opts.OnScrollToBottom,
		onPasteImage:      opts.OnPasteImage,
		onAcceptMission:   opts.OnAcceptMission,
	}
}

func (c *Composer) Editor() *widget.Editor { return c.editor }
func (c *Composer) Text() string           { return c.editor.Text() }
func (c *Composer) SetText(s string) {
	c.history.ResetNavigation()
	c.editor.SetText(s)
}
func (c *Composer) InsertText(s string)    { c.editor.HandlePaste(term.PasteEvent{Text: s}) }
func (c *Composer) RecordHistory(s string) { c.history.Record(s) }
func (c *Composer) AppendHistory(s string) { c.history.Append(s) }
func (c *Composer) History() []string      { return c.history.Items() }

// SetHistory replaces the composer's input history (on startup or workspace
// change). If an untouched recalled entry from the prior workspace is active,
// the stashed draft is restored.
func (c *Composer) SetHistory(entries []string) {
	if restore, ok := c.history.Set(entries, c.editor.Text()); ok {
		c.editor.SetText(restore)
		if c.suggestions != nil {
			c.suggestions.Clear()
		}
	}
}

// HistoryUp recalls the previous submitted prompt, stashing any current draft.
func (c *Composer) HistoryUp() bool {
	text, ok := c.history.Up(c.editor.Text())
	if !ok {
		return false
	}
	c.ghostSuggestion = ""
	c.editor.SetText(text)
	if c.suggestions != nil {
		c.suggestions.Clear()
	}
	return true
}

// HistoryDown advances toward newer history entries or restores the stashed draft.
func (c *Composer) HistoryDown() bool {
	text, ok := c.history.Down()
	if !ok {
		return false
	}
	c.ghostSuggestion = ""
	c.editor.SetText(text)
	if c.suggestions != nil {
		c.suggestions.Clear()
	}
	return true
}

func (c *Composer) Focused() bool     { return c.editor.Focused() }
func (c *Composer) SetFocused(f bool) { c.editor.SetFocused(f) }
func (c *Composer) Invalidate()       { c.editor.Invalidate() }

func (c *Composer) SetGhostSuggestion(s string) {
	s = strings.TrimSpace(s)
	if c.ghostSuggestion == s {
		return
	}
	c.ghostSuggestion = s
	c.editor.Invalidate()
}

func (c *Composer) GhostSuggestion() string { return c.ghostSuggestion }

func (c *Composer) SetMissionOffer(s string) {
	if c.missionOffer == s {
		return
	}
	c.missionOffer = s
	c.editor.Invalidate()
}

func (c *Composer) HandlePaste(e term.PasteEvent) tui.KeyResult {
	c.ghostSuggestion = ""
	return c.editor.HandlePaste(e)
}

func (c *Composer) HandleKey(e term.KeyEvent) tui.KeyResult {
	// Clipboard image paste (Ctrl+V / Ctrl+Y).
	if (e.String() == "ctrl+v" || e.String() == "ctrl+y") && c.onPasteImage != nil {
		if c.onPasteImage() {
			c.ghostSuggestion = ""
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	// When slash-command or @file suggestions are visible, Up/Down navigate
	// candidates, Tab completes, Esc dismisses, and Shift+Tab is ignored.
	if c.suggestions != nil && c.suggestions.Visible() {
		if e.String() == "shift+tab" {
			return tui.KeyResult{Handled: true}
		}
		switch e.Code {
		case term.KeyUp:
			c.suggestions.Move(-1)
			return tui.KeyResult{Handled: true, Render: true}
		case term.KeyDown:
			c.suggestions.Move(1)
			return tui.KeyResult{Handled: true, Render: true}
		case term.KeyTab:
			if sel, ok := c.suggestions.Selected(); ok {
				text := sel.Insert
				if text == "" {
					text = sel.Name
					if commandExpectsArgs(text) {
						text += " "
					}
				}
				c.SetText(text)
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
					if sel.KeepEditing {
						text := sel.Insert
						if text == "" {
							text = sel.Name
						}
						c.SetText(text)
						return tui.KeyResult{Handled: true, Render: true}
					}
					if commandExpectsArgs(sel.Name) && strings.TrimSpace(c.editor.Text()) != sel.Name {
						c.SetText(sel.Name + " ")
						return tui.KeyResult{Handled: true, Render: true}
					}
					c.SetText(sel.Name)
				}
			}
		}
	}
	// Accept idle Autopilot mission offer on Enter when composer is empty.
	if e.Code == term.KeyEnter && !e.Mod.Has(term.ModShift) && !e.Mod.Has(term.ModAlt) &&
		c.editor.Text() == "" && c.missionOffer != "" && c.onAcceptMission != nil {
		if c.onAcceptMission() {
			c.missionOffer = ""
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	// Accept idle ghost suggestion on Tab or Right when composer is empty.
	if (e.Code == term.KeyTab || e.Code == term.KeyRight) && c.editor.Text() == "" && c.ghostSuggestion != "" {
		s := c.ghostSuggestion
		c.ghostSuggestion = ""
		c.SetText(s)
		return tui.KeyResult{Handled: true, Render: true}
	}
	// Pressing Up on an empty composer recalls the most recently queued prompt
	// so the user can edit or cancel it before the current turn finishes.
	if e.Code == term.KeyUp && e.Mod == 0 && c.editor.Text() == "" && c.onPopQueuedPrompt != nil {
		if queued, ok := c.onPopQueuedPrompt(); ok {
			c.SetText(queued)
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
		if c.ghostSuggestion != "" {
			c.ghostSuggestion = ""
			c.editor.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if c.onInterrupt != nil {
			c.onInterrupt()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	if e.Code == term.KeyRune && c.ghostSuggestion != "" {
		c.ghostSuggestion = ""
	}
	if e.Code == term.KeyBackspace && e.Mod == 0 {
		before := c.editor.Text()
		res := c.editor.HandleKey(e)
		after := c.editor.Text()
		if extra := atomicImageTokenRemainder(before, after); extra > 0 {
			for range extra {
				c.editor.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
			}
			res.Render = true
		}
		return res
	}
	if e.Mod == 0 && (e.Code == term.KeyUp || e.Code == term.KeyDown) {
		// Delegate to widget.Editor first so multi-line buffers move between
		// lines before triggering history recall at the top/bottom boundary.
		// Because widget.Editor's own history stays empty, res.Render is true
		// iff the cursor actually moved between lines.
		res := c.editor.HandleKey(e)
		if res.Render {
			return res
		}
		if e.Code == term.KeyUp {
			if c.HistoryUp() {
				return tui.KeyResult{Handled: true, Render: true}
			}
			return res
		}
		if c.HistoryDown() {
			return tui.KeyResult{Handled: true, Render: true}
		}
		return res
	}
	return c.editor.HandleKey(e)
}

// atomicImageTokenRemainder returns how many additional backspaces to send
// when a single Backspace just deleted the closing ']' of an inline
// "[Image #N]" placeholder so the whole placeholder deletes atomically.
func atomicImageTokenRemainder(before, after string) int {
	br := []rune(before)
	ar := []rune(after)
	if len(br) != len(ar)+1 {
		return 0
	}
	pos := 0
	for pos < len(ar) && br[pos] == ar[pos] {
		pos++
	}
	if br[pos] != ']' {
		return 0
	}
	// Verify the rest of br matches ar after the deleted rune.
	for i := pos; i < len(ar); i++ {
		if br[i+1] != ar[i] {
			return 0
		}
	}
	// Scan backward from pos for digits preceded by "[Image #".
	const prefix = "[Image #"
	digitEnd := pos
	digitStart := pos
	for digitStart > 0 && br[digitStart-1] >= '0' && br[digitStart-1] <= '9' {
		digitStart--
	}
	if digitStart == digitEnd {
		return 0
	}
	pRunes := []rune(prefix)
	tokenStart := digitStart - len(pRunes)
	if tokenStart < 0 {
		return 0
	}
	for i, r := range pRunes {
		if br[tokenStart+i] != r {
			return 0
		}
	}
	return pos - tokenStart
}

func commandExpectsArgs(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "/btw", "/goal", "/name", "/loop", "/loop once", "/loop delete",
		"/context limit", "/mcp connect", "/mcp disconnect",
		"/plugin enable", "/plugin disable", "/plugin info",
		"/group join", "/group hold", "/group kick", "/group disband",
		"/flow show", "/flow run", "/flow edit", "/flow inspect", "/flow stop", "/flow new", "/flow from-skill":
		return true
	}
	return false
}

func (c *Composer) Render(ctx tui.RenderContext, width int) tui.Lines {
	lines := c.editor.Render(ctx, width)
	if c.editor.Text() != "" {
		return lines
	}
	hint := c.missionOffer
	if hint == "" && c.ghostSuggestion != "" {
		hint = c.ghostSuggestion
	}
	if hint == "" || len(lines.Rows) == 0 {
		return lines
	}
	th := ctx.ThemeOrDefault()
	promptW := ansi.Width(userPromptGlyph)
	avail := max(1, width-promptW-1)
	cursor := ""
	if c.editor.Focused() {
		cursor = ansi.CursorMarker
	}
	row := th.Fg(th.Accent, userPromptGlyph) + cursor + th.Fg(th.Dim, ansi.Truncate(hint, avail, "…"))
	return tui.Lines{Rows: []string{row}, Width: width, Version: lines.Version + 1}
}
