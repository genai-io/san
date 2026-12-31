package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

type VoiceDeviceOption struct {
	ID    string
	Label string
}

type VoiceState struct {
	Enabled          bool
	Speak            bool
	Ready            bool
	NeedsModels      bool
	FastModelLabel   string
	RecorderBackend  string
	RecorderAvail    bool
	SpeakerAvail     bool
	SpeakerBackend   string
	InputDevice      string
	InputDeviceLabel string
	InputDeviceEnv   string
	Devices          []VoiceDeviceOption
	DeviceListErr    string
	DevicesLoaded    bool
	DevicesLoading   bool
	Issue            string
	Status           string
	StatusErr        bool
}

type VoicePanelCallbacks struct {
	OnToggleVoice  func(enable bool) VoiceState
	OnToggleSpeak  func(enable bool) VoiceState
	OnLoadDevices  func() VoiceState
	OnSelectDevice func(deviceID string) VoiceState
	OnOpenModels   func()
	OnClose        func()
}

type VoicePanel struct {
	tui.Node
	state           VoiceState
	cb              VoicePanelCallbacks
	selected        int
	deviceScroll    int
	visibleDevices  int
	devicesHidden   bool
	lastViewportH   int
	autoFocusDevice bool
	focused         bool
	statusGen       uint64
	rowY            map[int]int
}

const voiceToggleCount = 2

func NewVoicePanel(state VoiceState, cb VoicePanelCallbacks) *VoicePanel {
	return &VoicePanel{
		state: state,
		cb:    cb,
	}
}

// NewVoiceDevicePanel opens the unified Voice card pre-focused on the active
// microphone row so users can pick an input in one glance without nested menus.
func NewVoiceDevicePanel(state VoiceState, cb VoicePanelCallbacks) *VoicePanel {
	p := &VoicePanel{
		state:           state,
		cb:              cb,
		autoFocusDevice: !state.DevicesLoaded,
	}
	p.focusActiveDevice()
	return p
}

func (p *VoicePanel) applyUpdatedState(state VoiceState) {
	if state.Status != p.state.Status || state.StatusErr != p.state.StatusErr {
		p.statusGen++
	}
	p.state = state
	total := p.totalRows()
	if p.selected >= total {
		p.selected = max(0, total-1)
	}
	p.clampDeviceScroll()
	p.Changed()
}

func (p *VoicePanel) SetState(state VoiceState) {
	if state.Status != p.state.Status || state.StatusErr != p.state.StatusErr {
		p.statusGen++
	}
	p.state = state
	if p.autoFocusDevice && state.DevicesLoaded {
		p.autoFocusDevice = false
		if !p.devicesHidden {
			p.focusActiveDevice()
		}
		p.Changed()
		return
	}
	total := p.totalRows()
	if p.selected >= total {
		p.selected = max(0, total-1)
	}
	p.clampDeviceScroll()
	p.Changed()
}

func (p *VoicePanel) State() VoiceState { return p.state }
func (p *VoicePanel) Focused() bool     { return p.focused }
func (p *VoicePanel) SetFocused(f bool) { p.focused = f; p.Changed() }

func (p *VoicePanel) SetStatus(text string, isErr bool) {
	p.statusGen++
	p.state.Status = text
	p.state.StatusErr = isErr
	p.Changed()
}

func (p *VoicePanel) StatusGen() uint64 { return p.statusGen }

func (p *VoicePanel) ClearStatusIfGen(gen uint64) {
	if p.statusGen != gen || (p.state.Status == "" && !p.state.StatusErr) {
		return
	}
	p.statusGen++
	p.state.Status = ""
	p.state.StatusErr = false
	p.Changed()
}

func (p *VoicePanel) deviceOptions() []VoiceDeviceOption {
	opts := make([]VoiceDeviceOption, 0, len(p.state.Devices)+2)
	opts = append(opts, VoiceDeviceOption{ID: "", Label: "System default"})
	foundSaved := p.state.InputDevice == ""
	for _, d := range p.state.Devices {
		if d.ID == "" {
			continue
		}
		if d.ID == p.state.InputDevice {
			foundSaved = true
		}
		opts = append(opts, d)
	}
	if !foundSaved && p.state.InputDevice != "" {
		opts = append(opts, VoiceDeviceOption{
			ID:    p.state.InputDevice,
			Label: p.state.InputDevice + " (saved)",
		})
	}
	return opts
}

