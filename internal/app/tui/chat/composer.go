package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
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
	OnPasteText       func(text string) bool
	OnAcceptMission   func() bool
	OnCopy            func(text string)
	Suggestions       *Suggestions
	Completer         widget.Completer
}

type textPos struct {
	row int
	col int
}

type composerSelection struct {
	dragging bool
	active   bool
	anchor   textPos
	focus    textPos
}

func (s composerSelection) ordered() (start, end textPos) {
	start, end = s.anchor, s.focus
	if start.row > end.row || (start.row == end.row && start.col > end.col) {
		start, end = end, start
	}
	return start, end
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
	onPasteText       func(text string) bool
	onAcceptMission   func() bool
	onCopy            func(text string)
	ghostSuggestion   string
	missionOffer      string
	promptTarget      string
	voicePlaceholder  string
	voiceFallbackHint string
	voiceDraftHint    string
	voiceIndicator    VoiceIndicator

	renderedLines []string
	promptWidth   int
	selection     composerSelection
}

// VoiceIndicator overrides the input row while Tap-to-Talk voice recording is
// active, preserving any underlying composer draft.
type VoiceIndicator struct {
	Active  bool
	Badge   string
	Meter   string
	Label   string
	Warning bool
	Hint    string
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
		onPasteText:       opts.OnPasteText,
		onAcceptMission:   opts.OnAcceptMission,
		onCopy:            opts.OnCopy,
	}
}

func (c *Composer) Editor() *widget.Editor { return c.editor }
func (c *Composer) SetPromptTarget(target string) {
	cleaned := sanitizeSingleLine(target)
	if c.promptTarget == cleaned {
		return
	}
	c.promptTarget = cleaned
	c.editor.Changed()
}
func (c *Composer) Text() string { return c.editor.Text() }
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
	c.editor.Changed()
}

func (c *Composer) GhostSuggestion() string { return c.ghostSuggestion }

func (c *Composer) SetMissionOffer(s string) {
	if c.missionOffer == s {
		return
	}
	c.missionOffer = s
	c.editor.Changed()
}

func (c *Composer) SetVoiceIndicator(v VoiceIndicator) bool {
	if c.voiceIndicator == v {
		return false
	}
	if v.Active {
		c.ClearSelection()
	}
	c.voiceIndicator = v
	c.editor.Changed()
	return true
}

func (c *Composer) SetVoiceReadyPrompts(placeholder, fallbackHint, draftHint string) {
	placeholder = strings.TrimSpace(placeholder)
	fallbackHint = strings.TrimSpace(fallbackHint)
	draftHint = strings.TrimSpace(draftHint)
	if c.voicePlaceholder == placeholder && c.voiceFallbackHint == fallbackHint && c.voiceDraftHint == draftHint {
		return
	}
	c.voicePlaceholder = placeholder
	c.voiceFallbackHint = fallbackHint
	c.voiceDraftHint = draftHint
	c.editor.Changed()
}

func (c *Composer) HandlePaste(e term.PasteEvent) bool {
	if c.voiceIndicator.Active {
		return true
	}
	c.ClearSelection()
	c.ghostSuggestion = ""
	if e.Text == "" {
		if c.onPasteImage != nil && c.onPasteImage() {
			return true
		}
		return false
	}
	if c.onPasteText != nil && c.onPasteText(e.Text) {
		return true
	}
	return c.editor.HandlePaste(e)
}

