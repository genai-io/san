package chat

import (
	"maps"
	"strings"
	"time"

	xansi "github.com/charmbracelet/x/ansi"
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

// ToolProgress carries live output counters and tail lines for an executing tool.
type ToolProgress struct {
	ShellLabel    string
	Counter       string
	Tail          string
	LineCount     int
	TailTruncated bool
}

// ToolResultData stores the settled result of a tool call for inline rendering.
type ToolResultData struct {
	ToolName          string
	Content           string
	IsError           bool
	Expanded          bool
	ToolInput         string
	AgentPreviewLines int
	Details           any
	CollapseDiff      bool
	Decision          *core.JudgeDecision
	statusInHeading   bool
}

// ToolCall renders a single tool invocation as a persistent, width-and-theme
// cached tui.Node component, delegating to domain renderers for Shell, Diff,
// Memory, Agent/Peer/AskUserQuestion, and generic tools.
type ToolCall struct {
	tui.Node
	call              core.ToolCall
	status            ToolStatus
	startedAt         time.Time
	elapsed           time.Duration
	now               func() time.Time
	frame             int
	bashPreviewLines  int
	agentPreviewLines int

	progress        *ToolProgress
	activity        []string
	agentIdentities map[string]AgentDisplay
	agentColors     map[string]string
	memberColors    map[string]int
	autoMemoryStore system.MemoryStore
	decision        *core.JudgeDecision
	dockedModal     bool
	resultData      *ToolResultData
	images          []*widget.Image
	lastProto       ansi.ImageProtocol
	expanded        bool
	foldable        bool
	headerRows      int
	imageActions    []imageActionHit
	imageStartRow   int
	imageEndRow     int
	imageSavedPath  string
	imageCopyStatus string // "", "copying", "copied", "error"
	onImageOpen     func(string) error
	onImageReveal   func(string) error
	onImageCopy     func(string)
	deskHits        []deskToolHit
	onDeskOpen      func(string)
	onChange        func()
}

func (t *ToolCall) SetOnChange(fn func()) {
	t.onChange = fn
}

func (t *ToolCall) markChanged() {
	t.Changed()
	if t.onChange != nil {
		t.onChange()
	}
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
	t.markChanged()
}

func (t *ToolCall) SetDecision(d *core.JudgeDecision) {
	t.decision = d
	if t.resultData != nil {
		t.resultData.Decision = d
	}
	t.markChanged()
}

func (t *ToolCall) SetDockedModalActive(active bool) {
	if t.dockedModal == active {
		return
	}
	t.dockedModal = active
	t.markChanged()
}

func (t *ToolCall) SetAutoMemoryStore(store system.MemoryStore) {
	t.autoMemoryStore = store
	t.markChanged()
}

func (t *ToolCall) SetMemberColors(colors map[string]int) {
	t.memberColors = maps.Clone(colors)
	t.markChanged()
}

// SetOnImageCopy overrides the Copy button handler on GenerateImage cards so
// the host can run clipboard writes off the UI loop.
func (t *ToolCall) SetOnImageCopy(fn func(path string)) {
	t.onImageCopy = fn
}

func (t *ToolCall) SetOnDeskOpen(fn func(member string)) {
	t.onDeskOpen = fn
}

// SetImageCopyStatus updates the Copy button feedback ("", "copying", "copied", "error").
func (t *ToolCall) SetImageCopyStatus(status string) {
	if t.imageCopyStatus == status {
		return
	}
	t.imageCopyStatus = status
	t.markChanged()
}

func (t *ToolCall) ID() string   { return t.call.ID }
func (t *ToolCall) Name() string { return t.call.Name }

func (t *ToolCall) SetInput(raw string) {
	if strings.TrimSpace(t.call.Input) != "" || strings.TrimSpace(raw) == "" {
		return
	}
	t.call.Input = raw
	t.markChanged()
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
	t.markChanged()
}

func (t *ToolCall) SetProgress(prog ToolProgress) {
	p := prog
	t.progress = &p
	t.markChanged()
}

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
	t.markChanged()
}

func (t *ToolCall) SetAgentContext(identities map[string]AgentDisplay, colors map[string]string) {
	t.agentIdentities = maps.Clone(identities)
	t.agentColors = maps.Clone(colors)
	t.markChanged()
}

func (t *ToolCall) Tick() {
	if t.status != ToolRunning {
		return
	}
	t.frame++
	t.markChanged()
}

func (t *ToolCall) TickClock() bool {
	if t.status != ToolRunning || (!tool.IsShellTool(t.call.Name) && !tool.IsAgentToolName(t.call.Name) && t.call.Name != tool.ToolToolScript) {
		return false
	}
	t.markChanged()
	return true
}

func (t *ToolCall) SetReplayed() {
	t.startedAt = time.Time{}
	t.elapsed = 0
	if t.status == ToolRunning {
		t.status = ToolDone
	}
	t.markChanged()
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
	t.resultData = &ToolResultData{
		ToolName: t.call.Name,
		Content:  content,
		IsError:  isError,
		Expanded: t.expanded,
		Details:  details,
		Decision: t.decision,
	}
	t.markChanged()
}

