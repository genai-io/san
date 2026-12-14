// Session selector feature — flattened from sessionui package.
package input

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/session"
)

// sessionSelectedMsg is sent when a session is selected.
type sessionSelectedMsg struct {
	SessionID string
}

// SessionSelector holds the state for the session selector.
type SessionSelector struct {
	active   bool
	sessions []session.ListItem
	filtered []session.ListItem
	nav      widgets.ListNav
	width    int
	height   int
	cwd      string

	loading    bool
	loadError  error
	generation uint64
	cancel     context.CancelFunc
}

// SessionState holds session selector UI state for the TUI model.
type SessionState struct {
	Selector        SessionSelector
	PendingSelector bool
}

// NewSessionSelector creates a new SessionSelector.
func NewSessionSelector() SessionSelector {
	return SessionSelector{nav: widgets.ListNav{MaxVisible: 6}}
}

func calculateSessionMaxVisible(height int) int {
	const (
		fixedLines      = 9 // title, filter, both scroll indicators, footer and spacing
		linesPerSession = 3
	)
	return max(1, min((height-fixedLines)/linesPerSession, 20))
}

func calculateSessionPreviewLength(width int) int {
	return max(30, min(width-10, 120))
}

type sessionsListedMsg struct {
	generation uint64
	sessions   []session.ListItem
	err        error
}

// EnterSelect paints immediately; disk I/O runs on the returned command.
func (s *SessionSelector) EnterSelect(width, height int, store *session.Store, cwd string) (tea.Cmd, error) {
	if store == nil {
		return nil, fmt.Errorf("session store is required")
	}
	s.Cancel()
	ctx, cancel := context.WithCancel(context.Background())
	s.active, s.loading, s.cancel = true, true, cancel
	s.cwd = cwd
	s.Resize(width, height)
	generation := s.generation
	return func() tea.Msg {
		defer cancel()
		var sessions []session.ListItem
		query := session.ListQuery{All: true, WithMessages: true, Limit: 200}
		for {
			page, err := store.List(ctx, query)
			if err != nil {
				return sessionsListedMsg{generation: generation, err: err}
			}
			for _, item := range page.Items {
				// Resume only opens main conversations, not standalone utility or worker records.
				if item.Parent == "" && (item.AgentID == "main" || item.Err != nil) {
					sessions = append(sessions, item)
				}
			}
			if page.Next == "" {
				return sessionsListedMsg{generation: generation, sessions: sessions}
			}
			query.Cursor = page.Next
		}
	}, nil
}

func (s *SessionSelector) Resize(width, height int) {
	s.width, s.height = width, height
	s.nav.MaxVisible = calculateSessionMaxVisible(height)
	s.nav.EnsureVisible()
}

func (s *SessionSelector) IsActive() bool {
	return s.active
}

func (s *SessionSelector) Cancel() {
	if s.cancel != nil {
		s.cancel()
	}
	generation := s.generation + 1
	*s = NewSessionSelector()
	s.generation = generation
}

func (s *SessionSelector) updateFilter() {
	query := strings.ToLower(s.nav.Search)
	s.filtered = s.filtered[:0]

	for _, sess := range s.sessions {
		if query != "" && !widgets.FuzzyMatch(strings.ToLower(sess.DisplayTitle()), query) &&
			!widgets.FuzzyMatch(strings.ToLower(sess.Model), query) {
			continue
		}
		s.filtered = append(s.filtered, sess)
	}

	s.nav.ResetCursor()
	s.nav.Total = len(s.filtered)
}

func (s *SessionSelector) Select() tea.Cmd {
	if s.loading || len(s.filtered) == 0 || s.nav.Selected >= len(s.filtered) {
		return nil
	}

	selected := s.filtered[s.nav.Selected]
	s.active = false

	return func() tea.Msg {
		return sessionSelectedMsg{SessionID: selected.SessionID}
	}
}

