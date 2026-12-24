package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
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
	CacheSummary     string
	MessageCount     int
	HasHistoryToggle bool
	HasTools         bool
	HasThinking      bool
	HasReminders     bool
	HasImages        bool
	TreeNodes        []htmlTreeNode
	BranchViews      []htmlBranchView
}

type htmlTreeNode struct {
	Seq       uint64
	Branch    uint64
	Prefix    string
	Kind      string
	Label     string
	Preview   string
	OnActive  bool
	IsHead    bool
	Selected  bool
	InDefault bool
	IsTool    bool
	IsFork    bool
}

type htmlBranchView struct {
	Seq      uint64
	Label    string
	Active   bool
	Messages []htmlMessage
}

type htmlUsage struct {
	Model      string
	Context    string
	Duration   string
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	Reasoning  int
	CacheHit   string
	CacheMiss  bool
	StopReason string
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
	Usage      *htmlUsage
}

type htmlImage struct {
	Src     template.URL
	Alt     string
	Caption string
}

type htmlBlock struct {
	Kind         string // text, md, meta, thinking, reminder, tool, tool_result, details, images
	CallID       string
	Name         string
	Detail       string
	Text         string
	HTML         template.HTML
	Images       []htmlImage
	ResultText   string
	ResultImages []htmlImage
	HasResult    bool
	ResultSeq    uint64
	ResultLabel  string
	ResultTag    string
	Duration     string
	IsError      bool
}

