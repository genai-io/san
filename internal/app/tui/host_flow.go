package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/flow"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
)

const flowCommandUsage = `Commands:
  /flow <goal>                       Generate a blueprint from a goal
  /flow new [name]                   Create a new flow template
  /flow from-skill <skill> [name]    Create a Skill-derived flow
  /flow edit <name>                  Show definition path and source
  /flow list                         List saved flows
  /flow show <name>                  Preview a flow graph
  /flow run <name> [key=value …]     Run a flow
  /flow inspect <run-id|task-id>     Inspect a run (add --resume to resume)
  /flow stop [run-id|task-id]        Stop a running flow`

// ── Main-session Flow lease bridge ──────────────────────────────────────────

type flowMainBridge struct {
	mu         sync.Mutex
	owner      *session.Session
	generation uint64
	lease      *flowMainLease
	events     chan flowMainMsg
}

type flowMainExecutor struct {
	bridge     *flowMainBridge
	owner      *session.Session
	generation uint64
}

type flowMainLease struct {
	bridge       *flowMainBridge
	owner        *session.Session
	generation   uint64
	done         chan struct{}
	instructions string
	capture      bool
	closeOnce    sync.Once
}

type flowMainOp uint8

const (
	flowMainRun flowMainOp = iota
	flowMainReview
	flowMainCancel
	flowMainClose
)

type flowMainReply struct {
	output       string
	revise       bool
	err          error
	finalization *core.TurnFinalization
}

type flowMainMsg struct {
	op       flowMainOp
	lease    *flowMainLease
	ctx      context.Context
	call     *flow.Call
	accepted bool
	err      error
	reply    chan flowMainReply
}

type flowMainRequest struct {
	msg       flowMainMsg
	messageID string
	outbox    <-chan core.Event
}

func newFlowMainBridge() *flowMainBridge {
	return &flowMainBridge{events: make(chan flowMainMsg, 64)}
}

func (b *flowMainBridge) bind(owner *session.Session) flowMainExecutor {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner != owner {
		if b.lease != nil {
			close(b.lease.done)
			b.lease = nil
		}
		b.owner = owner
		b.generation++
	}
	return flowMainExecutor{bridge: b, owner: owner, generation: b.generation}
}

func (e flowMainExecutor) Open(ctx context.Context, info flow.MainRunInfo) (flow.MainRunExecutor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b := e.bridge
	b.mu.Lock()
	defer b.mu.Unlock()
	if e.owner == nil || b.owner != e.owner || b.generation != e.generation {
		return nil, errors.New("main session replaced")
	}
	if info.SessionID != e.owner.ID() {
		return nil, errors.New("Flow main session does not match opened owner")
	}
	if b.lease != nil {
		return nil, errors.New("main session already has a Flow writer")
	}
	l := &flowMainLease{
		bridge:       b,
		owner:        e.owner,
		generation:   e.generation,
		done:         make(chan struct{}),
		capture:      true,
		instructions: info.Instructions,
	}
	b.lease = l
	return l, nil
}

func (l *flowMainLease) Instructions() string {
	l.bridge.mu.Lock()
	defer l.bridge.mu.Unlock()
	return l.instructions
}

func (l *flowMainLease) Close(err error) {
	l.closeOnce.Do(func() {
		b := l.bridge
		b.mu.Lock()
		current := b.lease == l && b.owner == l.owner && b.generation == l.generation
		if current {
			l.capture = true
		}
		b.mu.Unlock()
		if current {
			select {
			case b.events <- flowMainMsg{op: flowMainClose, lease: l, err: err}:
			case <-l.done:
			}
		}
	})
}

func (l *flowMainLease) exchange(ctx context.Context, msg flowMainMsg) (flowMainReply, error) {
	if err := ctx.Err(); err != nil {
		return flowMainReply{}, err
	}
	msg.lease = l
	msg.ctx = ctx
	msg.reply = make(chan flowMainReply, 1)
	select {
	case <-ctx.Done():
		return flowMainReply{}, ctx.Err()
	case <-l.done:
		return flowMainReply{}, errors.New("main Flow lease retired")
	case l.bridge.events <- msg:
	}
	select {
	case r := <-msg.reply:
		return r, r.err
	case <-l.done:
		return flowMainReply{}, errors.New("main Flow lease retired")
	case <-ctx.Done():
		select {
		case l.bridge.events <- flowMainMsg{op: flowMainCancel, lease: l, reply: msg.reply}:
		case <-l.done:
		}
		return flowMainReply{}, ctx.Err()
	}
}

