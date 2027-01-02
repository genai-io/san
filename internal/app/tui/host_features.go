package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/plugin"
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
		if maxOut := h.store.EffectiveMaxOutput(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID); maxOut > 0 {
			maxTokens = llm.OutputCap(maxOut)
		}
	}
	c := llm.NewClient(h.provider, h.currentModel.ModelID, maxTokens)
	c.SetDisableImages(!h.imagesAllowed())
	return c
}

// asidePrefix is the system prompt and tool schemas of the main agent. An
// Aside that sends both shares the main turn's cached prompt prefix.
func (h *Host) asidePrefix() (string, []core.ToolSchema) {
	if h.runtime == nil || h.runtime.System() == nil {
		return "", nil
	}
	var schemas []core.ToolSchema
	if tools := h.runtime.Tools(); tools != nil {
		schemas = tools.Schemas()
	}
	return h.runtime.System().Prompt(), schemas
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
	h.appendDocumentNode(chat.NewContextUsageView(h.contextUsage()))
}

func (h *Host) handleContextLimit(args string) {
	if h.store == nil || h.currentModel == nil {
		h.addAnnotation(chat.AnnotationWarning, "No model selected. Use /models to select a model first.")
		return
	}
	args = strings.TrimSpace(args)
	if args == "reset" {
		if err := h.store.ClearContextLimitFor(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID); err != nil {
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
		h.refreshStatus()
		h.addAnnotation(chat.AnnotationSuccess, "Cleared context limit override for "+h.currentModel.ModelID+".")
		return
	}
	var window, output int
	if _, err := fmt.Sscanf(args, "%d %d", &window, &output); err != nil || window <= 0 || output <= 0 {
		h.addAnnotation(chat.AnnotationInfo, "Usage:\n  /context limit <window> <output>  override the current model's context window and max output\n  /context limit reset              drop the override")
		return
	}
	if output >= window {
		h.addAnnotation(chat.AnnotationWarning, "Max output must be smaller than the context window.")
		return
	}
	if err := h.store.SetContextLimitFor(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID, window, output); err != nil {
		h.addAnnotation(chat.AnnotationError, err.Error())
		return
	}
	h.refreshStatus()
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("%s: window %s · max output %s · safe prompt budget %s",
		h.currentModel.ModelID,
		chat.FormatTokenCount(window),
		chat.FormatTokenCount(output),
		chat.FormatTokenCount(llm.ContextBudget(window, output)),
	))
}

// ── /compact ────────────────────────────────────────────────────────────────

func (h *Host) handleCompactCommand(args string) {
	if h.provider == nil || h.currentModel == nil {
		h.addAnnotation(chat.AnnotationWarning, noProviderMsg)
		return
	}
	if h.streaming {
		h.addAnnotation(chat.AnnotationWarning, "Cannot compact while streaming.")
		return
	}
	if h.compacting {
		h.addAnnotation(chat.AnnotationInfo, "Compaction is already in progress.")
		return
	}
	if h.branchSummarizing {
		h.addAnnotation(chat.AnnotationWarning, "Cannot compact while summarizing a branch.")
		return
	}
	resolved, rerr := h.routeSlot(setting.SlotCompaction)
	if rerr != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Compaction model unavailable: %v", rerr))
		return
	}
	client := resolved.Client(h.store, 0)
	if client == nil {
		client = h.buildLLMClient()
	} else {
		client.SetDisableImages(!h.imagesAllowed())
	}
	native := h.activeMessages()
	msgs := client.RequestMessages(native)
	if len(msgs) < core.MinMessagesToCompact {
		h.addAnnotation(chat.AnnotationInfo, "Not enough conversation history to compact.")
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
	focus := strings.TrimSpace(args)
	var preCompact func(context.Context) hook.HookOutcome
	if h.hooks != nil {
		preCompact = h.hooks.Prepare(hook.PreCompact, hook.HookInput{Trigger: "manual", CustomInstructions: focus})
	}
	compactCtx, compactCancel := context.WithCancel(context.Background())
	req := runtime.CompactRequest{
		Ctx:          compactCtx,
		Client:       client,
		Messages:     msgs,
		SummaryFocus: focus,
		PromptText:   promptText,
		PreCompact:   preCompact,
		Trigger:      "manual",
		Completion:   completion,
	}
	h.compactSeq++
	seq := h.compactSeq
	h.compacting = true
	h.compactCancel = compactCancel
	h.view.Wait.Start("Compacting context…")
	h.engine.RequestRender()

	owner := h.session
	go func() {
		res := req.Run()
		if h.engine == nil {
			compactCancel()
			if res.Completion != nil {
				_ = res.Completion.Close()
			}
			return
		}
		h.engine.Update(func() {
			compactCancel()
			if h.compactSeq != seq || owner != h.session {
				if res.Completion != nil {
					_ = res.Completion.Close()
				}
				return
			}
			h.compactCancel = nil
			if res.Err != nil {
				h.compacting = false
				h.view.Wait.Stop()
				if res.Completion != nil {
					_ = res.Completion.Close()
				}
				if errors.Is(res.Err, runtime.ErrNothingToCompact) {
					h.addAnnotation(chat.AnnotationInfo, "Not enough conversation history to compact.")
					h.drainIdleQueues()
				} else if !errors.Is(res.Err, context.Canceled) {
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Compaction failed: %v", res.Err))
					h.drainIdleQueues()
				}
				return
			}
			if h.runtime != nil && h.runtime.Active() && res.Completion != nil {
				if accepted, err := h.runtime.Compact(res.Compaction()); err != nil {
					h.compacting = false
					h.view.Wait.Stop()
					_ = res.Completion.Close()
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Compaction apply failed: %v", err))
					h.drainIdleQueues()
					return
				} else if accepted {
					// Keep h.compacting true until core.Compacted finishes
					// PostCompact and drains idle queues in order.
					return
				}
			}
			h.compacting = false
			h.view.Wait.Stop()
			if owner != nil && res.Completion != nil {
				summary, info, err := runtime.RecordManualCompaction(owner, res)
				if err != nil {
					_ = res.Completion.Close()
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Compaction record failed: %v", err))
					h.drainIdleQueues()
					return
				}
				if h.runtime != nil {
					h.runtime.SetMessages([]core.Message{summary})
				}
				runtime.PostCompact(info, h.hooks, h.reminders, h.fileCache, func() {
					h.refreshMemoryContext(h.cwd, "post_compact")
				})
				tokensBefore := res.TokensBefore
				if tokensBefore <= 0 {
					tokensBefore = h.contextTokens
				}
				h.contextTokens = 0
				h.compressions++
				h.routeState.Compacted = true
				h.refreshStatus()
				h.compactTranscript(chat.CompactBoundaryInfo{
					OriginalCount: res.OriginalCount,
					TokensBefore:  tokensBefore,
					Trigger:       "manual",
					Summary:       res.Summary,
				})
				h.drainIdleQueues()
				return
			}
			tokensBefore := res.TokensBefore
			if tokensBefore <= 0 {
				tokensBefore = h.contextTokens
			}
			h.compactTranscript(chat.CompactBoundaryInfo{
				OriginalCount: res.OriginalCount,
				TokensBefore:  tokensBefore,
				Trigger:       "manual",
				Summary:       res.Summary,
			})
			h.drainIdleQueues()
		})
	}()
}

