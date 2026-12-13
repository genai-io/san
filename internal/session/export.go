package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"
	"time"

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
			target, err = proj.ProjectAt(opts.Seq)
			if err != nil {
				return nil, err
			}
		}
		rows := s.ChatRows(target)
		return exportHTML(target, attrs, rows)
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

type exportHTMLData struct {
	Title     string
	SessionID string
	Model     string
	Head      uint64
	Branches  int
	Exported  string
	Rows      []exportHTMLRow
}

type exportHTMLRow struct {
	Role     string
	Text     string
	Thinking string
	Tools    []string
}

var exportHTMLTmpl = template.Must(template.New("session-export").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{{.Title}} — San Session</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; max-width: 900px; margin: 2rem auto; padding: 0 1.25rem; color: #1c1e21; line-height: 1.55; }
  header { border-bottom: 1px solid #d0d7de; padding-bottom: 1rem; margin-bottom: 1.5rem; }
  .meta { color: #57606a; font-size: 0.9rem; }
  .row { margin: 1rem 0; padding: 0.85rem 1rem; border-radius: 8px; border: 1px solid #e1e4e8; }
  .row.user { background: #f6f8fa; }
  .row.assistant { background: #ffffff; }
  .row.notice { background: #fff8c5; border-color: #eed888; }
  .role { font-weight: 600; font-size: 0.8rem; text-transform: uppercase; color: #57606a; margin-bottom: 0.35rem; }
  pre { white-space: pre-wrap; word-break: break-word; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.9rem; margin: 0.35rem 0 0; }
  details { margin-top: 0.5rem; }
  summary { cursor: pointer; color: #57606a; font-size: 0.85rem; }
</style>
</head>
<body>
<header>
  <h1>{{.Title}}</h1>
  <div class="meta">Session {{.SessionID}} · Model {{.Model}} · Head #{{.Head}} ({{.Branches}} branch(es)) · Exported {{.Exported}}</div>
</header>
{{range .Rows}}
<div class="row {{.Role}}">
  <div class="role">{{.Role}}</div>
  {{if .Thinking}}<details><summary>Thinking</summary><pre>{{.Thinking}}</pre></details>{{end}}
  {{if .Text}}<pre>{{.Text}}</pre>{{end}}
  {{range .Tools}}<details><summary>Tool</summary><pre>{{.}}</pre></details>{{end}}
</div>
{{end}}
</body>
</html>
`))

func exportHTML(proj Projection, attrs Attrs, rows []core.ChatMessage) ([]byte, error) {
	title := attrs.Title
	if title == "" {
		if st := proj.State(); st.Title != nil && *st.Title != "" {
			title = *st.Title
		} else if prompt := proj.FirstUserPrompt(); prompt != "" {
			title = prompt
		} else {
			title = proj.SessionID()
		}
	}
	model := "unknown"
	if cfg := proj.Config(); cfg.Model != nil && *cfg.Model != "" {
		model = *cfg.Model
	}
	tree := proj.Tree()
	outRows := make([]exportHTMLRow, 0, len(rows))
	for _, r := range rows {
		role := "assistant"
		switch r.Role {
		case core.ChatUser:
			role = "user"
		case core.ChatNotice:
			role = "notice"
		}
		text := r.DisplayContent
		if text == "" {
			text = r.Content
		}
		var tools []string
		for _, tc := range r.ToolCalls {
			tools = append(tools, fmt.Sprintf("%s(%s)", tc.Name, strings.TrimSpace(tc.Input)))
		}
		if r.ToolResult != nil {
			tools = append(tools, fmt.Sprintf("result[%s]: %s", r.ToolResult.ToolCallID, r.ToolResult.Content.Text()))
		}
		outRows = append(outRows, exportHTMLRow{
			Role:     role,
			Text:     text,
			Thinking: r.Thinking,
			Tools:    tools,
		})
	}
	var buf bytes.Buffer
	err := exportHTMLTmpl.Execute(&buf, exportHTMLData{
		Title:     title,
		SessionID: proj.SessionID(),
		Model:     model,
		Head:      proj.Head(),
		Branches:  tree.BranchCount(),
		Exported:  time.Now().UTC().Format(time.RFC3339),
		Rows:      outRows,
	})
	return buf.Bytes(), err
}