func (s *SessionSelector) HandleKeypress(key tea.KeyMsg) tea.Cmd {
	if key.String() == "enter" {
		return s.Select()
	}

	searchChanged, consumed := s.nav.HandleKey(key)
	if searchChanged {
		s.updateFilter()
	}
	if consumed {
		return nil
	}

	if key.String() == "esc" {
		s.Cancel()
		return func() tea.Msg { return widgets.DismissedMsg{} }
	}

	return nil
}

func sessionFormatCompactMetadata(sess session.ListItem) string {
	meta := widgets.Plural(sess.Messages, "msg") + " · " + sessionFormatRelativeTime(time.UnixMilli(sess.LastActive))
	if sess.ForkedFrom != "" {
		// A fork starts with its source's messages; without the mark the two
		// rows look like a duplicate.
		meta = "fork · " + meta
	}
	return meta
}

// sessionImageRef matches the "[Image #1: /tmp/…/paste.png]" placeholder a
// pasted image leaves in a prompt; the path is noise in a one-line preview.
// A title cut short may have lost the closing bracket.
var sessionImageRef = regexp.MustCompile(`\[Image #(\d+): (?:[^\]]*\]|[^\]]*$)`)

// sessionRowText returns a row's title and preview. A session that never got
// a generated title shows its latest prompt as the title instead of a column
// of identical "Untitled Session" rows.
func sessionRowText(sess session.ListItem) (title, preview string) {
	title, preview = sess.DisplayTitle(), sessionImageRef.ReplaceAllString(sess.LastPrompt, "[Image #$1]")
	if (title == "" || title == session.UntitledTitle) && preview != "" {
		return preview, ""
	}
	if title == "" {
		title = session.UntitledTitle
	}
	return sessionImageRef.ReplaceAllString(title, "[Image #$1]"), preview
}

func sessionTruncateToFirstLine(content string, maxLen int) string {
	content = strings.TrimSpace(content)
	if first, _, found := strings.Cut(content, "\n"); found {
		content = first
	}
	// maxLen is a column budget from calculateSessionPreviewLength; measuring
	// it in bytes cuts a Chinese prompt to a third of the row and can land
	// mid-rune.
	return widgets.TruncateText(content, maxLen)
}

func (s *SessionSelector) renderSession(sess session.ListItem, isSelected bool, sb *strings.Builder, boxWidth int) {
	// RenderSelectableRow adds a 4-char left prefix for unselected rows
	// ("  " + PaddingLeft(2)) and the same 4-char visual offset for
	// selected rows ("  ▎ "). We account for that below so the row is
	// exactly boxWidth columns wide with metadata flush right.

	displayTitle, preview := sessionRowText(sess)

	metadata := sessionFormatCompactMetadata(sess)
	mdWidth := lipgloss.Width(metadata)

	// Available width for the title: boxWidth minus RenderSelectableRow's 4-col
	// prefix, minus 1-space minimum gap, minus the metadata width.
	availTitleWidth := max(boxWidth-4-mdWidth-1, 10)
	title := widgets.TruncateText(displayTitle, availTitleWidth)

	// Pad so (title + padding + metadata) is boxWidth − 4, which makes the
	// full row (including RenderSelectableRow's 4-col prefix) exactly boxWidth.
	titleWidth := lipgloss.Width(title)
	gap := max(boxWidth-4-titleWidth-mdWidth, 1)
	padding := strings.Repeat(" ", gap)
	sb.WriteString(widgets.RenderSelectableRow(title+padding+metadata, isSelected) + "\n")

	if lastMsg := sessionTruncateToFirstLine(preview, calculateSessionPreviewLength(s.width)); lastMsg != "" {
		previewStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
		sb.WriteString(previewStyle.Render(fmt.Sprintf("    %s", lastMsg)))
	}
	sb.WriteString("\n\n")
}

