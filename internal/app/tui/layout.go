// Package tui implements San's next-generation interactive terminal host
// built on github.com/genai-io/tui-go: declarative Flex layout, persistent
// cached chat components, anchored overlays, and dual Fullscreen/Inline modes.
package tui

import (
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
)

// PromptSlot hosts a conversation-bound interactive prompt (such as
// AskUserQuestion or tool Approval) docked in place of the composer so the
// transcript above stays fully visible, un-dimmed, and scrollable.
type PromptSlot struct {
	current tui.Component
	focused bool
}

func (s *PromptSlot) Active() bool           { return s.current != nil }
func (s *PromptSlot) Current() tui.Component { return s.current }

func (s *PromptSlot) Set(comp tui.Component) {
	if s.current != nil {
		if f, ok := s.current.(tui.Focusable); ok {
			f.SetFocused(false)
		}
	}
	s.current = comp
	if s.current != nil {
		if f, ok := s.current.(tui.Focusable); ok {
			f.SetFocused(s.focused)
		}
	}
}

func (s *PromptSlot) Clear() { s.Set(nil) }

func (s *PromptSlot) Children() []tui.Component {
	if s.current == nil {
		return nil
	}
	return []tui.Component{s.current}
}

func (s *PromptSlot) Invalidate() {
	if s.current != nil {
		tui.InvalidateTree(s.current)
	}
}

func (s *PromptSlot) Focused() bool { return s.focused }

func (s *PromptSlot) SetFocused(focused bool) {
	s.focused = focused
	if s.current != nil {
		if f, ok := s.current.(tui.Focusable); ok {
			f.SetFocused(focused)
		}
	}
}

func (s *PromptSlot) HandleKey(e term.KeyEvent) tui.KeyResult {
	if s.current == nil {
		return tui.KeyResult{}
	}
	if kh, ok := s.current.(tui.KeyHandler); ok {
		return kh.HandleKey(e)
	}
	return tui.KeyResult{}
}

func (s *PromptSlot) HandlePaste(e term.PasteEvent) tui.KeyResult {
	if s.current == nil {
		return tui.KeyResult{}
	}
	if ph, ok := s.current.(tui.PasteHandler); ok {
		return ph.HandlePaste(e)
	}
	return tui.KeyResult{}
}

func (s *PromptSlot) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if s.current == nil {
		return tui.MouseResult{}
	}
	if mh, ok := s.current.(tui.MouseHandler); ok {
		return mh.HandleMouse(e)
	}
	return tui.MouseResult{}
}

func (s *PromptSlot) Render(ctx tui.RenderContext, width int) tui.Lines {
	if s.current == nil {
		return tui.Lines{Rows: []string{}, Width: width}
	}
	return s.current.Render(ctx, width)
}

// Layout holds the single declarative component tree shared across both
// ModeFullscreen and ModeInline, matching original San's visual hierarchy.
type Layout struct {
	Root        *tui.VStack
	Transcript  *tui.ScrollView
	Document    *tui.Container
	Welcome     *chat.Welcome
	Queue       *chat.QueuePreview
	Tracker     *chat.Tracker
	Suggestions *chat.Suggestions
	Wait        *chat.WaitIndicator
	PromptSlot  *PromptSlot
	Composer    *chat.Composer
	StatusBar   *chat.StatusBar
	GitBar      *chat.GitBar

	showGitBar  bool
	hideTracker bool
}

