package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ExportFormat selects the portable output format for Store.Export.
type ExportFormat string

const (
	ExportJSONL ExportFormat = "jsonl"
	ExportHTML  ExportFormat = "html"
)

// ExportOptions controls what and how Store.Export renders.
// Seq zero selects the active Head; FullTree includes all branches for both
// JSONL and HTML exports.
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
	format := ExportFormat(strings.ToLower(string(opts.Format)))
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
		return s.exportHTML(proj, attrs, opts)
	default:
		return nil, fmt.Errorf("unsupported export format %q", format)
	}
}

func exportJSONL(proj Projection, opts ExportOptions) ([]byte, error) {
	var events []Event
	if opts.FullTree {
		if opts.Seq != 0 && !proj.isTreeNode(opts.Seq) {
			return nil, fmt.Errorf("event %d is not a tree node", opts.Seq)
		}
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
	SessionID        string
	Title            string
	Provider         string
	Model            string
	CWD              string
	Head             uint64
	FocusSeq         uint64
	Branches         int
	FullTree         bool
	Usage            string
	MessageCount     int
	HasHistoryToggle bool
	HasTools         bool
	HasThinking      bool
	TreeNodes        []htmlTreeNode
	BranchViews      []htmlBranchView
}

type htmlTreeNode struct {
	Seq      uint64
	Branch   uint64
	Prefix   string
	Kind     string
	Label    string
	Preview  string
	OnActive bool
	IsHead   bool
	Selected bool
}

type htmlBranchView struct {
	Seq      uint64
	Label    string
	Active   bool
	Messages []htmlMessage
}

type htmlMessage struct {
	Seq        uint64
	Role       string // user, assistant, tool, annotation, event
	ExtraClass string // e.g. " inactive", " compact", " branch", " edit", " state"
	Title      string // optional display header override (defaults to Role)
	Label      string
	Time       string
	Tag        string // compacted, superseded, omitted, edited
	Blocks     []htmlBlock
}

type htmlBlock struct {
	Kind    string // text, meta, thinking, tool_call, tool_result, details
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
:root{color-scheme:light dark;--bg:#0f172a;--card:#1e293b;--fg:#e2e8f0;--muted:#94a3b8;--border:#334155;--user:#1d4ed8;--accent:#38bdf8;--ok:#22c55e;--warn:#f59e0b;--err:#ef4444}
@media (prefers-color-scheme:light){:root{--bg:#f8fafc;--card:#ffffff;--fg:#0f172a;--muted:#64748b;--border:#e2e8f0;--user:#2563eb;--accent:#0284c7;--ok:#16a34a;--warn:#d97706;--err:#dc2626}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:14px/1.6 ui-sans-serif,system-ui,-apple-system,sans-serif}
.layout{max-width:960px;margin:0 auto;padding:24px 16px 64px}
.layout.has-tree{max-width:1360px;display:grid;grid-template-columns:320px minmax(0,1fr);gap:20px;align-items:start}
.layout.has-tree.tree-collapsed{grid-template-columns:minmax(0,1fr)}
.layout.has-tree.tree-collapsed .sidebar{display:none}
@media (max-width:900px){.layout.has-tree{grid-template-columns:minmax(0,1fr)}.sidebar{position:static;max-height:42vh}}
.sidebar{position:sticky;top:16px;max-height:calc(100vh - 32px);overflow:auto;background:var(--card);border:1px solid var(--border);border-radius:8px;padding:12px}
.sidebar-head{display:flex;justify-content:space-between;align-items:center;gap:8px;margin-bottom:8px;font-size:12px;font-weight:600}
.tree-search{width:100%;margin-bottom:8px;padding:5px 8px;border:1px solid var(--border);border-radius:6px;background:var(--bg);color:var(--fg);font:12px/1.4 ui-sans-serif,system-ui,sans-serif}
.tree-list{list-style:none;margin:0;padding:0;font:12px/1.55 ui-monospace,SFMono-Regular,Menlo,monospace}
.tree-btn{display:flex;gap:6px;width:100%;text-align:left;background:none;border:0;color:var(--muted);padding:3px 6px;border-radius:4px;cursor:pointer;font:inherit}
.tree-btn:hover{background:rgba(148,163,184,.12);color:var(--fg)}
.tree-btn.active{color:var(--fg)}
.tree-btn.head{color:var(--accent);font-weight:600}
.tree-btn.selected{background:rgba(56,189,248,.16);color:var(--fg)}
.tree-pre{white-space:pre;color:var(--muted)}
.tree-kind{min-width:54px}
.tree-preview{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;flex:1}
main{min-width:0}
header{border-bottom:1px solid var(--border);padding-bottom:12px;margin-bottom:20px}
header h1{margin:0 0 6px;font-size:18px}
.meta{color:var(--muted);font-size:12px;display:flex;flex-wrap:wrap;gap:12px;align-items:center}
.controls{margin-top:10px;display:flex;flex-wrap:wrap;gap:12px;align-items:center;font-size:12px;color:var(--muted)}
.controls label{cursor:pointer;display:inline-flex;align-items:center;gap:6px;user-select:none}
.ctrl-btn{background:var(--card);color:var(--fg);border:1px solid var(--border);border-radius:6px;padding:3px 8px;font:12px/1.4 ui-sans-serif,system-ui,sans-serif;cursor:pointer}
.ctrl-btn:hover{border-color:var(--accent)}
.msg{background:var(--card);border:1px solid var(--border);border-radius:8px;padding:12px 14px;margin-bottom:12px}
.msg.user{border-left:3px solid var(--user)}
.msg.annotation{border-style:dashed;color:var(--muted)}
.msg.event{border-left:3px solid var(--muted);padding:10px 14px}
.msg.event.compact{border-left-color:var(--warn)}
.msg.event.branch{border-left-color:var(--ok)}
.msg.event.edit{border-left-color:var(--accent)}
.msg.event.state{border-style:dashed;padding:8px 12px}
.msg.inactive{opacity:.62;border-style:dashed}
main.active-only .msg.inactive{display:none}
.msg.flash{outline:2px solid var(--accent)}
.role{font-size:11px;font-weight:600;text-transform:uppercase;letter-spacing:.04em;color:var(--muted);margin-bottom:6px;display:flex;flex-wrap:wrap;gap:8px;align-items:center}
.seq,.ts{font-weight:400;text-transform:none;letter-spacing:0}
.badge{font-size:10px;font-weight:600;text-transform:none;letter-spacing:0;padding:1px 6px;border-radius:999px;border:1px solid var(--border);color:var(--accent)}
.badge.tag{color:var(--warn);border-color:var(--warn)}
.note{margin:2px 0 0;font-size:12px;color:var(--muted)}
pre{margin:6px 0 0;white-space:pre-wrap;word-break:break-word;font:13px/1.5 ui-monospace,SFMono-Regular,Menlo,monospace}
details{margin-top:8px;border:1px solid var(--border);border-radius:6px;padding:6px 10px}
summary{cursor:pointer;font-size:12px;color:var(--muted)}
.err{color:var(--err)}
</style>
</head>
<body>
<div class="layout{{if .TreeNodes}} has-tree{{end}}" id="layout">
{{if .TreeNodes}}
<aside class="sidebar" aria-label="Session Tree">
<div class="sidebar-head"><span>Session Tree ({{.Branches}} branch{{if ne .Branches 1}}es{{end}})</span></div>
<input type="search" class="tree-search" id="tree-search" placeholder="Filter nodes, #seq, or label…">
<ul class="tree-list">
{{range .TreeNodes}}
<li><button type="button" class="tree-btn{{if .IsHead}} head{{else if .OnActive}} active{{end}}{{if .Selected}} selected{{end}}" data-branch="{{.Branch}}" data-seq="{{.Seq}}">{{if .Prefix}}<span class="tree-pre">{{.Prefix}}</span>{{end}}<span>{{if .IsHead}}◆{{else if .OnActive}}●{{else}}○{{end}}</span><span>#{{.Seq}}</span><span class="tree-kind">{{.Kind}}</span>{{if .Label}}<span class="badge">{{.Label}}</span>{{end}}<span class="tree-preview">{{.Preview}}</span>{{if .IsHead}}<span class="badge">HEAD</span>{{end}}</button></li>
{{end}}
</ul>
</aside>
{{end}}
<main{{if .FocusSeq}} data-focus-seq="{{.FocusSeq}}"{{end}}>
<header>
<h1>{{.Title}}</h1>
<div class="meta">
<span>Session: {{.SessionID}}</span>
{{if .Provider}}<span>Provider: {{.Provider}}</span>{{end}}
{{if .Model}}<span>Model: {{.Model}}</span>{{end}}
{{if .CWD}}<span>CWD: {{.CWD}}</span>{{end}}
{{if .Head}}<span>Head: #{{.Head}}</span>{{end}}
{{if gt .Branches 1}}<span>Branches: {{.Branches}}</span>{{end}}
{{if .Usage}}<span>Tokens: {{.Usage}}</span>{{end}}
<span>Messages: {{.MessageCount}}</span>
</div>
{{if or .TreeNodes .HasHistoryToggle .HasTools .HasThinking}}
<div class="controls">
{{if .TreeNodes}}<button type="button" class="ctrl-btn" id="toggle-tree">Hide tree</button>{{end}}
{{if .HasHistoryToggle}}<label><input type="checkbox" id="active-only"> Active model context only (hide compacted &amp; omitted)</label>{{end}}
{{if .HasTools}}<label><input type="checkbox" id="expand-tools"> Expand tools</label>{{end}}
{{if .HasThinking}}<label><input type="checkbox" id="expand-thinking"> Expand thinking</label>{{end}}
</div>
{{end}}
</header>
{{range .BranchViews}}
<div class="branch-view" data-branch="{{.Seq}}"{{if not .Active}} hidden{{end}}>
{{range .Messages}}
<section class="msg {{.Role}}{{.ExtraClass}}">
<div class="role" data-seq="{{.Seq}}"><span>{{if .Title}}{{.Title}}{{else}}{{.Role}}{{end}}</span>{{if .Seq}}<span class="seq">#{{.Seq}}</span>{{end}}{{if .Label}}<span class="badge">{{.Label}}</span>{{end}}{{if .Tag}}<span class="badge tag">{{.Tag}}</span>{{end}}{{if .Time}}<span class="ts">{{.Time}}</span>{{end}}</div>
{{range .Blocks}}
{{if eq .Kind "meta"}}<p class="note">{{.Text}}</p>{{end}}
{{if eq .Kind "text"}}<pre>{{.Text}}</pre>{{end}}
{{if eq .Kind "thinking"}}<details class="blk-thinking"><summary>Thinking</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "tool_call"}}<details class="blk-tool"><summary>Tool call: {{.Name}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "tool_result"}}<details class="blk-tool"><summary{{if .IsError}} class="err"{{end}}>Tool result{{if .Name}}: {{.Name}}{{end}}{{if .IsError}} (error){{end}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "details"}}<details><summary>{{.Name}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{end}}
</section>
{{end}}
</div>
{{end}}
</main>
</div>
{{if or .TreeNodes .HasHistoryToggle .HasTools .HasThinking}}
<script>
(()=>{
const layout=document.getElementById('layout');
const main=document.querySelector('main');
const activeOnly=document.getElementById('active-only');
if(activeOnly){activeOnly.addEventListener('change',()=>main.classList.toggle('active-only',activeOnly.checked));}
const bindExpand=(id,sel)=>{const cb=document.getElementById(id);if(cb){cb.addEventListener('change',()=>document.querySelectorAll(sel).forEach(d=>{d.open=cb.checked;}));}};
bindExpand('expand-tools','details.blk-tool');
bindExpand('expand-thinking','details.blk-thinking');
const treeBtn=document.getElementById('toggle-tree');
if(treeBtn){treeBtn.addEventListener('click',()=>{const c=layout.classList.toggle('tree-collapsed');treeBtn.textContent=c?'Show tree':'Hide tree';});}
const search=document.getElementById('tree-search');
const btns=document.querySelectorAll('.tree-btn');
const views=document.querySelectorAll('.branch-view');
if(search){search.addEventListener('input',()=>{const q=search.value.trim().toLowerCase();btns.forEach(b=>{b.parentElement.hidden=q!==''&&!b.textContent.toLowerCase().includes(q);});});}
const focusNode=(view,seq)=>{
if(seq==='1'){window.scrollTo({top:0,behavior:'smooth'});return;}
const el=view&&view.querySelector('[data-seq="'+seq+'"]');
if(!el)return;
const sec=el.closest('.msg');
if(!sec)return;
if(sec.classList.contains('inactive')&&activeOnly&&activeOnly.checked){activeOnly.checked=false;main.classList.remove('active-only');}
sec.scrollIntoView({behavior:'smooth',block:'center'});
sec.classList.add('flash');
setTimeout(()=>sec.classList.remove('flash'),900);
};
btns.forEach(b=>b.addEventListener('click',()=>{
const br=b.dataset.branch,seq=b.dataset.seq;
let cur=Array.from(views).find(v=>!v.hidden);
if(!cur||!cur.querySelector('[data-seq="'+seq+'"]')){
views.forEach(v=>{v.hidden=v.dataset.branch!==br;});
cur=document.querySelector('.branch-view[data-branch="'+br+'"]');
}
btns.forEach(x=>x.classList.toggle('selected',x===b));
focusNode(cur,seq);
}));
const initSeq=main&&main.dataset.focusSeq;
if(initSeq){const cur=Array.from(views).find(v=>!v.hidden);if(cur)focusNode(cur,initSeq);}
})();
</script>
{{end}}
</body>
</html>
`))

type htmlBranchFlags struct {
	hasHistoryToggle bool
	hasTools         bool
	hasThinking      bool
}

func (f *htmlBranchFlags) merge(other htmlBranchFlags) {
	f.hasHistoryToggle = f.hasHistoryToggle || other.hasHistoryToggle
	f.hasTools = f.hasTools || other.hasTools
	f.hasThinking = f.hasThinking || other.hasThinking
}

func (s *Store) exportHTML(proj Projection, attrs Attrs, opts ExportOptions) ([]byte, error) {
	activeSeq := opts.Seq
	if activeSeq == 0 {
		activeSeq = proj.Head()
	}
	target := proj
	if activeSeq != proj.Head() {
		var err error
		target, err = proj.SnapshotAt(activeSeq)
		if err != nil {
			return nil, err
		}
	}

	headerProj := target
	if opts.FullTree {
		headerProj = proj
	}
	cfg := headerProj.Config()
	doc := htmlDoc{
		SessionID: proj.SessionID(),
		Title:     proj.SessionID(),
		CWD:       headerProj.ExecutionCWD(),
		Head:      headerProj.Head(),
		Branches:  proj.BranchCount(),
		FullTree:  opts.FullTree,
	}
	if cfg.Provider != nil {
		doc.Provider = *cfg.Provider
	}
	if cfg.Model != nil {
		doc.Model = *cfg.Model
	}
	if title := strings.TrimSpace(attrs.Title); title != "" {
		doc.Title = title
	} else if st := headerProj.State(); st.Title != nil && strings.TrimSpace(*st.Title) != "" {
		doc.Title = strings.TrimSpace(*st.Title)
	}
	if u := headerProj.TotalUsage(); u.Input > 0 || u.Output > 0 || u.CacheRead > 0 {
		doc.Usage = fmt.Sprintf("%d in / %d out", u.Input, u.Output)
		if u.CacheRead > 0 {
			hit := int(float64(u.CacheRead) / float64(u.Input+u.CacheRead) * 100)
			doc.Usage += fmt.Sprintf(" (%d%% cache hit)", hit)
		}
	}

	blobCache := map[string]string{}
	var flags htmlBranchFlags
	if !opts.FullTree {
		msgs, bf := s.buildHTMLBranchMessages(target, attrs.Labels, blobCache)
		flags.merge(bf)
		doc.MessageCount = len(msgs)
		doc.BranchViews = []htmlBranchView{{
			Seq:      target.Head(),
			Active:   true,
			Messages: msgs,
		}}
	} else {
		tree := proj.Tree(attrs.Labels)
		leaves := tree.Leaves()
		activeBranch := activeSeq
		if !slices.Contains(leaves, activeSeq) {
			if found := findBranchContaining(tree, leaves, proj.Head(), activeSeq); found != 0 {
				activeBranch = found
			} else {
				leaves = append(leaves, activeSeq)
			}
		}
		if len(leaves) == 0 && activeBranch != 0 {
			leaves = []uint64{activeBranch}
		}
		doc.TreeNodes = buildHTMLTreeNodes(tree, leaves, activeBranch, opts.Seq)
		if opts.Seq != 0 {
			doc.FocusSeq = opts.Seq
			for _, tn := range doc.TreeNodes {
				if tn.Selected {
					doc.FocusSeq = tn.Seq
					break
				}
			}
		}
		for _, leafSeq := range leaves {
			snap := proj
			if leafSeq != proj.Head() {
				var snapErr error
				snap, snapErr = proj.SnapshotAt(leafSeq)
				if snapErr != nil {
					continue
				}
			}
			msgs, bf := s.buildHTMLBranchMessages(snap, attrs.Labels, blobCache)
			flags.merge(bf)
			isActive := leafSeq == activeBranch
			if isActive {
				doc.MessageCount = len(msgs)
			}
			doc.BranchViews = append(doc.BranchViews, htmlBranchView{
				Seq:      leafSeq,
				Label:    attrs.Labels[leafSeq],
				Active:   isActive,
				Messages: msgs,
			})
		}
	}
	doc.HasHistoryToggle = flags.hasHistoryToggle
	doc.HasTools = flags.hasTools
	doc.HasThinking = flags.hasThinking

	var buf bytes.Buffer
	if err := htmlTemplate.Execute(&buf, doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func findBranchContaining(tree Tree, leaves []uint64, preferHead, seq uint64) uint64 {
	contains := func(leaf uint64) bool {
		for _, e := range tree.Path(leaf) {
			if e.Seq == seq {
				return true
			}
		}
		return false
	}
	if preferHead != 0 && slices.Contains(leaves, preferHead) && contains(preferHead) {
		return preferHead
	}
	for _, leaf := range leaves {
		if contains(leaf) {
			return leaf
		}
	}
	return 0
}

func (s *Store) buildHTMLBranchMessages(proj Projection, labels map[uint64]string, blobCache map[string]string) ([]htmlMessage, htmlBranchFlags) {
	events := proj.BranchEvents()
	consumed := map[string]bool{}
	for _, e := range events {
		if p, ok := e.Payload.(*MessageAppendPayload); ok && !p.Accepted {
			for _, m := range p.Messages {
				consumed[m.ID] = true
			}
		}
	}
	activeIDs := make(map[string]bool, len(proj.data.ActiveIDs))
	for _, id := range proj.data.ActiveIDs {
		activeIDs[id] = true
	}

	var out []htmlMessage
	var flags htmlBranchFlags
	for _, e := range events {
		lbl := labels[e.Seq]
		ts := formatExportTime(e.Time)

		switch p := e.Payload.(type) {
		case *MessageAppendPayload:
			for _, m := range p.Messages {
				if p.Accepted && consumed[m.ID] {
					continue
				}
				if m.Role == ai.RoleUser && len(m.ToolResults()) == 0 && core.IsOutputLimitResumePrompt(m.Text()) {
					continue
				}
				edit, hasEdit := proj.data.ContextEdits[m.ID]
				omitted := hasEdit && edit.Content.Value == nil
				edited := hasEdit && edit.Content.Value != nil
				compacted := !omitted && !activeIDs[m.ID]

				rows := chatRows([]core.Message{m}, true)
				for _, row := range rows {
					s.hydrateToolResult(proj.SessionID(), row.ToolResult, blobCache)
					hm := toHTMLMessage(row)
					if len(hm.Blocks) == 0 {
						continue
					}
					for _, blk := range hm.Blocks {
						switch blk.Kind {
						case "tool_call", "tool_result":
							flags.hasTools = true
						case "thinking":
							flags.hasThinking = true
						}
					}
					hm.Seq = e.Seq
					hm.Label = lbl
					hm.Time = ts
					switch {
					case omitted:
						hm.Tag = "omitted"
						hm.ExtraClass = " inactive"
						flags.hasHistoryToggle = true
					case compacted:
						hm.Tag = "compacted"
						hm.ExtraClass = " inactive"
						flags.hasHistoryToggle = true
					case edited:
						hm.Tag = "edited"
					}
					out = append(out, hm)
				}
			}

		case *ContextCompactPayload:
			var meta []string
			meta = append(meta, fmt.Sprintf("Compacted through #%d", p.Through))
			if p.TokensBefore > 0 {
				meta = append(meta, fmt.Sprintf("%d tokens before", p.TokensBefore))
			}
			meta = append(meta, compactDetailsMeta(p.Details)...)
			blocks := []htmlBlock{{Kind: "meta", Text: strings.Join(meta, " · ")}}
			if summary := strings.TrimSpace(p.Summary.Text()); summary != "" {
				blocks = append(blocks, htmlBlock{Kind: "details", Name: "Compaction summary", Text: summary})
			}
			extra, tag := " compact", ""
			if !activeIDs[p.Summary.ID] {
				extra += " inactive"
				tag = "superseded"
				flags.hasHistoryToggle = true
			}
			out = append(out, htmlMessage{
				Seq:        e.Seq,
				Role:       "event",
				ExtraClass: extra,
				Title:      "compaction",
				Label:      lbl,
				Tag:        tag,
				Time:       ts,
				Blocks:     blocks,
			})

		case *BranchSummarizePayload:
			from := fmt.Sprintf("Summarized from #%d", p.From)
			if fromLbl := labels[p.From]; fromLbl != "" {
				from += " [" + fromLbl + "]"
			}
			meta := append([]string{from}, compactDetailsMeta(p.Details)...)
			blocks := []htmlBlock{{Kind: "meta", Text: strings.Join(meta, " · ")}}
			if summary := strings.TrimSpace(p.Summary.Text()); summary != "" {
				blocks = append(blocks, htmlBlock{Kind: "details", Name: "Branch summary", Text: summary})
			}
			extra, tag := " branch", ""
			if !activeIDs[p.Summary.ID] {
				extra += " inactive"
				tag = "compacted"
				flags.hasHistoryToggle = true
			}
			out = append(out, htmlMessage{
				Seq:        e.Seq,
				Role:       "event",
				ExtraClass: extra,
				Title:      "branch summary",
				Label:      lbl,
				Tag:        tag,
				Time:       ts,
				Blocks:     blocks,
			})

		case *ContextEditPayload:
			action := fmt.Sprintf("Message #%d replaced in model context", p.Target)
			if p.Content.Value == nil {
				action = fmt.Sprintf("Message #%d omitted from model context", p.Target)
			}
			if p.Reason != "" {
				action += " · reason: " + p.Reason
			}
			blocks := []htmlBlock{{Kind: "meta", Text: action}}
			if p.Content.Value != nil {
				if txt := strings.TrimSpace(p.Content.Value.Text()); txt != "" {
					blocks = append(blocks, htmlBlock{Kind: "details", Name: "Model-visible replacement", Text: txt})
				}
			}
			out = append(out, htmlMessage{
				Seq:        e.Seq,
				Role:       "event",
				ExtraClass: " edit",
				Title:      "context edit",
				Label:      lbl,
				Time:       ts,
				Blocks:     blocks,
			})

		case *SessionUpdatePayload:
			if summary := describeExportSessionUpdate(p); summary != "" {
				out = append(out, htmlMessage{
					Seq:        e.Seq,
					Role:       "event",
					ExtraClass: " state",
					Title:      "session update",
					Label:      lbl,
					Time:       ts,
					Blocks:     []htmlBlock{{Kind: "meta", Text: summary}},
				})
			}

		case *AnnotationAddPayload:
			text := formatExportAnnotation(p.Text)
			if text == "" {
				continue
			}
			out = append(out, htmlMessage{
				Seq:    e.Seq,
				Role:   "annotation",
				Label:  lbl,
				Time:   ts,
				Blocks: []htmlBlock{{Kind: "text", Text: text}},
			})
		}
	}
	return out, flags
}

func compactDetailsMeta(d *CompactDetails) []string {
	if d == nil {
		return nil
	}
	var out []string
	if len(d.ReadFiles) > 0 {
		out = append(out, "read: "+strings.Join(d.ReadFiles, ", "))
	}
	if len(d.ModifiedFiles) > 0 {
		out = append(out, "modified: "+strings.Join(d.ModifiedFiles, ", "))
	}
	return out
}

func describeExportSessionUpdate(p *SessionUpdatePayload) string {
	var parts []string
	if p.Config != nil {
		if p.Config.Provider.Present && p.Config.Provider.Value != nil && *p.Config.Provider.Value != "" {
			parts = append(parts, "provider → "+*p.Config.Provider.Value)
		}
		if p.Config.Model.Present && p.Config.Model.Value != nil && *p.Config.Model.Value != "" {
			parts = append(parts, "model → "+*p.Config.Model.Value)
		}
		if p.Config.Mode.Present && p.Config.Mode.Value != nil && *p.Config.Mode.Value != "" {
			parts = append(parts, "mode → "+*p.Config.Mode.Value)
		}
	}
	if p.State != nil {
		if p.State.ExecutionCWD.Present && p.State.ExecutionCWD.Value != nil && *p.State.ExecutionCWD.Value != "" {
			parts = append(parts, "cwd → "+*p.State.ExecutionCWD.Value)
		}
	}
	return strings.Join(parts, " · ")
}

func formatExportAnnotation(raw string) string {
	text := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(text, "/memory-recalled "):
		var payload struct {
			Titles []string `json:"titles"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(text, "/memory-recalled ")), &payload) == nil && len(payload.Titles) > 0 {
			return "Memory recalled: " + strings.Join(payload.Titles, ", ")
		}
		return "Memory recalled"
	case strings.HasPrefix(text, "/btw "):
		rest := strings.TrimPrefix(text, "/btw ")
		q, a, ok := strings.Cut(rest, "\n\n")
		if ok {
			return "Side note · " + strings.TrimSpace(q) + "\n\n" + strings.TrimSpace(a)
		}
		return "Side note · " + strings.TrimSpace(rest)
	case strings.HasPrefix(text, "/recap "):
		rest := strings.TrimPrefix(text, "/recap ")
		facts, body, ok := strings.Cut(rest, "\n\n")
		if ok {
			if strings.TrimSpace(facts) != "" {
				return "Recap · " + strings.TrimSpace(facts) + "\n\n" + strings.TrimSpace(body)
			}
			return "Recap\n\n" + strings.TrimSpace(body)
		}
		return "Recap · " + strings.TrimSpace(rest)
	default:
		return text
	}
}