func (s *SessionSelector) Render() string {
	if !s.active {
		return ""
	}

	var sb strings.Builder

	count := fmt.Sprintf(" (%d/%d)", len(s.filtered), len(s.sessions))
	title := "Resume Session - " + filepath.Base(s.cwd)
	if s.width > 0 {
		title = ansi.Truncate(title, max(0, s.width-len(count)), "…")
	}
	title += count
	sb.WriteString(widgets.SelectorTitleStyle().Render(title) + "\n")

	searchLine := "Type to filter..."
	searchStyle := widgets.SelectorHintStyle()
	if s.nav.Search != "" {
		searchLine = s.nav.Search + "▏"
		if excess := ansi.StringWidth(searchLine) - s.width; s.width > 0 && excess > 0 {
			searchLine = ansi.TruncateLeft(searchLine, excess, "")
		}
		searchStyle = widgets.SelectorBreadcrumbStyle()
	}
	sb.WriteString(searchStyle.Render(searchLine) + "\n\n")

	if s.loading {
		sb.WriteString(widgets.SelectorHintStyle().Render("  Loading sessions…") + "\n")
	} else if s.loadError != nil {
		sb.WriteString(widgets.SelectorHintStyle().Render("  Failed to list sessions: "+s.loadError.Error()) + "\n")
	} else if len(s.sessions) == 0 {
		sb.WriteString(widgets.SelectorHintStyle().Render("  No sessions found") + "\n")
	} else if len(s.filtered) == 0 {
		sb.WriteString(widgets.SelectorHintStyle().Render("  No sessions match the filter") + "\n")
	} else {
		startIdx, endIdx := s.nav.VisibleRange()
		s.renderScrollIndicator(&sb, startIdx > 0, "↑ more above")

		for i := startIdx; i < endIdx; i++ {
			s.renderSession(s.filtered[i], i == s.nav.Selected, &sb, s.width)
		}

		s.renderScrollIndicator(&sb, endIdx < len(s.filtered), "↓ more below")
	}

	hint := "Esc cancel"
	if s.nav.Search != "" {
		hint = "Esc clear"
	}
	if !s.loading && len(s.filtered) > 0 {
		hint = "Enter select · " + hint
		if len(s.filtered) > 1 {
			hint = "↑/↓ navigate · " + hint
		}
	}
	sb.WriteString("\n" + widgets.SelectorHint(hint))
	return sb.String()
}

func (s *SessionSelector) renderScrollIndicator(sb *strings.Builder, show bool, text string) {
	if show {
		sb.WriteString(widgets.DimStyle().Render("  "+text) + "\n")
	}
}

func sessionFormatRelativeTime(t time.Time) string {
	diff := time.Since(t)

	switch {
	case diff < time.Minute:
		return "just now"
	case diff < time.Hour:
		return widgets.Plural(int(diff.Minutes()), "min") + " ago"
	case diff < 24*time.Hour:
		return widgets.Plural(int(diff.Hours()), "hour") + " ago"
	case diff < 48*time.Hour:
		return "yesterday"
	case diff < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(diff.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}

// UpdateSession routes session selection messages.
func UpdateSession(panel PanelContext, state *SessionState, msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case sessionsListedMsg:
		selector := &state.Selector
		if selector.active && selector.generation == msg.generation {
			selector.loading, selector.cancel = false, nil
			selector.sessions, selector.loadError = msg.sessions, msg.err
			selector.updateFilter()
		}
		return nil, true
	case sessionSelectedMsg:
		return handleSessionSelected(panel, msg), true
	}
	return nil, false
}

func handleSessionSelected(panel PanelContext, msg sessionSelectedMsg) tea.Cmd {
	if err := panel.LoadSession(msg.SessionID); err != nil {
		panel.Conv.AddNotice("Failed to load session: " + err.Error())
	}

	// Replay the restored conversation through the normal scrollback pipeline.
	return tea.Batch(panel.CommitAllMessages()...)
}