func (p *VoicePanel) totalRows() int {
	if p.devicesHidden {
		return voiceToggleCount
	}
	return voiceToggleCount + len(p.deviceOptions())
}

func (p *VoicePanel) focusActiveDevice() {
	opts := p.deviceOptions()
	for i, opt := range opts {
		if opt.ID == p.state.InputDevice {
			p.selected = voiceToggleCount + i
			p.clampDeviceScroll()
			return
		}
	}
	p.selected = voiceToggleCount
	p.clampDeviceScroll()
}

func (p *VoicePanel) clampDeviceScroll() {
	opts := p.deviceOptions()
	if p.visibleDevices <= 0 || len(opts) <= p.visibleDevices {
		p.deviceScroll = 0
		return
	}
	if p.selected >= voiceToggleCount {
		devIdx := p.selected - voiceToggleCount
		if devIdx < p.deviceScroll {
			p.deviceScroll = devIdx
		}
		if devIdx >= p.deviceScroll+p.visibleDevices {
			p.deviceScroll = devIdx - p.visibleDevices + 1
		}
	}
	maxScroll := max(0, len(opts)-p.visibleDevices)
	if p.deviceScroll > maxScroll {
		p.deviceScroll = maxScroll
	}
	if p.deviceScroll < 0 {
		p.deviceScroll = 0
	}
}

func (p *VoicePanel) moveSelection(delta int) {
	total := p.totalRows()
	if total == 0 {
		return
	}
	p.autoFocusDevice = false
	p.selected = (p.selected + delta + total) % total
	p.clampDeviceScroll()
	p.Changed()
}