func (l *flowMainLease) RunNode(ctx context.Context, c flow.Call) (string, error) {
	r, e := l.exchange(ctx, flowMainMsg{call: &c})
	if r.finalization != nil {
		if err := r.finalization.Wait(ctx); err != nil && err != core.ErrTurnCompleted {
			e = errors.Join(e, err)
		}
	}
	return r.output, e
}

func (l *flowMainLease) Review(ctx context.Context, accepted bool) (bool, error) {
	r, e := l.exchange(ctx, flowMainMsg{op: flowMainReview, accepted: accepted})
	return r.revise, e
}

func (h *Host) startFlowMainPump() {
	if h.flowMain == nil || h.flowMainStop != nil {
		return
	}
	stop := make(chan struct{})
	h.flowMainStop = stop
	events := h.flowMain.events
	go func() {
		for {
			select {
			case <-stop:
				return
			case msg := <-events:
				if h.engine != nil {
					h.engine.Update(func() {
						h.onFlowMain(msg)
					})
				}
			}
		}
	}()
}

func (h *Host) stopFlowMainPump() {
	if h.flowMainStop != nil {
		close(h.flowMainStop)
		h.flowMainStop = nil
	}
}

func (h *Host) flowMainLease() *flowMainLease {
	if h.flowMain == nil {
		return nil
	}
	b := h.flowMain
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner != h.session {
		return nil
	}
	return b.lease
}

func (h *Host) flowMainCapturing() bool {
	if h.flowMain == nil {
		return false
	}
	b := h.flowMain
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.owner == h.session && b.lease != nil && b.lease.capture
}

func replyFlowMain(msg flowMainMsg, r flowMainReply) {
	if msg.reply != nil {
		msg.reply <- r
	}
}

func (h *Host) onFlowMain(msg flowMainMsg) {
	if msg.lease != h.flowMainLease() || (msg.ctx != nil && msg.ctx.Err() != nil) {
		if msg.op == flowMainRun || msg.op == flowMainReview {
			replyFlowMain(msg, flowMainReply{err: errors.New("main Flow request retired")})
		}
		return
	}
	switch msg.op {
	case flowMainClose:
		l := msg.lease
		if r := h.flowMainRequest; r != nil && r.msg.lease == l {
			failure := msg.err
			if failure == nil {
				failure = errors.New("Flow closed before main node finalized")
			}
			h.failFlowMain(failure)
			if r.messageID != "" && r.outbox == h.currentOutbox() && l.owner == h.session {
				h.Interrupt()
			}
		}
		l.bridge.mu.Lock()
		close(l.done)
		l.bridge.lease = nil
		l.bridge.mu.Unlock()
		if msg.err == nil {
			h.drainPendingQueue()
		}
	case flowMainCancel:
		if r := h.flowMainRequest; r != nil && r.msg.lease == msg.lease && r.msg.reply == msg.reply {
			h.failFlowMain(context.Canceled)
			if r.messageID != "" && r.outbox == h.currentOutbox() && r.msg.lease.owner == h.session {
				h.Interrupt()
			}
		}
	case flowMainReview:
		revise := h.pendingQueue.len() > 0
		if msg.accepted && !revise {
			msg.lease.bridge.mu.Lock()
			msg.lease.capture = false
			msg.lease.bridge.mu.Unlock()
		}
		replyFlowMain(msg, flowMainReply{revise: revise})
	default:
		if h.flowMainRequest != nil {
			replyFlowMain(msg, flowMainReply{err: errors.New("main Flow node already pending")})
			return
		}
		h.flowMainRequest = &flowMainRequest{msg: msg}
		h.startFlowMainNode()
	}
}

func (h *Host) failFlowMain(err error) {
	if r := h.flowMainRequest; r != nil {
		h.flowMainRequest = nil
		replyFlowMain(r.msg, flowMainReply{err: err})
	}
}

