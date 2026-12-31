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
	tui.Node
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
	s.Changed()
}

// PromptSummary returns a safe summary without ever exposing the typed secret.
func (s *SecretPrompt) PromptSummary() string {
	if s != nil && s.prompt != "" {
		return "awaiting secret input: " + s.prompt
	}
	return "awaiting secret input"
}

func (s *SecretPrompt) HandlePaste(e term.PasteEvent) bool {
	clean := strings.ReplaceAll(strings.ReplaceAll(e.Text, "\r", ""), "\n", "")
	if clean == "" {
		return true
	}
	s.buf = append(s.buf, []rune(clean)...)
	s.Changed()
	return true
}

func (s *SecretPrompt) HandleKey(k term.KeyEvent) bool {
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
		return true
	case term.KeyEscape:
		for i := range s.buf {
			s.buf[i] = 0
		}
		s.buf = nil
		if s.onSubmit != nil {
			s.onSubmit("", false)
		}
		return true
	case term.KeyBackspace:
		if len(s.buf) > 0 {
			s.buf[len(s.buf)-1] = 0
			s.buf = s.buf[:len(s.buf)-1]
			s.Changed()
		}
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) && k.Rune == 'c' {
			for i := range s.buf {
				s.buf[i] = 0
			}
			s.buf = nil
			if s.onSubmit != nil {
				s.onSubmit("", false)
			}
			return true
		}
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			s.buf = append(s.buf, k.Rune)
			s.Changed()
			return true
		}
	}
	return true
}

func (s *SecretPrompt) Render(ctx tui.RenderContext, width int) []string {
	return s.Cache(ctx, width, func(cols int) []string {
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