func (p *VoicePanel) HandleKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		if p.cb.OnClose != nil {
			p.cb.OnClose()
		}
		return true
	case term.KeyUp:
		p.moveSelection(-1)
		return true
	case term.KeyDown:
		p.moveSelection(1)
		return true
	case term.KeyEnter:
		p.activateSelected()
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return true
		}
		switch k.Rune {
		case ' ':
			p.activateSelected()
			return true
		case 'k':
			p.moveSelection(-1)
			return true
		case 'j':
			p.moveSelection(1)
			return true
		case 'r', 'R':
			if p.cb.OnLoadDevices != nil {
				p.autoFocusDevice = false
				p.applyUpdatedState(p.cb.OnLoadDevices())
			}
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

func (p *VoicePanel) activateSelected() {
	p.autoFocusDevice = false
	switch p.selected {
	case 0:
		if p.cb.OnToggleVoice != nil {
			p.applyUpdatedState(p.cb.OnToggleVoice(!p.state.Enabled))
		}
	case 1:
		if p.cb.OnToggleSpeak != nil {
			p.applyUpdatedState(p.cb.OnToggleSpeak(!p.state.Speak))
		}
	default:
		devIdx := p.selected - voiceToggleCount
		opts := p.deviceOptions()
		if devIdx < 0 || devIdx >= len(opts) {
			return
		}
		chosen := opts[devIdx]
		if p.cb.OnSelectDevice != nil {
			p.applyUpdatedState(p.cb.OnSelectDevice(chosen.ID))
		} else {
			p.state.InputDevice = chosen.ID
			p.state.InputDeviceLabel = chosen.Label
			p.Changed()
		}
	}
}

func (p *VoicePanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	total := p.totalRows()
	if e.Type == term.MouseWheel && total > 0 {
		p.autoFocusDevice = false
		if e.WheelDelta < 0 {
			p.selected = max(0, p.selected-1)
		} else {
			p.selected = min(total-1, p.selected+1)
		}
		p.clampDeviceScroll()
		p.Changed()
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if idx, ok := p.rowY[e.Y]; ok && idx >= 0 && idx < total {
			p.autoFocusDevice = false
			if p.selected == idx {
				p.activateSelected()
			} else {
				p.selected = idx
				p.clampDeviceScroll()
				p.Changed()
			}
			return tui.MouseResult{Handled: true}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *VoicePanel) Render(ctx tui.RenderContext, width int) []string {
	if p.lastViewportH != ctx.Viewport.Height {
		p.lastViewportH = ctx.Viewport.Height
		p.Changed()
	}
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		bodyStartY := CardBodyStartY(false, false)
		p.rowY = make(map[int]int)
		opts := p.deviceOptions()

		voiceDesc := "Not ready"
		if p.state.Ready {
			var parts []string
			if p.state.FastModelLabel != "" {
				parts = append(parts, p.state.FastModelLabel)
			}
			if p.state.RecorderBackend != "" {
				parts = append(parts, p.state.RecorderBackend)
			}
			if len(parts) > 0 {
				voiceDesc = strings.Join(parts, " · ")
			} else {
				voiceDesc = "Ready"
			}
		} else if p.state.NeedsModels {
			voiceDesc = "Requires Auto + audio Fast model"
		} else if !p.state.RecorderAvail {
			voiceDesc = "Requires ffmpeg or sox"
		}

		speakDesc := "No OS speech backend"
		if p.state.SpeakerAvail {
			if p.state.SpeakerBackend != "" {
				speakDesc = "OS voice · " + p.state.SpeakerBackend
			} else {
				speakDesc = "OS voice"
			}
		}

		type toggleSpec struct {
			label  string
			status string
			on     bool
			warn   bool
		}
		toggles := []toggleSpec{
			{label: "Voice input", status: voiceDesc, on: p.state.Enabled, warn: !p.state.Ready},
			{label: "Voice output", status: speakDesc, on: p.state.Speak, warn: !p.state.SpeakerAvail},
		}

		footerW := max(1, innerW-2)
		var footer []string
		if !p.state.Ready && p.state.Issue != "" {
			for _, wl := range wrapStyled("⚠ "+p.state.Issue, footerW, func(line string) string {
				return th.Fg(th.Warning, line)
			}) {
				footer = append(footer, "  "+wl)
			}
		}
		if p.state.InputDeviceEnv != "" {
			for _, wl := range wrapStyled("SAN_VOICE_INPUT="+p.state.InputDeviceEnv+" overrides the saved input device.", footerW, func(line string) string {
				return th.Fg(th.Warning, line)
			}) {
				footer = append(footer, "  "+wl)
			}
		}
		if p.state.DeviceListErr != "" {
			for _, wl := range wrapStyled("⚠ "+p.state.DeviceListErr, footerW, func(line string) string {
				return th.Fg(th.Warning, line)
			}) {
				footer = append(footer, "  "+wl)
			}
		}
		if p.state.Status != "" && p.state.Status != p.state.Issue {
			clr := th.Success
			if p.state.StatusErr {
				clr = th.Error
			}
			for _, wl := range wrapStyled(p.state.Status, footerW, func(line string) string {
				return th.Fg(clr, line)
			}) {
				footer = append(footer, "  "+wl)
			}
		}

		// Lock the card to a steady height so async device discovery and status
		// feedback never shift the overlay or rows vertically.
		// Fixed non-device rows: Input & Output header (1) + 2 toggles (2) + spacer (1) + Input Device header (1) = 5.
		const (
			voiceFixedTotalRows = 13
			voiceReservedFooter = 2
		)
		footerNeed := len(footer)
		if footerNeed > 0 {
			footerNeed++
		}
		cardBudget := CardBodyHeight(ctx.Viewport.Height, false, false)
		bodyBudget := max(1, cardBudget-footerNeed)
		targetTotal := min(cardBudget, voiceFixedTotalRows)
		reservedFooter := max(min(voiceReservedFooter, max(0, targetTotal-6)), footerNeed)
		maxDevRows := min(6, max(0, targetTotal-reservedFooter-5))
		p.devicesHidden = maxDevRows == 0
		if p.devicesHidden && p.selected >= voiceToggleCount {
			p.selected = voiceToggleCount - 1
		}
		end := 0
		if maxDevRows > 0 {
			p.visibleDevices = min(len(opts), maxDevRows)
			p.clampDeviceScroll()
			end = min(len(opts), p.deviceScroll+p.visibleDevices)
		} else {
			p.visibleDevices = 0
		}

		// Align the right-hand info column across both sections using one shared label width.
		maxLabelCol := max(16, min(28, innerW/2-6))
		labelCol := 16
		for _, r := range toggles {
			if w := ansi.Width(r.label) + 2; w > labelCol {
				labelCol = w
			}
		}
		for i := p.deviceScroll; i < end; i++ {
			if w := ansi.Width(opts[i].Label) + 2; w > labelCol {
				labelCol = w
			}
		}
		labelCol = min(labelCol, maxLabelCol)

		body := make([]string, 0, 11)
		body = append(body, ansi.Truncate("  "+th.Style().Fg(th.Muted).Bold().Render("Input & Output"), innerW, "…"))
		for i, r := range toggles {
			isSel := i == p.selected
			dot := "○"
			dotStyle := th.Style().Fg(th.Dim)
			if r.on {
				dot = "●"
				dotStyle = th.Style().Fg(th.Focus).Bold()
			}
			statusStyle := th.Style().Fg(th.Dim)
			if r.warn {
				statusStyle = th.Style().Fg(th.Warning)
			} else if r.on || isSel {
				statusStyle = th.Style().Fg(th.Muted)
			}
			labelText := ansi.Truncate(r.label, max(1, labelCol-2), "…")
			pad := strings.Repeat(" ", max(2, labelCol-ansi.Width(labelText)))
			if len(body) < bodyBudget {
				p.rowY[bodyStartY+len(body)] = i
			}
			if isSel {
				body = append(body, renderSurfaceRow(th, innerW,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: dot, style: dotStyle},
					surfaceSpan{text: "  ", style: th.Style()},
					surfaceSpan{text: labelText, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: pad, style: th.Style()},
					surfaceSpan{text: r.status, style: statusStyle},
				))
			} else {
				left := "  " + dotStyle.Render(dot) + "  " + th.Fg(th.Text, labelText) + pad
				line := left
				if budget := innerW - ansi.Width(left); budget > 0 {
					line += statusStyle.Render(ansi.Truncate(r.status, budget, "…"))
				}
				body = append(body, ansi.Truncate(line, innerW, "…"))
			}
		}

		if maxDevRows > 0 {
			body = append(body, "")

			devHeader := "  " + th.Style().Fg(th.Muted).Bold().Render("Input Device")
			if p.state.DevicesLoading {
				devHeader += "  " + th.Fg(th.Dim, "scanning…")
			} else if len(opts) > p.visibleDevices {
				devHeader += "  " + th.Fg(th.Dim, fmt.Sprintf("%d–%d of %d", p.deviceScroll+1, end, len(opts)))
			}
			body = append(body, ansi.Truncate(devHeader, innerW, "…"))

			for i := p.deviceScroll; i < end; i++ {
				opt := opts[i]
				rowIdx := voiceToggleCount + i
				isSel := rowIdx == p.selected
				isActive := opt.ID == p.state.InputDevice
				dot := "○"
				dotStyle := th.Style().Fg(th.Dim)
				if isActive {
					dot = "●"
					dotStyle = th.Style().Fg(th.Focus).Bold()
				}
				meta := opt.ID
				if opt.ID == "" {
					meta = "OS default microphone"
				}
				if meta == opt.Label {
					meta = ""
				}
				maxLabelW := max(1, labelCol-2)
				if meta == "" {
					maxLabelW = max(maxLabelW, innerW-5)
				}
				labelText := ansi.Truncate(opt.Label, maxLabelW, "…")
				pad := strings.Repeat(" ", max(2, labelCol-ansi.Width(labelText)))
				if len(body) < bodyBudget {
					p.rowY[bodyStartY+len(body)] = rowIdx
				}
				if isSel {
					spans := []surfaceSpan{
						{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
						{text: " ", style: th.Style()},
						{text: dot, style: dotStyle},
						{text: "  ", style: th.Style()},
						{text: labelText, style: th.Style().Fg(th.TextBright).Bold()},
					}
					if meta != "" {
						spans = append(spans,
							surfaceSpan{text: pad, style: th.Style()},
							surfaceSpan{text: meta, style: th.Style().Fg(th.Muted)},
						)
					}
					body = append(body, renderSurfaceRow(th, innerW, spans...))
				} else {
					left := "  " + dotStyle.Render(dot) + "  " + th.Fg(th.Text, labelText)
					line := left
					if meta != "" {
						line += pad
						if budget := innerW - ansi.Width(line); budget > 0 {
							line += th.Fg(th.Dim, ansi.Truncate(meta, budget, "…"))
						}
					}
					body = append(body, ansi.Truncate(line, innerW, "…"))
				}
			}
		}

		glyph := "○"
		if p.state.Enabled && p.state.Ready {
			glyph = "◉"
		}

		hints := "↑/↓ navigate · Space/Enter select · r refresh · Esc close"
		if p.state.NeedsModels && p.cb.OnOpenModels != nil {
			hints = "↑/↓ navigate · Space/Enter select · m /models · r refresh · Esc close"
		}

		minBodyH := max(len(body), max(1, targetTotal-footerNeed))

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         glyph,
			Title:         "Voice",
			Tagline:       "Input, output & device",
			Focused:       p.focused,
			Body:          body,
			MinBodyHeight: minBodyH,
			Footer:        footer,
			Hints:         hints,
		})
	})
}
