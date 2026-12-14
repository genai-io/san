// Mission dialog: a mission editor. The text box holds the whole mission and is
// the mission — you type, paste, and edit it (alt+enter inserts a newline). That
// is the plain "input" path. The "input + thinking" path is ctrl+r: the copilot
// (an injected MissionRefiner) rewrites the box into a cleaner, more complete
// mission, shown in place. ctrl+c clears; enter or esc goes back to the menu.
// Like every panel edit, the mission takes effect when the panel is saved.
package input

import (
	"context"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

// MissionRefiner rewrites a mission draft into an improved mission. The app
// injects one backed by the session model; a nil refiner disables the ctrl+r
// refine action (editing the mission still works).
type MissionRefiner func(draft string) (func(context.Context) (string, error), func() (bool, error))

// MissionRefinedMsg carries a refined mission (or error) back to the panel; the
// app routes it to AutopilotSelector.DeliverRefinedMission.
type MissionRefinedMsg struct {
	Current func() (bool, error)
	Mission string
	Err     error
}

type missionDialog struct {
	input      textarea.Model // holds the whole mission; editing it IS the mission
	spinner    spinner.Model  // only the ticker; frame drives the live dot
	frame      int
	refining   bool
	status     string // transient notice/error under the editor
	generation uint64
}

func newMissionDialog() missionDialog {
	ta := newChromelessTextarea()
	ta.Placeholder = "Describe the mission: what should the copilot get done this session?"
	sp := spinner.New()
	sp.Spinner = spinner.Spinner{Frames: []string{"●"}, FPS: widgets.LiveDotFPS}
	return missionDialog{input: ta, spinner: sp}
}

// missionEditorHeight is how many lines the mission editor shows — enough to
// draft a short paragraph without dominating the card.
const missionEditorHeight = 6

// resetMission seeds the editor from the persisted mission so re-opening the
// panel shows the current mission, ready to edit.
func (p *AutopilotSelector) resetMission() {
	p.mission.generation++
	p.mission.refining = false
	p.mission.status = ""
	p.mission.input.SetValue(strings.TrimSpace(p.snap.Mission))
	p.mission.input.CursorEnd()
}

// enterMission focuses and sizes the editor when the view opens. The width leaves
// room for the focus rail renderComposer prefixes each line with.
func (p *AutopilotSelector) enterMission() {
	p.mission.input.SetWidth(p.innerWidth() - missionRailWidth)
	p.mission.input.SetHeight(missionEditorHeight)
	p.mission.input.Focus()
	p.mission.input.CursorEnd()
}

func (p *AutopilotSelector) handleMissionKey(msg tea.KeyMsg) tea.Cmd {
	// While a refine is in flight the box is about to be replaced — take only esc,
	// so keystrokes can't race the reply into a lost edit.
	if p.mission.refining && msg.String() != "esc" {
		return nil
	}
	switch msg.String() {
	case "esc", "enter":
		// Leaving the editor ends this refinement's lifetime, even if its reply
		// arrives after the mission view is opened again.
		p.mission.generation++
		p.mission.refining = false
		p.commitMission()
		p.mission.input.Blur()
		p.view = apMenu
		return nil
	case "alt+enter", "shift+enter":
		p.mission.input.InsertString("\n")
		return nil
	case "ctrl+r":
		return p.refineMission()
	case "ctrl+c":
		// The overlay captures ctrl+c (it never reaches the global quit here), so
		// give it a purpose: wipe the draft.
		p.mission.input.SetValue("")
		p.mission.input.CursorEnd()
		return nil
	default:
		var cmd tea.Cmd
		p.mission.input, cmd = p.mission.input.Update(msg)
		return cmd
	}
}

// refineMission (ctrl+r) is the "input + thinking" path: it hands the current
// draft to the copilot to rewrite into a cleaner mission, behind a spinner. A nil
// refiner (no model) leaves the draft untouched with a note.
func (p *AutopilotSelector) refineMission() tea.Cmd {
	draft := strings.TrimSpace(p.mission.input.Value())
	if draft == "" {
		return nil
	}
	if p.refine == nil {
		p.mission.status = "no copilot model to refine with"
		return nil
	}
	p.mission.status = ""
	p.mission.refining = true
	refine, ownerCurrent := p.refine(draft)
	p.mission.generation++
	generation := p.mission.generation
	current := func() (bool, error) {
		valid, err := true, error(nil)
		if ownerCurrent != nil {
			valid, err = ownerCurrent()
		}
		return valid && p.active && p.view == apMission && p.mission.generation == generation, err
	}
	request := func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		refined, err := refine(ctx)
		return MissionRefinedMsg{Mission: refined, Err: err, Current: current}
	}
	return tea.Batch(p.mission.spinner.Tick, request)
}