func (c *Composer) Selection() string {
	if !c.selection.active || len(c.renderedLines) == 0 {
		return ""
	}
	start, end := c.selection.ordered()
	startRow := max(0, min(start.row, len(c.renderedLines)-1))
	endRow := max(0, min(end.row, len(c.renderedLines)-1))
	if startRow > endRow {
		return ""
	}
	var out []string
	for row := startRow; row <= endRow; row++ {
		line := c.renderedLines[row]
		lineW := ansi.Width(line)
		lo := c.promptWidth
		hi := lineW
		if row == startRow {
			lo = max(c.promptWidth, min(start.col, lineW))
		}
		if row == endRow {
			hi = max(lo, min(end.col, lineW))
		}
		if hi <= lo {
			out = append(out, "")
			continue
		}
		out = append(out, strings.TrimRight(ansi.ExtractRange(line, lo, hi), " "))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func (c *Composer) ClearSelection() {
	if !c.selection.active && !c.selection.dragging {
		return
	}
	c.selection.active = false
	c.selection.dragging = false
	c.editor.Changed()
}

func (c *Composer) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if c.voiceIndicator.Active {
		return tui.MouseResult{}
	}
	if len(c.renderedLines) == 0 || c.editor.Text() == "" {
		if e.Type == term.MousePress && e.Button == term.MouseLeft {
			c.ClearSelection()
			return tui.MouseResult{Focus: true}
		}
		return tui.MouseResult{}
	}
	clampPos := func(x, y int) textPos {
		row := max(0, min(y, len(c.renderedLines)-1))
		col := max(c.promptWidth, min(x, ansi.Width(c.renderedLines[row])))
		return textPos{row: row, col: col}
	}

	switch e.Type {
	case term.MousePress:
		if e.Button != term.MouseLeft {
			return tui.MouseResult{}
		}
		pos := clampPos(e.X, e.Y)
		c.selection = composerSelection{dragging: true, anchor: pos, focus: pos}
		c.editor.Changed()
		return tui.MouseResult{Handled: true, Focus: true, Capture: true}
	case term.MouseDrag:
		if !c.selection.dragging {
			return tui.MouseResult{}
		}
		c.selection.focus = clampPos(e.X, e.Y)
		c.selection.active = c.selection.anchor != c.selection.focus
		c.editor.Changed()
		return tui.MouseResult{Handled: true}
	case term.MouseRelease:
		if !c.selection.dragging {
			return tui.MouseResult{}
		}
		c.selection.focus = clampPos(e.X, e.Y)
		c.selection.active = c.selection.anchor != c.selection.focus
		c.selection.dragging = false
		if c.selection.active && c.onCopy != nil {
			if sel := c.Selection(); sel != "" {
				c.onCopy(sel)
			}
		}
		c.editor.Changed()
		return tui.MouseResult{Handled: true}
	}
	return tui.MouseResult{}
}

func (c *Composer) HandleKey(e term.KeyEvent) bool {
	if c.selection.active {
		if e.Code == term.KeyEscape {
			c.ClearSelection()
			return true
		}
		c.ClearSelection()
	}
	// Clipboard paste (Ctrl+V on macOS/Linux, Alt+V on Windows/WSL).
	key := e.String()
	isCtrlV := strings.EqualFold(key, "ctrl+v")
	isAltV := strings.EqualFold(key, "alt+v")
	if (isCtrlV || isAltV) && c.onPasteImage != nil {
		if c.onPasteImage() {
			c.ghostSuggestion = ""
			return true
		}
		if isAltV {
			return true
		}
	}
	// When slash-command or @file suggestions are visible, Up/Down navigate
	// candidates, Tab completes, Esc dismisses, and Shift+Tab is ignored.
	if c.suggestions != nil && c.suggestions.Visible() {
		if e.String() == "shift+tab" {
			return true
		}
		switch e.Code {
		case term.KeyUp:
			c.suggestions.Move(-1)
			return true
		case term.KeyDown:
			c.suggestions.Move(1)
			return true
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
				return true
			}
		case term.KeyEscape:
			c.suggestions.Clear()
			return true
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
						return true
					}
					if commandExpectsArgs(sel.Name) && strings.TrimSpace(c.editor.Text()) != sel.Name {
						c.SetText(sel.Name + " ")
						return true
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
			return true
		}
	}
	// Accept idle ghost suggestion on Tab or Right when composer is empty.
	if (e.Code == term.KeyTab || e.Code == term.KeyRight) && c.editor.Text() == "" && c.ghostSuggestion != "" {
		s := c.ghostSuggestion
		c.ghostSuggestion = ""
		c.SetText(s)
		return true
	}
	// Pressing Up on an empty composer recalls the most recently queued prompt
	// so the user can edit or cancel it before the current turn finishes.
	if e.Code == term.KeyUp && e.Mod == 0 && c.editor.Text() == "" && c.onPopQueuedPrompt != nil {
		if queued, ok := c.onPopQueuedPrompt(); ok {
			c.SetText(queued)
			return true
		}
	}
	if e.Code == term.KeyEnd && c.editor.Text() == "" && c.onScrollToBottom != nil {
		c.onScrollToBottom()
		return true
	}
	switch e.String() {
	case "shift+tab":
		if c.onCycleMode != nil {
			c.onCycleMode()
		}
		return true
	case "esc":
		if c.ghostSuggestion != "" {
			c.ghostSuggestion = ""
			c.editor.Changed()
			return true
		}
		if c.onInterrupt != nil {
			c.onInterrupt()
		}
		return true
	}
	if e.Code == term.KeyRune && c.ghostSuggestion != "" {
		c.ghostSuggestion = ""
	}
	if e.Code == term.KeyBackspace && e.Mod == 0 {
		before := c.editor.Text()
		handled := c.editor.HandleKey(e)
		after := c.editor.Text()
		if extra := atomicImageTokenRemainder(before, after); extra > 0 {
			for range extra {
				c.editor.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
			}
			return true
		}
		return handled
	}
	if e.Mod == 0 && (e.Code == term.KeyUp || e.Code == term.KeyDown) {
		// Delegate to widget.Editor first so multi-line buffers move between
		// lines before triggering history recall at the top/bottom boundary.
		beforeRow, _ := c.editor.Cursor()
		c.editor.HandleKey(e)
		if afterRow, _ := c.editor.Cursor(); afterRow != beforeRow {
			return true
		}
		if e.Code == term.KeyUp {
			c.HistoryUp()
			return true
		}
		c.HistoryDown()
		return true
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
		"/desk", "/desk group", "/desk hold", "/all", "/all?", "/drop", "/stop", "/autonomy":
		return true
	}
	return false
}