// ── /btw ────────────────────────────────────────────────────────────────────

func (h *Host) handleBtwCommand(args string) {
	question := strings.Join(strings.Fields(strings.TrimSpace(args)), " ")
	if question == "" {
		if h.view != nil && h.view.Composer != nil {
			h.view.Composer.SetText("/btw ")
		}
		h.showStatus("Ask a side question without interrupting the main turn")
		return
	}
	resolved, rerr := h.routeSlot(setting.SlotBtw)
	if rerr != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Side question model unavailable: %v", rerr))
		return
	}
	client := resolved.Client(h.store, 0)
	if client == nil {
		h.addAnnotation(chat.AnnotationWarning, noProviderMsg)
		return
	}
	client.SetDisableImages(!h.imagesAllowed())
	sysPrompt, schemas := h.asidePrefix()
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
	h.appendDocumentNode(note)
	h.view.Transcript.ScrollToBottom()
	h.engine.RequestRender()

	parentCtx := h.sessionBackgroundContext()
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 2*time.Minute)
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
			_ = aside.FinishChange(context.Background(), rec, chat.SideAnnotation(question, answer), nil)
			note.SetAnswer(answer, isErr)
			h.engine.RequestRender()
		})
	}()
}

// ── /quota ──────────────────────────────────────────────────────────────────

func (h *Host) handleQuotaCommand(args string) {
	if strings.TrimSpace(args) != "" {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /quota")
		return
	}
	if h.currentModel == nil {
		h.addAnnotation(chat.AnnotationInfo, "No subscription quota available for the current model.")
		return
	}
	if h.usesCopilot() {
		notice := h.addAnnotation(chat.AnnotationInfo, "Fetching Copilot quota…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), quotaFetchTimeout)
			defer cancel()
			q, err := h.fetchCopilotQuota(ctx)
			h.engine.Update(func() {
				now := time.Now()
				h.applyCopilotQuotaResult(q, err, now)
				if err != nil {
					h.updateAnnotation(notice, chat.AnnotationWarning, fmt.Sprintf("Copilot quota unavailable: %v", err))
					return
				}
				summary := formatCopilotQuota(q, now)
				kind := chat.AnnotationSuccess
				if summary == "Copilot quota unavailable" || summary == "Copilot quota unknown" {
					kind = chat.AnnotationWarning
				}
				h.updateAnnotation(notice, kind, summary)
			})
		}()
		return
	}
	if h.usesChatGPTSubscription() {
		notice := h.addAnnotation(chat.AnnotationInfo, "Fetching ChatGPT subscription quota…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), quotaFetchTimeout)
			defer cancel()
			u, err := h.fetchChatGPTUsage(ctx)
			h.engine.Update(func() {
				now := time.Now()
				h.applyChatGPTUsageResult(u, err, now, false)
				if err != nil {
					h.updateAnnotation(notice, chat.AnnotationWarning, fmt.Sprintf("ChatGPT limits unavailable: %v", err))
					return
				}
				summary := formatCodexUsageSummary(u, now)
				kind := chat.AnnotationSuccess
				if summary == "ChatGPT limits unknown" {
					kind = chat.AnnotationWarning
				}
				h.updateAnnotation(notice, kind, summary)
			})
		}()
		return
	}
	h.addAnnotation(chat.AnnotationInfo, "No subscription quota available for the current model.")
}

