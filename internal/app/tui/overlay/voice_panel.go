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
	state            VoiceState
	cb               VoicePanelCallbacks
	selected         int
	pickingDevice    bool
	directDeviceMode bool
	deviceSelected   int
	deviceScroll     int
	visibleDevices   int
	focused          bool
	firstRowY        int
}

const voiceRowCount = 3

func NewVoicePanel(state VoiceState, cb VoicePanelCallbacks) *VoicePanel {
	return &VoicePanel{
		state: state,
		cb:    cb,
	}
}

// NewVoiceDevicePanel opens the Voice card directly in microphone selection mode.
func NewVoiceDevicePanel(state VoiceState, cb VoicePanelCallbacks) *VoicePanel {
	p := &VoicePanel{
		state:            state,
		cb:               cb,
		selected:         2,
		pickingDevice:    true,
		directDeviceMode: true,
	}
	p.syncDeviceSelection()
	return p
}

func (p *VoicePanel) SetState(state VoiceState) {
	p.state = state
	p.syncDeviceSelection()
	p.Changed()
}

func (p *VoicePanel) State() VoiceState { return p.state }
func (p *VoicePanel) Focused() bool     { return p.focused }
func (p *VoicePanel) SetFocused(f bool) { p.focused = f; p.Changed() }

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

func (p *VoicePanel) syncDeviceSelection() {
	opts := p.deviceOptions()
	for i, opt := range opts {
		if opt.ID == p.state.InputDevice {
			p.deviceSelected = i
			return
		}
	}
	if p.deviceSelected >= len(opts) {
		p.deviceSelected = 0
	}
}

func (p *VoicePanel) clampDeviceScroll() {
	if p.visibleDevices <= 0 {
		p.deviceScroll = 0
		return
	}
	opts := p.deviceOptions()
	if p.deviceSelected < p.deviceScroll {
		p.deviceScroll = p.deviceSelected
	}
	if p.deviceSelected >= p.deviceScroll+p.visibleDevices {
		p.deviceScroll = p.deviceSelected - p.visibleDevices + 1
	}
	maxScroll := max(0, len(opts)-p.visibleDevices)
	if p.deviceScroll > maxScroll {
		p.deviceScroll = maxScroll
	}
	if p.deviceScroll < 0 {
		p.deviceScroll = 0
	}
}

func (p *VoicePanel) enterDevicePicker() {
	p.pickingDevice = true
	if p.cb.OnLoadDevices != nil {
		p.state = p.cb.OnLoadDevices()
	}
	p.syncDeviceSelection()
	p.clampDeviceScroll()
	p.Changed()
}

func (p *VoicePanel) exitDevicePicker() {
	if p.directDeviceMode {
		if p.cb.OnClose != nil {
			p.cb.OnClose()
		}
		return
	}
	p.pickingDevice = false
	p.Changed()
}

func (p *VoicePanel) HandleKey(k term.KeyEvent) bool {
	if p.pickingDevice {
		return p.handleDeviceKey(k)
	}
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
	case term.KeyRight:
		if p.selected == 2 {
			p.enterDevicePicker()
		}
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

func (p *VoicePanel) handleDeviceKey(k term.KeyEvent) bool {
	opts := p.deviceOptions()
	count := len(opts)
	switch k.Code {
	case term.KeyEscape:
		p.exitDevicePicker()
		return true
	case term.KeyLeft:
		if !p.directDeviceMode {
			p.exitDevicePicker()
		}
		return true
	case term.KeyUp:
		if count > 0 {
			p.deviceSelected = (p.deviceSelected - 1 + count) % count
			p.clampDeviceScroll()
			p.Changed()
		}
		return true
	case term.KeyDown:
		if count > 0 {
			p.deviceSelected = (p.deviceSelected + 1) % count
			p.clampDeviceScroll()
			p.Changed()
		}
		return true
	case term.KeyEnter:
		p.commitSelectedDevice()
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return true
		}
		switch k.Rune {
		case ' ':
			p.commitSelectedDevice()
			return true
		case 'k':
			if count > 0 {
				p.deviceSelected = (p.deviceSelected - 1 + count) % count
				p.clampDeviceScroll()
				p.Changed()
			}
			return true
		case 'j':
			if count > 0 {
				p.deviceSelected = (p.deviceSelected + 1) % count
				p.clampDeviceScroll()
				p.Changed()
			}
			return true
		case 'r', 'R':
			if p.cb.OnLoadDevices != nil {
				p.state = p.cb.OnLoadDevices()
				p.syncDeviceSelection()
				p.Changed()
			}
			return true
		case 'q':
			p.exitDevicePicker()
			return true
		}
	}
	return true
}