func newLayout(welcome *chat.Welcome, composerOpts chat.ComposerOptions) *Layout {
	doc := tui.NewContainer()
	if welcome != nil {
		doc.Add(welcome)
	}
	transcript := tui.NewScrollView(doc, tui.ScrollViewOptions{
		Follow:    tui.FollowEnd,
		Primary:   true,
		Scrollbar: tui.ScrollbarAuto,
	})
	queue := chat.NewQueuePreview()
	tracker := chat.NewTracker()
	suggestions := chat.NewSuggestions()
	wait := chat.NewWaitIndicator()
	promptSlot := &PromptSlot{}
	composerOpts.Suggestions = suggestions
	composer := chat.NewComposer(composerOpts)
	statusBar := chat.NewStatusBar()
	gitBar := chat.NewGitBar()

	l := &Layout{
		Transcript:  transcript,
		Document:    doc,
		Welcome:     welcome,
		Queue:       queue,
		Tracker:     tracker,
		Suggestions: suggestions,
		Wait:        wait,
		PromptSlot:  promptSlot,
		Composer:    composer,
		StatusBar:   statusBar,
		GitBar:      gitBar,
	}

	queueVisible := func(_ term.Size) bool {
		return !promptSlot.Active() && queue.Visible()
	}
	// Keep the task tracker visible above docked Approval / AskUserQuestion
	// modals so background workers and their "Awaiting approval" state stay in view.
	trackerVisible := func(vp term.Size) bool {
		return !l.hideTracker && tracker.Visible() && vp.Height >= 16
	}
	suggestionsVisible := func(_ term.Size) bool {
		return !promptSlot.Active() && suggestions.Visible()
	}
	// When Tracker is visible it renders Wait's explicit phase label flush-right
	// on its "≣ Tasks" header row, keeping the dock compact and zero-stacking.
	waitVisible := func(vp term.Size) bool {
		if promptSlot.Active() {
			return false
		}
		if trackerVisible(vp) {
			return wait.HasUpdateNotice()
		}
		return wait.Visible(false, queueVisible(vp))
	}
	lowerDockVisible := func(vp term.Size) bool {
		return trackerVisible(vp) || suggestionsVisible(vp) || waitVisible(vp)
	}
	wait.SetVisibilityContext(func(vp term.Size) (bool, bool) {
		return trackerVisible(vp), queueVisible(vp)
	})
	tracker.SetInlineStatus(wait.InlineStatus)
	wait.SetOnChange(func() {
		if tracker.Visible() {
			tracker.Invalidate()
		}
	})

	dock := tui.NewVStack(
		tui.Flex(queue, tui.Shrink(1), tui.MinSize(0), tui.Visible(queueVisible)),
		tui.Flex(blankSpacer{}, tui.Shrink(0), tui.MinSize(1), tui.Visible(func(vp term.Size) bool {
			return queueVisible(vp) && lowerDockVisible(vp)
		})),
		tui.Flex(tracker, tui.Shrink(1), tui.MinSize(0), tui.Visible(trackerVisible)),
		tui.Flex(blankSpacer{}, tui.Shrink(0), tui.MinSize(1), tui.Visible(func(vp term.Size) bool {
			return trackerVisible(vp) && (suggestionsVisible(vp) || waitVisible(vp))
		})),
		tui.Flex(suggestions, tui.Shrink(1), tui.MinSize(0), tui.Visible(suggestionsVisible)),
		tui.Flex(wait, tui.Shrink(1), tui.MinSize(0), tui.Visible(waitVisible)),
		tui.Flex(chat.NewSeparator(), tui.Shrink(0), tui.MinSize(1)),
		tui.Flex(promptSlot, tui.Shrink(1), tui.MinSize(0), tui.Visible(func(_ term.Size) bool {
			return promptSlot.Active()
		})),
		tui.Flex(composer, tui.Shrink(1), tui.MinSize(1), tui.MaxSize(8), tui.Visible(func(_ term.Size) bool {
			return !promptSlot.Active()
		})),
		tui.Flex(chat.NewSeparator(), tui.Shrink(0), tui.MinSize(1)),
		tui.Flex(statusBar, tui.Shrink(1), tui.MinSize(1)),
		tui.Flex(gitBar, tui.Shrink(1), tui.MinSize(0), tui.Visible(func(vp term.Size) bool {
			return l.showGitBar && gitBar.Visible() && vp.Height >= 10
		})),
	)

	l.Root = tui.NewVStack(
		tui.Flex(transcript, tui.Basis(0), tui.Grow(1), tui.Shrink(1), tui.MinSize(1)),
		tui.Flex(dock, tui.BasisAuto(), tui.Shrink(1), tui.MinSize(1)),
	)
	return l
}

type blankSpacer struct{}

func (blankSpacer) Render(_ tui.RenderContext, width int) tui.Lines {
	return tui.Lines{Rows: []string{""}, Width: width}
}