// ── /think ──────────────────────────────────────────────────────────────────

func (h *Host) setThinkingEffort(args string) error {
	if h.provider == nil || h.currentModel == nil || h.store == nil {
		return fmt.Errorf("no active model to adjust thinking effort")
	}
	efforts := llm.ThinkingEffortsForModel(h.provider, h.store, h.currentModel)
	if len(efforts) == 0 {
		return fmt.Errorf("current model does not expose configurable thinking efforts")
	}
	arg := strings.TrimSpace(strings.ToLower(args))
	if arg == "" || arg == "toggle" {
		h.CycleThinkingEffort()
		return nil
	}
	if arg == "off" && !slices.ContainsFunc(efforts, func(e string) bool { return strings.EqualFold(e, "off") }) &&
		slices.ContainsFunc(efforts, func(e string) bool { return strings.EqualFold(e, "none") }) {
		arg = "none"
	}
	for _, allowed := range efforts {
		if strings.EqualFold(arg, allowed) {
			h.applyThinkingEffort(allowed, true)
			h.persistThinkingEffort(allowed)
			return nil
		}
	}
	return fmt.Errorf("invalid thinking effort %q (allowed: %s)", args, strings.Join(efforts, "|"))
}

func (h *Host) handleThinkCommand(args string) {
	if h.provider == nil || h.currentModel == nil || h.store == nil {
		h.addAnnotation(chat.AnnotationWarning, "No active model to adjust thinking effort.")
		return
	}
	efforts := llm.ThinkingEffortsForModel(h.provider, h.store, h.currentModel)
	if len(efforts) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "Current model does not expose configurable thinking efforts.")
		return
	}
	if err := h.setThinkingEffort(args); err != nil {
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Usage: /think [%s]", strings.Join(efforts, "|")))
	}
}

// ── /init & /trust ──────────────────────────────────────────────────────────

func (h *Host) handleInitCommand(args string) {
	res, err := handleInitCommand(h.cwd, args)
	if err != nil {
		h.addAnnotation(chat.AnnotationError, err.Error())
		return
	}
	if res != "" {
		h.addAnnotation(chat.AnnotationInfo, res)
	}
}

