// Package tui2 implements San's next-generation interactive terminal host
// built on github.com/genai-io/tui-go: declarative Flex layout, persistent
// cached chat components, anchored overlays, and dual Fullscreen/Inline modes.
package tui2

import (
	"github.com/genai-io/san/internal/app/tui2/chat"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// Layout holds the single declarative component tree shared across both
// ModeFullscreen and ModeInline.
type Layout struct {
	Root       *tui.VStack
	Transcript *tui.ScrollView
	Document   *tui.Container
	Welcome    *chat.Welcome
	Tracker    *chat.Tracker
	Wait       *widget.Spinner
	Composer   *chat.Composer
	StatusBar  *chat.StatusBar
	GitBar     *chat.GitBar

	waiting    bool
	showGitBar bool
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
	tracker := chat.NewTracker()
	wait := widget.NewSpinner("")
	composer := chat.NewComposer(composerOpts)
	statusBar := chat.NewStatusBar()
	gitBar := chat.NewGitBar()

	l := &Layout{
		Transcript: transcript,
		Document:   doc,
		Welcome:    welcome,
		Tracker:    tracker,
		Wait:       wait,
		Composer:   composer,
		StatusBar:  statusBar,
		GitBar:     gitBar,
	}

	dock := tui.NewVStack(
		tui.Flex(tracker, tui.Shrink(1), tui.MinSize(0), tui.Visible(func(vp term.Size) bool {
			return tracker.HasItems() && vp.Height >= 16
		})),
		tui.Flex(wait, tui.Shrink(1), tui.MinSize(0), tui.Visible(func(_ term.Size) bool {
			return l.waiting
		})),
		tui.Flex(chat.NewSeparator(), tui.Shrink(0), tui.MinSize(1)),
		tui.Flex(composer, tui.Shrink(1), tui.MinSize(1), tui.MaxSize(8)),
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

func (l *Layout) SetWaiting(active bool, label string) {
	l.waiting = active
	l.Wait.SetLabel(label)
}
