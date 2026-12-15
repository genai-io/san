package overlay

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// SecretPrompt is a docked masked-input prompt used when an interactive shell
// command requests a password or token.
type SecretPrompt struct {
	tui.Cache
	prompt   string
	buf      []rune
	focused  bool
	onSubmit func(value string, ok bool)
}

func NewSecretPrompt(prompt string, onSubmit func(value string, ok bool)) *SecretPrompt {
	return &SecretPrompt{
		prompt:   strings.TrimSpace(prompt),
		onSubmit: onSubmit,
	}
}

func (s *SecretPrompt) Focused() bool { return s.focused }
func (s *SecretPrompt) SetFocused(f bool) {
	s.focused = f
	s.Invalidate()
}

func (s *SecretPrompt) HandlePaste(e term.PasteEvent) tui.KeyResult {
	clean := strings.ReplaceAll(strings.ReplaceAll(e.Text, "\r", ""), "\n", "")
	if clean == "" {
		return tui.KeyResult{Handled: true}
	}
	s.buf = append(s.buf, []rune(clean)...)
	s.Invalidate()
	return tui.KeyResult{Handled: true, Render: true}
}

func (s *SecretPrompt) HandleKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEnter:
		val := string(s.buf)
		for i := range s.buf {
			s.buf[i] = 0
		}
		s.buf = nil
		if s.onSubmit != nil {
			s.onSubmit(val, true)
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEscape:
		for i := range s.buf {
			s.buf[i] = 0
		}
		s.buf = nil
		if s.onSubmit != nil {
			s.onSubmit("", false)
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		if len(s.buf) > 0 {
			s.buf[len(s.buf)-1] = 0
			s.buf = s.buf[:len(s.buf)-1]
			s.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) && k.Rune == 'c' {
			for i := range s.buf {
				s.buf[i] = 0
			}
			s.buf = nil
			if s.onSubmit != nil {
				s.onSubmit("", false)
			}
			return tui.KeyResult{Handled: true, Render: true}
		}
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			s.buf = append(s.buf, k.Rune)
			s.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	return tui.KeyResult{Handled: true}
}

func (s *SecretPrompt) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		contentW := max(1, cols-4)
		title := s.prompt
		if title == "" {
			title = "Enter secret"
		}
		masked := clipInputTail(strings.Repeat("•", len(s.buf)), max(1, contentW-3))
		cursor := ""
		if s.focused {
			cursor = ansi.CursorMarker + ansi.SoftCursor(" ")
		}
		return []string{
			"",
			"  " + th.Fg(th.Warning, "⚿ ") + th.Style().Fg(th.TextBright).Bold().Render(ansi.Truncate(title, max(1, contentW-2), "…")),
			"  " + th.Fg(th.Accent, "❭ ") + th.Fg(th.TextBright, masked) + cursor,
			"  " + th.Fg(th.Muted, ansi.Truncate("Enter submit · Esc cancel", contentW, "…")),
			"",
		}
	})
}