func (h *Host) handleTrustCommand() {
	key := setting.TrustKey(h.cwd)
	if setting.IsWorkspaceTrusted(h.cwd) {
		h.addAnnotation(chat.AnnotationInfo, key+" is already trusted.")
		return
	}
	findings := trust.Findings(h.cwd)
	if err := setting.TrustWorkspace(h.cwd); err != nil {
		h.addAnnotation(chat.AnnotationError, "Failed to trust "+key+": "+err.Error())
		return
	}
	setting.LoadWorkingDirEnv(h.cwd)
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	if !h.imagesAllowed() != h.agentDisableImages {
		h.agentReloadPending = true
		h.reconfigureAgentTool()
	}
	h.syncVoiceCapability()
	if h.personas != nil {
		h.personas.Reload()
	}
	h.reloadPlugins()
	h.refreshMemoryContext(h.cwd, "trust")
	if len(findings) == 0 {
		h.addAnnotation(chat.AnnotationSuccess, "Trusted "+key+".")
		return
	}
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Trusted %s. Now on:\n- %s", key, strings.Join(findings, "\n- ")))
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
			h.addAnnotation(chat.AnnotationInfo, "No goal set. /goal <what to achieve> — autopilot drives until it's done.")
		} else {
			h.addAnnotation(chat.AnnotationInfo, "Goal: "+cur+" (/goal clear to stand down)")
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
		h.addAnnotation(chat.AnnotationWarning, "Loop scheduler unavailable.")
		return
	}
	args = strings.TrimSpace(args)
	if args == "" {
		if len(h.cron.List()) > 0 {
			h.openLoopPanel()
		} else {
			h.addAnnotation(chat.AnnotationInfo, loopUsageText)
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
			h.addAnnotation(chat.AnnotationInfo, "Usage: /loop delete <job-id|all>")
			return
		}
		if strings.EqualFold(fields[1], "all") {
			jobs := h.cron.List()
			for _, j := range jobs {
				_ = h.cron.Delete(j.ID)
			}
			h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Cancelled %d scheduled task(s).", len(jobs)))
			return
		}
		if err := h.cron.Delete(fields[1]); err != nil {
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Cancelled scheduled task %s.", fields[1]))
		return
	}
	if strings.HasPrefix(strings.ToLower(args), "once ") {
		parsed, err := cron.ParseLoopOnceCommand(strings.TrimSpace(args[5:]), time.Now())
		if err != nil {
			h.addAnnotation(chat.AnnotationInfo, loopUsageText)
			return
		}
		job, err := h.cron.CreateLoop(parsed)
		if err != nil {
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Scheduled one-shot task %s (%s).%s", job.ID, parsed.Human, parsed.Note))
		return
	}
	parsed, err := cron.ParseLoopCommand(args, time.Now())
	if err != nil {
		h.addAnnotation(chat.AnnotationInfo, loopUsageText)
		return
	}
	job, err := h.cron.CreateLoop(parsed)
	if err != nil {
		h.addAnnotation(chat.AnnotationError, err.Error())
		return
	}
	schedule := parsed.Human
	if parsed.Cron != "" {
		schedule += fmt.Sprintf(", cron `%s`", parsed.Cron)
	}
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Scheduled recurring task %s (%s).%s Executing now.", job.ID, schedule, parsed.Note))
	h.submitOrQueue(parsed.Prompt)
}

// ── /tree, /memory, /reflect, /mcp, /plugin subcommand dispatch ─────────────

func (h *Host) handleTreeCommand(args string) {
	const usage = "Usage: /tree  |  /tree switch <#seq|label>  |  /tree summarize <seq> [focus]  |  /tree label [#seq] <name|clear>  |  /tree fork [#seq] [--full-tree]"
	args = strings.TrimSpace(args)
	if args == "" {
		h.openTreePanel()
		return
	}
	sub, rest, _ := strings.Cut(args, " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(sub) {
	case "switch":
		if rest == "" {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /tree switch <#seq|label>")
			return
		}
		if h.session == nil {
			h.addAnnotation(chat.AnnotationWarning, "No active session.")
			return
		}
		seq, ok := resolveTreeCommandTarget(h.session.Tree(), rest)
		if !ok {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("No tree node or label matching %q.", rest))
			return
		}
		h.switchBranch(seq, false, "")
		return
	case "fork":
		if h.session == nil {
			h.addAnnotation(chat.AnnotationWarning, "No active session.")
			return
		}
		var seq uint64
		var fullTree bool
		for _, tok := range strings.Fields(rest) {
			if tok == "--full-tree" {
				fullTree = true
				continue
			}
			if strings.HasPrefix(tok, "-") || seq != 0 {
				h.addAnnotation(chat.AnnotationInfo, "Usage: /tree fork [#seq] [--full-tree]")
				return
			}
			parsed, err := strconv.ParseUint(strings.TrimPrefix(tok, "#"), 10, 64)
			if err != nil || parsed == 0 {
				h.addAnnotation(chat.AnnotationInfo, "Usage: /tree fork [#seq] [--full-tree]")
				return
			}
			seq = parsed
		}
		h.forkCurrentSessionAt(seq, fullTree)
		return
	case "summarize":
		if h.session == nil {
			h.addAnnotation(chat.AnnotationWarning, "No active session.")
			return
		}
		seqStr, focus, _ := strings.Cut(rest, " ")
		seq, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(seqStr), "#"), 10, 64)
		if err != nil || seq == 0 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /tree summarize <seq> [focus]")
			return
		}
		h.switchBranch(seq, true, strings.TrimSpace(focus))
		return
	case "label":
		if h.session == nil {
			h.addAnnotation(chat.AnnotationWarning, "No active session.")
			return
		}
		tree := h.session.Tree()
		targetSeq := h.session.Head()
		labelText := rest
		if strings.HasPrefix(rest, "#") {
			seqTok, tail, hasTail := strings.Cut(rest, " ")
			if parsed, err := strconv.ParseUint(strings.TrimPrefix(seqTok, "#"), 10, 64); err == nil {
				if parsed == 0 || !hasTail || strings.TrimSpace(tail) == "" {
					h.addAnnotation(chat.AnnotationInfo, "Usage: /tree label [#seq] <name|clear>")
					return
				}
				if _, ok := tree.Node(parsed); !ok {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Tree node #%d not found.", parsed))
					return
				}
				targetSeq = parsed
				labelText = strings.TrimSpace(tail)
			}
		}
		if targetSeq == 0 {
			h.addAnnotation(chat.AnnotationInfo, "No committed node to label yet.")
			return
		}
		if labelText == "" {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /tree label [#seq] <name|clear>")
			return
		}
		label := labelText
		if strings.EqualFold(label, "clear") {
			label = ""
		}
		if err := h.setTreeNodeLabel(targetSeq, label, nil); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to label node #%d: %v", targetSeq, err))
			return
		}
		if label == "" {
			h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Cleared label on node #%d.", targetSeq))
		} else {
			h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Labeled node #%d as %q.", targetSeq, label))
		}
		return
	}
	h.addAnnotation(chat.AnnotationInfo, usage)
}

