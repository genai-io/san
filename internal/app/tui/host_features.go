package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/flow"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/reflect/recap"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/setting/trust"
)

const btwSystemInstructions = `<system-reminder>This is a side question from the user. Answer it directly in a single response from what this conversation already holds.
- You are a separate, one-off answer: the main work is not interrupted and continues on its own, and there is no follow-up turn.
- Answer only this question. Requests earlier in the conversation are the main agent's to carry out, not yours.
- You cannot use tools here, and nothing written as a tool call runs. If answering needs reading files, running commands or searching, say it can't be checked from a side question and suggest asking in the main conversation.
- If you don't know, say so; never promise to look it up.
</system-reminder>`

func (h *Host) buildLLMClient() *llm.Client {
	if h.provider == nil || h.currentModel == nil {
		return nil
	}
	var maxTokens int
	if h.store != nil {
		_, maxOut := h.store.CachedModelLimitsForProvider(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID)
		maxTokens = llm.OutputCap(maxOut)
	}
	return llm.NewClient(h.provider, h.currentModel.ModelID, maxTokens)
}

func (h *Host) activeMessages() []core.Message {
	if h.runtime != nil && h.runtime.Active() {
		if msgs := h.runtime.Messages(); len(msgs) > 0 {
			return msgs
		}
	}
	if h.session != nil {
		snap := h.session.Snapshot()
		return snap.Messages()
	}
	return nil
}

// ── /context ────────────────────────────────────────────────────────────────

func (h *Host) handleContextCommand(args string) {
	if sub, rest, _ := strings.Cut(strings.TrimSpace(args), " "); sub == "limit" {
		h.handleContextLimit(rest)
		return
	}
	rendered := oldchat.RenderContextUsage(h.contextUsage())
	h.addNotice(chat.NoticeInfo, rendered)
}

func (h *Host) handleContextLimit(args string) {
	if h.store == nil || h.currentModel == nil {
		h.addNotice(chat.NoticeWarning, "No model selected. Use /models to select a model first.")
		return
	}
	args = strings.TrimSpace(args)
	if args == "reset" {
		if err := h.store.ClearContextLimit(h.currentModel.ModelID); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.refreshStatus()
		h.addNotice(chat.NoticeSuccess, "Cleared context limit override for "+h.currentModel.ModelID+".")
		return
	}
	var window, output int
	if _, err := fmt.Sscanf(args, "%d %d", &window, &output); err != nil || window <= 0 || output <= 0 {
		h.addNotice(chat.NoticeInfo, "Usage:\n  /context limit <window> <output>  override the current model's context window and max output\n  /context limit reset              drop the override")
		return
	}
	if output >= window {
		h.addNotice(chat.NoticeWarning, "Max output must be smaller than the context window.")
		return
	}
	if err := h.store.SetContextLimit(h.currentModel.ModelID, window, output); err != nil {
		h.addNotice(chat.NoticeError, err.Error())
		return
	}
	h.refreshStatus()
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("%s: window %s · max output %s · safe prompt budget %s",
		h.currentModel.ModelID,
		widgets.FormatTokenCount(window),
		widgets.FormatTokenCount(output),
		widgets.FormatTokenCount(llm.ContextBudget(window, output)),
	))
}

// ── /compact ────────────────────────────────────────────────────────────────

