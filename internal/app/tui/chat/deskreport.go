package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

type DeskReport struct {
	tui.Node
	from        string
	subject     string
	broadcastID string
	md          *chatMarkdown
}

func NewDeskReport(from, subject, broadcastID, body string) *DeskReport {
	r := &DeskReport{
		from:        sanitizeSingleLine(from),
		subject:     sanitizeSingleLine(subject),
		broadcastID: sanitizeSingleLine(broadcastID),
	}
	trimmed := strings.TrimSpace(sanitizeMultiline(body))
	if trimmed != "" {
		r.md = newChatMarkdown()
		r.md.SetText(trimmed)
	}
	return r
}

func (r *DeskReport) Render(ctx tui.RenderContext, width int) []string {
	return r.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		cols = max(1, cols)
		maxHeaderW := max(1, cols-1)

		dot := th.Fg(deskOnlineColor(th), "●")
		from := r.from
		if from == "" {
			from = "session"
		}
		prefix := dot + " " + th.Style().Fg(th.TextBright).Bold().Render(from)
		suffix := ""
		if r.broadcastID != "" {
			suffix = " " + th.Fg(th.Dim, "["+r.broadcastID+"]")
		}
		header := prefix
		if r.subject != "" {
			sep := th.Fg(th.Dim, " · ")
			avail := maxHeaderW - ansi.Width(prefix) - ansi.Width(sep) - ansi.Width(suffix)
			if avail >= 4 {
				subj := ansi.Truncate(r.subject, avail, "…")
				header += sep + th.Fg(th.Text, subj)
			}
		}
		header += suffix
		if ansi.Width(header) > maxHeaderW {
			header = ansi.Truncate(header, maxHeaderW, "…")
		}

		out := []string{header}
		if r.md != nil {
			bodyW := max(1, cols-4)
			for _, line := range r.md.Render(ctx, bodyW) {
				if line == "" {
					out = append(out, "")
				} else {
					out = append(out, continuationGutter+line)
				}
			}
		}
		return append(out, "")
	})
}
