package overlay

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

type VoiceState struct {
	Enabled         bool
	Speak           bool
	Ready           bool
	NeedsModels     bool
	FastModelLabel  string
	RecorderBackend string
	RecorderAvail   bool
	SpeakerAvail    bool
	Issue           string
	Status          string
	StatusErr       bool
}

type VoicePanelCallbacks struct {
	OnToggleVoice func(enable bool) VoiceState
	OnToggleSpeak func(enable bool) VoiceState
	OnOpenModels  func()
	OnClose       func()
}

type VoicePanel struct {
	tui.Node
	state     VoiceState
	cb        VoicePanelCallbacks
	selected  int
	focused   bool
	firstRowY int
}

const voiceRowCount = 2

func NewVoicePanel(state VoiceState, cb VoicePanelCallbacks) *VoicePanel {
	return &VoicePanel{
		state: state,
		cb:    cb,
	}
}

func (p *VoicePanel) SetState(state VoiceState) {
	p.state = state
	p.Changed()
}

func (p *VoicePanel) State() VoiceState { return p.state }
func (p *VoicePanel) Focused() bool     { return p.focused }
func (p *VoicePanel) SetFocused(f bool) { p.focused = f; p.Changed() }

func (p *VoicePanel) HandleKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		if p.cb.OnClose != nil {
			p.cb.OnClose()
		}
		return true
	case term.KeyUp:
		p.selected = (p.selected - 1 + voiceRowCount) % voiceRowCount
		p.Changed()
		return true
	case term.KeyDown:
		p.selected = (p.selected + 1) % voiceRowCount
		p.Changed()
		return true
	case term.KeyEnter:
		p.toggleSelected()
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return true
		}
		switch k.Rune {
		case ' ':
			p.toggleSelected()
			return true
		case 'k':
			p.selected = (p.selected - 1 + voiceRowCount) % voiceRowCount
			p.Changed()
			return true
		case 'j':
			p.selected = (p.selected + 1) % voiceRowCount
			p.Changed()
			return true
		case 'q':
			if p.cb.OnClose != nil {
				p.cb.OnClose()
			}
			return true
		case 'm', 'M':
			if p.cb.OnOpenModels != nil {
				p.cb.OnOpenModels()
			}
			return true
		}
	}
	return true
}

func (p *VoicePanel) toggleSelected() {
	switch p.selected {
	case 0:
		if p.cb.OnToggleVoice != nil {
			p.state = p.cb.OnToggleVoice(!p.state.Enabled)
			p.Changed()
		}
	case 1:
		if p.cb.OnToggleSpeak != nil {
			p.state = p.cb.OnToggleSpeak(!p.state.Speak)
			p.Changed()
		}
	}
}

func (p *VoicePanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if e.WheelDelta < 0 {
			p.selected = max(0, p.selected-1)
		} else {
			p.selected = min(voiceRowCount-1, p.selected+1)
		}
		p.Changed()
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		idx := e.Y - p.firstRowY
		if idx >= 0 && idx < voiceRowCount {
			if p.selected == idx {
				p.toggleSelected()
			} else {
				p.selected = idx
				p.Changed()
			}
			return tui.MouseResult{Handled: true}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *VoicePanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		p.firstRowY = CardBodyStartY(false, false)

		voiceDesc := "Tap Space (empty) or Ctrl+Y to speak"
		if !p.state.Ready {
			if p.state.NeedsModels {
				voiceDesc = "Requires Auto + audio-capable Fast model"
			} else if !p.state.RecorderAvail {
				voiceDesc = "Requires a local microphone recorder"
			}
		}
		speakDesc := "Read fast voice replies aloud (OS TTS)"
		if !p.state.SpeakerAvail {
			speakDesc = "No OS speech backend detected"
		}

		type rowSpec struct {
			label string
			desc  string
			on    bool
		}
		rows := []rowSpec{
			{label: "Voice mode", desc: voiceDesc, on: p.state.Enabled},
			{label: "Spoken replies", desc: speakDesc, on: p.state.Speak},
		}

		const labelCol = 16
		body := make([]string, 0, len(rows))
		for i, r := range rows {
			isSel := i == p.selected
			prefix := "  "
			if isSel {
				prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ")
			}
			check := th.Fg(th.Dim, "[ ]")
			if r.on {
				check = th.Fg(th.Success, "[✓]")
			}
			var label string
			if isSel {
				label = th.Style().Fg(th.TextBright).Bold().Render(r.label)
			} else {
				label = th.Fg(th.Text, r.label)
			}
			pad := strings.Repeat(" ", max(2, labelCol-ansi.Width(r.label)))
			left := prefix + check + " " + label + pad
			descBudget := max(0, innerW-ansi.Width(left))
			line := left
			if descBudget > 0 {
				descClr := th.Dim
				if isSel {
					descClr = th.Muted
				}
				line += th.Fg(descClr, ansi.Truncate(r.desc, descBudget, "…"))
			}
			body = append(body, ansi.Truncate(line, innerW, "…"))
		}

		var footer []string
		if p.state.Ready {
			parts := []string{th.Fg(th.Success, "Ready")}
			if p.state.FastModelLabel != "" {
				parts = append(parts, th.Fg(th.Muted, "Fast: "+p.state.FastModelLabel+" (audio)"))
			}
			if p.state.RecorderBackend != "" {
				parts = append(parts, th.Fg(th.Muted, "Mic: "+p.state.RecorderBackend))
			}
			footer = append(footer, ansi.Truncate(strings.Join(parts, th.Fg(th.Dim, " · ")), innerW, "…"))
		} else if p.state.Issue != "" {
			for _, wl := range wrapStyled("⚠ "+p.state.Issue, innerW, func(line string) string {
				return th.Fg(th.Warning, line)
			}) {
				footer = append(footer, wl)
			}
		}
		if p.state.Status != "" && p.state.Status != p.state.Issue {
			clr := th.Success
			if p.state.StatusErr {
				clr = th.Error
			}
			for _, wl := range wrapStyled(p.state.Status, innerW, func(line string) string {
				return th.Fg(clr, line)
			}) {
				footer = append(footer, wl)
			}
		}

		glyph := "○"
		if p.state.Enabled && p.state.Ready {
			glyph = "◉"
		}

		hints := "↑↓ navigate · Space/Enter toggle · Esc close"
		if p.state.NeedsModels && p.cb.OnOpenModels != nil {
			hints = "↑↓ navigate · Space/Enter toggle · m open /models · Esc close"
		}

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         glyph,
			Title:         "Voice",
			Tagline:       "Tap-to-talk input and spoken replies",
			Focused:       p.focused,
			Body:          body,
			MinBodyHeight: voiceRowCount,
			Footer:        footer,
			Hints:         hints,
		})
	})
}