func (h *Host) startFlowMainNode() {
	r := h.flowMainRequest
	if r == nil || r.messageID != "" || h.streaming || h.compacting {
		return
	}
	if r.msg.lease != h.flowMainLease() || r.msg.ctx.Err() != nil {
		h.failFlowMain(errors.New("main Flow node retired"))
		return
	}
	prompt := r.msg.call.Prompt
	amendments := h.pendingQueue.drainTexts()
	if len(amendments) > 0 {
		h.refreshQueuePreview()
		prompt += "\n\nAdditional user instructions:\n" + strings.Join(amendments, "\n\n")
	}
	if !h.runUserPromptSubmitHook(prompt) {
		h.failFlowMain(errors.New("blocked by UserPromptSubmit hook"))
		return
	}
	for _, entry := range amendments {
		h.recordInputHistory(entry, true)
	}
	if err := h.ensureRuntime(); err != nil {
		h.failFlowMain(err)
		return
	}
	msg := h.reminders.PrepareInput(core.UserMessage(prompt, nil))
	r.messageID = msg.ID
	r.outbox = h.currentOutbox()
	if r.msg.call.OnExecution != nil {
		r.msg.call.OnExecution(flow.Execution{SessionID: r.msg.lease.owner.ID(), MessageID: msg.ID})
	}
	h.streaming = true
	h.view.Wait.Start("")
	h.refreshTracker()
	h.syncGroupState()
	h.engine.RequestRender()
	if err := h.runtime.SendInput(runtime.PendingInput{
		Message:   msg,
		FromUser:  true,
		Synthetic: true,
	}); err != nil {
		h.streaming = false
		h.view.Wait.Stop()
		h.syncGroupState()
		h.failFlowMain(err)
	}
}

func (h *Host) retireFlowMain() {
	if h.flowMain != nil {
		h.flowMain.bind(nil)
	}
	h.failFlowMain(errors.New("main session retired"))
}

func (h *Host) finishFlowMain(result core.Result, err error) bool {
	r := h.flowMainRequest
	if r == nil || r.messageID == "" || r.outbox != h.currentOutbox() || r.msg.lease.owner != h.session {
		return false
	}
	h.flowMainRequest = nil
	if err == nil && result.StopReason != core.StopEndTurn {
		err = fmt.Errorf("main writer stopped: %s", result.StopReason)
	}
	if err == nil {
		err = r.msg.ctx.Err()
	}
	replyFlowMain(r.msg, flowMainReply{
		output:       result.Content,
		err:          err,
		finalization: result.Finalization,
	})
	return true
}

// ── Flow scheduler configuration & /flow commands ───────────────────────────

func (h *Host) configureFlowScheduler(adapter *subagent.ExecutorAdapter) {
	if h.flows == nil {
		return
	}
	h.flows.SetSearchPaths(h.flowDirs())
	if adapter != nil {
		h.flows.SetExecutor(adapter)
	}
	if h.flowMain != nil && h.session != nil {
		h.flows.SetMainExecutor(h.flowMain.bind(h.session))
	}
}

func (h *Host) hasRunningFlow() bool {
	if h.tasks == nil {
		return false
	}
	for _, bg := range h.tasks.ListRunning() {
		if bg.GetStatus().Scheduler {
			return true
		}
	}
	return false
}

func (h *Host) savedFlowExists(name string) bool {
	if h.flows == nil {
		return false
	}
	for _, d := range h.flows.SavedDefinitions() {
		if d.Name == name {
			return true
		}
	}
	return false
}

func isFlowSubcommandShape(fields []string, saved func(string) bool) bool {
	n := len(fields)
	if n == 0 {
		return true
	}
	switch fields[0] {
	case "list":
		return n == 1
	case "show", "edit":
		return n == 2
	case "inspect":
		return n == 2 || (n == 3 && fields[2] == "--resume")
	case "stop", "new":
		return n <= 2
	case "from-skill":
		return n == 2 || n == 3
	case "run":
		if n < 2 || (saved != nil && saved(fields[1])) {
			return true
		}
		for _, kv := range fields[2:] {
			if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
				return false
			}
		}
		return true
	}
	return false
}

