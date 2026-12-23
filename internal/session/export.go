package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"

	"github.com/genai-io/san/internal/core"
)

// ExportFormat selects the portable output format for Store.Export.
type ExportFormat string

const (
	ExportJSONL ExportFormat = "jsonl"
	ExportHTML  ExportFormat = "html"
)

// ExportOptions controls what and how Store.Export renders.
// Seq zero selects the active Head; FullTree includes all branches (JSONL).
type ExportOptions struct {
	Format   ExportFormat
	Seq      uint64
	FullTree bool
}

// Export renders a committed session to standalone JSONL or HTML without
// claiming the writer lock.
func (s *Store) Export(ctx context.Context, id string, opts ExportOptions) ([]byte, error) {
	if err := s.checkID(ctx, id); err != nil {
		return nil, err
	}
	format := opts.Format
	if format == "" {
		format = ExportJSONL
	}
	proj, err := s.Read(ctx, id)
	if err != nil {
		return nil, err
	}
	attrs, err := s.Attrs(ctx, id)
	if err != nil {
		return nil, err
	}
	switch format {
	case ExportJSONL:
		return exportJSONL(proj, opts)
	case ExportHTML:
		target := proj
		if opts.Seq != 0 {
			target, err = proj.SnapshotAt(opts.Seq)
			if err != nil {
				return nil, err
			}
		}
		return exportHTML(target, attrs, s.ChatRows(target))
	default:
		return nil, fmt.Errorf("unsupported export format %q", format)
	}
}