func (h *Host) handleCompactCommand(args string) {
	if h.provider == nil || h.currentModel == nil {
		h.addNotice(chat.NoticeWarning, input.NoProviderMsg)
		return
	}
	if h.streaming {
		h.addNotice(chat.NoticeWarning, "Cannot compact while streaming.")
		return
	}
	if h.compacting {
		h.addNotice(chat.NoticeInfo, "Compaction is already in progress.")
		return
	}
	client := h.buildLLMClient()
	native := h.activeMessages()
	msgs := client.RequestMessages(native)
	if len(msgs) < core.MinMessagesToCompact {
		h.addNotice(chat.NoticeInfo, "Not enough conversation history to compact.")
		return
	}

	var completion *session.Completion
	if h.session != nil {
		completion = h.session.Completion(session.PurposeCompaction)
	}
	var promptText string
	if h.settings != nil {
		promptText = h.settings.Compaction().PromptText()
	}
	compactCtx, compactCancel := context.WithCancel(context.Background())
	req := runtime.CompactRequest{
		Ctx:          compactCtx,
		Client:       client,
		Messages:     msgs,
		SummaryFocus: strings.TrimSpace(args),
		PromptText:   promptText,
		Trigger:      "manual",
		Completion:   completion,
	}
	h.compacting = true
	h.compactCancel = compactCancel
	h.layout.Wait.Start("Compacting context…")
	h.engine.RequestRender()

	owner := h.session
	go func() {
		res := req.Run()
		h.engine.Update(func() {
			compactCancel()
			h.compactCancel = nil
			h.compacting = false
			h.layout.Wait.Stop()
			if res.Err != nil {
				if res.Completion != nil {
					_ = res.Completion.Close()
				}
				if !errors.Is(res.Err, context.Canceled) {
					h.addNotice(chat.NoticeError, fmt.Sprintf("Compaction failed: %v", res.Err))
				}
				return
			}
			if owner != h.session {
				if res.Completion != nil {
					_ = res.Completion.Close()
				}
				return
			}
			if h.runtime != nil && h.runtime.Active() && res.Completion != nil {
				if accepted, err := h.runtime.Compact(res.Completion.Compaction(res.Summary)); err != nil {
					_ = res.Completion.Close()
					h.addNotice(chat.NoticeError, fmt.Sprintf("Compaction apply failed: %v", err))
					return
				} else if accepted {
					return
				}
			}
			if owner != nil && res.Completion != nil {
				if summary, info, err := runtime.RecordManualCompaction(owner, res); err == nil {
					if h.runtime != nil {
						h.runtime.SetMessages([]core.Message{summary})
					}
					runtime.PostCompact(info, h.hooks, h.reminders, h.fileCache, nil)
					h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Compacted %d messages.", res.OriginalCount))
					return
				}
				_ = res.Completion.Close()
			}
			h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Compacted %d messages:\n%s", res.OriginalCount, res.Summary))
		})
	}()
}

// ── /btw & /recap ───────────────────────────────────────────────────────────

func (h *Host) handleBtwCommand(args string) {
	question := strings.Join(strings.Fields(strings.TrimSpace(args)), " ")
	if question == "" {
		if h.layout != nil && h.layout.Composer != nil {
			h.layout.Composer.SetText("/btw ")
		}
		h.showToast("Ask a side question without interrupting the main turn")
		return
	}
	client := h.buildLLMClient()
	if client == nil {
		h.addNotice(chat.NoticeWarning, input.NoProviderMsg)
		return
	}
	var sysPrompt string
	var schemas []core.ToolSchema
	if h.runtime != nil && h.runtime.System() != nil {
		sysPrompt = h.runtime.System().Prompt()
		if tools := h.runtime.Tools(); tools != nil {
			schemas = tools.Schemas()
		}
	}
	owner := h.session
	snap := aside.NewSnapshot(aside.SnapshotOptions{
		Client:   client,
		System:   sysPrompt,
		Tools:    schemas,
		Messages: h.activeMessages(),
		Owner:    owner,
		Purpose:  session.PurposeBtw,
	}, btwSystemInstructions, question)

	note := chat.NewSideNote(question)
	h.activeSideNotes = append(h.activeSideNotes, note)
	h.layout.Document.Add(note)
	h.layout.Transcript.ScrollToEnd()
	h.engine.RequestRender()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		resp, err := snap.Complete(ctx)
		rec := snap.Recording()
		answer := ""
		isErr := false
		if err != nil {
			answer = "Error: " + err.Error()
			isErr = true
		} else if txt := strings.TrimSpace(resp.Content.Text()); txt != "" {
			answer = txt
		} else if calls := resp.Content.ToolCalls(); len(calls) > 0 {
			answer = fmt.Sprintf("(The model tried to call %s instead of answering. Ask in the main conversation.)", calls[0].Name)
		} else {
			answer = "(No answer.)"
		}
		h.engine.Update(func() {
			if idx := slices.Index(h.activeSideNotes, note); idx >= 0 {
				h.activeSideNotes = slices.Delete(h.activeSideNotes, idx, idx+1)
			}
			if owner != h.session {
				_ = rec.Close()
				return
			}
			_ = aside.FinishChange(context.Background(), rec, oldchat.SideNotice(question, answer), nil)
			note.SetAnswer(answer, isErr)
			h.engine.RequestRender()
		})
	}()
}

