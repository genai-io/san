package overlay

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/autopilot/judge"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

type autopilotView uint8

const (
	apMenu autopilotView = iota
	apMission
	apSystemPrompt
	apModel
	apExport
	apImport
)

const (
	apSessionModelLabel  = "session model"
	apDefaultEffortLabel = "default"
	apMissionEditorLines = 6
)

var apContinuationLadder = []int{5, 10, 20, 50, 100, setting.AutoPilotUnlimitedContinuations}

// AutopilotCallbacks wires live session data and persistence from Host into
// the /autopilot overlay without coupling overlay to Host internals.
type AutopilotCallbacks struct {
	Driving       bool
	ModelSource   func() []string
	EffortSource  func(ref string) []string
	RefineMission func(ctx context.Context, modelRef, draft string, deliver func(refined string, err error))
	OnSave        func(cfg setting.AutoPilotSettings)
	OnClose       func()
}

// Autopilot renders San's canonical one-page /autopilot copilot panel inside
// the shared rounded CardFrame, plus its five sub-views: Mission editor (with
// Ctrl+R refine), System prompt editor, Model/thinking picker, Save preset,
// and Load preset.
type Autopilot struct {
	tui.Cache
	cb       AutopilotCallbacks
	snap     setting.AutoPilotSettings
	baseline setting.AutoPilotSettings
	driving  bool
	view     autopilotView
	focused  bool

	// Menu state.
	cursor     int
	menuScroll int
	status     string
	statusErr  bool

	// Cached hit geometry for mouse clicking in menu / list sub-views.
	bodyStartY     int
	menuRows       []int // row indices rendered starting at bodyStartY (accounting for scroll indicator)
	listStartY     int
	listScroll     int
	listVisibleEnd int
	presetLoaded   bool

	// Mission editor sub-view.
	missionEditor *widget.Editor
	refining      bool
	refineGen     uint64
	refineCancel  context.CancelFunc
	refineFrame   int
	missionStatus string

	// System prompt editor sub-view.
	promptEditor *widget.Editor

	// Model picker sub-view.
	models      []string
	pickVendor  string
	pickModel   string
	efforts     []string
	modelFilter []rune
	modelCursor int

	// Preset sub-views.
	presets      []string
	nameBuffer   []rune
	importCursor int
}

// NewAutopilot creates the /autopilot overlay seeded with the live session config.
func NewAutopilot(live setting.AutoPilotSettings, cb AutopilotCallbacks) *Autopilot {
	presets, _ := setting.ListAutoPilotPresets()
	p := &Autopilot{
		cb:       cb,
		snap:     live.Clone(),
		baseline: live.Clone(),
		driving:  cb.Driving,
		presets:  presets,
	}
	p.missionEditor = widget.NewEditor(widget.EditorOptions{
		Placeholder:     "Describe the mission: what should the copilot get done this session?",
		MaxVisibleLines: apMissionEditorLines,
	})
	p.promptEditor = widget.NewEditor(widget.EditorOptions{
		MaxVisibleLines: 10,
	})
	p.cursor = p.firstSelectable()
	return p
}

func (p *Autopilot) Focused() bool { return p.focused }

func (p *Autopilot) SetFocused(f bool) {
	p.focused = f
	p.syncEditorFocus()
	p.Invalidate()
}

func (p *Autopilot) syncEditorFocus() {
	p.missionEditor.SetFocused(p.focused && p.view == apMission && !p.refining)
	p.promptEditor.SetFocused(p.focused && p.view == apSystemPrompt)
}

// Refining reports whether an async Ctrl+R mission refinement is in flight.
func (p *Autopilot) Refining() bool { return p.view == apMission && p.refining }

// Tick advances the mission-refining indicator frame while in flight.
func (p *Autopilot) Tick() bool {
	if !p.Refining() {
		return false
	}
	p.refineFrame++
	p.Invalidate()
	return true
}

// Cancel stops any background refinement when the overlay is dismissed externally.
func (p *Autopilot) Cancel() {
	p.stopRefine()
}

func (p *Autopilot) stopRefine() {
	p.refineGen++
	p.refining = false
	if p.refineCancel != nil {
		p.refineCancel()
		p.refineCancel = nil
	}
	p.syncEditorFocus()
}

// ── Rows ─────────────────────────────────────────────────────────────────────

type apRowKind uint8

const (
	apRowEntry apRowKind = iota
	apRowToggle
	apRowSection
	apRowSpacer
)

type apRow struct {
	kind     apRowKind
	label    string
	desc     string
	value    string
	on       bool
	disabled bool
	idle     bool
	act      func(*Autopilot)
	adjust   func(*Autopilot, int)
}

func (r apRow) selectable() bool { return r.kind == apRowEntry || r.kind == apRowToggle }

