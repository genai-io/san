package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

const (
	deskInboundPreviewLines      = 1
	DeskInboundAnnotationPrefix  = "/desk-inbound "
	DeskOutboundAnnotationPrefix = "/desk-outbound "
)

type deskInboundRecord struct {
	From        string `json:"from"`
	Subject     string `json:"subject,omitempty"`
	BroadcastID string `json:"broadcastID,omitempty"`
	Body        string `json:"body,omitempty"`
}

type deskOutboundRecord struct {
	To   string `json:"to"`
	Body string `json:"body"`
	Tag  string `json:"tag,omitempty"`
}

func FormatDeskInboundAnnotation(from, subject, broadcastID, body string) string {
	raw, err := json.Marshal(deskInboundRecord{
		From:        sanitizeSingleLine(from),
		Subject:     sanitizeSingleLine(subject),
		BroadcastID: sanitizeSingleLine(broadcastID),
		Body:        strings.TrimSpace(sanitizeMultiline(body)),
	})
	if err != nil {
		return ""
	}
	return DeskInboundAnnotationPrefix + string(raw)
}

func ParseDeskInboundAnnotation(raw string) (*DeskInbound, bool) {
	var rec deskInboundRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || rec.From == "" {
		return nil, false
	}
	return NewDeskInbound(rec.From, rec.Subject, rec.BroadcastID, rec.Body), true
}

func FormatDeskOutboundAnnotation(to, body, tag string) string {
	raw, err := json.Marshal(deskOutboundRecord{
		To:   sanitizeSingleLine(to),
		Body: sanitizeSingleLine(body),
		Tag:  sanitizeSingleLine(tag),
	})
	if err != nil {
		return ""
	}
	return DeskOutboundAnnotationPrefix + string(raw)
}

func ParseDeskOutboundAnnotation(raw string) (*DeskOutbound, bool) {
	var rec deskOutboundRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || rec.To == "" {
		return nil, false
	}
	return NewDeskOutbound(rec.To, rec.Body, rec.Tag), true
}

type DeskInbound struct {
	tui.Node
	from        string
	subject     string
	broadcastID string
	md          *chatMarkdown
	expanded    bool
	foldable    bool
}

func NewDeskInbound(from, subject, broadcastID, body string) *DeskInbound {
	r := &DeskInbound{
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

func (r *DeskInbound) SetExpanded(expanded bool) {
	if r.expanded == expanded {
		return
	}
	r.expanded = expanded
	r.Changed()
}

func (r *DeskInbound) HandleClick(e tui.MouseEvent) bool {
	if !r.foldable || e.Y < 0 || e.Y >= e.Height-1 {
		return false
	}
	if r.expanded && e.Y != 0 {
		return false
	}
	r.SetExpanded(!r.expanded)
	return true
}

func (r *DeskInbound) Render(ctx tui.RenderContext, width int) []string {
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
		r.foldable = false
		if r.md != nil {
			bodyW := max(1, cols-4)
			rendered := r.md.Render(ctx, bodyW)
			for len(rendered) > 0 && rendered[len(rendered)-1] == "" {
				rendered = rendered[:len(rendered)-1]
			}
			r.foldable = len(rendered) > deskInboundPreviewLines
			truncated := 0
			if !r.expanded && len(rendered) > deskInboundPreviewLines {
				truncated = len(rendered) - deskInboundPreviewLines
				rendered = rendered[:deskInboundPreviewLines]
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

type DeskOutbound struct {
	tui.Node
	to   string
	body string
	tag  string
}

func NewDeskOutbound(to, body, tag string) *DeskOutbound {
	return &DeskOutbound{
		to:   sanitizeSingleLine(to),
		body: sanitizeSingleLine(body),
		tag:  sanitizeSingleLine(tag),
	}
}

func (o *DeskOutbound) Render(ctx tui.RenderContext, width int) []string {
	return o.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		cols = max(1, cols)
		maxW := max(1, cols-1)

		to := o.to
		if to == "" {
			to = "session"
		}
		hue := memberColor(th, to, nil)
		prefix := th.Fg(hue, "→ "+to) + th.Fg(th.Dim, ": ")
		suffix := ""
		if o.tag != "" {
			suffix = " " + th.Fg(th.Dim, "("+o.tag+")")
		}
		avail := maxW - ansi.Width(prefix) - ansi.Width(suffix)
		body := o.body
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