func (h *Host) handleRecapCommand() {
	client := h.buildLLMClient()
	if client == nil {
		h.addNotice(chat.NoticeWarning, input.NoProviderMsg)
		return
	}
	msgs := h.activeMessages()
	if len(msgs) == 0 {
		h.addNotice(chat.NoticeInfo, "Nothing to recap yet.")
		return
	}
	var sysPrompt string
	if h.runtime != nil && h.runtime.System() != nil {
		sysPrompt = h.runtime.System().Prompt()
	}
	goal := strings.TrimSpace(h.autoPilot.ActiveMission())
	prompt := recap.Instructions("", goal)
	owner := h.session
	snap := aside.NewSnapshot(aside.SnapshotOptions{
		Client:   client,
		System:   sysPrompt,
		Messages: msgs,
		Owner:    owner,
		Purpose:  session.PurposeRecap,
	}, prompt)

	notice := h.addNotice(chat.NoticeInfo, "Generating session recap…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		resp, err := snap.Complete(ctx)
		rec := snap.Recording()
		h.engine.Update(func() {
			if owner != h.session {
				_ = rec.Close()
				return
			}
			if err != nil {
				_ = rec.Close()
				h.updateNotice(notice, chat.NoticeError, fmt.Sprintf("Recap failed: %v", err))
				return
			}
			text := strings.TrimSpace(resp.Content.Text())
			if text == "" {
				text = "(No recap generated.)"
			}
			_ = aside.FinishChange(context.Background(), rec, "/recap \n\n"+text, nil)
			h.layout.Document.Remove(notice)
			h.layout.Document.Add(chat.NewRecapNotice("", text))
			if h.layout.Transcript.FollowingEnd() {
				h.layout.Transcript.ScrollToEnd()
			}
			h.engine.RequestRender()
		})
	}()
}

// ── /quota ──────────────────────────────────────────────────────────────────

func (h *Host) handleQuotaCommand(args string) {
	if strings.TrimSpace(args) != "" {
		h.addNotice(chat.NoticeInfo, "Usage: /quota")
		return
	}
	if h.currentModel == nil {
		h.addNotice(chat.NoticeInfo, "No subscription quota available for the current model.")
		return
	}
	if h.usesCopilot() {
		notice := h.addNotice(chat.NoticeInfo, "Fetching Copilot quota…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), quotaFetchTimeout)
			defer cancel()
			q, err := h.fetchCopilotQuota(ctx)
			h.engine.Update(func() {
				now := time.Now()
				h.applyCopilotQuotaResult(q, err, now)
				if err != nil {
					h.updateNotice(notice, chat.NoticeWarning, fmt.Sprintf("Copilot quota unavailable: %v", err))
					return
				}
				summary := formatCopilotQuota(q, now)
				kind := chat.NoticeSuccess
				if summary == "Copilot quota unavailable" || summary == "Copilot quota unknown" {
					kind = chat.NoticeWarning
				}
				h.updateNotice(notice, kind, summary)
			})
		}()
		return
	}
	if h.usesChatGPTSubscription() {
		notice := h.addNotice(chat.NoticeInfo, "Fetching ChatGPT subscription quota…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), quotaFetchTimeout)
			defer cancel()
			u, err := h.fetchChatGPTUsage(ctx)
			h.engine.Update(func() {
				now := time.Now()
				h.applyChatGPTUsageResult(u, err, now, false)
				if err != nil {
					h.updateNotice(notice, chat.NoticeWarning, fmt.Sprintf("ChatGPT limits unavailable: %v", err))
					return
				}
				summary := formatCodexUsageSummary(u, now)
				kind := chat.NoticeSuccess
				if summary == "ChatGPT limits unknown" {
					kind = chat.NoticeWarning
				}
				h.updateNotice(notice, kind, summary)
			})
		}()
		return
	}
	h.addNotice(chat.NoticeInfo, "No subscription quota available for the current model.")
}

// ── /think ──────────────────────────────────────────────────────────────────