func (h *Host) handleFlowCommand(args string) {
	args = strings.TrimSpace(args)
	if args == "" {
		h.openFlowPanel()
		return
	}
	if h.flows != nil {
		h.flows.SetSearchPaths(h.flowDirs())
	}
	fields, err := command.SplitArguments(args)
	if err != nil || !isFlowSubcommandShape(fields, h.savedFlowExists) {
		h.generateFlowDraft(args)
		return
	}
	switch fields[0] {
	case "list":
		if h.flows != nil {
			saved := h.flows.SavedDefinitions()
			if len(saved) == 0 {
				h.addNotice(chat.NoticeInfo, "No saved flows. Describe a goal with /flow <goal>.\n\n"+flowCommandUsage)
				return
			}
		}
		h.openFlowPanel()
	case "show":
		if len(fields) != 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /flow show <name>")
			return
		}
		if h.flows != nil {
			if preview, err := h.flows.Preview(fields[1], h.viewportWidth()); err == nil {
				h.addNotice(chat.NoticeInfo, preview)
				return
			}
		}
		src, err := flow.ReadDefinition(fields[1], h.flowDirs()...)
		if err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Flow %s:\n%s", fields[1], src))
	case "stop":
		h.stopFlowCommand(fields[1:])
	case "run":
		h.runFlowCommand(fields[1:])
	case "inspect":
		h.inspectFlowCommand(fields[1:])
	case "new":
		name := "new-flow"
		if len(fields) == 2 {
			name = fields[1]
		}
		src := formatFlowTemplate(name, "work", "## work\nmode: explore\n\nComplete the request below and return the result:\n{{input}}\n")
		h.saveFlowDraftNotice(name, src)
	case "from-skill":
		if h.skills == nil {
			h.addNotice(chat.NoticeError, "Skill registry unavailable.")
			return
		}
		sk, ok := h.skills.Get(fields[1])
		if !ok || !sk.IsEnabled() {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Skill %q is missing or disabled.", fields[1]))
			return
		}
		name := strings.ReplaceAll(sk.FullName(), ":", "-")
		if len(fields) == 3 {
			name = fields[2]
		}
		section := fmt.Sprintf("## work\nmode: default\n\nUse the Skill tool to invoke %q for this request:\n{{input}}\n\nPreserve the skill's original order, constraints and resource paths.\n", sk.FullName())
		h.saveFlowDraftNotice(name, formatFlowTemplate(name, "work", section))
	case "edit":
		if h.flows == nil {
			h.addNotice(chat.NoticeError, "Flow scheduler unavailable.")
			return
		}
		src, err := h.flows.Definition(fields[1])
		if err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		path := filepath.Join(flow.DefinitionDir(confdir.Dir(h.cwd)), fields[1]+".md")
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Flow %s (%s):\n%s", fields[1], path, src))
	default:
		h.addNotice(chat.NoticeInfo, flowCommandUsage)
	}
}

func formatFlowTemplate(name, graph, sections string) string {
	return fmt.Sprintf("---\nname: %q\nmax_parallel: 1\n---\n\n```mermaid\nflowchart LR\n  %s\n```\n\n%s", name, graph, sections)
}

func (h *Host) saveFlowDraftNotice(name, src string) {
	if h.flows == nil {
		h.addNotice(chat.NoticeInfo, src)
		return
	}
	if err := h.flows.SaveDefinition(name, src, ""); err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to save flow %q: %v", name, err))
		return
	}
	path := filepath.Join(flow.DefinitionDir(confdir.Dir(h.cwd)), name+".md")
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Saved flow %s → %s\nRun with: /flow run %s input=\"...\"", name, path, name))
}

func (h *Host) runFlowCommand(args []string) {
	if len(args) < 1 {
		h.addNotice(chat.NoticeInfo, "Usage: /flow run <name> [key=value …]")
		return
	}
	if h.flows == nil {
		h.addNotice(chat.NoticeError, "Flow scheduler unavailable.")
		return
	}
	if h.provider == nil || h.currentModel == nil {
		h.addNotice(chat.NoticeWarning, noProviderMsg)
		h.openModelPicker()
		return
	}
	h.reconfigureAgentTool()

	name := args[0]
	inputs := map[string]string{}
	for _, kv := range args[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Invalid input %q: expected key=value", kv))
			return
		}
		inputs[k] = v
	}
	keys, err := h.flows.SavedInputNames(name)
	if err != nil {
		h.addNotice(chat.NoticeError, err.Error())
		return
	}
	var missing []string
	for _, k := range keys {
		if strings.TrimSpace(inputs[k]) == "" {
			missing = append(missing, k+"=...")
		}
	}
	if len(missing) > 0 {
		h.addNotice(chat.NoticeWarning, fmt.Sprintf("Flow %s requires inputs: /flow run %s %s", name, name, strings.Join(missing, " ")))
		return
	}
	runID, err := h.flows.Launch(name, inputs, h.viewportWidth())
	if err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to launch flow %s: %v", name, err))
		return
	}
	h.refreshTracker()
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Launched flow %s (run %s). Use /flow inspect %s or /flow stop %s.", name, runID, runID, runID))
}