func (p *Autopilot) rows() []apRow {
	s := p.snap
	advanceRow := apRow{
		kind:   apRowToggle,
		label:  "Advance mission",
		on:     s.Steers.TurnEnd,
		desc:   apContinueLimit(s),
		idle:   !p.driving,
		act:    func(p *Autopilot) { p.snap.Steers.TurnEnd = !p.snap.Steers.TurnEnd },
		adjust: apStepContinuations,
	}
	if strings.TrimSpace(s.Mission) == "" {
		advanceRow.disabled = true
		advanceRow.desc = "needs a mission"
		advanceRow.act = func(p *Autopilot) {
			p.status = "Write a mission first"
			p.statusErr = false
		}
		advanceRow.adjust = nil
	}

	loadDesc := strconv.Itoa(len(p.presets)) + " saved"
	if p.baseline.MissionState == setting.MissionRunning {
		loadDesc += " · replaces the running mission"
	}

	drivingHeader := apRow{kind: apRowSection, label: "While it drives"}
	suggestDesc := "while you drive"
	if !p.driving {
		drivingHeader.desc = "shift+tab to drive"
		suggestDesc = "your next input · Tab to accept"
	}

	return []apRow{
		{kind: apRowSection, label: "Always"},
		{
			kind: apRowToggle, label: "Suggest", desc: suggestDesc, on: s.Steers.SuggestOn(),
			act: func(p *Autopilot) { apFlip(&p.snap.Steers.Suggest, p.snap.Steers.SuggestOn()) },
		},
		{kind: apRowSpacer},
		drivingHeader,
		{
			kind: apRowEntry, label: "Mission", desc: "the goal it works toward",
			value: p.missionValue(), idle: !p.driving, act: (*Autopilot).openMission,
		},
		{
			kind: apRowEntry, label: "System", desc: "how it thinks and decides (system prompt)",
			value: apSystemPromptValue(s), idle: !p.driving, act: (*Autopilot).openSystemPrompt,
		},
		{
			kind: apRowEntry, label: "Model", desc: "which model makes the calls",
			value: apModelValue(s), idle: !p.driving, act: (*Autopilot).beginModelPick,
		},
		{
			kind: apRowToggle, label: "Review tool calls", desc: "within permission rules",
			on: s.Steers.PermissionOn(), idle: !p.driving,
			act: func(p *Autopilot) { apFlip(&p.snap.Steers.Permission, p.snap.Steers.PermissionOn()) },
		},
		{
			kind: apRowToggle, label: "Shell prompts", desc: "reply to running commands",
			on: s.Steers.BashPrompt, idle: !p.driving,
			act: func(p *Autopilot) { p.snap.Steers.BashPrompt = !p.snap.Steers.BashPrompt },
		},
		{
			kind: apRowToggle, label: "Answer agent questions", desc: "choose on your behalf",
			on: s.Steers.Question, idle: !p.driving,
			act: func(p *Autopilot) { p.snap.Steers.Question = !p.snap.Steers.Question },
		},
		advanceRow,
		{kind: apRowSpacer},
		{
			kind: apRowEntry, label: "Save preset…", desc: "reuse this setup in other sessions",
			act: (*Autopilot).beginExport,
		},
		{
			kind: apRowEntry, label: "Load preset…", desc: loadDesc,
			act: (*Autopilot).beginImport,
		},
	}
}

func (p *Autopilot) firstSelectable() int { return apStep(p.rows(), 0, +1, 0) }

func apStep(rows []apRow, start, step, fallback int) int {
	for i := start; i >= 0 && i < len(rows); i += step {
		if rows[i].selectable() {
			return i
		}
	}
	return fallback
}

func apFlip(ptr **bool, current bool) {
	v := !current
	*ptr = &v
}

func apStepContinuations(p *Autopilot, step int) {
	cur := p.snap.MaxContinuations
	if cur == 0 {
		cur = setting.AutoPilotDefaultMaxContinuations
	}
	rank := func(v int) int {
		if v < 0 {
			return 1 << 30
		}
		return v
	}
	if step > 0 {
		for _, v := range apContinuationLadder {
			if rank(v) > rank(cur) {
				p.snap.MaxContinuations = v
				return
			}
		}
		return
	}
	for i := len(apContinuationLadder) - 1; i >= 0; i-- {
		if rank(apContinuationLadder[i]) < rank(cur) {
			p.snap.MaxContinuations = apContinuationLadder[i]
			return
		}
	}
}

func apContinueLimit(s setting.AutoPilotSettings) string {
	if s.ContinuationsUnlimited() {
		return "no limit"
	}
	return strconv.Itoa(s.ResolvedMaxContinuations()) + "-turn limit"
}

func (p *Autopilot) missionValue() string {
	mission := strings.TrimSpace(p.snap.Mission)
	if mission == "" {
		return "not set · Enter to write"
	}
	label := "ready"
	if !p.presetLoaded && mission == strings.TrimSpace(p.baseline.Mission) {
		switch p.baseline.MissionState {
		case setting.MissionDone:
			label = "✓ done"
		case "":
		default:
			label = string(p.baseline.MissionState)
		}
	}
	return ansi.Truncate(mission, 32, "…") + " · " + label
}

func apSystemPromptValue(s setting.AutoPilotSettings) string {
	switch {
	case s.SystemPrompt != "":
		return "custom"
	case s.SystemPromptFile != "":
		return "file"
	default:
		return "built-in"
	}
}

func apModelValue(s setting.AutoPilotSettings) string {
	if s.Model == "" {
		return "same as session"
	}
	if s.ThinkingEffort == "" {
		return s.Model
	}
	return s.Model + " · " + s.ThinkingEffort
}

// ── Key & Paste Handling ─────────────────────────────────────────────────────

func (p *Autopilot) HandlePaste(ev term.PasteEvent) tui.KeyResult {
	switch p.view {
	case apMission:
		if p.refining {
			return tui.KeyResult{Handled: true}
		}
		res := p.missionEditor.HandlePaste(ev)
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: res.Render || true}
	case apSystemPrompt:
		res := p.promptEditor.HandlePaste(ev)
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: res.Render || true}
	case apExport:
		clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(ev.Text))
		if clean != "" {
			for _, r := range clean {
				if len(p.nameBuffer) >= 60 {
					break
				}
				p.nameBuffer = append(p.nameBuffer, r)
			}
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case apModel:
		if p.modelFiltering() {
			clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(ev.Text))
			if clean != "" {
				p.modelFilter = append(p.modelFilter, []rune(clean)...)
				p.modelCursor = 0
				p.Invalidate()
			}
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *Autopilot) HandleKey(k term.KeyEvent) tui.KeyResult {
	switch p.view {
	case apMission:
		return p.handleMissionKey(k)
	case apSystemPrompt:
		return p.handlePromptKey(k)
	case apModel:
		return p.handleModelKey(k)
	case apExport:
		return p.handleExportKey(k)
	case apImport:
		return p.handleImportKey(k)
	default:
		return p.handleMenuKey(k)
	}
}