// commitMission persists the editor content as the mission directive.
func (p *AutopilotSelector) commitMission() {
	p.snap.Mission = strings.TrimSpace(p.mission.input.Value())
}

// DeliverRefinement fences the owner and editor generation before clearing its spinner.
func (p *AutopilotSelector) DeliverRefinement(msg MissionRefinedMsg) {
	if msg.Current != nil {
		current, err := msg.Current()
		if !current {
			return
		}
		if err != nil {
			msg.Err = err
		}
	}
	p.DeliverRefinedMission(msg.Mission, msg.Err)
}

// DeliverRefinedMission is called by the app when a MissionRefinedMsg arrives:
// the refined mission replaces the editor content. On error the draft is kept
// as-is so a failed refine never loses the mission.
func (p *AutopilotSelector) DeliverRefinedMission(mission string, err error) {
	p.mission.refining = false
	if err != nil {
		p.mission.status = "copilot error: " + err.Error()
		return
	}
	if m := strings.TrimSpace(mission); m != "" {
		p.mission.input.SetValue(m)
		p.mission.input.CursorEnd()
		p.commitMission()
	}
}

// Thinking reports whether the mission dialog is awaiting a reply — the app
// gates spinner ticks on this.
func (p *AutopilotSelector) Thinking() bool {
	return p.active && p.view == apMission && p.mission.refining
}

// UpdateSpinner advances the mission spinner and returns its next tick.
func (p *AutopilotSelector) UpdateSpinner(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	p.mission.spinner, cmd = p.mission.spinner.Update(msg)
	if cmd != nil {
		p.mission.frame++
	}
	return cmd
}

func (p *AutopilotSelector) missionHint() string {
	return widgets.HintLine(keycap("enter")+" done", keycap("alt+enter")+" newline", keycap("ctrl+r")+" refine", keycap("ctrl+c")+" clear")
}

func (p *AutopilotSelector) renderMission() string {
	var b strings.Builder
	b.WriteString(p.renderComposer())
	if p.mission.refining {
		b.WriteString("\n")
		b.WriteString(widgets.LiveDot(p.mission.frame) + " " + apDescStyle.Render("refining…"))
	}
	if p.mission.status != "" {
		b.WriteString("\n")
		b.WriteString(apDescStyle.Render(p.mission.status))
	}
	return b.String()
}

// missionRailWidth is the column the focus rail (+ its gap) occupies to the left
// of the editor; enterMission subtracts it so the railed editor still fits.
const missionRailWidth = 2

// renderComposer draws the mission editor with the shared focus rail
// (widgets.FocusBar) down its left edge, so it reads as the active field — the same
// affordance every selectable list row uses. Kept minimal — one thin bar, no box.
func (p *AutopilotSelector) renderComposer() string {
	rail := widgets.FocusBarStyle().Render(widgets.FocusBar) + " "
	lines := strings.Split(p.mission.input.View(), "\n")
	for i, ln := range lines {
		lines[i] = rail + ln
	}
	return strings.Join(lines, "\n")
}