func (h *Host) stopFlowCommand(args []string) {
	if h.tasks == nil {
		h.addNotice(chat.NoticeError, "Task manager unavailable.")
		return
	}
	if len(args) == 1 {
		if target, ok := h.tasks.Get(args[0]); ok && target.GetStatus().Scheduler {
			if !target.IsRunning() {
				h.addNotice(chat.NoticeInfo, fmt.Sprintf("Flow task %s has already finished.", args[0]))
				return
			}
			if err := target.Stop(); err != nil {
				h.addNotice(chat.NoticeError, err.Error())
				return
			}
			h.addNotice(chat.NoticeSuccess, "Stopping flow "+target.GetID()+".")
			return
		}
		if h.flows == nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Running flow %s not found.", args[0]))
			return
		}
		if err := h.flows.StopRun(args[0]); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Running flow %s not found: %v", args[0], err))
			return
		}
		h.addNotice(chat.NoticeSuccess, "Stopping flow run "+args[0]+".")
		return
	}
	var running []task.BackgroundTask
	for _, bg := range h.tasks.ListRunning() {
		if bg.GetStatus().Scheduler {
			running = append(running, bg)
		}
	}
	switch len(running) {
	case 0:
		h.addNotice(chat.NoticeInfo, "No running flows.")
	case 1:
		if err := running[0].Stop(); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.addNotice(chat.NoticeSuccess, "Stopping flow "+running[0].GetID()+".")
	default:
		ids := make([]string, 0, len(running))
		for _, bg := range running {
			ids = append(ids, bg.GetID())
		}
		sort.Strings(ids)
		h.addNotice(chat.NoticeInfo, "Several flows are running. Choose one: /flow stop <task-id>\n  "+strings.Join(ids, "\n  "))
	}
}

func (h *Host) inspectFlowCommand(args []string) {
	if h.flows == nil || len(args) == 0 {
		h.addNotice(chat.NoticeInfo, "Usage: /flow inspect <run-id|task-id> [--resume]")
		return
	}
	id := args[0]
	if len(args) == 2 && args[1] == "--resume" {
		if h.provider == nil || h.currentModel == nil {
			h.addNotice(chat.NoticeWarning, noProviderMsg)
			return
		}
		h.reconfigureAgentTool()
		if _, err := h.flows.ResumeRun(id, "", h.viewportWidth()); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to resume flow %s: %v", id, err))
			return
		}
		h.refreshTracker()
		h.addNotice(chat.NoticeSuccess, "Resumed flow "+id+".")
		return
	}
	snap, err := h.flows.GetRun(id)
	if err != nil {
		h.addNotice(chat.NoticeError, err.Error())
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Flow %s · %s (%s)\n", snap.Name, snap.ID, snap.Status)
	ids := make([]string, 0, len(snap.Nodes))
	for nodeID := range snap.Nodes {
		ids = append(ids, nodeID)
	}
	sort.Strings(ids)
	for _, nodeID := range ids {
		cp := snap.Nodes[nodeID]
		fmt.Fprintf(&b, "  • %s [%s]", nodeID, cp.Status)
		if cp.Error != "" {
			fmt.Fprintf(&b, " — %s", cp.Error)
		}
		b.WriteByte('\n')
	}
	h.addNotice(chat.NoticeInfo, strings.TrimRight(b.String(), "\n"))
}

func (h *Host) generateFlowDraft(goal string) {
	if h.provider == nil || h.currentModel == nil {
		h.addNotice(chat.NoticeWarning, noProviderMsg)
		h.openModelPicker()
		return
	}
	catalog := ""
	if h.subagents != nil {
		catalog = h.subagents.AgentCatalog()
	}
	resolved, rerr := h.resolveSlot(setting.SlotUtilityFlow)
	if rerr != nil || resolved.Provider == nil || resolved.ModelID == "" {
		if rerr != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Flow draft model unavailable: %v", rerr))
			return
		}
		h.addNotice(chat.NoticeWarning, noProviderMsg)
		h.openModelPicker()
		return
	}
	provider, modelID, effort := resolved.Provider, resolved.ModelID, resolved.ThinkingEffort
	owner := h.session
	prompt := flow.AuthoringPrompt(catalog, goal)
	h.addNotice(chat.NoticeInfo, "Drafting flow blueprint for: "+goal)

	parentCtx := h.sessionBackgroundContext()
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 2*time.Minute)
		defer cancel()
		var scope *session.Completion
		if owner != nil {
			scope = owner.Completion(session.PurposeFlow)
		}
		resp, err := aside.Complete(ctx, provider, llm.CompletionOptions{
			Model:          modelID,
			Messages:       []core.Message{core.UserMessage(prompt, nil)},
			MaxTokens:      2048,
			ThinkingEffort: effort,
		}, scope)
		if scope != nil {
			if err == nil {
				_ = scope.Finish(context.Background())
			} else {
				_ = scope.Close()
			}
		}
		h.engine.Update(func() {
			if owner != h.session {
				return
			}
			if err != nil {
				h.addNotice(chat.NoticeError, fmt.Sprintf("Flow draft failed: %v", err))
				return
			}
			draft := flow.UnwrapDraft(resp.Content.Text())
			if strings.TrimSpace(draft) == "" {
				h.addNotice(chat.NoticeError, "Flow draft returned empty blueprint.")
				return
			}
			h.addNotice(chat.NoticeSuccess, "Generated flow blueprint:\n"+draft)
		})
	}()
}