func (h *Host) handleThinkCommand(args string) {
	if h.provider == nil || h.currentModel == nil || h.store == nil {
		h.addNotice(chat.NoticeWarning, "No active model to adjust thinking effort.")
		return
	}
	efforts := llm.ThinkingEffortsForModel(h.provider, h.store, h.currentModel)
	if len(efforts) == 0 {
		h.addNotice(chat.NoticeInfo, "Current model does not expose configurable thinking efforts.")
		return
	}
	arg := strings.TrimSpace(strings.ToLower(args))
	if arg == "" || arg == "toggle" {
		h.CycleThinkingEffort()
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Thinking effort: %s", h.thinkingEffort))
		return
	}
	if arg == "off" && !slices.ContainsFunc(efforts, func(e string) bool { return strings.EqualFold(e, "off") }) &&
		slices.ContainsFunc(efforts, func(e string) bool { return strings.EqualFold(e, "none") }) {
		arg = "none"
	}
	for _, allowed := range efforts {
		if strings.EqualFold(arg, allowed) {
			h.thinkingEffort = allowed
			_ = h.store.SetThinkingEffort(h.currentModel.ModelID, allowed)
			h.refreshStatus()
			h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Thinking effort set to %s", allowed))
			return
		}
	}
	h.addNotice(chat.NoticeInfo, fmt.Sprintf("Usage: /think [%s]", strings.Join(efforts, "|")))
}

// ── /init & /trust ──────────────────────────────────────────────────────────

func (h *Host) handleInitCommand(args string) {
	res, err := input.HandleInitCommand(h.cwd, args)
	if err != nil {
		h.addNotice(chat.NoticeError, err.Error())
		return
	}
	if res != "" {
		h.addNotice(chat.NoticeInfo, res)
	}
}

func (h *Host) handleTrustCommand() {
	key := setting.TrustKey(h.cwd)
	if setting.IsWorkspaceTrusted(h.cwd) {
		h.addNotice(chat.NoticeInfo, key+" is already trusted.")
		return
	}
	findings := trust.Findings(h.cwd)
	if err := setting.TrustWorkspace(h.cwd); err != nil {
		h.addNotice(chat.NoticeError, "Failed to trust "+key+": "+err.Error())
		return
	}
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	if h.personas != nil {
		h.personas.Reload()
	}
	h.reloadPlugins()
	h.refreshMemoryContext(h.cwd, "trust")
	if len(findings) == 0 {
		h.addNotice(chat.NoticeSuccess, "Trusted "+key+".")
		return
	}
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Trusted %s. Now on:\n- %s", key, strings.Join(findings, "\n- ")))
}

// ── /goal ───────────────────────────────────────────────────────────────────

func (h *Host) handleGoalCommand(args string) {
	goal := strings.TrimSpace(args)
	if strings.EqualFold(goal, "clear") {
		h.clearGoal()
		return
	}
	if goal == "" {
		if cur := strings.TrimSpace(h.autoPilot.Mission); cur == "" {
			h.addNotice(chat.NoticeInfo, "No goal set. /goal <what to achieve> — autopilot drives until it's done.")
		} else {
			h.addNotice(chat.NoticeInfo, "Goal: "+cur+" (/goal clear to stand down)")
		}
		return
	}
	h.startGoal(goal)
}

// ── /loop ───────────────────────────────────────────────────────────────────

const loopUsageText = "Usage:\n" +
	"  /loop [interval] <prompt>       schedule a recurring prompt (e.g. /loop 5m check build)\n" +
	"  /loop once <interval> <prompt>  schedule a one-shot prompt\n" +
	"  /loop list                      open scheduled loop jobs\n" +
	"  /loop delete <job-id|all>       cancel scheduled loop job(s)"

