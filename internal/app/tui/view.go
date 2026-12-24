// Package tui implements San's interactive terminal host built on
// github.com/genai-io/tui-go: container-centric layout (Box, Stack, Scroll, List),
// virtualized O(viewport) transcript, docked Box prompts, anchored overlays, and
// dual Fullscreen/Inline screen modes.
package tui

import (
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
)

// View holds the single declarative component tree shared across both
// ModeFullscreen and ModeInline, matching original San's visual hierarchy.
type View struct {
	Root           *tui.Stack
	DeskBar        *chat.DeskBar
	DeskBoard      *chat.DeskBoard
	DeskChatToggle *chat.DeskChatToggle
	DeskChatFooter *chat.DeskChatFooter
	Transcript     *tui.ScrollView
	Document       *tui.List
	Welcome        *chat.Welcome
	Queue          *chat.QueuePreview
	Tracker        *chat.Tracker
	Suggestions    *chat.Suggestions
	Wait           *chat.WaitIndicator
	Prompt         *tui.BoxView
	Composer       *chat.Composer
	StatusBar      *chat.StatusBar
	GitBar         *chat.GitBar

	showGitBar  bool
	hideTracker bool
}

func newView(welcome *chat.Welcome, composerOpts chat.ComposerOptions) *View {
	doc := tui.NewList()
	if welcome != nil {
		doc.Append(welcome)
	}
	transcript := tui.Scroll(doc).PinBottom().Primary()
	queue := chat.NewQueuePreview()
	tracker := chat.NewTracker()
	suggestions := chat.NewSuggestions()
	wait := chat.NewWaitIndicator()
	prompt := tui.Box()
	composerOpts.Suggestions = suggestions
	composer := chat.NewComposer(composerOpts)
	statusBar := chat.NewStatusBar()
	gitBar := chat.NewGitBar()

	v := &View{
		Transcript:  transcript,
		Document:    doc,
		Welcome:     welcome,
		Queue:       queue,
		Tracker:     tracker,
		Suggestions: suggestions,
		Wait:        wait,
		Prompt:      prompt,
		Composer:    composer,
		StatusBar:   statusBar,
		GitBar:      gitBar,
	}

	queueVisible := func(_ tui.Size) bool {
		return !prompt.Active() && queue.Visible()
	}
	// Keep the task tracker visible above docked Approval / AskUserQuestion
	// modals so background workers and their "Awaiting approval" state stay in view.
	trackerVisible := func(vp tui.Size) bool {
		return !v.hideTracker && tracker.Visible() && vp.Height >= 16
	}
	suggestionsVisible := func(_ tui.Size) bool {
		return !prompt.Active() && suggestions.Visible()
	}
	// When Tracker is visible it renders Wait's explicit phase label flush-right
	// on its "≣ Tasks" header row, keeping the dock compact and zero-stacking.
	waitVisible := func(vp tui.Size) bool {
		if prompt.Active() {
			return false
		}
		if trackerVisible(vp) {
			return wait.HasUpdateNotice()
		}
		return wait.Visible(false, queueVisible(vp))
	}
	lowerDockVisible := func(vp tui.Size) bool {
		return trackerVisible(vp) || suggestionsVisible(vp) || waitVisible(vp)
	}
	wait.SetVisibilityContext(func(vp tui.Size) (bool, bool) {
		return trackerVisible(vp), queueVisible(vp)
	})
	tracker.SetInlineStatus(wait.InlineStatus)
	wait.SetOnChange(func() {
		if tracker.Visible() {
			tracker.Invalidate()
		}
	})

	dock := tui.VStack(
		tui.Box(queue).WhenSize(queueVisible),
		tui.Box(tui.Spacer(1)).Fixed(1).WhenSize(func(vp tui.Size) bool {
			return queueVisible(vp) && lowerDockVisible(vp)
		}),
		tui.Box(tracker).WhenSize(trackerVisible),
		tui.Box(tui.Spacer(1)).Fixed(1).WhenSize(func(vp tui.Size) bool {
			return trackerVisible(vp) && (suggestionsVisible(vp) || waitVisible(vp))
		}),
		tui.Box(suggestions).WhenSize(suggestionsVisible),
		tui.Box(wait).WhenSize(waitVisible),
		tui.Box(chat.NewSeparator()).Fixed(1),
		prompt.When(prompt.Active),
		tui.Box(composer).Min(1).Max(8).When(func() bool { return !prompt.Active() }),
		tui.Box(chat.NewSeparator()).Fixed(1),
		tui.Box(statusBar).Min(1),
		tui.Box(gitBar).WhenSize(func(vp tui.Size) bool {
			return v.showGitBar && gitBar.Visible() && vp.Height >= 10
		}),
	).Min(1)

	v.Root = tui.VStack(
		transcript.Fill(),
		dock,
	)
	return v
}

func (v *View) enableDeskBar(onSelect, onOpenBoardSession, onContextSession func(string), onSpotlightAction func(chat.DeskBoardAction), onToggleChat func()) {
	if v == nil || v.DeskBar != nil {
		return
	}
	bar := chat.NewDeskBar(onSelect)
	bar.SetContextHandler(onContextSession)
	v.DeskBar = bar
	v.DeskBoard = chat.NewDeskBoard(onOpenBoardSession, onContextSession, onSpotlightAction)
	v.DeskChatToggle = chat.NewDeskChatToggle(onToggleChat)
	v.DeskChatFooter = chat.NewDeskChatFooter(onToggleChat)
	children := v.Root.Children()
	items := make([]tui.Component, 0, len(children)+1)
	items = append(items, tui.Box(bar).Fixed(2))
	for _, child := range children {
		if child == v.Transcript {
			items = append(items, &deskViewportMouse{
				Stack: tui.VStack(v.Transcript).Fill(),
				sv:    v.Transcript,
				board: v.DeskBoard,
				doc:   v.Document,
			})
			continue
		}
		items = append(items, child)
	}
	v.Root = tui.VStack(items...)
}

type deskViewportMouse struct {
	*tui.Stack
	sv    *tui.ScrollView
	board *chat.DeskBoard
	doc   *tui.List
}

var _ tui.MouseHandler = (*deskViewportMouse)(nil)

func (w *deskViewportMouse) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type != term.MousePress || e.Button != term.MouseRight || w.board == nil || w.doc == nil || w.sv == nil {
		return tui.MouseResult{}
	}
	children := w.doc.Children()
	if len(children) == 0 || children[0] != w.board {
		return tui.MouseResult{}
	}
	if w.board.HandleRightClick(e.X, e.Y+w.sv.ScrollTop()) {
		return tui.MouseResult{Handled: true}
	}
	return tui.MouseResult{}
}