func exportJSONL(proj Projection, opts ExportOptions) ([]byte, error) {
	var events []Event
	if opts.FullTree {
		events = proj.Events()
	} else {
		seq := opts.Seq
		if seq == 0 {
			seq = proj.Head()
		}
		tree := proj.Tree()
		events = tree.Path(seq)
		if len(events) == 0 {
			return nil, fmt.Errorf("event %d is not on a valid tree path", seq)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, e := range events {
		if err := enc.Encode(e); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

type htmlDoc struct {
	SessionID string
	Title     string
	Provider  string
	Model     string
	CWD       string
	Head      uint64
	Branches  int
	Messages  []htmlMessage
}

type htmlMessage struct {
	Role   string // user, assistant, tool, annotation
	Blocks []htmlBlock
}

type htmlBlock struct {
	Kind    string // text, thinking, tool_call, tool_result
	Name    string
	Text    string
	IsError bool
}

var htmlTemplate = template.Must(template.New("session-export").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}} — San Session</title>
<style>
:root{color-scheme:light dark;--bg:#0f172a;--card:#1e293b;--fg:#e2e8f0;--muted:#94a3b8;--border:#334155;--user:#1d4ed8;--err:#ef4444}
@media (prefers-color-scheme:light){:root{--bg:#f8fafc;--card:#ffffff;--fg:#0f172a;--muted:#64748b;--border:#e2e8f0;--user:#2563eb;--err:#dc2626}}
body{margin:0;background:var(--bg);color:var(--fg);font:14px/1.6 ui-sans-serif,system-ui,-apple-system,sans-serif}
main{max-width:900px;margin:0 auto;padding:24px 16px 64px}
header{border-bottom:1px solid var(--border);padding-bottom:12px;margin-bottom:20px}
header h1{margin:0 0 6px;font-size:18px}
.meta{color:var(--muted);font-size:12px;display:flex;flex-wrap:wrap;gap:12px}
.msg{background:var(--card);border:1px solid var(--border);border-radius:8px;padding:12px 14px;margin-bottom:12px}
.msg.user{border-left:3px solid var(--user)}
.msg.annotation{border-style:dashed;color:var(--muted)}
.role{font-size:11px;font-weight:600;text-transform:uppercase;letter-spacing:.04em;color:var(--muted);margin-bottom:6px}
pre{margin:6px 0 0;white-space:pre-wrap;word-break:break-word;font:13px/1.5 ui-monospace,SFMono-Regular,Menlo,monospace}
details{margin-top:8px;border:1px solid var(--border);border-radius:6px;padding:6px 10px}
summary{cursor:pointer;font-size:12px;color:var(--muted)}
.err{color:var(--err)}
</style>
</head>
<body>
<main>
<header>
<h1>{{.Title}}</h1>
<div class="meta">
<span>Session: {{.SessionID}}</span>
{{if .Provider}}<span>Provider: {{.Provider}}</span>{{end}}
{{if .Model}}<span>Model: {{.Model}}</span>{{end}}
{{if .CWD}}<span>CWD: {{.CWD}}</span>{{end}}
{{if .Head}}<span>Head: #{{.Head}}</span>{{end}}
{{if gt .Branches 1}}<span>Branches: {{.Branches}}</span>{{end}}
<span>Messages: {{len .Messages}}</span>
</div>
</header>
{{range .Messages}}
<section class="msg {{.Role}}">
<div class="role">{{.Role}}</div>
{{range .Blocks}}
{{if eq .Kind "text"}}<pre>{{.Text}}</pre>{{end}}
{{if eq .Kind "thinking"}}<details><summary>Thinking</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "tool_call"}}<details><summary>Tool call: {{.Name}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "tool_result"}}<details><summary{{if .IsError}} class="err"{{end}}>Tool result{{if .Name}}: {{.Name}}{{end}}{{if .IsError}} (error){{end}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{end}}
</section>
{{end}}
</main>
</body>
</html>
`))

func exportHTML(proj Projection, attrs Attrs, rows []core.ChatMessage) ([]byte, error) {
	cfg := proj.Config()
	doc := htmlDoc{
		SessionID: proj.SessionID(),
		Title:     proj.SessionID(),
		CWD:       proj.ExecutionCWD(),
		Head:      proj.Head(),
		Branches:  proj.BranchCount(),
	}
	if cfg.Provider != nil {
		doc.Provider = *cfg.Provider
	}
	if cfg.Model != nil {
		doc.Model = *cfg.Model
	}
	if title := strings.TrimSpace(attrs.Title); title != "" {
		doc.Title = title
	} else if st := proj.State(); st.Title != nil && strings.TrimSpace(*st.Title) != "" {
		doc.Title = strings.TrimSpace(*st.Title)
	}
	for _, row := range rows {
		if msg := toHTMLMessage(row); len(msg.Blocks) > 0 {
			doc.Messages = append(doc.Messages, msg)
		}
	}
	var buf bytes.Buffer
	if err := htmlTemplate.Execute(&buf, doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func toHTMLMessage(row core.ChatMessage) htmlMessage {
	if row.ToolResult != nil {
		return htmlMessage{
			Role: "tool",
			Blocks: []htmlBlock{{
				Kind:    "tool_result",
				Name:    row.ToolResult.ToolName,
				Text:    row.ToolResult.Content.Text(),
				IsError: row.ToolResult.IsError,
			}},
		}
	}
	switch row.Role {
	case core.ChatUser:
		text := strings.TrimSpace(row.DisplayContent)
		if text == "" {
			text = strings.TrimSpace(row.Content)
		}
		if text == "" {
			return htmlMessage{}
		}
		return htmlMessage{
			Role:   "user",
			Blocks: []htmlBlock{{Kind: "text", Text: text}},
		}
	case core.ChatAssistant:
		msg := htmlMessage{Role: "assistant"}
		if strings.TrimSpace(row.Thinking) != "" {
			msg.Blocks = append(msg.Blocks, htmlBlock{Kind: "thinking", Text: row.Thinking})
		}
		if strings.TrimSpace(row.Content) != "" {
			msg.Blocks = append(msg.Blocks, htmlBlock{Kind: "text", Text: row.Content})
		}
		for _, tc := range row.ToolCalls {
			msg.Blocks = append(msg.Blocks, htmlBlock{Kind: "tool_call", Name: tc.Name, Text: tc.Input})
		}
		return msg
	case core.ChatAnnotation:
		text := strings.TrimSpace(row.Content)
		if text == "" {
			return htmlMessage{}
		}
		return htmlMessage{
			Role:   "annotation",
			Blocks: []htmlBlock{{Kind: "text", Text: text}},
		}
	default:
		return htmlMessage{}
	}
}