func (h *Host) handleLoopCommand(args string) {
	if h.cron == nil {
		h.addNotice(chat.NoticeWarning, "Loop scheduler unavailable.")
		return
	}
	args = strings.TrimSpace(args)
	if args == "" {
		if len(h.cron.List()) > 0 {
			h.openLoopPanel()
		} else {
			h.addNotice(chat.NoticeInfo, loopUsageText)
		}
		return
	}
	fields := strings.Fields(args)
	switch strings.ToLower(fields[0]) {
	case "list", "ls":
		h.openLoopPanel()
		return
	case "delete", "del", "rm", "remove", "cancel":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /loop delete <job-id|all>")
			return
		}
		if strings.EqualFold(fields[1], "all") {
			jobs := h.cron.List()
			for _, j := range jobs {
				_ = h.cron.Delete(j.ID)
			}
			h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Cancelled %d scheduled task(s).", len(jobs)))
			return
		}
		if err := h.cron.Delete(fields[1]); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Cancelled scheduled task %s.", fields[1]))
		return
	}
	if strings.HasPrefix(strings.ToLower(args), "once ") {
		parsed, err := cron.ParseLoopOnceCommand(strings.TrimSpace(args[5:]), time.Now())
		if err != nil {
			h.addNotice(chat.NoticeInfo, loopUsageText)
			return
		}
		job, err := h.cron.CreateLoop(parsed)
		if err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Scheduled one-shot task %s (%s).%s", job.ID, parsed.Human, parsed.Note))
		return
	}
	parsed, err := cron.ParseLoopCommand(args, time.Now())
	if err != nil {
		h.addNotice(chat.NoticeInfo, loopUsageText)
		return
	}
	job, err := h.cron.CreateLoop(parsed)
	if err != nil {
		h.addNotice(chat.NoticeError, err.Error())
		return
	}
	schedule := parsed.Human
	if parsed.Cron != "" {
		schedule += fmt.Sprintf(", cron `%s`", parsed.Cron)
	}
	h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Scheduled recurring task %s (%s).%s Executing now.", job.ID, schedule, parsed.Note))
	h.submitOrQueue(parsed.Prompt)
}

// ── /group ──────────────────────────────────────────────────────────────────

const groupUsageText = "Usage:\n" +
	"  /group                                                   open group panel\n" +
	"  /group members                                           who is in your group\n" +
	"  /group list                                              every group\n" +
	"  /group join [group] [--as NAME] [--role TEXT] [--hold]   join or create a group\n" +
	"  /group leave                                             leave your group\n" +
	"  /group hold on|off                                       hold incoming messages\n" +
	"  /group kick <member>                                     remove a member\n" +
	"  /group disband <group>                                   remove a group"

func (h *Host) handleGroupCommand(args string) {
	args = strings.TrimSpace(args)
	if args == "" {
		h.openGroupPanel()
		return
	}
	fields, err := command.SplitArguments(args)
	if err != nil || len(fields) == 0 {
		h.addNotice(chat.NoticeInfo, groupUsageText)
		return
	}
	switch strings.ToLower(fields[0]) {
	case "members":
		if listing := group.Listing(); listing != "" {
			h.addNotice(chat.NoticeInfo, listing)
		} else {
			h.addNotice(chat.NoticeInfo, "Not in a group. Use /group join to join one.")
		}
	case "list":
		h.addNotice(chat.NoticeInfo, group.GroupsListing())
	case "join":
		h.handleGroupJoin(fields[1:])
	case "leave":
		g, _ := group.Current()
		if err := group.Leave(); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.reconcileGroupMembership()
		h.stopGroupPolling()
		h.deliverGroupReminder("Left group "+g+".", "You left group "+g+group.NoSendMessage)
	case "hold":
		if len(fields) != 2 || (fields[1] != "on" && fields[1] != "off") {
			h.addNotice(chat.NoticeInfo, "Usage: /group hold on|off")
			return
		}
		if err := group.SetHold(fields[1] == "on"); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.reconcileGroupMembership()
		h.addNotice(chat.NoticeSuccess, "Group message hold: "+fields[1])
	case "kick":
		if len(fields) != 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /group kick <member>")
			return
		}
		if err := group.Kick(strings.TrimPrefix(fields[1], "@")); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.addNotice(chat.NoticeSuccess, "Removed "+fields[1]+" from group.")
	case "disband":
		if len(fields) != 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /group disband <group>")
			return
		}
		if err := group.Disband(fields[1]); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.reconcileGroupMembership()
		h.addNotice(chat.NoticeSuccess, "Disbanded group "+fields[1]+".")
	default:
		h.resolveGroupControl(args)
	}
}

func (h *Host) handleGroupJoin(args []string) {
	grpName, asName, role, hold := parseGroupJoinArgs(args)
	if asName == "" {
		asName, _ = group.Fallback("", h.cwd)
		asName = group.FreeName(grpName, asName)
	}
	sessID := h.sessionID()
	mem, err := group.Join(grpName, group.Member{
		Name:      asName,
		Role:      role,
		SessionID: sessID,
		Cwd:       h.cwd,
		PID:       os.Getpid(),
		Hold:      hold,
		State:     group.Idle,
	})
	if err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to join group: %v", err))
		return
	}
	h.reconcileGroupMembership()
	h.startGroupPolling()
	h.syncGroupState()
	h.deliverGroupReminder(
		fmt.Sprintf("Joined group %s as @%s", grpName, mem.Name),
		fmt.Sprintf("You joined group %s as @%s.", grpName, mem.Name),
	)
}