func (t *ToolCall) SetImages(imgs []ai.Image) {
	t.images = t.images[:0]
	for _, im := range imgs {
		if w := NewInlineImage(im, "  "); w != nil {
			t.images = append(t.images, w)
		}
	}
	t.markChanged()
}

func (t *ToolCall) invalidateLocal() {
	for _, im := range t.images {
		im.Invalidate()
	}
	t.Node.Invalidate()
}

func (t *ToolCall) Invalidate() {
	t.invalidateLocal()
	if t.onChange != nil {
		t.onChange()
	}
}

func (t *ToolCall) SetExpanded(expanded bool) {
	if t.expanded == expanded {
		return
	}
	t.expanded = expanded
	if t.resultData != nil {
		t.resultData.Expanded = expanded
	}
	t.markChanged()
}

func (t *ToolCall) HandleClick(e tui.MouseEvent) bool {
	if IsDeskToolName(t.call.Name) {
		return t.handleDeskCardClick(e)
	}
	if t.call.Name == tool.ToolGenerateImage && t.handleImageCardClick(e) {
		return true
	}
	if !t.foldable || e.Y < 0 || e.Y >= e.Height-1 {
		return false
	}
	headerRows := max(1, t.headerRows)
	if t.expanded || t.call.Name == tool.ToolEdit || t.call.Name == tool.ToolWrite {
		if e.Y >= headerRows {
			return false
		}
	}
	t.SetExpanded(!t.expanded)
	return true
}

func (t *ToolCall) callIcon(th *theme.Theme) string {
	if t.status != ToolRunning || t.resultData != nil || t.dockedModal {
		return "●"
	}
	return LiveDot(th, t.frame)
}

func (t *ToolCall) runningDetail(th *theme.Theme) string {
	if t.resultData != nil {
		return ""
	}
	if t.status == ToolAwaitingApproval {
		return th.Fg(th.Dim, " · waiting for approval")
	}
	if t.status != ToolRunning || t.dockedModal || t.startedAt.IsZero() {
		return ""
	}
	elapsed := formatElapsedTime(t.startedAt)
	if elapsed == "" {
		return ""
	}
	detail := " · " + elapsed
	if t.progress != nil && t.progress.Counter != "" {
		detail += " · " + t.progress.Counter
	}
	return th.Fg(th.Dim, detail)
}

func (t *ToolCall) Render(ctx tui.RenderContext, width int) []string {
	if ctx.ImageProtocol != t.lastProto {
		t.lastProto = ctx.ImageProtocol
		t.invalidateLocal()
	}
	return t.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		if cols <= 0 {
			cols = 80
		}
		effCols := max(1, cols-1)

		var lines []string
		t.headerRows = 1
		t.foldable = false
		if op, ok := parseMemoryOp(t.autoMemoryStore, t.call.Name, t.call.Input); ok && !t.expanded && (t.resultData == nil || !t.resultData.IsError) {
			if op.verb == "Read" && !op.index {
				t.foldable = true
				done := t.resultData != nil || t.status == ToolDone || t.status == ToolError
				animate := !done && !t.dockedModal && t.status == ToolRunning
				lines = renderMemoryReadLines(th, op, done, animate, t.frame, effCols)
			}
		} else if tool.IsShellTool(t.call.Name) {
			lines = t.renderShellCard(th, cols)
		} else if t.call.Name == tool.ToolToolScript {
			lines = t.renderToolScriptCard(th, cols)
		} else if IsDeskToolName(t.call.Name) {
			lines = t.renderDeskToolCard(th, cols)
		} else {
			switch {
			case t.call.Name == tool.ToolPeer:
				lines = t.renderPeerCall(th, parsePeerCall(t.call), effCols)
			case t.call.Name == tool.ToolSubagent:
				lines = t.renderAgentCall(ctx, th, effCols)
			case t.call.Name == tool.ToolAskUserQuestion:
				lines = t.renderAskUserCall(th, effCols)
			case t.call.Name == tool.ToolGenerateImage:
				lines = t.renderImageGenCall(ctx, th, effCols)
			default:
				lines = t.renderGenericCall(th, effCols)
			}
		}
		if len(lines) > 0 && effCols > 0 && !tool.IsShellTool(t.call.Name) && t.call.Name != tool.ToolToolScript && !IsDeskToolName(t.call.Name) {
			wrapped := make([]string, 0, len(lines))
			for _, line := range lines {
				for part := range strings.SplitSeq(normalizeNewlines(line), "\n") {
					if ansi.Width(part) > effCols {
						wrapped = append(wrapped, strings.Split(xansi.Hardwrap(part, effCols, true), "\n")...)
					} else {
						wrapped = append(wrapped, part)
					}
				}
			}
			lines = wrapped
		}

		t.imageStartRow = -1
		t.imageEndRow = -1
		if ctx.ImageProtocol != ansi.ImageProtocolNone && len(t.images) > 0 {
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			t.imageStartRow = len(lines)
			for _, im := range t.images {
				if imgLines := im.Render(ctx, cols); len(imgLines) > 0 {
					lines = append(lines, imgLines...)
				}
			}
			t.imageEndRow = len(lines)
		}
		if len(lines) == 0 {
			return []string{}
		}
		lines = append(lines, "")
		return lines
	})
}