func (p *Autopilot) handleMenuKey(k term.KeyEvent) tui.KeyResult {
	rows := p.rows()
	if p.cursor >= len(rows) || !rows[p.cursor].selectable() {
		p.cursor = p.firstSelectable()
	}
	row := rows[p.cursor]
	switch k.Code {
	case term.KeyEscape:
		p.saveAndClose()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		p.cursor = apStep(rows, p.cursor-1, -1, p.cursor)
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		p.cursor = apStep(rows, p.cursor+1, +1, p.cursor)
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyLeft:
		if row.adjust != nil {
			row.adjust(p, -1)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRight:
		if row.adjust != nil {
			row.adjust(p, +1)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		if row.act != nil {
			p.status = ""
			p.statusErr = false
			row.act(p)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return tui.KeyResult{Handled: true}
		}
		switch k.Rune {
		case 'k':
			p.cursor = apStep(rows, p.cursor-1, -1, p.cursor)
			p.Invalidate()
		case 'j':
			p.cursor = apStep(rows, p.cursor+1, +1, p.cursor)
			p.Invalidate()
		case 'h':
			if row.adjust != nil {
				row.adjust(p, -1)
				p.Invalidate()
			}
		case 'l':
			if row.adjust != nil {
				row.adjust(p, +1)
				p.Invalidate()
			}
		case ' ':
			if row.act != nil {
				p.status = ""
				p.statusErr = false
				row.act(p)
				p.Invalidate()
			}
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *Autopilot) saveAndClose() {
	p.stopRefine()
	dirty := !p.snap.Equal(p.baseline) || (p.presetLoaded && p.baseline.MissionState != "")
	if dirty && p.cb.OnSave != nil {
		p.cb.OnSave(p.snap.Clone())
	}
	if p.cb.OnClose != nil {
		p.cb.OnClose()
	}
}

// ── Mission Sub-View ─────────────────────────────────────────────────────────

func (p *Autopilot) openMission() {
	p.stopRefine()
	p.missionStatus = ""
	p.missionEditor.SetText(strings.TrimSpace(p.snap.Mission))
	p.view = apMission
	p.syncEditorFocus()
}

func (p *Autopilot) handleMissionKey(k term.KeyEvent) tui.KeyResult {
	if p.refining && k.Code != term.KeyEscape {
		return tui.KeyResult{Handled: true}
	}
	switch {
	case k.Code == term.KeyEscape:
		p.stopRefine()
		p.snap.Mission = strings.TrimSpace(p.missionEditor.Text())
		if p.snap.Mission != strings.TrimSpace(p.baseline.Mission) {
			p.snap.MissionState = ""
		}
		p.view = apMenu
		p.syncEditorFocus()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case k.Code == term.KeyEnter && !k.Mod.Has(term.ModShift) && !k.Mod.Has(term.ModAlt):
		p.stopRefine()
		p.snap.Mission = strings.TrimSpace(p.missionEditor.Text())
		if p.snap.Mission != strings.TrimSpace(p.baseline.Mission) {
			p.snap.MissionState = ""
		}
		p.view = apMenu
		p.syncEditorFocus()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case k.Code == term.KeyEnter && (k.Mod.Has(term.ModShift) || k.Mod.Has(term.ModAlt)):
		p.missionEditor.HandlePaste(term.PasteEvent{Text: "\n"})
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case k.Code == term.KeyRune && k.Mod.Has(term.ModCtrl) && (k.Rune == 'r' || k.Rune == 'R'):
		p.startRefine()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case k.Code == term.KeyRune && k.Mod.Has(term.ModCtrl) && (k.Rune == 'c' || k.Rune == 'C'):
		p.missionEditor.SetText("")
		p.missionStatus = ""
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	default:
		p.missionEditor.HandleKey(k)
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
}

func (p *Autopilot) startRefine() {
	draft := strings.TrimSpace(p.missionEditor.Text())
	if draft == "" {
		return
	}
	if p.cb.RefineMission == nil {
		p.missionStatus = "no copilot model to refine with"
		return
	}
	p.stopRefine()
	p.missionStatus = ""
	p.refining = true
	p.refineFrame = 0
	gen := p.refineGen
	ctx, cancel := context.WithCancel(context.Background())
	p.refineCancel = cancel
	p.syncEditorFocus()
	p.cb.RefineMission(ctx, p.snap.Model, draft, func(refined string, err error) {
		if p.refineGen != gen || p.view != apMission {
			return
		}
		p.refining = false
		p.refineCancel = nil
		p.syncEditorFocus()
		if err != nil {
			p.missionStatus = "copilot error: " + err.Error()
		} else if m := strings.TrimSpace(refined); m != "" {
			p.missionEditor.SetText(m)
			p.snap.Mission = m
			if m != strings.TrimSpace(p.baseline.Mission) {
				p.snap.MissionState = ""
			}
		}
		p.Invalidate()
	})
}

// ── System Prompt Sub-View ───────────────────────────────────────────────────

func (p *Autopilot) openSystemPrompt() {
	seed := p.snap.SystemPrompt
	if seed == "" {
		seed = judge.DefaultSteeringInstructions()
	}
	p.promptEditor.SetText(seed)
	p.view = apSystemPrompt
	p.syncEditorFocus()
}

func (p *Autopilot) handlePromptKey(k term.KeyEvent) tui.KeyResult {
	if k.Code == term.KeyEscape {
		val := strings.TrimRight(p.promptEditor.Text(), "\n")
		if strings.TrimSpace(val) == strings.TrimSpace(judge.DefaultSteeringInstructions()) {
			val = ""
		}
		p.snap.SystemPrompt = val
		p.view = apMenu
		p.syncEditorFocus()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	if k.Code == term.KeyEnter {
		p.promptEditor.HandlePaste(term.PasteEvent{Text: "\n"})
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	}
	p.promptEditor.HandleKey(k)
	p.Invalidate()
	return tui.KeyResult{Handled: true, Render: true}
}

// ── Model Picker Sub-View ────────────────────────────────────────────────────

func (p *Autopilot) beginModelPick() {
	p.models = nil
	if p.cb.ModelSource != nil {
		p.models = p.cb.ModelSource()
	}
	p.pickVendor, p.pickModel, p.efforts = "", "", nil
	p.modelFilter = p.modelFilter[:0]
	p.modelCursor = 0
	p.listScroll = 0
	if vendor, _, ok := llm.ParseVendorModel(p.snap.Model); ok {
		p.modelCursor = max(slices.Index(p.modelChoices(), string(vendor)), 0)
	}
	p.view = apModel
	p.syncEditorFocus()
}

func (p *Autopilot) modelFiltering() bool { return p.pickVendor != "" && p.pickModel == "" }

func (p *Autopilot) modelChoices() []string {
	switch {
	case p.pickModel != "":
		return append([]string{apDefaultEffortLabel}, p.efforts...)
	case p.pickVendor != "":
		var out []string
		q := strings.ToLower(strings.TrimSpace(string(p.modelFilter)))
		for _, ref := range p.models {
			vendor, id, _ := llm.ParseVendorModel(ref)
			if string(vendor) == p.pickVendor && (q == "" || strings.Contains(strings.ToLower(id), q)) {
				out = append(out, id)
			}
		}
		return out
	default:
		out := []string{apSessionModelLabel}
		for _, ref := range p.models {
			if vendor, _, ok := llm.ParseVendorModel(ref); ok && !slices.Contains(out, string(vendor)) {
				out = append(out, string(vendor))
			}
		}
		return out
	}
}

func (p *Autopilot) currentModelChoice() string {
	v, id, _ := llm.ParseVendorModel(p.snap.Model)
	vendor := string(v)
	switch {
	case p.pickModel != "":
		if p.pickModel != p.snap.Model {
			return ""
		}
		if p.snap.ThinkingEffort == "" {
			return apDefaultEffortLabel
		}
		return p.snap.ThinkingEffort
	case p.pickVendor != "":
		if vendor != p.pickVendor {
			return ""
		}
		return id
	case p.snap.Model == "":
		return apSessionModelLabel
	default:
		return vendor
	}
}

func (p *Autopilot) modelCrumb() string {
	switch {
	case p.pickModel != "":
		return "Model › " + p.pickModel + " › Thinking"
	case p.pickVendor != "":
		return "Model › " + p.pickVendor
	default:
		return "Model"
	}
}

func (p *Autopilot) setJudgeModel(ref, effort string) {
	if effort == apDefaultEffortLabel {
		effort = ""
	}
	p.snap.Model, p.snap.ThinkingEffort = ref, effort
}

func (p *Autopilot) handleModelKey(k term.KeyEvent) tui.KeyResult {
	choices := p.modelChoices()
	switch k.Code {
	case term.KeyEscape:
		switch {
		case p.pickModel != "":
			p.pickModel, p.efforts, p.modelCursor, p.listScroll = "", nil, 0, 0
		case p.pickVendor != "":
			if len(p.modelFilter) > 0 {
				p.modelFilter = p.modelFilter[:0]
				p.modelCursor, p.listScroll = 0, 0
			} else {
				p.pickVendor, p.modelCursor, p.listScroll = "", 0, 0
			}
		default:
			p.view = apMenu
		}
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		if len(choices) > 0 {
			p.modelCursor = max(p.modelCursor-1, 0)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		if len(choices) > 0 {
			p.modelCursor = min(p.modelCursor+1, len(choices)-1)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		p.pickModelChoice(choices)
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		if p.modelFiltering() && len(p.modelFilter) > 0 {
			p.modelFilter = p.modelFilter[:len(p.modelFilter)-1]
			p.modelCursor, p.listScroll = 0, 0
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return tui.KeyResult{Handled: true}
		}
		if k.Rune == ' ' && (!p.modelFiltering() || len(p.modelFilter) == 0) {
			p.pickModelChoice(choices)
			p.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
		if p.modelFiltering() {
			p.modelFilter = append(p.modelFilter, k.Rune)
			p.modelCursor, p.listScroll = 0, 0
			p.Invalidate()
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	return tui.KeyResult{Handled: true}
}

func (p *Autopilot) pickModelChoice(choices []string) {
	if len(choices) == 0 {
		return
	}
	pick := choices[min(p.modelCursor, len(choices)-1)]
	switch {
	case p.pickModel != "":
		p.setJudgeModel(p.pickModel, pick)
		p.view = apMenu
	case p.pickVendor != "":
		ref := p.pickVendor + "/" + pick
		if p.cb.EffortSource != nil {
			p.efforts = p.cb.EffortSource(ref)
		}
		if len(p.efforts) == 0 {
			p.setJudgeModel(ref, "")
			p.view = apMenu
			return
		}
		p.pickModel, p.modelCursor, p.listScroll = ref, 0, 0
		if ref == p.snap.Model {
			p.modelCursor = max(slices.Index(p.modelChoices(), p.snap.ThinkingEffort), 0)
		}
	case pick == apSessionModelLabel:
		p.setJudgeModel("", "")
		p.view = apMenu
	default:
		p.pickVendor, p.modelCursor, p.listScroll = pick, 0, 0
		p.modelFilter = p.modelFilter[:0]
	}
}

// ── Preset Sub-Views ─────────────────────────────────────────────────────────

func (p *Autopilot) beginExport() {
	p.nameBuffer = p.nameBuffer[:0]
	p.status = ""
	p.statusErr = false
	p.view = apExport
	p.syncEditorFocus()
}

func (p *Autopilot) handleExportKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEscape:
		p.view = apMenu
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		path, err := setting.ExportAutoPilot(string(p.nameBuffer), p.snap)
		if err != nil {
			p.status = "save failed: " + err.Error()
			p.statusErr = true
		} else {
			p.status = "saved → " + shortenHomePath(path)
			p.statusErr = false
			p.presets, _ = setting.ListAutoPilotPresets()
		}
		p.view = apMenu
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		if len(p.nameBuffer) > 0 {
			p.nameBuffer = p.nameBuffer[:len(p.nameBuffer)-1]
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) && len(p.nameBuffer) < 60 {
			p.nameBuffer = append(p.nameBuffer, k.Rune)
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *Autopilot) beginImport() {
	names, err := setting.ListAutoPilotPresets()
	if err != nil {
		p.status = "load failed: " + err.Error()
		p.statusErr = true
		return
	}
	p.presets = names
	p.importCursor = 0
	p.listScroll = 0
	p.status = ""
	p.statusErr = false
	p.view = apImport
	p.syncEditorFocus()
}

func (p *Autopilot) handleImportKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEscape:
		p.view = apMenu
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		if p.importCursor > 0 {
			p.importCursor--
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		if p.importCursor < len(p.presets)-1 {
			p.importCursor++
			p.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		p.loadSelectedPreset()
		p.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) || k.Mod.Has(term.ModAlt) {
			return tui.KeyResult{Handled: true}
		}
		switch k.Rune {
		case 'k':
			if p.importCursor > 0 {
				p.importCursor--
				p.Invalidate()
			}
		case 'j':
			if p.importCursor < len(p.presets)-1 {
				p.importCursor++
				p.Invalidate()
			}
		}
		return tui.KeyResult{Handled: true, Render: true}
	}
	return tui.KeyResult{Handled: true}
}

func (p *Autopilot) loadSelectedPreset() {
	if len(p.presets) == 0 {
		p.view = apMenu
		return
	}
	name := p.presets[min(p.importCursor, len(p.presets)-1)]
	cfg, err := setting.ImportAutoPilot(name)
	if err != nil {
		p.status = "load failed: " + err.Error()
		p.statusErr = true
	} else {
		p.snap = cfg.Clone()
		p.snap.MissionState = ""
		p.presetLoaded = true
		p.status = "loaded ← " + name + " · Esc to save & apply"
		p.statusErr = false
	}
	p.view = apMenu
}

// ── Mouse Handling ───────────────────────────────────────────────────────────

func (p *Autopilot) HandleMouse(e term.MouseEvent) tui.MouseResult {
	switch p.view {
	case apMenu:
		rows := p.rows()
		if e.Type == term.MouseWheel {
			if e.WheelDelta < 0 {
				p.cursor = apStep(rows, p.cursor-1, -1, p.cursor)
			} else {
				p.cursor = apStep(rows, p.cursor+1, +1, p.cursor)
			}
			p.Invalidate()
			return tui.MouseResult{Handled: true, Render: true}
		}
		if e.Type == term.MousePress && e.Button == term.MouseLeft {
			idx := e.Y - p.bodyStartY
			if idx >= 0 && idx < len(p.menuRows) {
				rowIdx := p.menuRows[idx]
				if rowIdx >= 0 && rowIdx < len(rows) && rows[rowIdx].selectable() {
					if p.cursor == rowIdx {
						if rows[rowIdx].act != nil {
							p.status = ""
							p.statusErr = false
							rows[rowIdx].act(p)
						}
					} else {
						p.cursor = rowIdx
					}
					p.Invalidate()
					return tui.MouseResult{Handled: true, Render: true}
				}
			}
		}
	case apModel:
		choices := p.modelChoices()
		if e.Type == term.MouseWheel && len(choices) > 0 {
			if e.WheelDelta < 0 {
				p.modelCursor = max(0, p.modelCursor-1)
			} else {
				p.modelCursor = min(len(choices)-1, p.modelCursor+1)
			}
			p.Invalidate()
			return tui.MouseResult{Handled: true, Render: true}
		}
		if e.Type == term.MousePress && e.Button == term.MouseLeft && e.Y >= p.listStartY {
			idx := p.listScroll + (e.Y - p.listStartY)
			if idx >= p.listScroll && idx < p.listVisibleEnd && idx < len(choices) {
				if p.modelCursor == idx {
					p.pickModelChoice(choices)
				} else {
					p.modelCursor = idx
				}
				p.Invalidate()
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	case apImport:
		if e.Type == term.MouseWheel && len(p.presets) > 0 {
			if e.WheelDelta < 0 {
				p.importCursor = max(0, p.importCursor-1)
			} else {
				p.importCursor = min(len(p.presets)-1, p.importCursor+1)
			}
			p.Invalidate()
			return tui.MouseResult{Handled: true, Render: true}
		}
		if e.Type == term.MousePress && e.Button == term.MouseLeft && e.Y >= p.listStartY {
			idx := p.listScroll + (e.Y - p.listStartY)
			if idx >= p.listScroll && idx < p.listVisibleEnd && idx < len(p.presets) {
				if p.importCursor == idx {
					p.loadSelectedPreset()
				} else {
					p.importCursor = idx
				}
				p.Invalidate()
				return tui.MouseResult{Handled: true, Render: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

// ── Rendering ────────────────────────────────────────────────────────────────

func (p *Autopilot) Render(ctx tui.RenderContext, width int) tui.Lines {
	return p.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)

		switch p.view {
		case apMission:
			return p.renderMissionCard(ctx, th, cols, innerW)
		case apSystemPrompt:
			return p.renderPromptCard(ctx, th, cols, innerW)
		case apModel:
			return p.renderModelCard(ctx, th, cols, innerW)
		case apExport:
			return p.renderExportCard(ctx, th, cols, innerW)
		case apImport:
			return p.renderImportCard(ctx, th, cols, innerW)
		default:
			return p.renderMenuCard(ctx, th, cols, innerW)
		}
	})
}

func (p *Autopilot) renderMenuCard(ctx tui.RenderContext, th *theme.Theme, cols, innerW int) []string {
	rows := p.rows()
	if p.cursor >= len(rows) || !rows[p.cursor].selectable() {
		p.cursor = p.firstSelectable()
	}

	labelW := 0
	for _, r := range rows {
		if r.selectable() {
			labelW = max(labelW, ansi.Width(r.label))
		}
	}
	if innerW < 2*labelW+10 {
		labelW = 0
	}

	budget := CardBodyHeight(ctx.Viewport.Height, false, false)
	if p.status != "" {
		budget = max(3, budget-1)
	}

	// Keep the cursor visible on compact viewports without clipping Save/Load preset.
	if len(rows) <= budget {
		p.menuScroll = 0
	} else {
		limit := max(1, budget-2)
		if p.cursor < p.menuScroll {
			p.menuScroll = p.cursor
		}
		if p.cursor >= p.menuScroll+limit {
			p.menuScroll = p.cursor - limit + 1
		}
		if p.menuScroll > 0 && p.menuScroll < len(rows) && rows[p.menuScroll-1].kind == apRowSection && p.cursor == p.menuScroll {
			p.menuScroll--
		}
	}

	var body []string
	p.menuRows = p.menuRows[:0]
	p.bodyStartY = CardBodyStartY(false, false)

	start := p.menuScroll
	end := len(rows)
	if len(rows) > budget {
		avail := budget
		if start > 0 {
			body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
			p.menuRows = append(p.menuRows, -1)
			avail--
		}
		if start+avail < len(rows) {
			avail = max(1, avail-1)
		}
		end = min(len(rows), start+avail)
	}

	for i := start; i < end; i++ {
		r := rows[i]
		var line string
		switch r.kind {
		case apRowSection:
			line = th.Style().Fg(th.Muted).Bold().Render(strings.ToUpper(r.label))
			if r.desc != "" {
				line += th.Fg(th.Dim, " · "+r.desc)
			}
		case apRowEntry:
			line = p.renderEntryRow(th, i, r, innerW, labelW)
		case apRowToggle:
			line = p.renderToggleRow(th, i, r, innerW, labelW)
		case apRowSpacer:
			line = ""
		}
		body = append(body, ansi.Truncate(line, innerW, "…"))
		p.menuRows = append(p.menuRows, i)
	}
	if end < len(rows) {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
		p.menuRows = append(p.menuRows, -1)
	}

	return RenderCard(ctx, cols, CardFrame{
		Glyph:     "✦",
		Title:     "Autopilot",
		Focused:   p.focused,
		Body:      body,
		Status:    p.status,
		StatusErr: p.statusErr,
		Hints:     "↑/↓ navigate · Enter/Space edit/toggle · ←/→ adjust · Esc save & close",
	}).Rows
}

func (p *Autopilot) renderEntryRow(th *theme.Theme, i int, r apRow, width, labelW int) string {
	isSel := i == p.cursor
	cursor := "  "
	if isSel {
		cursor = th.Style().Fg(th.Focus).Bold().Render("▸ ")
	}
	labelText := r.label
	if labelW > 0 {
		labelText = ansi.PadRight(labelText, labelW)
	}
	var styledLabel string
	switch {
	case isSel:
		styledLabel = th.Style().Fg(th.TextBright).Bold().Render(labelText)
	case r.idle:
		styledLabel = th.Fg(th.Dim, labelText)
	default:
		styledLabel = th.Fg(th.Text, labelText)
	}
	// Four spaces where a toggle draws "[✓] " keep every label aligned in one column.
	label := cursor + "    " + styledLabel
	labelCols := 6 + ansi.Width(labelText)

	var right string
	rightCols := 0
	if r.value != "" {
		if room := width - labelCols - 2; room > 0 {
			valText := ansi.Truncate(r.value, room, "…")
			rightCols = ansi.Width(valText)
			switch {
			case isSel:
				right = th.Fg(th.Text, valText)
			case r.idle:
				right = th.Fg(th.Dim, valText)
			default:
				right = th.Fg(th.Muted, valText)
			}
		}
	}

	desc := ""
	descCols := 0
	if r.desc != "" {
		room := width - labelCols - rightCols - 4
		if rightCols == 0 {
			room = width - labelCols - 2
		}
		if room > 0 {
			descText := ansi.Truncate(r.desc, room, "…")
			descCols = 2 + ansi.Width(descText)
			if r.idle && !isSel {
				desc = "  " + th.Fg(th.Dim, descText)
			} else {
				desc = "  " + th.Fg(th.Muted, descText)
			}
		}
	}

	left := label + desc
	leftCols := labelCols + descCols
	if right == "" {
		return left
	}
	gap := max(width-leftCols-rightCols, 2)
	return left + strings.Repeat(" ", gap) + right
}

func (p *Autopilot) renderToggleRow(th *theme.Theme, i int, r apRow, width, labelW int) string {
	isSel := i == p.cursor
	cursor := "  "
	if isSel {
		cursor = th.Style().Fg(th.Focus).Bold().Render("▸ ")
	}
	mark := "[ ]"
	if r.on && !r.disabled {
		mark = "[✓]"
	}
	var styledMark string
	switch {
	case r.disabled || r.idle:
		styledMark = th.Fg(th.Dim, mark)
	case r.on:
		styledMark = th.Fg(th.Success, mark)
	default:
		styledMark = th.Fg(th.Dim, mark)
	}

	labelText := r.label
	if labelW > 0 {
		labelText = ansi.PadRight(labelText, labelW)
	}
	var styledLabel string
	switch {
	case isSel && !r.disabled:
		styledLabel = th.Style().Fg(th.TextBright).Bold().Render(labelText)
	case isSel && r.disabled:
		styledLabel = th.Style().Fg(th.Muted).Bold().Render(labelText)
	case r.disabled || r.idle:
		styledLabel = th.Fg(th.Dim, labelText)
	default:
		styledLabel = th.Fg(th.Text, labelText)
	}

	left := cursor + styledMark + " " + styledLabel
	leftCols := 6 + ansi.Width(labelText)
	if r.desc == "" {
		return left
	}
	room := width - leftCols - 2
	if room <= 0 {
		return left
	}
	descText := ansi.Truncate(r.desc, room, "…")
	if r.disabled || (r.idle && !isSel) {
		return left + "  " + th.Fg(th.Dim, descText)
	}
	return left + "  " + th.Fg(th.Muted, descText)
}

func (p *Autopilot) renderMissionCard(ctx tui.RenderContext, th *theme.Theme, cols, innerW int) []string {
	edLines := p.missionEditor.Render(ctx, max(1, innerW-2)).Rows
	rail := th.Fg(th.Focus, "▎") + " "
	body := make([]string, 0, len(edLines)+2)
	for _, ln := range edLines {
		body = append(body, rail+ln)
	}
	if p.refining {
		dot := "●"
		if p.refineFrame%2 != 0 {
			dot = "○"
		}
		body = append(body, "", th.Fg(th.Focus, dot)+" "+th.Fg(th.Muted, "refining…"))
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "✦",
		Title:         "Autopilot",
		Breadcrumb:    "Mission",
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: apMissionEditorLines + 1,
		Status:        p.missionStatus,
		StatusErr:     strings.HasPrefix(p.missionStatus, "copilot error:"),
		Hints:         "Enter done · Alt+Enter newline · Ctrl+R refine · Ctrl+C clear · Esc back",
	}).Rows
}

func (p *Autopilot) renderPromptCard(ctx tui.RenderContext, th *theme.Theme, cols, innerW int) []string {
	note := ansi.Wrap(th.Fg(th.Muted, "Safety rules are fixed and always apply; this edits how it drives. Applies to this session only."), innerW)
	edLines := p.promptEditor.Render(ctx, max(1, innerW-2)).Rows
	rail := th.Fg(th.Focus, "▎") + " "
	body := make([]string, 0, len(note)+1+len(edLines))
	body = append(body, note...)
	body = append(body, "")
	for _, ln := range edLines {
		body = append(body, rail+ln)
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "✦",
		Title:         "Autopilot",
		Breadcrumb:    "System prompt",
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: 10,
		Hints:         "Esc save & back",
	}).Rows
}

func (p *Autopilot) renderModelCard(ctx tui.RenderContext, th *theme.Theme, cols, innerW int) []string {
	choices := p.modelChoices()
	current := p.currentModelChoice()
	budget := CardBodyHeight(ctx.Viewport.Height, false, false)

	var body []string
	switch {
	case p.pickModel != "":
		body = append(body, wrapStyled("How hard it thinks before each call. Lower is faster and cheaper.", innerW, func(s string) string { return th.Fg(th.Muted, s) })...)
	case p.pickVendor != "":
		query := string(p.modelFilter)
		var spans []surfaceSpan
		spans = append(spans, surfaceSpan{text: " ", style: th.Style()})
		if query == "" {
			if p.focused {
				spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
			}
			spans = append(spans, surfaceSpan{text: "Type to filter models…", style: th.Style().Fg(th.Muted)})
		} else {
			shown := tailToWidth(query, max(1, innerW-3))
			spans = append(spans, surfaceSpan{text: shown, style: th.Style().Fg(th.TextBright)})
			if p.focused {
				spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
			}
		}
		body = append(body, renderSurfaceRow(th, innerW, spans...))
	default:
		body = append(body, wrapStyled("Pick a connected provider, or keep the session model. A cheap, fast model is usually enough.", innerW, func(s string) string { return th.Fg(th.Muted, s) })...)
	}
	body = append(body, "")

	listLimit := max(3, budget-len(body)-2)
	if p.modelCursor < p.listScroll {
		p.listScroll = p.modelCursor
	}
	if p.modelCursor >= p.listScroll+listLimit {
		p.listScroll = p.modelCursor - listLimit + 1
	}

	p.listStartY = CardBodyStartY(false, false) + len(body)
	if p.listScroll > 0 {
		body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
		p.listStartY++
	}
	end := min(len(choices), p.listScroll+listLimit)
	p.listVisibleEnd = end
	for i := p.listScroll; i < end; i++ {
		text := choices[i]
		suffix := ""
		if text == current {
			suffix = "  " + th.Fg(th.Success, "✓")
		}
		if i == p.modelCursor {
			body = append(body, ansi.Truncate(th.Style().Fg(th.Focus).Bold().Render("▸ ")+th.Style().Fg(th.TextBright).Bold().Render(text)+suffix, innerW, "…"))
		} else {
			body = append(body, ansi.Truncate("  "+th.Fg(th.Text, text)+suffix, innerW, "…"))
		}
	}
	if end < len(choices) {
		body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
	}
	if len(p.models) == 0 {
		body = append(body, "", "  "+th.Fg(th.Dim, "No cached models — open /model once to load a provider's list."))
	}

	hints := "↑/↓ navigate · Enter pick · Esc back"
	if p.modelFiltering() {
		hints = "↑/↓ navigate · type to filter · Enter pick · Esc back"
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "✦",
		Title:         "Autopilot",
		Breadcrumb:    p.modelCrumb(),
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: 8,
		Hints:         hints,
	}).Rows
}

func (p *Autopilot) renderExportCard(ctx tui.RenderContext, th *theme.Theme, cols, innerW int) []string {
	dir := shortenHomePath(setting.AutoPilotPresetDir())
	body := wrapStyled("Save this setup — mission, system prompt, model and switches — as a preset under "+dir+"/", innerW, func(s string) string {
		return th.Fg(th.Muted, s)
	})
	body = append(body, "")

	name := string(p.nameBuffer)
	label := th.Fg(th.Text, "Name") + "  "
	boxW := max(1, min(48, innerW-6))
	var spans []surfaceSpan
	spans = append(spans, surfaceSpan{text: " ", style: th.Style()})
	if name == "" {
		if p.focused {
			spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
		}
		spans = append(spans, surfaceSpan{text: "preset-name", style: th.Style().Fg(th.Muted)})
	} else {
		shown := tailToWidth(name, max(1, boxW-3))
		spans = append(spans, surfaceSpan{text: shown, style: th.Style().Fg(th.TextBright)})
		if p.focused {
			spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
		}
	}
	body = append(body, ansi.Truncate(label+renderSurfaceRow(th, boxW, spans...), innerW, ""))
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		preview := ansi.Truncate("→ "+trimmed+".json", max(1, innerW-6), "…")
		body = append(body, "", "      "+th.Fg(th.Dim, preview))
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "✦",
		Title:         "Autopilot",
		Breadcrumb:    "Save preset",
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: 6,
		Hints:         "Enter save · Esc cancel",
	}).Rows
}

func (p *Autopilot) renderImportCard(ctx tui.RenderContext, th *theme.Theme, cols, innerW int) []string {
	var body []string
	if len(p.presets) == 0 {
		p.listVisibleEnd = 0
		body = append(body, "  "+th.Fg(th.Muted, "No presets yet — save one first."))
	} else {
		body = append(body, ansi.Wrap(th.Fg(th.Muted, "Load a preset into the panel, then press Esc on the menu to save & apply it. A loaded mission starts ready."), innerW)...)
		body = append(body, "")
		budget := CardBodyHeight(ctx.Viewport.Height, false, false)
		listLimit := max(3, budget-len(body)-1)
		if p.importCursor < p.listScroll {
			p.listScroll = p.importCursor
		}
		if p.importCursor >= p.listScroll+listLimit {
			p.listScroll = p.importCursor - listLimit + 1
		}
		p.listStartY = CardBodyStartY(false, false) + len(body)
		if p.listScroll > 0 {
			body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
			p.listStartY++
		}
		end := min(len(p.presets), p.listScroll+listLimit)
		p.listVisibleEnd = end
		for i := p.listScroll; i < end; i++ {
			name := p.presets[i]
			if i == p.importCursor {
				body = append(body, ansi.Truncate(th.Style().Fg(th.Focus).Bold().Render("▸ ")+th.Style().Fg(th.TextBright).Bold().Render(name), innerW, "…"))
			} else {
				body = append(body, ansi.Truncate("  "+th.Fg(th.Text, name), innerW, "…"))
			}
		}
		if end < len(p.presets) {
			body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
		}
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "✦",
		Title:         "Autopilot",
		Breadcrumb:    "Load preset",
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: 6,
		Hints:         "↑/↓ navigate · Enter load · Esc cancel",
	}).Rows
}

func tailToWidth(s string, maxW int) string {
	if maxW <= 0 || ansi.Width(s) <= maxW {
		return s
	}
	runes := []rune(s)
	w := 0
	start := len(runes)
	for start > 0 {
		rw := ansi.Width(string(runes[start-1]))
		if w+rw > maxW {
			break
		}
		w += rw
		start--
	}
	return string(runes[start:])
}

func shortenHomePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	prefix := filepath.Clean(home) + string(filepath.Separator)
	if strings.HasPrefix(p, prefix) {
		return "~" + string(filepath.Separator) + strings.TrimPrefix(p, prefix)
	}
	return p
}