func (c *Composer) Render(ctx tui.RenderContext, width int) []string {
	th := ctx.ThemeOrDefault()
	if c.voiceIndicator.Active {
		var left strings.Builder
		if dot, rest, ok := strings.Cut(c.voiceIndicator.Badge, " "); ok && rest != "" {
			left.WriteString(th.Fg(th.Error, dot))
			left.WriteString(" ")
			left.WriteString(th.Fg(th.TextBright, rest))
		} else {
			left.WriteString(th.Style().Fg(th.Error).Bold().Render(c.voiceIndicator.Badge))
		}
		if c.voiceIndicator.Meter != "" {
			left.WriteString("  ")
			left.WriteString(styleVoiceMeter(th, c.voiceIndicator.Meter))
		}
		if c.voiceIndicator.Label != "" {
			left.WriteString("  ")
			labelColor := th.TextBright
			if c.voiceIndicator.Warning {
				labelColor = th.Warning
			}
			left.WriteString(th.Fg(labelColor, c.voiceIndicator.Label))
		}
		leftStr := left.String()
		row := leftStr
		if c.voiceIndicator.Hint != "" {
			hintPlain := c.voiceIndicator.Hint
			hintStyled := styleVoiceControlHints(th, hintPlain)
			if width-ansi.Width(leftStr)-ansi.Width(hintPlain) >= 4 {
				row = leftStr + "    " + hintStyled
			} else {
				row = leftStr + "  " + hintStyled
			}
		}
		row = ansi.Truncate(row, max(1, width), "…")
		c.promptWidth = 0
		c.renderedLines = append(c.renderedLines[:0], row)
		return []string{row}
	}
	prefix := ""
	prefixW := 0
	if c.promptTarget != "" {
		raw := c.promptTarget + " "
		prefixW = ansi.Width(raw)
		if prefixW < width-4 {
			prefix = th.Style().Fg(th.Accent).Bold().Render(c.promptTarget) + " "
		} else {
			prefixW = 0
		}
	}
	innerW := max(1, width-prefixW)
	lines := c.editor.Render(ctx, innerW)
	inlineVoicePlaceholder := false
	if c.editor.Text() == "" {
		hint := c.missionOffer
		if hint == "" && c.ghostSuggestion != "" {
			hint = c.ghostSuggestion
		}
		if hint == "" && c.voicePlaceholder != "" {
			hint = c.voicePlaceholder
			inlineVoicePlaceholder = true
		}
		if hint != "" && len(lines) > 0 {
			promptW := ansi.Width(userPromptGlyph)
			avail := max(1, innerW-promptW-1)
			cursor := ""
			if c.editor.Focused() {
				cursor = ansi.CursorMarker
			}
			row := th.Fg(th.Accent, userPromptGlyph) + cursor + th.Fg(th.Dim, ansi.Truncate(hint, avail, "…"))
			lines = []string{row}
		}
	}
	if prefixW > 0 {
		pad := strings.Repeat(" ", prefixW)
		out := make([]string, len(lines))
		for i, l := range lines {
			if i == 0 {
				out[i] = prefix + l
			} else {
				out[i] = pad + l
			}
		}
		lines = out
	}
	c.promptWidth = prefixW + ansi.Width(userPromptGlyph)
	c.renderedLines = append(c.renderedLines[:0], lines...)
	if !c.selection.active && len(lines) > 0 {
		var hint string
		switch {
		case c.editor.Text() != "":
			hint = c.voiceDraftHint
		case !inlineVoicePlaceholder:
			hint = c.voiceFallbackHint
		}
		if hint != "" {
			targetIdx := len(lines) - 1
			leftW := ansi.Width(lines[targetIdx])
			hintW := ansi.Width(hint) + 1
			if gap := width - leftW - hintW; gap >= 3 {
				out := make([]string, len(lines))
				copy(out, lines)
				out[targetIdx] = lines[targetIdx] + strings.Repeat(" ", gap) + styleVoiceReadyHint(th, hint)
				return out
			}
		}
	}
	if !c.selection.active || len(lines) == 0 {
		return lines
	}
	selPrefix := composerSelectionPrefix(th)
	start, end := c.selection.ordered()
	out := make([]string, len(lines))
	copy(out, lines)
	for row := max(0, start.row); row <= min(len(out)-1, end.row); row++ {
		w := ansi.Width(out[row])
		lo := c.promptWidth
		hi := w
		if row == start.row {
			lo = max(c.promptWidth, min(start.col, w))
		}
		if row == end.row {
			hi = max(lo, min(end.col, w))
		}
		if hi > lo {
			out[row] = ansi.Highlight(out[row], lo, hi, selPrefix)
		}
	}
	return out
}