var htmlTemplate = template.Must(template.New("session-export").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}} — San Session</title>
<style>
:root{color-scheme:light dark;--bg:#0f172a;--card:#1e293b;--fg:#e2e8f0;--muted:#94a3b8;--border:#334155;--user:#2563eb;--accent:#38bdf8;--ok:#22c55e;--warn:#f59e0b;--err:#ef4444}
@media (prefers-color-scheme:light){:root{--bg:#f8fafc;--card:#ffffff;--fg:#0f172a;--muted:#64748b;--border:#e2e8f0;--user:#2563eb;--accent:#0284c7;--ok:#16a34a;--warn:#d97706;--err:#dc2626}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:13px/1.45 ui-sans-serif,system-ui,-apple-system,sans-serif}
.layout{max-width:1100px;margin:0 auto;padding:12px 14px 36px}
.layout.has-tree{max-width:none;display:grid;grid-template-columns:320px minmax(0,1fr);gap:14px;align-items:start}
.layout.has-tree.tree-collapsed{grid-template-columns:minmax(0,1fr)}
.layout.has-tree.tree-collapsed .sidebar{display:none}
@media (max-width:900px){.layout.has-tree{grid-template-columns:minmax(0,1fr)}.sidebar{position:static;max-height:42vh}}
.sidebar{position:sticky;top:12px;max-height:calc(100vh - 24px);display:flex;flex-direction:column;background:var(--card);border:1px solid var(--border);border-radius:6px;overflow:hidden}
.sidebar-top{padding:8px 10px 6px;border-bottom:1px solid var(--border)}
.tree-search{width:100%;padding:4px 7px;border:1px solid var(--border);border-radius:5px;background:var(--bg);color:var(--fg);font:12px/1.35 ui-sans-serif,system-ui,sans-serif}
.tree-filters{display:flex;flex-wrap:wrap;gap:4px;margin-top:6px}
.filter-btn{background:transparent;color:var(--muted);border:1px solid var(--border);border-radius:4px;padding:1px 6px;font:11px/1.35 ui-sans-serif,system-ui,sans-serif;cursor:pointer}
.filter-btn:hover{color:var(--fg);border-color:var(--muted)}
.filter-btn.active{color:var(--accent);border-color:var(--accent);background:rgba(56,189,248,.12);font-weight:600}
.tree-scroll{overflow:auto;padding:4px 6px;flex:1}
.tree-list{list-style:none;margin:0;padding:0;font:11.5px/1.45 ui-monospace,SFMono-Regular,Menlo,monospace}
.tree-btn{display:flex;gap:5px;width:100%;text-align:left;background:none;border:0;color:var(--muted);padding:2px 5px;border-radius:4px;cursor:pointer;font:inherit}
.tree-btn:hover{background:rgba(148,163,184,.12);color:var(--fg)}
.tree-btn.active{color:var(--fg)}
.tree-btn.head{color:var(--accent);font-weight:600}
.tree-btn.selected{background:rgba(56,189,248,.16);color:var(--fg)}
.tree-pre{white-space:pre;color:var(--muted)}
.tree-kind{min-width:44px}
.tree-btn[data-kind="user"] .tree-kind{color:var(--user);font-weight:600}
.tree-btn[data-kind="ai"] .tree-kind{color:var(--ok)}
.tree-btn[data-kind="tool"] .tree-kind{color:var(--accent)}
.tree-btn[data-kind="compact"] .tree-kind,.tree-btn[data-kind="branch"] .tree-kind{color:var(--warn)}
.tree-preview{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;flex:1}
.sidebar-foot{padding:5px 10px;border-top:1px solid var(--border);font:11px/1.35 ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--muted);display:flex;justify-content:space-between}
main{min-width:0}
header{border-bottom:1px solid var(--border);padding-bottom:8px;margin-bottom:10px}
header h1{margin:0 0 4px;font-size:16px}
.meta{color:var(--muted);font-size:11.5px;display:flex;flex-wrap:wrap;gap:10px;align-items:center}
.controls{margin-top:6px;display:flex;flex-wrap:wrap;gap:10px;align-items:center;font-size:11.5px;color:var(--muted)}
.controls label{cursor:pointer;display:inline-flex;align-items:center;gap:5px;user-select:none}
.ctrl-btn{background:var(--card);color:var(--fg);border:1px solid var(--border);border-radius:5px;padding:2px 7px;font:11.5px/1.35 ui-sans-serif,system-ui,sans-serif;cursor:pointer}
.ctrl-btn:hover{border-color:var(--accent)}
.msg{background:var(--card);border:1px solid var(--border);border-radius:6px;padding:8px 11px;margin-bottom:7px}
.msg.user{border-left:3px solid var(--user)}
.msg.annotation{border-style:dashed;color:var(--muted);padding:6px 10px}
.msg.event{border-left:3px solid var(--muted);padding:6px 10px}
.msg.event.compact{border-left-color:var(--warn)}
.msg.event.branch{border-left-color:var(--ok)}
.msg.event.edit{border-left-color:var(--accent)}
.msg.event.state{border-style:dashed;padding:5px 10px}
.msg.inactive{opacity:.62;border-style:dashed}
main.active-only .msg.inactive{display:none}
.msg.flash,.blk-tool.flash{outline:2px solid var(--accent)}
.role{font-size:10.5px;font-weight:600;text-transform:uppercase;letter-spacing:.04em;color:var(--muted);margin-bottom:3px;display:flex;flex-wrap:wrap;gap:7px;align-items:center}
.seq,.ts{font-weight:400;text-transform:none;letter-spacing:0}
.badge{font-size:10px;font-weight:600;text-transform:none;letter-spacing:0;padding:0 5px;border-radius:999px;border:1px solid var(--border);color:var(--accent)}
.badge.tag{color:var(--warn);border-color:var(--warn)}
.note{margin:1px 0 0;font-size:11.5px;color:var(--muted)}
pre{margin:3px 0 0;white-space:pre-wrap;word-break:break-word;font:12.5px/1.42 ui-monospace,SFMono-Regular,Menlo,monospace}
.md{margin:2px 0 0;font-size:13px;line-height:1.5;word-break:break-word}
.md>*:first-child{margin-top:0}
.md>*:last-child{margin-bottom:0}
.md p{margin:0 0 6px}
.md h1,.md h2,.md h3,.md h4{margin:10px 0 4px;line-height:1.3}
.md h1{font-size:15px}.md h2{font-size:14px}.md h3,.md h4{font-size:13px}
.md ul,.md ol{margin:0 0 6px;padding-left:20px}
.md li{margin:2px 0}
.md blockquote{margin:6px 0;padding:2px 10px;border-left:3px solid var(--border);color:var(--muted)}
.md code{font:12px/1.4 ui-monospace,SFMono-Regular,Menlo,monospace;background:rgba(148,163,184,.16);padding:1px 4px;border-radius:4px}
.md pre{margin:6px 0;padding:8px 10px;background:var(--bg);border:1px solid var(--border);border-radius:5px;overflow:auto;max-height:420px}
.md pre code{background:none;padding:0;border-radius:0;font-size:12px}
.md table{border-collapse:collapse;margin:6px 0;font-size:12px;max-width:100%;display:block;overflow:auto}
.md th,.md td{border:1px solid var(--border);padding:3px 8px;text-align:left}
.md th{background:rgba(148,163,184,.1)}
.md a{color:var(--accent);text-decoration:none}
.md a:hover{text-decoration:underline}
details{margin-top:5px;border:1px solid var(--border);border-radius:5px;padding:4px 8px}
details pre{max-height:420px;overflow:auto}
summary{cursor:pointer;font-size:11.5px;color:var(--muted)}
.tool-detail{color:var(--fg);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:11.5px;margin-left:4px}
.tool-meta{color:var(--muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:10.5px;margin-left:6px}
.tool-part{margin-top:5px;padding-top:4px;border-top:1px dashed var(--border)}
.tool-part-hdr{font-size:10px;font-weight:600;text-transform:uppercase;letter-spacing:.04em;color:var(--muted)}
.err{color:var(--err)}
.usage{margin-top:6px;padding-top:5px;border-top:1px solid var(--border);display:flex;flex-wrap:wrap;gap:6px;align-items:center;font:11px/1.35 ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--muted)}
.usage span+span::before{content:"·";margin-right:6px;color:var(--border)}
.kv-hit{color:var(--ok);font-weight:600}
.kv-write{color:var(--warn)}
.kv-miss{color:var(--err);font-weight:600}
.img-gallery{display:flex;flex-wrap:wrap;gap:8px;margin-top:6px}
.img-card{margin:0;border:1px solid var(--border);border-radius:6px;background:var(--bg);padding:5px;max-width:420px}
.img-card img{display:block;max-width:100%;max-height:320px;border-radius:4px;cursor:zoom-in;object-fit:contain}
.img-card figcaption{margin-top:4px;font:11px/1.3 ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--muted);word-break:break-all}
dialog.img-lightbox{padding:8px;border:1px solid var(--border);border-radius:8px;background:var(--card);color:var(--fg);max-width:94vw;max-height:94vh}
dialog.img-lightbox::backdrop{background:rgba(15,23,42,.78)}
dialog.img-lightbox img{display:block;max-width:90vw;max-height:84vh;border-radius:4px;object-fit:contain;cursor:zoom-out}
dialog.img-lightbox .lb-cap{margin-top:6px;font:11.5px/1.35 ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--muted);text-align:center}
</style>
</head>
<body>
<div class="layout{{if .TreeNodes}} has-tree{{end}}" id="layout">
{{if .TreeNodes}}
<aside class="sidebar" aria-label="Session Tree">
<div class="sidebar-top">
<input type="search" class="tree-search" id="tree-search" placeholder="Search…">
<div class="tree-filters" role="group" aria-label="Tree filters">
<button type="button" class="filter-btn active" data-filter="default">Default</button>
<button type="button" class="filter-btn" data-filter="no-tools">No-tools</button>
<button type="button" class="filter-btn" data-filter="user">User</button>
<button type="button" class="filter-btn" data-filter="labeled">Labeled</button>
<button type="button" class="filter-btn" data-filter="all">All</button>
</div>
</div>
<div class="tree-scroll">
<ul class="tree-list">
{{range .TreeNodes}}
<li{{if not .InDefault}} hidden{{end}}><button type="button" class="tree-btn{{if .IsHead}} head{{else if .OnActive}} active{{end}}{{if .Selected}} selected{{end}}" data-branch="{{.Branch}}" data-seq="{{.Seq}}" data-kind="{{.Kind}}" data-default="{{if .InDefault}}1{{else}}0{{end}}" data-tool="{{if .IsTool}}1{{else}}0{{end}}" data-labeled="{{if .Label}}1{{else}}0{{end}}" data-head="{{if .IsHead}}1{{else}}0{{end}}" data-fork="{{if .IsFork}}1{{else}}0{{end}}">{{if .Prefix}}<span class="tree-pre">{{.Prefix}}</span>{{end}}<span>{{if .IsHead}}◆{{else if .OnActive}}●{{else}}○{{end}}</span><span>#{{.Seq}}</span><span class="tree-kind">{{.Kind}}</span>{{if .Label}}<span class="badge">{{.Label}}</span>{{end}}<span class="tree-preview">{{.Preview}}</span>{{if .IsHead}}<span class="badge">HEAD</span>{{end}}</button></li>
{{end}}
</ul>
</div>
<div class="sidebar-foot">
<span>Session Tree ({{.Branches}} branch{{if ne .Branches 1}}es{{end}})</span>
<span id="tree-count"></span>
</div>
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
{{if .CacheSummary}}<span>KV Cache: {{.CacheSummary}}</span>{{end}}
<span>Messages: {{.MessageCount}}</span>
</div>
{{if or .TreeNodes .HasHistoryToggle .HasTools .HasThinking .HasReminders}}
<div class="controls">
{{if .TreeNodes}}<button type="button" class="ctrl-btn" id="toggle-tree">Hide tree</button>{{end}}
{{if .HasHistoryToggle}}<label><input type="checkbox" id="active-only"> Active model context only (hide compacted &amp; omitted)</label>{{end}}
{{if .HasTools}}<label><input type="checkbox" id="expand-tools"> Expand tools</label>{{end}}
{{if .HasThinking}}<label><input type="checkbox" id="expand-thinking"> Expand thinking</label>{{end}}
{{if .HasReminders}}<label><input type="checkbox" id="expand-reminders"> Expand reminders</label>{{end}}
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
{{if eq .Kind "md"}}<div class="md">{{.HTML}}</div>{{end}}
{{if eq .Kind "thinking"}}<details class="blk-thinking"><summary>Thinking</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "reminder"}}<details class="blk-reminder"><summary>Reminder · {{.Name}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{if eq .Kind "tool"}}<details class="blk-tool"{{if .ResultSeq}} data-seq="{{.ResultSeq}}"{{end}}><summary{{if .IsError}} class="err"{{end}}>Tool: {{.Name}}{{if .Detail}} <span class="tool-detail">{{.Detail}}</span>{{end}}{{if .IsError}} (error){{end}}{{if .Duration}} <span class="tool-meta">{{.Duration}}</span>{{end}}{{if .ResultSeq}} <span class="tool-meta">#{{.ResultSeq}}</span>{{end}}{{if .ResultLabel}} <span class="badge">{{.ResultLabel}}</span>{{end}}{{if .ResultTag}} <span class="badge tag">{{.ResultTag}}</span>{{end}}</summary><div class="tool-part"><div class="tool-part-hdr">Input</div><pre>{{.Text}}</pre></div>{{if .HasResult}}<div class="tool-part"><div class="tool-part-hdr{{if .IsError}} err{{end}}">{{if .IsError}}Error{{else}}Result{{end}}</div>{{if .ResultText}}<pre>{{.ResultText}}</pre>{{end}}{{if .ResultImages}}<div class="img-gallery">{{range .ResultImages}}<figure class="img-card"><img src="{{.Src}}" alt="{{.Alt}}" loading="lazy">{{if .Caption}}<figcaption>{{.Caption}}</figcaption>{{end}}</figure>{{end}}</div>{{end}}</div>{{end}}</details>{{if .ResultImages}}<div class="img-gallery">{{range .ResultImages}}<figure class="img-card"><img src="{{.Src}}" alt="{{.Alt}}" loading="lazy">{{if .Caption}}<figcaption>{{.Caption}}</figcaption>{{end}}</figure>{{end}}</div>{{end}}{{end}}
{{if eq .Kind "tool_result"}}<details class="blk-tool"><summary{{if .IsError}} class="err"{{end}}>Tool result{{if .Name}}: {{.Name}}{{end}}{{if .IsError}} (error){{end}}</summary>{{if .Text}}<pre>{{.Text}}</pre>{{end}}{{if .Images}}<div class="img-gallery">{{range .Images}}<figure class="img-card"><img src="{{.Src}}" alt="{{.Alt}}" loading="lazy">{{if .Caption}}<figcaption>{{.Caption}}</figcaption>{{end}}</figure>{{end}}</div>{{end}}</details>{{if .Images}}<div class="img-gallery">{{range .Images}}<figure class="img-card"><img src="{{.Src}}" alt="{{.Alt}}" loading="lazy">{{if .Caption}}<figcaption>{{.Caption}}</figcaption>{{end}}</figure>{{end}}</div>{{end}}{{end}}
{{if eq .Kind "images"}}<div class="img-gallery">{{range .Images}}<figure class="img-card"><img src="{{.Src}}" alt="{{.Alt}}" loading="lazy">{{if .Caption}}<figcaption>{{.Caption}}</figcaption>{{end}}</figure>{{end}}</div>{{end}}
{{if eq .Kind "details"}}<details><summary>{{.Name}}</summary><pre>{{.Text}}</pre></details>{{end}}
{{end}}
{{if .Usage}}
<div class="usage">
{{if .Usage.Model}}<span>{{.Usage.Model}}</span>{{end}}
{{if .Usage.Context}}<span>ctx {{.Usage.Context}}</span>{{end}}
<span>in {{.Usage.Input}} · out {{.Usage.Output}}</span>
{{if .Usage.CacheRead}}<span class="kv-hit">cache read {{.Usage.CacheRead}} ({{.Usage.CacheHit}})</span>{{else if .Usage.CacheMiss}}<span class="kv-miss">cache read 0 (miss)</span>{{else if .Usage.Input}}<span>cache read 0</span>{{end}}
{{if .Usage.CacheWrite}}<span class="kv-write">cache write {{.Usage.CacheWrite}}</span>{{end}}
{{if .Usage.Reasoning}}<span>reasoning {{.Usage.Reasoning}}</span>{{end}}
{{if .Usage.Duration}}<span>{{.Usage.Duration}}</span>{{end}}
{{if .Usage.StopReason}}<span>{{.Usage.StopReason}}</span>{{end}}
</div>
{{end}}
</section>
{{end}}
</div>
{{end}}
</main>
</div>
{{if or .TreeNodes .HasHistoryToggle .HasTools .HasThinking .HasReminders}}
<script>
(()=>{
const layout=document.getElementById('layout');
const main=document.querySelector('main');
const activeOnly=document.getElementById('active-only');
if(activeOnly){activeOnly.addEventListener('change',()=>main.classList.toggle('active-only',activeOnly.checked));}
const bindExpand=(id,sel)=>{const cb=document.getElementById(id);if(cb){cb.addEventListener('change',()=>document.querySelectorAll(sel).forEach(d=>{d.open=cb.checked;}));}};
bindExpand('expand-tools','details.blk-tool');
bindExpand('expand-thinking','details.blk-thinking');
bindExpand('expand-reminders','details.blk-reminder');
const treeBtn=document.getElementById('toggle-tree');
if(treeBtn){treeBtn.addEventListener('click',()=>{const c=layout.classList.toggle('tree-collapsed');treeBtn.textContent=c?'Show tree':'Hide tree';});}
const search=document.getElementById('tree-search');
const filterBtns=document.querySelectorAll('.filter-btn');
const btns=document.querySelectorAll('.tree-btn');
const countEl=document.getElementById('tree-count');
const views=document.querySelectorAll('.branch-view');
let activeFilter='default';
const applyTreeFilter=()=>{
const q=search?search.value.trim().toLowerCase():'';
let shown=0;
btns.forEach(b=>{
const d=b.dataset;
let match=true;
if(activeFilter==='default')match=d.default==='1';
else if(activeFilter==='no-tools')match=d.default==='1'&&d.tool!=='1';
else if(activeFilter==='user')match=d.kind==='root'||d.kind==='user'||d.head==='1'||d.fork==='1';
else if(activeFilter==='labeled')match=d.kind==='root'||d.labeled==='1'||d.head==='1';
if(match&&q!=='')match=b.textContent.toLowerCase().includes(q);
b.parentElement.hidden=!match;
if(match)shown++;
});
if(countEl)countEl.textContent=shown+'/'+btns.length;
};
filterBtns.forEach(fb=>fb.addEventListener('click',()=>{
activeFilter=fb.dataset.filter;
filterBtns.forEach(x=>x.classList.toggle('active',x===fb));
applyTreeFilter();
}));
if(search)search.addEventListener('input',applyTreeFilter);
if(btns.length)applyTreeFilter();
const focusNode=(view,seq)=>{
if(seq==='1'){window.scrollTo({top:0,behavior:'smooth'});return;}
const el=view&&view.querySelector('[data-seq="'+seq+'"]');
if(!el)return;
const sec=el.closest('.msg');
if(!sec)return;
if(sec.classList.contains('inactive')&&activeOnly&&activeOnly.checked){activeOnly.checked=false;main.classList.remove('active-only');}
const target=el.matches('details.blk-tool')?el:sec;
target.scrollIntoView({behavior:'smooth',block:'center'});
target.classList.add('flash');
setTimeout(()=>target.classList.remove('flash'),900);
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
{{if .HasImages}}
<dialog class="img-lightbox" id="img-lightbox"><img alt=""><div class="lb-cap"></div></dialog>
<script>
(()=>{
const lb=document.getElementById('img-lightbox');
if(!lb)return;
const lbImg=lb.querySelector('img'),lbCap=lb.querySelector('.lb-cap');
document.addEventListener('click',e=>{
const img=e.target.closest&&e.target.closest('.img-card img');
if(!img)return;
lbImg.src=img.src;lbImg.alt=img.alt||'';
const cap=img.closest('.img-card')?.querySelector('figcaption')?.textContent||'';
lbCap.textContent=cap;lbCap.hidden=!cap;
lb.showModal();
});
lb.addEventListener('click',()=>lb.close());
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
	hasReminders     bool
	hasImages        bool
}

func (f *htmlBranchFlags) merge(other htmlBranchFlags) {
	f.hasHistoryToggle = f.hasHistoryToggle || other.hasHistoryToggle
	f.hasTools = f.hasTools || other.hasTools
	f.hasThinking = f.hasThinking || other.hasThinking
	f.hasReminders = f.hasReminders || other.hasReminders
	f.hasImages = f.hasImages || other.hasImages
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
		Branches:  1,
		FullTree:  opts.FullTree,
	}
	if opts.FullTree {
		doc.Branches = proj.BranchCount()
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
	if u := headerProj.TotalUsage(); u.Input > 0 || u.Output > 0 || u.CacheRead > 0 || u.CacheWrite > 0 {
		doc.Usage = fmt.Sprintf("%d in / %d out", u.Input, u.Output)
		var cacheParts []string
		if u.CacheRead > 0 {
			hit := int(float64(u.CacheRead) / float64(u.Input+u.CacheRead) * 100)
			cacheParts = append(cacheParts, fmt.Sprintf("%d read (%d%% hit)", u.CacheRead, hit))
		} else if u.Input > 0 {
			cacheParts = append(cacheParts, "0 read (0% hit)")
		}
		if u.CacheWrite > 0 {
			cacheParts = append(cacheParts, fmt.Sprintf("%d write", u.CacheWrite))
		}
		if len(cacheParts) > 0 {
			doc.CacheSummary = strings.Join(cacheParts, " · ")
		}
	}

	blobCache := map[string]string{}
	var flags htmlBranchFlags
	if !opts.FullTree {
		msgs, bf := s.buildHTMLBranchMessages(target, attrs.Labels, blobCache)
		flags.merge(bf)
		doc.MessageCount = len(msgs)
		doc.TreeNodes = buildHTMLPathTreeNodes(target, attrs.Labels, target.Head())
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
	doc.HasReminders = flags.hasReminders
	doc.HasImages = flags.hasImages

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

	// Index inference.start & inference.finish (including detached finishes) to
	// attach per-response token usage and KV cache metrics to assistant outputs.
	infStarts := map[uint64]*InferenceStartPayload{}
	infFinishes := map[uint64]*InferenceFinishPayload{}
	for _, e := range proj.data.Events {
		switch p := e.Payload.(type) {
		case *InferenceStartPayload:
			infStarts[e.Seq] = p
		case *InferenceFinishPayload:
			if e.Source != nil && e.Source.Session == "" {
				infFinishes[e.Source.Seq] = p
			}
		}
	}

	sawCacheHit := false
	lookupUsage := func(e Event) *htmlUsage {
		if e.Source == nil || e.Source.Session != "" {
			return nil
		}
		fin := infFinishes[e.Source.Seq]
		if fin == nil || fin.Usage == nil {
			return nil
		}
		u := *fin.Usage
		if u.Input == 0 && u.Output == 0 && u.CacheRead == 0 && u.CacheWrite == 0 && u.Reasoning == 0 {
			return nil
		}
		hu := &htmlUsage{
			Input:      u.Input,
			Output:     u.Output,
			CacheRead:  u.CacheRead,
			CacheWrite: u.CacheWrite,
			Reasoning:  u.Reasoning,
			StopReason: fin.StopReason,
		}
		if ctxTok := u.Input + u.CacheRead; ctxTok > 0 {
			hu.Context = formatExportCompactTokens(ctxTok)
		}
		if st := infStarts[e.Source.Seq]; st != nil && st.Request.Model != nil {
			hu.Model = *st.Request.Model
		}
		if fin.DurationMS != nil && *fin.DurationMS > 0 {
			hu.Duration = fmt.Sprintf("%dms", *fin.DurationMS)
		}
		if u.CacheRead > 0 {
			hit := int(float64(u.CacheRead) / float64(u.Input+u.CacheRead) * 100)
			hu.CacheHit = fmt.Sprintf("%d%% hit", hit)
			sawCacheHit = true
		} else if sawCacheHit && u.Input > 0 {
			hu.CacheMiss = true
		}
		return hu
	}

	type branchToolResult struct {
		seq     uint64
		timeMS  int64
		text    string
		images  []htmlImage
		isError bool
		label   string
		tag     string
	}
	toolResults := map[string]branchToolResult{}
	for _, e := range events {
		p, ok := e.Payload.(*MessageAppendPayload)
		if !ok {
			continue
		}
		for _, m := range p.Messages {
			if p.Accepted && consumed[m.ID] {
				continue
			}
			if len(m.ToolResults()) == 0 {
				continue
			}
			edit, hasEdit := proj.data.ContextEdits[m.ID]
			omitted := hasEdit && edit.Content.Value == nil
			edited := hasEdit && edit.Content.Value != nil
			compacted := !omitted && !activeIDs[m.ID]
			tag := ""
			switch {
			case omitted:
				tag = "omitted"
			case compacted:
				tag = "compacted"
			case edited:
				tag = "edited"
			}
			for _, row := range chatRows([]core.Message{m}, true) {
				if row.ToolResult == nil || row.ToolResult.ToolCallID == "" {
					continue
				}
				s.hydrateToolResult(proj.SessionID(), row.ToolResult, blobCache)
				toolResults[row.ToolResult.ToolCallID] = branchToolResult{
					seq:     e.Seq,
					timeMS:  e.Time,
					text:    row.ToolResult.Content.Text(),
					images:  extractExportContentImages(row.ToolResult.Content),
					isError: row.ToolResult.IsError,
					label:   labels[e.Seq],
					tag:     tag,
				}
			}
		}
	}
	mergedToolCalls := map[string]bool{}

	var out []htmlMessage
	var flags htmlBranchFlags
	var curProvider, curModel, curMode, curCWD, curEffort string
	for _, e := range events {
		lbl := labels[e.Seq]
		ts := formatExportTime(e.Time)

		switch p := e.Payload.(type) {
		case *SessionCreatePayload:
			curCWD = p.InitialCWD
			if p.Config != nil {
				if p.Config.Provider != nil {
					curProvider = *p.Config.Provider
				}
				if p.Config.Model != nil {
					curModel = *p.Config.Model
				}
				if p.Config.Mode != nil {
					curMode = *p.Config.Mode
				}
				if p.Config.GenerationOptions != nil {
					curEffort = string(p.Config.GenerationOptions.Effort)
				}
			}

		case *InferenceStartPayload:
			if p.Purpose == PurposeTurn {
				if curProvider == "" && p.Request.Provider != nil {
					curProvider = *p.Request.Provider
				}
				if curModel == "" && p.Request.Model != nil {
					curModel = *p.Request.Model
				}
				if curMode == "" && p.Request.Mode != nil {
					curMode = *p.Request.Mode
				}
				if curEffort == "" && p.Request.GenerationOptions != nil {
					curEffort = string(p.Request.GenerationOptions.Effort)
				}
			}

		case *MessageAppendPayload:
			usage := lookupUsage(e)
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
				var reminders []htmlBlock
				if m.Role == ai.RoleUser && len(m.ToolResults()) == 0 {
					reminders = extractExportReminders(m)
				}
				for idx, row := range rows {
					if row.ToolResult != nil && mergedToolCalls[row.ToolResult.ToolCallID] {
						continue
					}
					s.hydrateToolResult(proj.SessionID(), row.ToolResult, blobCache)
					hm := toHTMLMessage(row)
					if hm.Role == "assistant" {
						for bi := range hm.Blocks {
							if hm.Blocks[bi].Kind != "tool" || hm.Blocks[bi].CallID == "" {
								continue
							}
							if res, ok := toolResults[hm.Blocks[bi].CallID]; ok {
								hm.Blocks[bi].HasResult = true
								hm.Blocks[bi].ResultText = res.text
								hm.Blocks[bi].ResultImages = res.images
								hm.Blocks[bi].IsError = res.isError
								hm.Blocks[bi].ResultSeq = res.seq
								hm.Blocks[bi].ResultLabel = res.label
								hm.Blocks[bi].ResultTag = res.tag
								hm.Blocks[bi].Duration = formatExportToolDuration(e.Time, res.timeMS)
								mergedToolCalls[hm.Blocks[bi].CallID] = true
							}
						}
					}
					if hm.Role == "user" && idx == len(rows)-1 && len(reminders) > 0 {
						hm.Blocks = append(hm.Blocks, reminders...)
						flags.hasReminders = true
					}
					if len(hm.Blocks) == 0 {
						continue
					}
					for _, blk := range hm.Blocks {
						switch blk.Kind {
						case "tool", "tool_result":
							flags.hasTools = true
						case "thinking":
							flags.hasThinking = true
						}
						if len(blk.Images) > 0 || len(blk.ResultImages) > 0 {
							flags.hasImages = true
						}
					}
					hm.Seq = e.Seq
					hm.Label = lbl
					hm.Time = ts
					if hm.Role == "assistant" && idx == len(rows)-1 && usage != nil {
						hm.Usage = usage
					}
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
				Usage:      lookupUsage(e),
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
				Usage:      lookupUsage(e),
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
			if summary := describeExportSessionUpdate(p, &curProvider, &curModel, &curMode, &curCWD, &curEffort); summary != "" {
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

func describeExportSessionUpdate(p *SessionUpdatePayload, curProvider, curModel, curMode, curCWD, curEffort *string) string {
	var parts []string
	track := func(label string, cur *string, next string) {
		if next == "" {
			return
		}
		if *cur != "" && *cur != next {
			parts = append(parts, label+" → "+next)
		}
		*cur = next
	}
	if p.Config != nil {
		if p.Config.Provider.Present && p.Config.Provider.Value != nil {
			track("provider", curProvider, *p.Config.Provider.Value)
		}
		if p.Config.Model.Present && p.Config.Model.Value != nil {
			track("model", curModel, *p.Config.Model.Value)
		}
		if p.Config.Mode.Present && p.Config.Mode.Value != nil {
			track("mode", curMode, *p.Config.Mode.Value)
		}
		if p.Config.GenerationOptions.Present && p.Config.GenerationOptions.Value != nil {
			track("thinking", curEffort, string(p.Config.GenerationOptions.Value.Effort))
		}
	}
	if p.State != nil {
		if p.State.ExecutionCWD.Present && p.State.ExecutionCWD.Value != nil {
			track("cwd", curCWD, *p.State.ExecutionCWD.Value)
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

func isAssistantToolCallOnly(e Event) bool {
	p, ok := e.Payload.(*MessageAppendPayload)
	if !ok || len(p.Messages) == 0 {
		return false
	}
	m := p.Messages[0]
	return m.Role == ai.RoleAssistant && strings.TrimSpace(m.Text()) == "" && len(m.ToolCalls()) > 0
}

type exportToolCallInfo struct {
	Name   string
	Detail string
}

func summarizeExportToolCall(tc ai.ToolCall) exportToolCallInfo {
	info := exportToolCallInfo{Name: tc.Name}
	var args map[string]any
	if err := json.Unmarshal([]byte(tc.Input), &args); err == nil {
		for _, key := range []string{"file_path", "path", "command", "pattern", "query", "url", "description"} {
			if raw, ok := args[key]; ok {
				if s, ok := raw.(string); ok {
					s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
					if s != "" {
						if r := []rune(s); len(r) > 60 {
							s = string(r[:60]) + "…"
						}
						info.Detail = s
						break
					}
				}
			}
		}
	}
	return info
}

// buildHTMLPathTreeNodes builds the left sidebar tree strictly for the single
// active branch path (no sibling branch events are included).
func buildHTMLPathTreeNodes(proj Projection, labels map[uint64]string, branchSeq uint64) []htmlTreeNode {
	events := proj.BranchEvents()
	if len(events) == 0 {
		return nil
	}
	pathProj := Projection{
		data: projectionData{
			SessionID: proj.SessionID(),
			Events:    events,
			Head:      proj.Head(),
		},
	}
	tree := pathProj.Tree(labels)
	return buildHTMLTreeNodes(tree, []uint64{branchSeq}, branchSeq, 0)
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

	// Track consumed queued inputs and index tool calls by ID so tool result
	// rows display their tool name and target/command details cleanly.
	consumed := map[string]bool{}
	toolCalls := map[string]exportToolCallInfo{}
	for _, e := range tree.projection.data.Events {
		if p, ok := e.Payload.(*MessageAppendPayload); ok {
			for _, m := range p.Messages {
				if !p.Accepted {
					consumed[m.ID] = true
				}
				for _, tc := range m.ToolCalls() {
					if tc.ID != "" {
						toolCalls[tc.ID] = summarizeExportToolCall(tc)
					}
				}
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

	show := func(n *Node) bool {
		if n.Seq == 1 {
			return true
		}
		if isTreeBookkeeping(n) {
			return false
		}
		if p, ok := n.Event.Payload.(*MessageAppendPayload); ok {
			if len(p.Messages) == 0 {
				return false
			}
			m := p.Messages[0]
			if p.Accepted && consumed[m.ID] {
				return false
			}
			if m.Role == ai.RoleUser && len(m.ToolResults()) == 0 && core.IsOutputLimitResumePrompt(m.Text()) {
				return false
			}
		}
		return true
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
		if show(n) {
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
		kind, preview := describeExportTreeNode(vn.node.Event, toolCalls)
		br := nodeBranch[vn.node.Seq]
		if br == 0 {
			br = activeBranch
		}
		isFork := len(vn.children) > 1
		toolCallOnly := isAssistantToolCallOnly(vn.node.Event)
		isSettings := kind == "edit"
		// Default mirrors pi: show user, assistant prose, tool executions (with name & details),
		// compaction, and branch summaries; hide duplicate tool-call-only assistant nodes and
		// internal settings/edits (still visible in All).
		inDefault := vn.node.Seq == 1 || vn.isHead || vn.label != "" || isFork || (!toolCallOnly && !isSettings)
		isTool := kind == "tool" || toolCallOnly
		items = append(items, htmlTreeNode{
			Seq:       vn.node.Seq,
			Branch:    br,
			Prefix:    nodePrefix,
			Kind:      kind,
			Label:     vn.label,
			Preview:   preview,
			OnActive:  onActive[vn.node.Seq],
			IsHead:    vn.isHead,
			Selected:  vn.selected,
			InDefault: inDefault,
			IsTool:    isTool,
			IsFork:    isFork,
		})
		for i, c := range vn.children {
			walk(c, childPrefix, i == len(vn.children)-1, false, isFork)
		}
	}
	for i, r := range roots {
		walk(r, "", i == len(roots)-1, true, len(roots) > 1)
	}
	return items
}

func describeExportTreeNode(e Event, toolCalls map[string]exportToolCallInfo) (kind, preview string) {
	clean := func(s string) string {
		s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
		if r := []rune(s); len(r) > 100 {
			return string(r[:100]) + "…"
		}
		return s
	}
	formatToolSummary := func(info exportToolCallInfo, isErr bool) string {
		out := info.Name
		if out == "" {
			out = "tool"
		}
		if info.Detail != "" {
			out += " " + info.Detail
		}
		if isErr {
			out += " [err]"
		}
		return out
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
				var parts []string
				for _, tr := range trs {
					info := toolCalls[tr.ToolCallID]
					if info.Name == "" {
						info.Name = tr.ToolName
					}
					parts = append(parts, formatToolSummary(info, tr.IsError))
				}
				if len(parts) > 2 {
					return "tool", fmt.Sprintf("%s, %s (+%d)", parts[0], parts[1], len(parts)-2)
				}
				return "tool", strings.Join(parts, ", ")
			}
			return "user", clean(harnessInjectedRe.ReplaceAllString(m.Text(), ""))
		case ai.RoleAssistant:
			txt := clean(m.Text())
			if txt == "" {
				if tcs := m.ToolCalls(); len(tcs) > 0 {
					var parts []string
					for _, tc := range tcs {
						parts = append(parts, formatToolSummary(summarizeExportToolCall(tc), false))
					}
					if len(parts) > 2 {
						return "tool", fmt.Sprintf("%s, %s (+%d)", parts[0], parts[1], len(parts)-2)
					}
					return "tool", strings.Join(parts, ", ")
				}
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

var exportReminderRe = regexp.MustCompile(`(?s)<system-reminder(?:\s+source="([^"]*)")?[^>]*>(.*?)</system-reminder>`)

var exportReminderTitles = map[string]string{
	"environment":             "Environment",
	"memory-user":             "User instructions",
	"memory-project":          "Project instructions",
	"memory-auto":             "Auto Memory index",
	"memory-recall":           "Auto Memory recall",
	"skills-directory":        "Skills directory",
	"group":                   "Session group",
	"hook-session-start":      "Session start hook",
	"hook-user-prompt-submit": "User prompt hook",
	"restored-files":          "Restored files",
}

func extractExportReminders(m ai.Message) []htmlBlock {
	var out []htmlBlock
	for _, b := range m.Content {
		if b.Type != ai.BlockText {
			continue
		}
		for _, match := range exportReminderRe.FindAllStringSubmatch(b.Text, -1) {
			if len(match) < 3 {
				continue
			}
			body := strings.TrimSpace(match[2])
			if body == "" {
				continue
			}
			name := exportReminderTitles[match[1]]
			if name == "" {
				name = strings.TrimSpace(match[1])
			}
			if name == "" {
				name = "Context"
			}
			out = append(out, htmlBlock{Kind: "reminder", Name: name, Text: body})
		}
	}
	return out
}

func prettyExportJSON(raw string) string {
	var buf bytes.Buffer
	if json.Indent(&buf, []byte(raw), "", "  ") == nil {
		return buf.String()
	}
	return raw
}

var exportMarkdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
)

func renderExportMarkdown(src string) template.HTML {
	var buf bytes.Buffer
	if err := exportMarkdown.Convert([]byte(src), &buf); err != nil {
		return template.HTML("<pre>" + template.HTMLEscapeString(src) + "</pre>")
	}
	return template.HTML(buf.String())
}

func formatExportCompactTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatExportToolDuration(startTS, endTS int64) string {
	if startTS <= 0 || endTS <= startTS {
		return ""
	}
	norm := func(ts int64) int64 {
		if ts < 1e12 {
			return ts * 1000
		}
		return ts
	}
	diff := norm(endTS) - norm(startTS)
	if diff <= 0 {
		return ""
	}
	if diff < 1000 {
		return fmt.Sprintf("%dms", diff)
	}
	return fmt.Sprintf("%.1fs", float64(diff)/1000)
}

var exportBase64Re = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)

func isSafeExportImage(img ai.Image) bool {
	switch img.MediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return false
	}
	return img.Data != "" && exportBase64Re.MatchString(img.Data)
}

func buildExportImages(imgs []ai.Image) []htmlImage {
	var out []htmlImage
	for i, img := range imgs {
		if !isSafeExportImage(img) {
			continue
		}
		alt := img.FileName
		if alt == "" {
			alt = fmt.Sprintf("Image #%d", i+1)
		}
		caption := img.MediaType
		if img.FileName != "" {
			caption = img.FileName + " · " + img.MediaType
		}
		out = append(out, htmlImage{
			Src:     template.URL("data:" + img.MediaType + ";base64," + img.Data),
			Alt:     alt,
			Caption: caption,
		})
	}
	return out
}

func extractExportContentImages(content ai.Content) []htmlImage {
	var imgs []ai.Image
	for _, blk := range content {
		if blk.Type == ai.BlockImage && blk.Image != nil {
			imgs = append(imgs, *blk.Image)
		}
	}
	return buildExportImages(imgs)
}

func toHTMLMessage(row core.ChatMessage) htmlMessage {
	if row.ToolResult != nil {
		return htmlMessage{
			Role: "tool",
			Blocks: []htmlBlock{{
				Kind:    "tool_result",
				Name:    row.ToolResult.ToolName,
				Text:    row.ToolResult.Content.Text(),
				Images:  extractExportContentImages(row.ToolResult.Content),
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
		var rawImgs []ai.Image
		for _, att := range row.Images {
			rawImgs = append(rawImgs, att.Image)
		}
		imgs := buildExportImages(rawImgs)
		if text == "" && len(imgs) == 0 {
			return htmlMessage{}
		}
		var blocks []htmlBlock
		if text != "" {
			blocks = append(blocks, htmlBlock{Kind: "text", Text: text})
		}
		if len(imgs) > 0 {
			blocks = append(blocks, htmlBlock{Kind: "images", Images: imgs})
		}
		return htmlMessage{
			Role:   "user",
			Blocks: blocks,
		}
	case core.ChatAssistant:
		msg := htmlMessage{Role: "assistant"}
		if strings.TrimSpace(row.Thinking) != "" {
			msg.Blocks = append(msg.Blocks, htmlBlock{Kind: "thinking", Text: row.Thinking})
		}
		if strings.TrimSpace(row.Content) != "" {
			msg.Blocks = append(msg.Blocks, htmlBlock{Kind: "md", HTML: renderExportMarkdown(row.Content)})
		}
		for _, tc := range row.ToolCalls {
			info := summarizeExportToolCall(tc)
			msg.Blocks = append(msg.Blocks, htmlBlock{
				Kind:   "tool",
				CallID: tc.ID,
				Name:   tc.Name,
				Detail: info.Detail,
				Text:   prettyExportJSON(tc.Input),
			})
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