// ── /flow ───────────────────────────────────────────────────────────────────

func (h *Host) flowDirs() []string {
	var dirs []string
	if h.cwd != "" {
		dirs = append(dirs, flow.DefinitionDir(confdir.Dir(h.cwd)))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, flow.DefinitionDir(confdir.Dir(home)))
	}
	return dirs
}

// ── /tree, /memory, /reflect, /mcp, /plugin subcommand dispatch ─────────────

func (h *Host) handleTreeCommand(args string) {
	args = strings.TrimSpace(args)
	if args == "" {
		h.openTreePanel()
		return
	}
	sub, rest, _ := strings.Cut(args, " ")
	if sub == "label" {
		if h.session == nil {
			h.addNotice(chat.NoticeWarning, "No active session.")
			return
		}
		head := h.session.Head()
		if head == 0 {
			h.addNotice(chat.NoticeInfo, "No committed node to label yet.")
			return
		}
		label := strings.TrimSpace(rest)
		if strings.EqualFold(label, "clear") {
			label = ""
		}
		patch := session.ClearField[string]()
		if label != "" {
			patch = session.SetField(label)
		}
		if err := h.session.SetAttrs(context.Background(), session.AttrsPatch{
			Labels: map[uint64]session.PatchField[string]{head: patch},
		}); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to label node #%d: %v", head, err))
			return
		}
		if label == "" {
			h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Cleared label on node #%d.", head))
		} else {
			h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Labeled node #%d as %q.", head, label))
		}
		return
	}
	h.addNotice(chat.NoticeInfo, "Usage: /tree  or  /tree label <name>")
}

func (h *Host) handleMemoryCommand(args string) {
	raw := strings.TrimSpace(args)
	fields := strings.Fields(strings.ToLower(raw))
	sub := ""
	if len(fields) > 0 {
		sub = fields[0]
	}
	switch sub {
	case "", "browse", "list", "show":
		h.openMemoryPanel()
	case "on", "off":
		if h.settings == nil {
			h.addNotice(chat.NoticeWarning, "Settings unavailable.")
			return
		}
		on := sub == "on"
		if err := setting.SaveAutoMemory(h.cwd, on, setting.ScopeUser); err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		_ = h.settings.Reload(h.cwd)
		h.agentReloadPending = true
		h.addNotice(chat.NoticeSuccess, "Auto Memory "+sub+".")
	case "edit":
		scope := "project"
		if len(fields) > 1 {
			scope = fields[1]
		}
		paths := system.GetAllMemoryPaths(h.cwd)
		target := paths.Local
		switch scope {
		case "global", "user":
			target = paths.Global
		case "local":
			target = paths.Local
		default:
			if p := system.FindNearestMemoryFile(paths.Project); p != "" {
				target = p
			} else if len(paths.Project) > 0 {
				target = paths.Project[0]
			}
		}
		if editor := os.Getenv("VISUAL"); editor != "" {
			h.addNotice(chat.NoticeInfo, fmt.Sprintf("Edit %s memory file:\n  %s %s", scope, editor, target))
		} else if editor := os.Getenv("EDITOR"); editor != "" {
			h.addNotice(chat.NoticeInfo, fmt.Sprintf("Edit %s memory file:\n  %s %s", scope, editor, target))
		} else {
			h.addNotice(chat.NoticeInfo, fmt.Sprintf("Memory file (%s): %s", scope, target))
		}
	default:
		paths := system.GetAllMemoryPaths(h.cwd)
		var b strings.Builder
		b.WriteString("Memory files:\n")
		b.WriteString("  Global:  " + paths.Global + "\n")
		if p := system.FindNearestMemoryFile(paths.Project); p != "" {
			b.WriteString("  Project: " + p + "\n")
		} else if len(paths.Project) > 0 {
			b.WriteString("  Project: " + paths.Project[0] + " (not created)\n")
		}
		b.WriteString("  Local:   " + paths.Local)
		h.addNotice(chat.NoticeInfo, b.String())
	}
}