func (h *Host) viewportWidth() int {
	if h.termSize.Width > 0 {
		return h.termSize.Width
	}
	return 100
}

// flowSuggestionsForHost generates dynamic /flow subcommand, saved flow name,
// and template input (key=) suggestions matching tuilegacy/command_suggestions.go.
func (h *Host) flowSuggestionsForHost(args string) []chat.CommandSuggestion {
	sub, rest, hasSub := strings.Cut(args, " ")
	if !hasSub {
		var out []chat.CommandSuggestion
		for _, s := range []struct{ verb, desc string }{
			{"list", "List saved flows"},
			{"show", "Preview a saved flow graph"},
			{"run", "Run a saved flow [key=value…]"},
			{"stop", "Stop a running flow"},
			{"inspect", "Inspect or resume a flow run"},
			{"edit", "View or edit a saved flow"},
			{"new", "Create a new flow template"},
			{"from-skill", "Create a flow from an enabled skill"},
		} {
			if strings.HasPrefix(s.verb, sub) {
				out = append(out, chat.CommandSuggestion{Name: "/flow " + s.verb, Description: s.desc})
			}
		}
		return out
	}
	if h.flows == nil {
		return nil
	}
	h.flows.SetSearchPaths(h.flowDirs())
	switch sub {
	case "show", "edit":
		return flowNameSuggestions(h.flows, sub, rest)
	case "run":
		name, inputs, hasInputs := strings.Cut(rest, " ")
		if !hasInputs {
			return flowNameSuggestions(h.flows, "run", name)
		}
		return flowInputSuggestions(h.flows, name, inputs)
	case "stop", "inspect":
		runs, err := h.flows.Runs()
		if err != nil {
			return nil
		}
		var out []chat.CommandSuggestion
		for _, r := range runs {
			if strings.HasPrefix(r.ID, rest) {
				out = append(out, chat.CommandSuggestion{
					Name:        "/flow " + sub + " " + r.ID,
					Description: fmt.Sprintf("%s · %s", r.Name, r.Status),
				})
			}
		}
		return out
	}
	return nil
}

func flowNameSuggestions(svc *flow.Scheduler, sub, partial string) []chat.CommandSuggestion {
	var out []chat.CommandSuggestion
	for _, d := range svc.SavedDefinitions() {
		if strings.HasPrefix(d.Name, partial) {
			out = append(out, chat.CommandSuggestion{
				Name:        "/flow " + sub + " " + d.Name,
				Description: d.Description,
			})
		}
	}
	return out
}

func flowInputSuggestions(svc *flow.Scheduler, name, rest string) []chat.CommandSuggestion {
	keys, err := svc.SavedInputNames(name)
	if err != nil || len(keys) == 0 {
		return nil
	}
	i := strings.LastIndex(rest, " ")
	done, partial := rest[:i+1], rest[i+1:]
	used := map[string]bool{}
	for _, field := range strings.Fields(done) {
		if k, _, ok := strings.Cut(field, "="); ok {
			used[k] = true
		}
	}
	var out []chat.CommandSuggestion
	for _, k := range keys {
		label := "/flow run " + name + " " + done + k + "="
		if !used[k] && strings.HasPrefix(k+"=", partial) && !slices.ContainsFunc(out, func(s chat.CommandSuggestion) bool { return s.Name == label }) {
			out = append(out, chat.CommandSuggestion{
				Name:        label,
				Description: "Flow input parameter",
			})
		}
	}
	return out
}