func styleVoiceMeter(th *theme.Theme, meter string) string {
	var sb strings.Builder
	for _, r := range meter {
		s := string(r)
		if r == '▁' {
			sb.WriteString(th.Fg(th.Dim, s))
		} else {
			sb.WriteString(th.Fg(th.Accent, s))
		}
	}
	return sb.String()
}

func styleVoiceControlHints(th *theme.Theme, hints string) string {
	parts := strings.Split(hints, " · ")
	styled := make([]string, len(parts))
	for i, part := range parts {
		if key, desc, ok := strings.Cut(part, " "); ok && desc != "" {
			styled[i] = th.Fg(th.Muted, key) + " " + th.Fg(th.Dim, desc)
		} else {
			styled[i] = th.Fg(th.Muted, part)
		}
	}
	return strings.Join(styled, th.Fg(th.Dim, " · "))
}

func styleVoiceReadyHint(th *theme.Theme, hint string) string {
	if before, after, ok := strings.Cut(hint, " speak"); ok {
		return th.Fg(th.Muted, before) + th.Fg(th.Dim, " speak"+after)
	}
	return th.Fg(th.Dim, hint)
}

func composerSelectionPrefix(th *theme.Theme) string {
	if th == nil || th.Profile == theme.ProfileNone {
		return "\x1b[7m"
	}
	fg := th.SelectionFg.ANSI(true, th.Profile)
	bg := th.SelectionBg.ANSI(false, th.Profile)
	switch {
	case fg != "" && bg != "":
		return fmt.Sprintf("\x1b[%s;%sm", fg, bg)
	case bg != "":
		return fmt.Sprintf("\x1b[%sm", bg)
	default:
		return "\x1b[7m"
	}
}
