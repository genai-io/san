package chat

import (
	"maps"
	"strings"
	"time"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

// ToolStatus represents the lifecycle state of a ToolCall component.
type ToolStatus uint8

const (
	ToolRunning ToolStatus = iota
	ToolAwaitingApproval
	ToolDone
	ToolError
)

// ToolCall wraps San's canonical oldchat.RenderToolCalls inside a persistent,
// width-and-theme cached tui.Component. Every built-in tool (Bash with
// CommandBg, Edit/Write with word-level diffs, Read, Grep, Glob, Web, Skill,
// Agent, AskUserQuestion, etc.) renders identically to original San — down to
// exact 2-col / 4-col indentations, "  ┊ " / "  └ " rails, and colors — while
// gaining O(1) caching, in-place Ctrl+O expansion across history, and live
// resize / theme re-rendering.
type ToolCall struct {
	tui.Cache
	call              core.ToolCall
	status            ToolStatus
	startedAt         time.Time
	elapsed           time.Duration
	now               func() time.Time
	frame             int
	bashPreviewLines  int
	agentPreviewLines int

	progress        *oldchat.ToolProgress
	activity        []string
	agentIdentities map[string]oldchat.AgentDisplay
	agentColors     map[string]string
	memberColors    map[string]int
	autoMemoryStore system.MemoryStore
	decision        *core.JudgeDecision
	dockedModal     bool
	md              *oldchat.MDRenderer
	mdWidth         int
	resultData      *oldchat.ToolResultData
	images          []*widget.Image
	lastProto       ansi.ImageProtocol
	expanded        bool
}

func (t *ToolCall) currentTime() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func NewToolCall(id, name, rawInput string, bashPreviewLines, agentPreviewLines int) *ToolCall {
	if bashPreviewLines < 0 {
		bashPreviewLines = 4
	}
	if agentPreviewLines < 0 {
		agentPreviewLines = 4
	}
	return &ToolCall{
		call: core.ToolCall{
			ID:    id,
			Name:  name,
			Input: rawInput,
		},
		status:            ToolRunning,
		startedAt:         time.Now(),
		bashPreviewLines:  bashPreviewLines,
		agentPreviewLines: agentPreviewLines,
	}
}

func (t *ToolCall) SetPreviewLines(bashLines, agentLines int) {
	if bashLines < 0 {
		bashLines = 0
	}
	if agentLines < 0 {
		agentLines = 0
	}
	if t.bashPreviewLines == bashLines && t.agentPreviewLines == agentLines {
		return
	}
	t.bashPreviewLines = bashLines
	t.agentPreviewLines = agentLines
	t.Invalidate()
}

func (t *ToolCall) SetDecision(d *core.JudgeDecision) {
	t.decision = d
	if t.resultData != nil {
		t.resultData.Decision = d
	}
	t.Invalidate()
}

func (t *ToolCall) SetDockedModalActive(active bool) {
	if t.dockedModal == active {
		return
	}
	t.dockedModal = active
	t.Invalidate()
}

func (t *ToolCall) SetAutoMemoryStore(store system.MemoryStore) {
	t.autoMemoryStore = store
	t.Invalidate()
}

func (t *ToolCall) SetMemberColors(colors map[string]int) {
	t.memberColors = maps.Clone(colors)
	t.Invalidate()
}

func (t *ToolCall) ID() string { return t.call.ID }

// SetInput backfills raw tool arguments when ToolStart delivers them after an
// initially empty call announcement.
func (t *ToolCall) SetInput(raw string) {
	if strings.TrimSpace(t.call.Input) != "" || strings.TrimSpace(raw) == "" {
		return
	}
	t.call.Input = raw
	t.Invalidate()
}

func (t *ToolCall) SetAwaitingApproval(waiting bool) {
	if t.status == ToolDone || t.status == ToolError {
		return
	}
	next := ToolRunning
	if waiting {
		next = ToolAwaitingApproval
	}
	if t.status == next {
		return
	}
	t.status = next
	t.Invalidate()
}

func (t *ToolCall) SetProgress(prog oldchat.ToolProgress) {
	p := prog
	t.progress = &p
	t.Invalidate()
}

// AppendActivity records one live activity line for a running subagent call.
func (t *ToolCall) AppendActivity(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	const maxRetainedActivity = 64
	t.activity = append(t.activity, msg)
	if len(t.activity) > maxRetainedActivity {
		t.activity = t.activity[len(t.activity)-maxRetainedActivity:]
	}
	t.Invalidate()
}

// SetAgentContext attaches the session's agent display identities and configured
// agent color palette so subagent headings and results match Bubble Tea styling.
func (t *ToolCall) SetAgentContext(identities map[string]oldchat.AgentDisplay, colors map[string]string) {
	t.agentIdentities = maps.Clone(identities)
	t.agentColors = maps.Clone(colors)
	t.Invalidate()
}

func (t *ToolCall) mdRenderer(width int) *oldchat.MDRenderer {
	if t.md == nil || t.mdWidth != width {
		t.md = oldchat.NewMDRenderer(width)
		t.mdWidth = width
	}
	return t.md
}

func (t *ToolCall) Tick() {
	if t.status != ToolRunning {
		return
	}
	t.frame++
	t.Invalidate()
}

// TickClock refreshes live elapsed time for running shell and agent cards
// without accelerating their breathing dot cadence.
func (t *ToolCall) TickClock() bool {
	if t.status != ToolRunning || (!tool.IsShellTool(t.call.Name) && !tool.IsAgentToolName(t.call.Name)) {
		return false
	}
	t.Invalidate()
	return true
}

func (t *ToolCall) SetResult(content string, isError bool, details any) {
	t.progress = nil
	if !t.startedAt.IsZero() && t.elapsed == 0 {
		t.elapsed = t.currentTime().Sub(t.startedAt)
	}
	if isError {
		t.status = ToolError
	} else {
		t.status = ToolDone
	}
	t.resultData = &oldchat.ToolResultData{
		ToolName: t.call.Name,
		Content:  content,
		IsError:  isError,
		Expanded: t.expanded,
		Details:  details,
		Decision: t.decision,
	}
	t.Invalidate()
}

func (t *ToolCall) SetImages(imgs []ai.Image) {
	t.images = t.images[:0]
	for _, im := range imgs {
		if w := NewInlineImage(im, "  "); w != nil {
			t.images = append(t.images, w)
		}
	}
	t.Invalidate()
}

func (t *ToolCall) Invalidate() {
	for _, im := range t.images {
		im.Invalidate()
	}
	t.Cache.Invalidate()
}

func (t *ToolCall) SetExpanded(expanded bool) {
	if t.expanded == expanded {
		return
	}
	t.expanded = expanded
	if t.resultData != nil {
		t.resultData.Expanded = expanded
	}
	t.Invalidate()
}

func (t *ToolCall) Render(ctx tui.RenderContext, width int) tui.Lines {
	if ctx.ImageProtocol != t.lastProto {
		t.lastProto = ctx.ImageProtocol
		t.Invalidate()
	}
	return t.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		var lines []string
		if tool.IsShellTool(t.call.Name) {
			lines = t.renderShellCard(th, cols)
		} else {
			params := oldchat.ToolCallsParams{
				ToolCalls:         []core.ToolCall{t.call},
				ToolCallsExpanded: t.expanded,
				Width:             max(1, cols-1),
				Frame:             t.frame,
				SpinnerView:       widgets.LiveDot(t.frame),
				Interactive:       true,
				CompactAgentLabel: false,
				BashPreviewLines:  t.bashPreviewLines,
				AgentPreviewLines: t.agentPreviewLines,
				AgentIdentities:   t.agentIdentities,
				AgentColors:       t.agentColors,
				MemberColors:      t.memberColors,
				AutoMemoryStore:   t.autoMemoryStore,
				DockedModalActive: t.dockedModal,
				MDRenderer:        t.mdRenderer(max(1, cols-1)),
			}

			if t.resultData != nil {
				res := *t.resultData
				res.Expanded = t.expanded
				res.Decision = t.decision
				params.ResultMap = map[string]oldchat.ToolResultData{
					t.call.ID: res,
				}
			} else {
				params.PendingCalls = []core.ToolCall{t.call}
				params.CurrentIdx = 0
				params.ToolStartedAt = map[string]time.Time{
					t.call.ID: t.startedAt,
				}
				if len(t.activity) > 0 {
					params.TaskActivity = map[int][]string{
						0: t.activity,
					}
				}
				if t.status == ToolAwaitingApproval {
					params.AwaitingApprovalID = t.call.ID
					params.DockedModalActive = true
				}
				if t.progress != nil {
					params.ToolProgress = map[string]oldchat.ToolProgress{
						t.call.ID: *t.progress,
					}
				}
			}

			rendered := strings.TrimRight(oldchat.RenderToolCalls(params), "\n")
			if rendered == "" {
				return []string{}
			}
			lines = strings.Split(rendered, "\n")
		}
		if ctx.ImageProtocol != ansi.ImageProtocolNone && len(t.images) > 0 {
			for _, im := range t.images {
				imgLines := im.Render(ctx, cols).Rows
				if len(imgLines) > 0 {
					lines = append(lines, imgLines...)
				}
			}
		}
		lines = append(lines, "")
		return lines
	})
}

func syncWidgetsTheme(th *theme.Theme) {
	if th == nil {
		return
	}
	wantDark := th.Appearance == theme.AppearanceDark
	if widgets.IsDarkBackground() != wantDark {
		if wantDark {
			widgets.InitTheme("dark")
		} else {
			widgets.InitTheme("light")
		}
	}
}