func (h *Host) handleReflectCommand(args string) {
	switch strings.TrimSpace(strings.ToLower(args)) {
	case "":
		h.openReflectPanel()
	case "memory":
		h.triggerManualMemoryUpdate()
	default:
		h.addNotice(chat.NoticeInfo, "Usage: /reflect [memory]")
	}
}

func (h *Host) handleMCPCommand(args string) {
	args = strings.TrimSpace(args)
	if args == "" || args == "list" {
		h.openMCPPanel()
		return
	}
	fields := strings.Fields(args)
	if h.mcp == nil {
		h.addNotice(chat.NoticeWarning, "MCP service unavailable.")
		return
	}
	switch strings.ToLower(fields[0]) {
	case "connect":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /mcp connect <server>")
			return
		}
		name := fields[1]
		notice := h.addNotice(chat.NoticeInfo, "Connecting MCP server "+name+"…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := h.mcp.Connect(ctx, name)
			h.engine.Update(func() {
				if err != nil {
					h.updateNotice(notice, chat.NoticeError, fmt.Sprintf("MCP connect %s failed: %v", name, err))
				} else {
					h.agentReloadPending = true
					h.updateNotice(notice, chat.NoticeSuccess, "Connected MCP server "+name)
				}
			})
		}()
	case "disconnect":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /mcp disconnect <server>")
			return
		}
		h.mcp.Disconnect(fields[1])
		h.agentReloadPending = true
		h.addNotice(chat.NoticeSuccess, "Disconnected MCP server "+fields[1])
	case "reconnect":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /mcp reconnect <server>")
			return
		}
		name := fields[1]
		h.mcp.Disconnect(name)
		notice := h.addNotice(chat.NoticeInfo, "Reconnecting MCP server "+name+"…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := h.mcp.Connect(ctx, name)
			h.engine.Update(func() {
				if err != nil {
					h.updateNotice(notice, chat.NoticeError, fmt.Sprintf("MCP reconnect %s failed: %v", name, err))
				} else {
					h.agentReloadPending = true
					h.updateNotice(notice, chat.NoticeSuccess, "Reconnected MCP server "+name)
				}
			})
		}()
	case "remove":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /mcp remove <server>")
			return
		}
		if err := h.mcp.RemoveServer(fields[1]); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to remove MCP server %s: %v", fields[1], err))
			return
		}
		h.agentReloadPending = true
		h.addNotice(chat.NoticeSuccess, "Removed MCP server "+fields[1])
	case "get":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /mcp get <server>")
			return
		}
		cfg, ok := h.mcp.Config(fields[1])
		if !ok {
			h.addNotice(chat.NoticeWarning, "MCP server not found: "+fields[1])
			return
		}
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("MCP %s: command=%q url=%q", fields[1], cfg.Command, cfg.URL))
	default:
		h.openMCPPanel()
	}
}

func (h *Host) handlePluginCommand(args string) {
	args = strings.TrimSpace(args)
	if args == "" || args == "list" {
		h.openPluginPanel()
		return
	}
	fields := strings.Fields(args)
	if h.plugins == nil {
		h.addNotice(chat.NoticeWarning, "Plugin registry unavailable.")
		return
	}
	switch strings.ToLower(fields[0]) {
	case "enable", "disable":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /plugin "+fields[0]+" <name>")
			return
		}
		p, ok := h.plugins.Get(fields[1])
		if !ok {
			h.addNotice(chat.NoticeWarning, "Plugin not found: "+fields[1])
			return
		}
		var err error
		if strings.EqualFold(fields[0], "enable") {
			err = h.plugins.Enable(p.FullName(), p.Scope)
		} else {
			err = h.plugins.Disable(p.FullName(), p.Scope)
		}
		if err != nil {
			h.addNotice(chat.NoticeError, err.Error())
			return
		}
		h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Updated plugin %s (run /reload-plugins to apply).", p.FullName()))
	case "info":
		if len(fields) < 2 {
			h.addNotice(chat.NoticeInfo, "Usage: /plugin info <name>")
			return
		}
		p, ok := h.plugins.Get(fields[1])
		if !ok {
			h.addNotice(chat.NoticeWarning, "Plugin not found: "+fields[1])
			return
		}
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("%s v%s [%s]\n%s\nPath: %s",
			p.FullName(), p.Manifest.Version, p.Scope, p.Manifest.Description, filepath.Clean(p.Path)))
	default:
		h.openPluginPanel()
	}
}