func resolveTreeCommandTarget(tree session.Tree, raw string) (uint64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if strings.HasPrefix(raw, "#") {
		if seq, err := strconv.ParseUint(strings.TrimPrefix(raw, "#"), 10, 64); err == nil && seq > 0 {
			if _, ok := tree.Node(seq); ok {
				return seq, true
			}
		}
	}
	var matched uint64
	var walk func(n *session.Node)
	walk = func(n *session.Node) {
		if n == nil {
			return
		}
		if n.Label != "" && strings.EqualFold(n.Label, raw) && n.Seq > matched {
			matched = n.Seq
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(tree.Root())
	if matched != 0 {
		return matched, true
	}
	if !strings.HasPrefix(raw, "#") {
		if seq, err := strconv.ParseUint(raw, 10, 64); err == nil && seq > 0 {
			_, ok := tree.Node(seq)
			return seq, ok
		}
	}
	return 0, false
}

func (h *Host) exportCurrentSession(opts session.ExportOptions, outPath string) (string, error) {
	if h.session == nil || h.sessions == nil {
		return "", fmt.Errorf("no active session to export")
	}
	ctx := context.Background()
	if err := h.session.Save(ctx); err != nil {
		return "", err
	}
	if opts.Format == "" {
		opts.Format = session.ExportHTML
	}
	if opts.Format != session.ExportHTML && opts.Format != session.ExportJSONL {
		return "", fmt.Errorf("unsupported export format %q (use html or jsonl)", opts.Format)
	}
	if outPath == "" {
		outPath = filepath.Join(h.cwd, fmt.Sprintf("san-session-%s.%s", h.session.ID(), opts.Format))
	} else if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(h.cwd, outPath)
	}
	data, err := h.sessions.Export(ctx, h.session.ID(), opts)
	if err != nil {
		return "", err
	}
	if err := atomicfile.WriteFile(outPath, data, 0o600); err != nil {
		return "", err
	}
	return outPath, nil
}

func (h *Host) handleExportCommand(args string) {
	const usage = "Usage: /export [--full-tree] [path]"
	opts := session.ExportOptions{Format: session.ExportHTML}
	var outPath string
	for _, tok := range strings.Fields(strings.TrimSpace(args)) {
		switch {
		case tok == "--full-tree":
			opts.FullTree = true
		case strings.HasPrefix(tok, "-"):
			h.addAnnotation(chat.AnnotationInfo, usage)
			return
		default:
			if outPath != "" {
				h.addAnnotation(chat.AnnotationInfo, usage)
				return
			}
			outPath = tok
		}
	}
	if strings.EqualFold(filepath.Ext(outPath), ".jsonl") {
		opts.Format = session.ExportJSONL
	}
	written, err := h.exportCurrentSession(opts, outPath)
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Export failed: %v", err))
		return
	}
	h.appendDocumentNode(chat.NewLinkAnnotation(
		chat.AnnotationSuccess,
		"Exported session to ",
		chat.ShortenPathForProject(written, h.cwd),
		launcher.FileURL(written),
	))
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
			h.addAnnotation(chat.AnnotationWarning, "Settings unavailable.")
			return
		}
		on := sub == "on"
		scope := setting.ScopeUser
		if setting.IsGitRepo(confdir.RepoRoot(h.cwd)) {
			scope = setting.ScopeProject
		}
		if err := setting.SaveAutoMemory(h.cwd, on, scope); err != nil {
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
		_ = h.settings.Reload(h.cwd)
		h.agentReloadPending = true
		if h.settings.AutoMemory() != on {
			state := "off"
			if !on {
				state = "on"
			}
			h.addAnnotation(chat.AnnotationWarning, "Saved, but a higher-precedence setting keeps Auto Memory "+state+".")
			return
		}
		h.addAnnotation(chat.AnnotationSuccess, "Auto Memory "+sub+" (from the next turn).")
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
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Edit %s memory file:\n  %s %s", scope, editor, target))
		} else if editor := os.Getenv("EDITOR"); editor != "" {
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Edit %s memory file:\n  %s %s", scope, editor, target))
		} else {
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Memory file (%s): %s", scope, target))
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
		h.addAnnotation(chat.AnnotationInfo, b.String())
	}
}

