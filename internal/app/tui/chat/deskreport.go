package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
)

type DeskReport struct {
	tui.Node
	from        string
	subject     string
	broadcastID string
	md          *chatMarkdown
	hasBody     bool
}

func NewDeskReport(from, subject, broadcastID, body string) *DeskReport {
	r := &DeskReport{
		from:        strings.TrimSpace(from),
		subject:     strings.TrimSpace(subject),
		broadcastID: strings.TrimSpace(broadcastID),
	}
	trimmed := strings.TrimSpace(body)
	if trimmed != "" {
		r.md = newChatMarkdown()
		r.md.SetText(trimmed)
		r.hasBody = true
	}
	return r
}

func (r *DeskReport) Render(ctx tui.RenderContext, width int) []string {
	return r.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		cols = max(1, cols)

		dot := th.Fg(adaptiveHex(th, "#10B981", "#059669"), "●")
		header := dot + " " + th.Style().Fg(th.TextBright).Bold().Render(r.from)
		if r.subject != "" {
			header += th.Fg(th.Dim, " · ") + th.Fg(th.Text, r.subject)
		}
		if r.broadcastID != "" {
			header += " " + th.Fg(th.Dim, "["+r.broadcastID+"]")
		}

		out := []string{"", header}
		if r.hasBody && r.md != nil {
			bodyW := max(1, cols-len(continuationGutter))
			for _, line := range r.md.Render(ctx, bodyW) {
				if line == "" {
					out = append(out, "")
				} else {
					out = append(out, continuationGutter+line)
				}
			}
		}
		return out
	})
}
