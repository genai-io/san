package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

const (
	deskReportPreviewLines    = 4
	DeskReportNoticePrefix    = "/desk-report "
	DeskDirectiveNoticePrefix = "/desk-directive "
)

type deskReportRecord struct {
	From        string `json:"from"`
	Subject     string `json:"subject,omitempty"`
	BroadcastID string `json:"broadcastID,omitempty"`
	Body        string `json:"body,omitempty"`
}

type deskDirectiveRecord struct {
	To   string `json:"to"`
	Body string `json:"body"`
	Tag  string `json:"tag,omitempty"`
}

func FormatDeskReportNotice(from, subject, broadcastID, body string) string {
	raw, err := json.Marshal(deskReportRecord{
		From:        sanitizeSingleLine(from),
		Subject:     sanitizeSingleLine(subject),
		BroadcastID: sanitizeSingleLine(broadcastID),
		Body:        strings.TrimSpace(sanitizeMultiline(body)),
	})
	if err != nil {
		return ""
	}
	return DeskReportNoticePrefix + string(raw)
}

func ParseDeskReportNotice(raw string) (*DeskReport, bool) {
	var rec deskReportRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || rec.From == "" {
		return nil, false
	}
	return NewDeskReport(rec.From, rec.Subject, rec.BroadcastID, rec.Body), true
}

func FormatDeskDirectiveNotice(to, body, tag string) string {
	raw, err := json.Marshal(deskDirectiveRecord{
		To:   sanitizeSingleLine(to),
		Body: sanitizeSingleLine(body),
		Tag:  sanitizeSingleLine(tag),
	})
	if err != nil {
		return ""
	}
	return DeskDirectiveNoticePrefix + string(raw)
}

func ParseDeskDirectiveNotice(raw string) (*DeskDirective, bool) {
	var rec deskDirectiveRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || rec.To == "" {
		return nil, false
	}
	return NewDeskDirective(rec.To, rec.Body, rec.Tag), true
}

type DeskReport struct {
	tui.Node
	from        string
	subject     string
	broadcastID string
	md          *chatMarkdown
	expanded    bool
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

func (r *DeskReport) SetExpanded(expanded bool) {
	if r.expanded == expanded {
		return
	}
	r.expanded = expanded
	r.Changed()
}

func (r *DeskReport) Render(ctx tui.RenderContext, width int) []string {
	return r.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		cols = max(1, cols)
		maxHeaderW := max(1, cols-1)

		from := r.from
		if from == "" {
			from = "session"
		}
		hue := memberColor(th, from, nil)
		prefix := th.Fg(hue, "●") + " " + th.Style().Fg(hue).Bold().Render(from)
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
			rendered := r.md.Render(ctx, bodyW)
			for len(rendered) > 0 && rendered[len(rendered)-1] == "" {
				rendered = rendered[:len(rendered)-1]
			}
			truncated := 0
			if !r.expanded && len(rendered) > deskReportPreviewLines {
				truncated = len(rendered) - deskReportPreviewLines
				rendered = rendered[:deskReportPreviewLines]
				for len(rendered) > 0 && rendered[len(rendered)-1] == "" {
					rendered = rendered[:len(rendered)-1]
					truncated++
				}
			}
			for _, line := range rendered {
				if line == "" {
					out = append(out, "")
				} else {
					out = append(out, continuationGutter+line)
				}
			}
			if truncated > 0 {
				hint := fmt.Sprintf("… +%d lines (ctrl+e to expand)", truncated)
				out = append(out, continuationGutter+th.Fg(th.Dim, ansi.Truncate(hint, bodyW, "…")))
			}
		}
		return append(out, "")
	})
}

type DeskDirective struct {
	tui.Node
	to   string
	body string
	tag  string
}

func NewDeskDirective(to, body, tag string) *DeskDirective {
	return &DeskDirective{
		to:   sanitizeSingleLine(to),
		body: sanitizeSingleLine(body),
		tag:  sanitizeSingleLine(tag),
	}
}

func (d *DeskDirective) Render(ctx tui.RenderContext, width int) []string {
	return d.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		cols = max(1, cols)
		maxW := max(1, cols-1)

		to := d.to
		if to == "" {
			to = "session"
		}
		hue := memberColor(th, to, nil)
		prefix := th.Fg(hue, "→ "+to) + th.Fg(th.Dim, ": ")
		suffix := ""
		if d.tag != "" {
			suffix = " " + th.Fg(th.Dim, "("+d.tag+")")
		}
		avail := maxW - ansi.Width(prefix) - ansi.Width(suffix)
		body := d.body
		if avail > 0 {
			body = ansi.Truncate(body, avail, "…")
		} else {
			body = ""
		}
		line := prefix + th.Fg(th.Text, body) + suffix
		if ansi.Width(line) > maxW {
			line = ansi.Truncate(line, maxW, "…")
		}
		return []string{line, ""}
	})
}
