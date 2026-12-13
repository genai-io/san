package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"path/filepath"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/session"
)

type sessionExportDocument struct {
	SessionID string
	Title     string
	Provider  string
	Model     string
	CWD       string
	Messages  []sessionExportMessage
}

type sessionExportMessage struct {
	Role   string // user, assistant, tool, notice
	Blocks []sessionExportBlock
}

type sessionExportBlock struct {
	Kind    string // text, thinking, tool_call, tool_result
	Name    string
	Text    string
	IsError bool
}

var sessionExportTemplate = template.Must(template.New("session-export").Parse(`<!doctype html>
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
.msg.notice{border-style:dashed;color:var(--muted)}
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

// ExportOptions configures CLI session export.
type ExportOptions struct {
	Format   session.ExportFormat // html (default) or jsonl
	FullTree bool                 // include all branches when Format is jsonl
	OutPath  string
}

// ExportSession writes a session from cwd's project store as a standalone HTML
// file and returns the output path. Empty sessionID exports the latest session;
// empty outPath writes san-session-<id>.html in cwd.
func ExportSession(ctx context.Context, cwd, sessionID, outPath string) (written string, err error) {
	return Export(ctx, cwd, sessionID, ExportOptions{Format: session.ExportHTML, OutPath: outPath})
}

// Export writes a session from cwd's project store as HTML or JSONL (active
// branch by default, or all branches when opts.FullTree is set).
func Export(ctx context.Context, cwd, sessionID string, opts ExportOptions) (written string, err error) {
	store, err := session.OpenStore(ctx, cwd)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	if sessionID == "" {
		page, err := store.List(ctx, session.ListQuery{Limit: 1, WithMessages: true})
		if err != nil {
			return "", err
		}
		if len(page.Items) == 0 {
			return "", fmt.Errorf("no sessions found for %s", cwd)
		}
		sessionID = page.Items[0].SessionID
	}
	format := opts.Format
	if format == "" {
		format = session.ExportHTML
	}
	outPath := opts.OutPath
	if outPath == "" {
		ext := "html"
		if format == session.ExportJSONL {
			ext = "jsonl"
		}
		outPath = filepath.Join(cwd, fmt.Sprintf("san-session-%s.%s", sessionID, ext))
	}
	switch format {
	case session.ExportHTML:
		var buf bytes.Buffer
		if err := ExportHTML(ctx, store, sessionID, &buf); err != nil {
			return "", err
		}
		if err := atomicfile.WriteFile(outPath, buf.Bytes(), 0o600); err != nil {
			return "", err
		}
	case session.ExportJSONL:
		data, err := store.Export(ctx, sessionID, session.ExportOptions{Format: session.ExportJSONL, FullTree: opts.FullTree})
		if err != nil {
			return "", err
		}
		if err := atomicfile.WriteFile(outPath, data, 0o600); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported export format %q (use html or jsonl)", format)
	}
	return outPath, nil
}

// ExportHTML renders sessionID from store as a standalone HTML document.
func ExportHTML(ctx context.Context, store *session.Store, sessionID string, w io.Writer) error {
	projection, err := store.Read(ctx, sessionID)
	if err != nil {
		return err
	}
	cfg := projection.Config()
	doc := sessionExportDocument{
		SessionID: projection.SessionID(),
		Title:     projection.SessionID(),
		CWD:       projection.ExecutionCWD(),
	}
	if cfg.Provider != nil {
		doc.Provider = *cfg.Provider
	}
	if cfg.Model != nil {
		doc.Model = *cfg.Model
	}
	if state := projection.State(); state.Title != nil && strings.TrimSpace(*state.Title) != "" {
		doc.Title = strings.TrimSpace(*state.Title)
	}
	for _, row := range store.ChatRows(projection) {
		if msg := chatRowToExportMessage(row); len(msg.Blocks) > 0 {
			doc.Messages = append(doc.Messages, msg)
		}
	}
	return sessionExportTemplate.Execute(w, doc)
}

func chatRowToExportMessage(row core.ChatMessage) sessionExportMessage {
	if row.ToolResult != nil {
		return sessionExportMessage{
			Role: "tool",
			Blocks: []sessionExportBlock{{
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
			return sessionExportMessage{}
		}
		return sessionExportMessage{
			Role:   "user",
			Blocks: []sessionExportBlock{{Kind: "text", Text: text}},
		}
	case core.ChatAssistant:
		msg := sessionExportMessage{Role: "assistant"}
		if strings.TrimSpace(row.Thinking) != "" {
			msg.Blocks = append(msg.Blocks, sessionExportBlock{Kind: "thinking", Text: row.Thinking})
		}
		if strings.TrimSpace(row.Content) != "" {
			msg.Blocks = append(msg.Blocks, sessionExportBlock{Kind: "text", Text: row.Content})
		}
		for _, tc := range row.ToolCalls {
			msg.Blocks = append(msg.Blocks, sessionExportBlock{Kind: "tool_call", Name: tc.Name, Text: tc.Input})
		}
		return msg
	case core.ChatNotice:
		text := strings.TrimSpace(row.Content)
		if text == "" {
			return sessionExportMessage{}
		}
		return sessionExportMessage{
			Role:   "notice",
			Blocks: []sessionExportBlock{{Kind: "text", Text: text}},
		}
	default:
		return sessionExportMessage{}
	}
}