func (p *VoicePanel) commitSelectedDevice() {
	opts := p.deviceOptions()
	if p.deviceSelected < 0 || p.deviceSelected >= len(opts) {
		return
	}
	chosen := opts[p.deviceSelected]
	if p.cb.OnSelectDevice != nil {
		p.state = p.cb.OnSelectDevice(chosen.ID)
	} else {
		p.state.InputDevice = chosen.ID
		p.state.InputDeviceLabel = chosen.Label
	}
	p.exitDevicePicker()
}

func (p *VoicePanel) activateSelected() {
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
	case 2:
		p.enterDevicePicker()
	}
}

func (p *VoicePanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if p.pickingDevice {
		opts := p.deviceOptions()
		count := len(opts)
		if e.Type == term.MouseWheel && count > 0 {
			if e.WheelDelta < 0 {
				p.deviceSelected = max(0, p.deviceSelected-1)
			} else {
				p.deviceSelected = min(count-1, p.deviceSelected+1)
			}
			p.clampDeviceScroll()
			p.Changed()
			return tui.MouseResult{Handled: true}
		}
		if e.Type == term.MousePress && e.Button == term.MouseLeft {
			idx := p.deviceScroll + (e.Y - p.firstRowY)
			if e.Y >= p.firstRowY && idx >= 0 && idx < count && (p.visibleDevices == 0 || e.Y < p.firstRowY+p.visibleDevices) {
				if p.deviceSelected == idx {
					p.commitSelectedDevice()
				} else {
					p.deviceSelected = idx
					p.clampDeviceScroll()
					p.Changed()
				}
			}
		}
		return tui.MouseResult{Handled: true}
	}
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
				p.activateSelected()
			} else {
				p.selected = idx
				p.Changed()
			}
			return tui.MouseResult{Handled: true}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *VoicePanel) currentDeviceSummary() string {
	if p.state.InputDeviceEnv != "" {
		return p.state.InputDeviceEnv + " (SAN_VOICE_INPUT)"
	}
	if p.state.InputDeviceLabel != "" {
		return p.state.InputDeviceLabel
	}
	if p.state.InputDevice != "" {
		return p.state.InputDevice
	}
	return "System default"
}

func (p *VoicePanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		if p.pickingDevice {
			return p.renderDevicePicker(ctx, cols)
		}
		return p.renderMain(ctx, cols)
	})
}