func (h *Host) handleReflectCommand(args string) {
	switch strings.TrimSpace(strings.ToLower(args)) {
	case "":
		h.openReflectPanel()
	case "memory":
		h.triggerManualMemoryUpdate()
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /reflect [memory]")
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
		h.addAnnotation(chat.AnnotationWarning, "MCP service unavailable.")
		return
	}
	switch strings.ToLower(fields[0]) {
	case "add":
		rest := strings.TrimSpace(args[len(fields[0]):])
		if rest == "" {
			h.openMCPPanelWith(true, "")
			return
		}
		tokens, err := mcp.SplitShellArgs(rest)
		if err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Invalid /mcp add arguments: %v", err))
			return
		}
		spec, err := mcp.ParseAddCommand(tokens)
		if err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Invalid /mcp add: %v", err))
			return
		}
		if spec.Scope == mcp.ScopeProject && h.cwd != "" && !setting.IsWorkspaceTrusted(h.cwd) {
			h.addAnnotation(chat.AnnotationWarning, "Workspace is untrusted — run /trust first or choose -s local or -s user.")
			return
		}
		if h.plugins != nil {
			for _, ps := range h.plugins.MCPServers() {
				if ps.Name == spec.Name {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("%s is managed by a plugin (disable via /plugin)", spec.Name))
					return
				}
			}
		}
		serverSet := h.mcp
		spec.Config.CWD = h.cwd
		oldCfg, existed := serverSet.Config(spec.Name)
		if existed {
			if err := serverSet.UpdateServer(spec.Name, oldCfg.Scope, spec.Name, spec.Config, spec.Scope); err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save MCP server %s: %v", spec.Name, err))
				return
			}
			h.syncMCPTools()
		} else if err := serverSet.AddServer(spec.Name, spec.Config, spec.Scope); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save MCP server %s: %v", spec.Name, err))
			return
		}
		serverSet.SetConnecting(spec.Name, true)
		notice := h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Saved MCP server %s (%s) — connecting…", spec.Name, spec.Scope))
		go func(ss *mcp.ServerSet, name string, scope mcp.Scope) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := ss.Connect(ctx, name)
			if h.engine == nil {
				ss.SetConnecting(name, false)
				return
			}
			h.engine.Update(func() {
				ss.SetConnecting(name, false)
				if err != nil {
					ss.SetConnectError(name, err.Error())
					h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("Saved MCP server %s (%s), connect failed: %v", name, scope, err))
				} else {
					ss.SetConnectError(name, "")
					h.syncMCPTools()
					h.updateAnnotation(notice, chat.AnnotationSuccess, fmt.Sprintf("Connected MCP server %s (%s)", name, scope))
				}
			})
		}(serverSet, spec.Name, spec.Scope)
	case "edit":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /mcp edit <server>")
			return
		}
		name := fields[1]
		if _, ok := h.mcp.Config(name); !ok {
			h.addAnnotation(chat.AnnotationWarning, "MCP server not found: "+name)
			return
		}
		if h.plugins != nil {
			for _, ps := range h.plugins.MCPServers() {
				if ps.Name == name {
					h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("%s is managed by a plugin (disable via /plugin)", name))
					return
				}
			}
		}
		h.openMCPPanelWith(false, name)
	case "connect":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /mcp connect <server>")
			return
		}
		name := fields[1]
		notice := h.addAnnotation(chat.AnnotationInfo, "Connecting MCP server "+name+"…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := h.mcp.Connect(ctx, name)
			h.engine.Update(func() {
				if err != nil {
					h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("MCP connect %s failed: %v", name, err))
				} else {
					h.syncMCPTools()
					h.updateAnnotation(notice, chat.AnnotationSuccess, "Connected MCP server "+name)
				}
			})
		}()
	case "disconnect":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /mcp disconnect <server>")
			return
		}
		h.mcp.Disconnect(fields[1])
		h.syncMCPTools()
		h.addAnnotation(chat.AnnotationSuccess, "Disconnected MCP server "+fields[1])
	case "reconnect":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /mcp reconnect <server>")
			return
		}
		name := fields[1]
		h.mcp.Disconnect(name)
		notice := h.addAnnotation(chat.AnnotationInfo, "Reconnecting MCP server "+name+"…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := h.mcp.Connect(ctx, name)
			h.engine.Update(func() {
				if err != nil {
					h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("MCP reconnect %s failed: %v", name, err))
				} else {
					h.syncMCPTools()
					h.updateAnnotation(notice, chat.AnnotationSuccess, "Reconnected MCP server "+name)
				}
			})
		}()
	case "remove":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /mcp remove <server>")
			return
		}
		if err := h.mcp.RemoveServer(fields[1]); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to remove MCP server %s: %v", fields[1], err))
			return
		}
		h.syncMCPTools()
		h.addAnnotation(chat.AnnotationSuccess, "Removed MCP server "+fields[1])
	case "get":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /mcp get <server>")
			return
		}
		cfg, ok := h.mcp.Config(fields[1])
		if !ok {
			h.addAnnotation(chat.AnnotationWarning, "MCP server not found: "+fields[1])
			return
		}
		parts := []string{fmt.Sprintf("transport=%s", cfg.GetType())}
		if cfg.Scope != "" {
			parts = append(parts, fmt.Sprintf("scope=%s", cfg.Scope))
		}
		if cfg.URL != "" {
			parts = append(parts, fmt.Sprintf("url=%q", cfg.URL))
		} else if cfg.Command != "" {
			parts = append(parts, fmt.Sprintf("command=%q", mcp.FormatCommandArgs(cfg.Command, cfg.Args)))
		}
		if len(cfg.Env) > 0 {
			keys := slices.Sorted(maps.Keys(cfg.Env))
			parts = append(parts, fmt.Sprintf("env=[%s]", strings.Join(keys, ", ")))
		}
		if len(cfg.Headers) > 0 {
			keys := slices.Sorted(maps.Keys(cfg.Headers))
			parts = append(parts, fmt.Sprintf("headers=[%s]", strings.Join(keys, ", ")))
		}
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("MCP %s: %s", fields[1], strings.Join(parts, " ")))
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
		h.addAnnotation(chat.AnnotationWarning, "Plugin registry unavailable.")
		return
	}
	switch strings.ToLower(fields[0]) {
	case "install":
		h.handlePluginInstall(fields[1:])
	case "uninstall":
		h.handlePluginUninstall(fields[1:])
	case "update":
		h.handlePluginUpdate(fields[1:])
	case "marketplace":
		h.handlePluginMarketplace(fields[1:])
	case "errors":
		var sb strings.Builder
		for _, p := range h.plugins.List() {
			if len(p.Errors) == 0 {
				continue
			}
			fmt.Fprintf(&sb, "%s:\n", p.FullName())
			for _, err := range p.Errors {
				fmt.Fprintf(&sb, "  - %s\n", err)
			}
		}
		if sb.Len() == 0 {
			h.addAnnotation(chat.AnnotationInfo, "No plugin errors.")
		} else {
			h.addAnnotation(chat.AnnotationWarning, strings.TrimRight(sb.String(), "\n"))
		}
	case "enable", "disable":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin "+fields[0]+" <name>")
			return
		}
		p, ok := h.plugins.Get(fields[1])
		if !ok {
			h.addAnnotation(chat.AnnotationWarning, "Plugin not found: "+fields[1])
			return
		}
		var err error
		if strings.EqualFold(fields[0], "enable") {
			err = h.plugins.Enable(p.FullName(), p.Scope)
		} else {
			err = h.plugins.Disable(p.FullName(), p.Scope)
		}
		if err != nil {
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Updated plugin %s (run /reload-plugins to apply).", p.FullName()))
	case "info":
		if len(fields) < 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin info <name>")
			return
		}
		p, ok := h.plugins.Get(fields[1])
		if !ok {
			h.addAnnotation(chat.AnnotationWarning, "Plugin not found: "+fields[1])
			return
		}
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("%s v%s [%s]\n%s\nPath: %s",
			p.FullName(), p.Manifest.Version, p.Scope, p.Manifest.Description, filepath.Clean(p.Path)))
	default:
		h.openPluginPanel()
	}
}