func formatExportTime(ts int64) string {
	if ts <= 0 {
		return ""
	}
	t := time.UnixMilli(ts)
	if ts < 1e12 {
		t = time.Unix(ts, 0)
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func isTreeBookkeeping(n *Node) bool {
	switch n.Event.Payload.(type) {
	case *SessionCreatePayload, *MessageAppendPayload,
		*ContextCompactPayload, *BranchSummarizePayload, *ContextEditPayload:
		return false
	default:
		return true
	}
}

func buildHTMLTreeNodes(tree Tree, leaves []uint64, activeBranch, focusSeq uint64) []htmlTreeNode {
	root := tree.Root()
	if root == nil {
		return nil
	}
	head := tree.Head()
	onActive := map[uint64]bool{}
	for _, e := range tree.Path(head) {
		onActive[e.Seq] = true
	}

	// Track consumed queued inputs so accepted duplicates do not appear twice.
	consumed := map[string]bool{}
	for _, e := range tree.projection.data.Events {
		if p, ok := e.Payload.(*MessageAppendPayload); ok && !p.Accepted {
			for _, m := range p.Messages {
				consumed[m.ID] = true
			}
		}
	}

	// Map every node to a leaf branch containing it (prefer activeBranch).
	nodeBranch := map[uint64]uint64{}
	for _, leaf := range leaves {
		for _, e := range tree.Path(leaf) {
			if _, exists := nodeBranch[e.Seq]; !exists || leaf == activeBranch {
				nodeBranch[e.Seq] = leaf
			}
		}
	}

	type viewNode struct {
		node     *Node
		children []*viewNode
		isHead   bool
		label    string
		selected bool
	}
	type compactRes struct {
		nodes         []*viewNode
		rolledHead    bool
		rolledLabel   string
		rolledFocused bool
	}

	show := func(n *Node, kids int) bool {
		if n.Seq == 1 {
			return true
		}
		if isTreeBookkeeping(n) {
			return false
		}
		if n.Seq == head || n.Label != "" || kids > 1 {
			return true
		}
		switch p := n.Event.Payload.(type) {
		case *MessageAppendPayload:
			if len(p.Messages) == 0 {
				return false
			}
			m := p.Messages[0]
			if p.Accepted && consumed[m.ID] {
				return false
			}
			if m.Role == ai.RoleUser && (len(m.ToolResults()) > 0 || core.IsOutputLimitResumePrompt(m.Text())) {
				return false
			}
			if m.Role == ai.RoleAssistant && strings.TrimSpace(m.Text()) == "" && len(m.ToolCalls()) > 0 {
				return false
			}
			return true
		case *ContextCompactPayload, *BranchSummarizePayload, *ContextEditPayload:
			return true
		default:
			return false
		}
	}

	var compact func(n *Node) compactRes
	compact = func(n *Node) compactRes {
		var kids []*viewNode
		var rolledHead bool
		var rolledLabel string
		var rolledFocused bool
		for _, c := range n.Children {
			res := compact(c)
			kids = append(kids, res.nodes...)
			if res.rolledHead {
				rolledHead = true
				if res.rolledLabel != "" {
					rolledLabel = res.rolledLabel
				}
			} else if res.rolledLabel != "" && rolledLabel == "" {
				rolledLabel = res.rolledLabel
			}
			if res.rolledFocused {
				rolledFocused = true
			}
		}
		lbl := n.Label
		if lbl == "" {
			lbl = rolledLabel
		}
		if show(n, len(kids)) {
			return compactRes{
				nodes: []*viewNode{{
					node:     n,
					children: kids,
					isHead:   n.Seq == head || rolledHead,
					label:    lbl,
					selected: focusSeq != 0 && (n.Seq == focusSeq || rolledFocused),
				}},
			}
		}
		return compactRes{
			nodes:         kids,
			rolledHead:    n.Seq == head || rolledHead,
			rolledLabel:   lbl,
			rolledFocused: focusSeq != 0 && (n.Seq == focusSeq || rolledFocused),
		}
	}

	roots := compact(root).nodes
	var items []htmlTreeNode
	var walk func(vn *viewNode, prefix string, isLast, isRoot, forked bool)
	walk = func(vn *viewNode, prefix string, isLast, isRoot, forked bool) {
		nodePrefix, childPrefix := prefix, prefix
		if !isRoot && forked {
			if isLast {
				nodePrefix = prefix + "└─ "
				childPrefix = prefix + "   "
			} else {
				nodePrefix = prefix + "├─ "
				childPrefix = prefix + "│  "
			}
		}
		kind, preview := describeExportTreeNode(vn.node.Event)
		br := nodeBranch[vn.node.Seq]
		if br == 0 {
			br = activeBranch
		}
		items = append(items, htmlTreeNode{
			Seq:      vn.node.Seq,
			Branch:   br,
			Prefix:   nodePrefix,
			Kind:     kind,
			Label:    vn.label,
			Preview:  preview,
			OnActive: onActive[vn.node.Seq],
			IsHead:   vn.isHead,
			Selected: vn.selected,
		})
		isFork := len(vn.children) > 1
		for i, c := range vn.children {
			walk(c, childPrefix, i == len(vn.children)-1, false, isFork)
		}
	}
	for i, r := range roots {
		walk(r, "", i == len(roots)-1, true, len(roots) > 1)
	}
	return items
}

func describeExportTreeNode(e Event) (kind, preview string) {
	clean := func(s string) string {
		s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
		if r := []rune(s); len(r) > 100 {
			return string(r[:100]) + "…"
		}
		return s
	}
	switch p := e.Payload.(type) {
	case *SessionCreatePayload:
		return "root", p.AgentID
	case *MessageAppendPayload:
		if len(p.Messages) == 0 {
			return "msg", ""
		}
		m := p.Messages[0]
		switch m.Role {
		case ai.RoleUser:
			if trs := m.ToolResults(); len(trs) > 0 {
				return "tool", fmt.Sprintf("[%d tool result(s)]", len(trs))
			}
			return "user", clean(harnessInjectedRe.ReplaceAllString(m.Text(), ""))
		case ai.RoleAssistant:
			txt := clean(m.Text())
			if txt == "" && len(m.ToolCalls()) > 0 {
				txt = fmt.Sprintf("[%d tool call(s)]", len(m.ToolCalls()))
			}
			return "ai", txt
		default:
			return string(m.Role), clean(m.Text())
		}
	case *ContextCompactPayload:
		return "compact", fmt.Sprintf("through #%d", p.Through)
	case *BranchSummarizePayload:
		return "branch", fmt.Sprintf("from #%d", p.From)
	case *ContextEditPayload:
		action := "replaced"
		if p.Content.Value == nil {
			action = "omitted"
		}
		if p.Reason != "" {
			return "edit", fmt.Sprintf("#%d %s (%s)", p.Target, action, p.Reason)
		}
		return "edit", fmt.Sprintf("#%d %s", p.Target, action)
	default:
		return string(e.Type), ""
	}
}

func prettyExportJSON(raw string) string {
	var buf bytes.Buffer
	if json.Indent(&buf, []byte(raw), "", "  ") == nil {
		return buf.String()
	}
	return raw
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
			msg.Blocks = append(msg.Blocks, htmlBlock{Kind: "tool_call", Name: tc.Name, Text: prettyExportJSON(tc.Input)})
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
