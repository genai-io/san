// Package tui implements San's interactive terminal host built on
// github.com/genai-io/tui-go: intent-based layout, virtualized O(viewport)
// transcript list, docked Slot prompts, anchored overlays, and dual
// Fullscreen/Inline screen modes.
package tui

import (
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/tui-go"
)

// Layout holds the single declarative component tree shared across both
// ModeFullscreen and ModeInline, matching original San's visual hierarchy.
type Layout struct {
	Root        *tui.Stack
	Transcript  *tui.ScrollView
	Document    *tui.List
	Welcome     *chat.Welcome
	Queue       *chat.QueuePreview
	Tracker     *chat.Tracker
	Suggestions *chat.Suggestions
	Wait        *chat.WaitIndicator
	PromptSlot  *tui.Slot
	Composer    *chat.Composer
	StatusBar   *chat.StatusBar
	GitBar      *chat.GitBar

	showGitBar  bool
	hideTracker bool
}

func newLayout(welcome *chat.Welcome, composerOpts chat.ComposerOptions) *Layout {
	doc := tui.NewList()
	if welcome != nil {
		doc.Append(welcome)
	}
	transcript := tui.Scroll(doc, tui.FollowEnd, tui.PrimaryScroll)
	queue := chat.NewQueuePreview()
	tracker := chat.NewTracker()
	suggestions := chat.NewSuggestions()
	wait := chat.NewWaitIndicator()
	promptSlot := tui.NewSlot()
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

	queueVisible := func(_ tui.Size) bool {
		return !promptSlot.Active() && queue.Visible()
	}
	// Keep the task tracker visible above docked Approval / AskUserQuestion
	// modals so background workers and their "Awaiting approval" state stay in view.
	trackerVisible := func(vp tui.Size) bool {
		return !l.hideTracker && tracker.Visible() && vp.Height >= 16
	}
	suggestionsVisible := func(_ tui.Size) bool {
		return !promptSlot.Active() && suggestions.Visible()
	}
	// When Tracker is visible it renders Wait's explicit phase label flush-right
	// on its "≣ Tasks" header row, keeping the dock compact and zero-stacking.
	waitVisible := func(vp tui.Size) bool {
		if promptSlot.Active() {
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
		tui.WhenSize(queueVisible, queue),
		tui.WhenSize(func(vp tui.Size) bool {
			return queueVisible(vp) && lowerDockVisible(vp)
		}, tui.Fixed(1, tui.Spacer(1))),
		tui.WhenSize(trackerVisible, tracker),
		tui.WhenSize(func(vp tui.Size) bool {
			return trackerVisible(vp) && (suggestionsVisible(vp) || waitVisible(vp))
		}, tui.Fixed(1, tui.Spacer(1))),
		tui.WhenSize(suggestionsVisible, suggestions),
		tui.WhenSize(waitVisible, wait),
		tui.Fixed(1, chat.NewSeparator()),
		tui.When(promptSlot.Active, promptSlot),
		tui.When(func() bool { return !promptSlot.Active() }, tui.Clamp(1, 8, composer)),
		tui.Fixed(1, chat.NewSeparator()),
		tui.Clamp(1, 0, statusBar),
		tui.WhenSize(func(vp tui.Size) bool {
			return l.showGitBar && gitBar.Visible() && vp.Height >= 10
		}, gitBar),
	)

	l.Root = tui.VStack(
		tui.Expand(transcript),
		tui.Clamp(1, 0, dock),
	)
	return l
}