func (h *Host) handlePluginInstall(args []string) {
	if len(args) == 0 || len(args) > 2 {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin install <plugin>@<marketplace> [user|project|local]")
		return
	}
	scope, err := parsePluginScopeArg("")
	if err == nil && len(args) == 2 {
		scope, err = parsePluginScopeArg(args[1])
	}
	if err != nil {
		h.addAnnotation(chat.AnnotationWarning, err.Error())
		return
	}
	ref := args[0]
	notice := h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Installing plugin %s (%s)…", ref, scope))
	cwd := h.cwd
	reg := h.plugins
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		err := plugin.Install(ctx, reg, cwd, ref, scope)
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if err != nil {
				h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("Failed to install plugin %s: %v", ref, err))
				return
			}
			h.updateAnnotation(notice, chat.AnnotationSuccess, fmt.Sprintf("Installed plugin %s (%s). Run /reload-plugins to apply.", ref, scope))
		})
	}()
}

func (h *Host) handlePluginUninstall(args []string) {
	if len(args) != 1 {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin uninstall <name>")
		return
	}
	p, ok := h.plugins.Get(args[0])
	if !ok {
		h.addAnnotation(chat.AnnotationWarning, "Plugin not found: "+args[0])
		return
	}
	inst := plugin.NewInstaller(h.plugins, h.cwd)
	if err := inst.Uninstall(p.FullName(), p.Scope); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to uninstall %s: %v", p.FullName(), err))
		return
	}
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Uninstalled plugin %s. Run /reload-plugins to apply.", p.FullName()))
}

func (h *Host) handlePluginUpdate(args []string) {
	if len(args) != 1 {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin update <name>")
		return
	}
	p, ok := h.plugins.Get(args[0])
	if !ok {
		h.addAnnotation(chat.AnnotationWarning, "Plugin not found: "+args[0])
		return
	}
	notice := h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Updating plugin %s…", p.FullName()))
	inst := plugin.NewInstaller(h.plugins, h.cwd)
	name, scope := p.FullName(), p.Scope
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		err := inst.Update(ctx, name, scope)
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if err != nil {
				h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("Failed to update %s: %v", name, err))
				return
			}
			h.updateAnnotation(notice, chat.AnnotationSuccess, fmt.Sprintf("Updated plugin %s. Run /reload-plugins to apply.", name))
		})
	}()
}