func (p *VoicePanel) renderDevicePicker(ctx tui.RenderContext, cols int) []string {
	th := ctx.ThemeOrDefault()
	innerW := max(1, cols-cardFrameWidth)
	p.firstRowY = CardBodyStartY(false, false)

	var footer []string
	if p.state.DevicesLoading {
		footer = append(footer, th.Fg(th.Dim, "Scanning microphones…"))
	}
	if p.state.InputDeviceEnv != "" {
		for _, wl := range wrapStyled("SAN_VOICE_INPUT="+p.state.InputDeviceEnv+" overrides the saved device.", innerW, func(line string) string {
			return th.Fg(th.Warning, line)
		}) {
			footer = append(footer, wl)
		}
	}
	if p.state.DeviceListErr != "" {
		for _, wl := range wrapStyled("⚠ "+p.state.DeviceListErr, innerW, func(line string) string {
			return th.Fg(th.Warning, line)
		}) {
			footer = append(footer, wl)
		}
	} else if len(p.state.Devices) == 0 && p.state.DevicesLoaded && !p.state.DevicesLoading {
		footer = append(footer, th.Fg(th.Dim, "No additional microphones detected; using system default."))
	}

	opts := p.deviceOptions()
	maxRows := CardBodyHeight(ctx.Viewport.Height, false, false) - len(footer)
	if maxRows < 3 {
		maxRows = 3
	}
	if maxRows > 10 {
		maxRows = 10
	}
	p.visibleDevices = min(len(opts), maxRows)
	p.clampDeviceScroll()
	end := min(len(opts), p.deviceScroll+p.visibleDevices)

	body := make([]string, 0, end-p.deviceScroll)
	for i := p.deviceScroll; i < end; i++ {
		opt := opts[i]
		isSel := i == p.deviceSelected
		isActive := opt.ID == p.state.InputDevice
		prefix := "  "
		if isSel {
			prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ")
		}
		mark := "  "
		if isActive {
			mark = th.Fg(th.Success, "✓ ")
		}
		var label string
		if isSel {
			label = th.Style().Fg(th.TextBright).Bold().Render(opt.Label)
		} else {
			label = th.Fg(th.Text, opt.Label)
		}
		left := prefix + mark + label
		meta := opt.ID
		if opt.ID == "" {
			meta = "OS default microphone"
		}
		if meta != "" && meta != opt.Label {
			budget := innerW - ansi.Width(left) - 2
			if budget > 4 {
				left += "  " + th.Fg(th.Dim, ansi.Truncate(meta, budget, "…"))
			}
		}
		body = append(body, ansi.Truncate(left, innerW, "…"))
	}
	if len(opts) > p.visibleDevices {
		footer = append([]string{th.Fg(th.Dim, fmt.Sprintf("Showing %d–%d of %d", p.deviceScroll+1, end, len(opts)))}, footer...)
	}

	glyph := "○"
	if p.state.Enabled && p.state.Ready {
		glyph = "◉"
	}
	backLabel := "Esc back"
	if p.directDeviceMode {
		backLabel = "Esc close"
	}
	hints := "↑↓ navigate · Enter select · r refresh · " + backLabel

	return RenderCard(ctx, cols, CardFrame{
		Glyph:         glyph,
		Title:         "Voice",
		Tagline:       "Select microphone input",
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: max(1, len(body)),
		Footer:        footer,
		Hints:         hints,
	})
}

func (p *VoicePanel) renderMain(ctx tui.RenderContext, cols int) []string {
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
		label   string
		desc    string
		on      bool
		isValue bool
	}
	rows := []rowSpec{
		{label: "Voice mode", desc: voiceDesc, on: p.state.Enabled},
		{label: "Spoken replies", desc: speakDesc, on: p.state.Speak},
		{label: "Input device", desc: p.currentDeviceSummary() + " ▸", isValue: true},
	}

	const labelCol = 16
	body := make([]string, 0, len(rows))
	for i, r := range rows {
		isSel := i == p.selected
		prefix := "  "
		if isSel {
			prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ")
		}
		check := "   "
		if !r.isValue {
			check = th.Fg(th.Dim, "[ ]")
			if r.on {
				check = th.Fg(th.Success, "[✓]")
			}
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
			if r.isValue {
				descClr = th.Muted
				if isSel {
					descClr = th.TextBright
				}
			} else if isSel {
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

	hints := "↑↓ navigate · Space/Enter select · Esc close"
	if p.state.NeedsModels && p.cb.OnOpenModels != nil {
		hints = "↑↓ navigate · Space/Enter select · m open /models · Esc close"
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
}