func (h *Host) handlePluginMarketplace(args []string) {
	if len(args) == 0 {
		h.addAnnotation(chat.AnnotationInfo, strings.Join([]string{
			"Usage: /plugin marketplace <subcommand>",
			"  /plugin marketplace list",
			"  /plugin marketplace add <owner/repo|path> [id]",
			"  /plugin marketplace remove <id>",
			"  /plugin marketplace sync <id|all>",
		}, "\n"))
		return
	}
	mkts := plugin.NewMarketplaces(h.cwd)
	if err := mkts.Load(); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to load marketplaces: %v", err))
		return
	}
	switch strings.ToLower(args[0]) {
	case "list":
		ids := mkts.List()
		sort.Strings(ids)
		if len(ids) == 0 {
			h.addAnnotation(chat.AnnotationInfo, "No marketplaces configured. Add one with: /plugin marketplace add <owner/repo|path> [id]")
			return
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Marketplaces (%d):\n", len(ids))
		for _, id := range ids {
			if entry, ok := mkts.Get(id); ok {
				src := entry.Source.Path
				if entry.Source.Source == "github" {
					src = entry.Source.Repo
				}
				fmt.Fprintf(&sb, "  %s  %s\n", id, src)
			}
		}
		h.addAnnotation(chat.AnnotationInfo, strings.TrimRight(sb.String(), "\n"))
	case "add":
		if len(args) < 2 || len(args) > 3 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin marketplace add <owner/repo|path> [id]")
			return
		}
		explicitID := ""
		if len(args) == 3 {
			explicitID = strings.TrimSpace(args[2])
		}
		id, norm, addFn, err := parseMarketplaceSource(h.cwd, args[1], explicitID)
		if err != nil {
			h.addAnnotation(chat.AnnotationWarning, err.Error())
			return
		}
		if err := addFn(mkts, id); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to add marketplace: %v", err))
			return
		}
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Added marketplace %s (%s). Install with: /plugin install <plugin>@%s", id, norm, id))
	case "remove":
		if len(args) != 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin marketplace remove <id>")
			return
		}
		id := strings.TrimSpace(args[1])
		if _, ok := mkts.Get(id); !ok {
			h.addAnnotation(chat.AnnotationWarning, "Marketplace not found: "+id)
			return
		}
		if err := mkts.Remove(id); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to remove marketplace %s: %v", id, err))
			return
		}
		h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Removed marketplace %s.", id))
	case "sync":
		if len(args) != 2 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /plugin marketplace sync <id|all>")
			return
		}
		target := strings.TrimSpace(args[1])
		notice := h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Syncing marketplace %s…", target))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if target == "all" {
				errs := mkts.SyncAll(ctx)
				if h.engine == nil {
					return
				}
				h.engine.Update(func() {
					if len(errs) == 0 {
						h.updateAnnotation(notice, chat.AnnotationSuccess, "Synced all marketplaces.")
						return
					}
					var sb strings.Builder
					sb.WriteString("Failed to sync some marketplaces:\n")
					for _, err := range errs {
						fmt.Fprintf(&sb, "  - %v\n", err)
					}
					h.updateAnnotation(notice, chat.AnnotationError, strings.TrimRight(sb.String(), "\n"))
				})
				return
			}
			err := mkts.SyncOrPrune(ctx, target)
			if h.engine == nil {
				return
			}
			h.engine.Update(func() {
				if err != nil {
					h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("Failed to sync marketplace %s: %v", target, err))
					return
				}
				h.updateAnnotation(notice, chat.AnnotationSuccess, fmt.Sprintf("Synced marketplace %s.", target))
			})
		}()
	default:
		h.addAnnotation(chat.AnnotationWarning, "Unknown marketplace subcommand: "+args[0])
	}
}

func parsePluginScopeArg(raw string) (plugin.Scope, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(plugin.ScopeUser):
		return plugin.ScopeUser, nil
	case string(plugin.ScopeProject):
		return plugin.ScopeProject, nil
	case string(plugin.ScopeLocal):
		return plugin.ScopeLocal, nil
	default:
		return "", fmt.Errorf("invalid scope: %s (expected user, project, or local)", raw)
	}
}

func isLocalMarketplacePath(source string) bool {
	return source == "~" ||
		strings.HasPrefix(source, "~/") ||
		strings.HasPrefix(source, `~\`) ||
		strings.HasPrefix(source, "./") ||
		strings.HasPrefix(source, "../") ||
		strings.HasPrefix(source, `.\`) ||
		strings.HasPrefix(source, `..\`) ||
		strings.HasPrefix(source, "/") ||
		filepath.IsAbs(source)
}

func parseMarketplaceSource(cwd, source, explicitID string) (id, norm string, addFn func(*plugin.Marketplaces, string) error, err error) {
	source = strings.TrimSpace(strings.TrimPrefix(strings.TrimSuffix(source, "]"), "["))
	if source == "" {
		return "", "", nil, fmt.Errorf("usage: /plugin marketplace add <owner/repo|path> [id]")
	}
	if isLocalMarketplacePath(source) {
		if source == "~" || strings.HasPrefix(source, "~/") || strings.HasPrefix(source, `~\`) {
			home, homeErr := os.UserHomeDir()
			if homeErr != nil {
				return "", "", nil, homeErr
			}
			rest := strings.TrimLeft(source[1:], `/\`)
			source = filepath.Join(home, rest)
		} else if !filepath.IsAbs(source) && cwd != "" {
			source = filepath.Join(cwd, source)
		}
		absPath, absErr := filepath.Abs(source)
		if absErr != nil {
			return "", "", nil, absErr
		}
		id = explicitID
		if id == "" {
			id = filepath.Base(absPath)
		}
		return id, absPath, func(m *plugin.Marketplaces, id string) error {
			return m.AddDirectory(id, absPath)
		}, nil
	}
	repo := source
	if after, ok := strings.CutPrefix(repo, "https://github.com/"); ok {
		repo = strings.TrimSuffix(strings.TrimSuffix(after, ".git"), "/")
	}
	if strings.Contains(repo, "/") && !strings.Contains(repo, "://") {
		parts := strings.Split(repo, "/")
		if len(parts) < 2 {
			return "", "", nil, fmt.Errorf("invalid GitHub repository: %s", repo)
		}
		id = explicitID
		if id == "" {
			id = parts[len(parts)-1]
		}
		return id, repo, func(m *plugin.Marketplaces, id string) error {
			return m.AddGitHub(id, repo)
		}, nil
	}
	return "", "", nil, fmt.Errorf("invalid source format; use owner/repo, https://github.com/owner/repo, or ./path")
}
