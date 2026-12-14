// Submit dispatch — what happens when the user presses Enter, plus the
// single SubmitToAgent exit point that every input path funnels through.
// Lives entirely on *model so a reader can follow Enter → agent without
// jumping packages.
package tuilegacy

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
)

// submitAutopilotInstruction submits plain guidance to the agent. Unlike a
// keyboard submission, it cannot invoke UI commands or attach local files.
func (m *model) submitAutopilotInstruction(instruction string, completion *session.Completion, trigger autopilotTrigger) tea.Cmd {
	if blocked, reason := m.runPromptSubmitHook(context.Background(), instruction); blocked {
		closeAutopilot(completion)
		m.pauseMission()
		m.conv.AddNotice("Prompt blocked: " + reason)
		return tea.Batch(m.autopilotStandDown(trigger), tea.Batch(m.CommitMessages()...))
	}
	m.userInput.PromptSuggestion.Clear()
	m.conv.Compact.ClearResult()
	m.autopilotContinuations++
	msg := m.conv.Append(core.ChatMessage{Role: core.ChatUser, Content: instruction, AutopilotNote: m.continuationCount()})
	message, _ := msg.ToMessage()
	return m.submit(pendingMessage{Message: message, FromUser: true, Synthetic: true, Completion: completion})
}

// handleSubmit reads the composer and queues input while a turn or compaction
// is active; otherwise it runs the keyboard submission pipeline.
func (m *model) handleSubmit() tea.Cmd { return m.submitComposer(true) }

// A startup hook contributes plain text, never a local command or an attachment.
func (m *model) submitStartupHook(text string) tea.Cmd {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if blocked, reason := m.runPromptSubmitHook(context.Background(), text); blocked {
		m.conv.AddNotice("Prompt blocked: " + reason)
		return tea.Batch(m.CommitMessages()...)
	}
	item := asyncHookRewake{ContinuationPrompt: text}
	if m.conv.Stream.Active || m.conv.Compact.Active || m.pendingBranchSummary != nil {
		m.asyncHookQueue.push(item)
		return nil
	}
	return m.injectAsyncHookContinuation(item)
}

// Only a direct submission supplies intent, not a preloaded startup prompt.
func (m *model) submitComposer(direct bool) tea.Cmd {
	m.userInput.PromptSuggestion.Clear()

	raw := strings.TrimSpace(m.userInput.FullValue())
	if raw == "" && len(m.userInput.Images.Pending) == 0 {
		return nil
	}
	// The person is back: the unattended count restarts, and messages this
	// member was holding ride on this input.
	m.grp.unattended, m.grp.userTyped = 0, true

	if m.flowMainCapturing() && !m.isSlashCommand(raw) && !input.IsExitRequest(raw) {
		return m.enqueueInput(raw, direct)
	}

	if m.conv.Stream.Active {
		// A Flow may keep running while the parent model streams. Its stop
		// command must reach the task now, not after that model turn ends.
		// Side commands, including group control, run outside the main turn.
		if input.IsFlowStopCommand(raw) || input.IsSideCommand(raw) {
			m.userInput.RecordSubmission(m.env.CWD, raw)
			result, cmd, _ := m.executeCommand(context.Background(), raw)
			m.userInput.Reset()
			if result == "" {
				return cmd
			}
			// Show the stop result even while the parent inference continues.
			return tea.Batch(cmd, m.deliverNotice(mainNotice{Display: result}))
		}
		log.Logger().Sugar().Debugf("handleSubmit: stream active, enqueue %q", raw)
		return m.enqueueInput(raw, direct)
	}

	// Keep input outside the history being summarized until its replacement is applied.
	if m.conv.Compact.Active || m.pendingBranchSummary != nil {
		return m.enqueueInput(raw, direct)
	}

	log.Logger().Sugar().Debugf("handleSubmit: stream idle, normal submit %q", raw)
	m.conv.Compact.ClearResult()
	return m.dispatchSubmission(raw, direct)
}

// enqueueInput parks input and resets the textarea. Safe boundaries and edit
// exit drain it automatically unless cancellation holds it for explicit input.
func (m *model) enqueueInput(raw string, direct bool) tea.Cmd {
	images := m.userInput.PendingImages()
	id := m.userInput.Queue.EnqueueItem(input.QueueItem{Content: raw, Images: images, NonInteractive: !direct})
	if id < 0 {
		m.conv.AddNotice("Input queue is full. Please wait for the current turn to complete.")
		return nil
	}
	if m.flowMainCapturing() {
		m.userInput.Queue.RequirePromptAdmission(id)
	}
	m.userInput.Reset()
	log.Logger().Sugar().Debugf("enqueueInput: queued %q queueLen=%d", raw, m.userInput.Queue.Len())
	return nil
}

// dispatchSubmission runs the submission pipeline: exit shortcut →
// prompt-hook gate → history → slash command? → otherwise send to
// agent. Shared by the Enter handler and sendNextQueuedInputIfIdle.
func (m *model) dispatchSubmission(raw string, direct bool) tea.Cmd {
	if input.IsExitRequest(raw) {
		cmd, _ := m.QuitWithCancel()
		return cmd
	}

	if blocked, reason := m.runPromptSubmitHook(context.Background(), raw); blocked {
		m.conv.AddNotice("Prompt blocked: " + reason)
		m.userInput.Reset()
		return tea.Batch(m.CommitMessages()...)
	}

	m.userInput.RecordSubmission(m.env.CWD, raw)

	if m.isSlashCommand(raw) {
		if cmd, handled := m.runSlashCommandIfMatched(raw); handled {
			return cmd
		}
	}

	// The human's own message takes the helm from a running mission.
	m.pauseMission()

	msg, ok := m.buildUserMessage(raw)
	if !ok {
		return tea.Batch(m.CommitMessages()...)
	}
	// Text-only models can't receive image parts, so inline each image's path
	// into the content and let the model decide how to use it (e.g. call an
	// MCP tool to inspect the file) instead of refusing the turn. The appended
	// message keeps its images; only inference input drops them.
	msg.Content = m.describeImages(msg.Content, msg.Images)
	msg = m.conv.Append(msg)
	m.userInput.Reset()
	message, _ := msg.ToMessage()
	return m.submit(composerInput(message, raw, direct))
}

func composerInput(message core.Message, raw string, direct bool) pendingMessage {
	p := pendingMessage{Message: message, FromUser: true}
	if direct {
		p.UserRequest = raw
	}
	return p
}

// isSlashCommand excludes leading image paths, which also start with "/".
func (m *model) isSlashCommand(raw string) bool {
	_, _, isCmd := command.ParseCommand(raw)
	return isCmd && input.LeadingImagePath(m.env.CWD, raw) == ""
}

// runSlashCommandIfMatched returns (cmd, true) if `raw` is a slash command
// the controller handled, or (nil, false) if it should fall through to a
// provider turn.
func (m *model) runSlashCommandIfMatched(raw string) (tea.Cmd, bool) {
	ctrl := input.NewSlashCommandController(m.slashCommandEnv())
	return ctrl.HandleSubmit(raw)
}

// buildUserMessage resolves image references in raw text into a ChatMessage
// ready to append. Returns ok=false if image resolution failed (in which
// case a notice has already been appended to conv).
func (m *model) buildUserMessage(raw string) (core.ChatMessage, bool) {
	content, fileImages, err := input.ProcessImageRefs(m.env.CWD, raw)
	if err != nil {
		m.conv.AddNotice("Image error: " + err.Error())
		return core.ChatMessage{}, false
	}
	content, inlineImages := m.userInput.ExtractInlineImages(content)
	displayContent, allImages := input.ImageDisplay(m.env.CWD, raw, inlineImages, fileImages)
	return core.ChatMessage{
		Role:           core.ChatUser,
		Content:        content,
		DisplayContent: displayContent,
		Images:         allImages,
	}, true
}

// describeImages keeps an inspectable source path alongside each attachment,
// including for vision models: the image block disappears after compaction, but
// the path in the text survives so the model can read the file again. Pasted
// images live in the session blob dir for as long as the transcript can be resumed.
func (m *model) describeImages(content string, images []core.Attachment) string {
	if len(images) == 0 {
		return content
	}
	vision := llm.SupportsImages(m.env.LLMProvider, m.env.GetModelID())
	var sb strings.Builder
	if content != "" {
		sb.WriteString(content)
		sb.WriteString("\n\n")
	}
	if !vision {
		sb.WriteString("[Attached image(s) — this model cannot view images directly. The files are on disk; use an available tool (e.g. an MCP image-description tool) to inspect them if you need their contents.]\n")
	}
	var imagesDir string
	for i, img := range images {
		path := img.Path
		if path == "" {
			// Keep clipboard bytes available when the transcript is resumed.
			if imagesDir == "" {
				if owner, err := m.openCurrentSession(); err == nil {
					imagesDir, _ = owner.ImagesDir(context.Background())
				}
			}
			if imagesDir != "" {
				path, _ = image.EnsureFilePath(img, imagesDir)
			}
		}
		if path == "" {
			// Never claim a filename is a readable path when writing failed.
			path = "file unavailable"
		}
		fmt.Fprintf(&sb, "[Image #%d: %s]\n", i+1, path)
	}
	return strings.TrimSpace(sb.String())
}

// sendNextQueuedInputIfIdle dispatches queued commands and at most one message,
// preserving the composer draft. A head item under edit waits until editing ends.
func (m *model) sendNextQueuedInputIfIdle() tea.Cmd {
	return m.sendNextQueuedInput(false)
}

// Only queue-selection Enter may bypass the manual-stop hold, never the fence.
func (m *model) sendNextQueuedInput(explicit bool) tea.Cmd {
	cmd, _ := m.sendQueuedInputs(explicit)
	return cmd
}

// sendQueuedInputs reports whether a turn or UI/session transition supersedes
// idle completion. Synchronous local commands alone must not strand the queue.
func (m *model) sendQueuedInputs(explicit bool) (tea.Cmd, bool) {
	var cmds []tea.Cmd
	for m.userInput.Queue.Len() > 0 {
		if m.flowMainBlocksQueue() {
			head, _ := m.userInput.Queue.At(0)
			if !m.isSlashCommand(head.Content) && !input.IsExitRequest(head.Content) {
				return tea.Batch(cmds...), true
			}
		}
		if !m.pendingMessages.CanDeliver(explicit) || m.conv.Compact.Active || m.pendingBranchSummary != nil || m.conv.Stream.Active || m.userInput.Queue.SelectIdx == 0 {
			break
		}
		if _, active := m.activeOverlay(); active {
			return tea.Batch(cmds...), true
		}
		item, _ := m.userInput.Queue.Dequeue()
		isCommand := m.isSlashCommand(item.Content)
		name, _, _ := command.ParseCommand(item.Content)
		previousSession, previousOutbox := m.features.Session, m.AgentOutbox()
		cmds = append(cmds, m.dispatchQueuedInput(item))
		explicit = false
		if !isCommand || name == "exit" || name == "quit" ||
			m.features.Session != previousSession || m.AgentOutbox() != previousOutbox ||
			m.conv.Stream.Active || m.conv.Compact.Active || m.pendingBranchSummary != nil || m.pendingMessages.Len() > 0 {
			return tea.Batch(cmds...), true
		}
		if _, active := m.activeOverlay(); active {
			return tea.Batch(cmds...), true
		}
	}
	return tea.Batch(cmds...), false
}

func (m *model) dispatchQueuedInput(item input.QueueItem) tea.Cmd {
	m.conv.Compact.ClearResult()

	// The textarea may hold an unrelated draft (in-progress typing on the
	// cancel path, the restored pre-edit stash on the edit-exit path) —
	// dispatchSubmission resets the textarea after a send, so park the draft
	// and put it back.
	draft := m.userInput.Textarea.Value()
	draftImages := slices.Clone(m.userInput.Images.Pending)
	draftNextID := m.userInput.Images.NextID
	m.userInput.RestoreQueuedImages(item.Content, item.Images)
	cmd := m.dispatchSubmission(item.Content, !item.NonInteractive)
	if current := m.userInput.Textarea.Value(); current == "" || current == draft {
		if current == "" {
			m.userInput.Textarea.SetValue(draft)
			m.userInput.Textarea.CursorEnd()
		}
		m.userInput.Images.Pending = draftImages
		m.userInput.Images.NextID = draftNextID
	}
	return cmd
}

// SubmitToAgent is the single exit point for "send this message to the
// agent" — user Enter, slash command output, skill button, cron fire,
// hook continuation, hub notification. Ensures the agent session is up,
// pushes the already-identified message onto its inbox, returns the
// outbox-poll cmd.
// On no-provider or ensureAgentRuntime failure, posts a notice and
// returns a commit cmd (the agent is not contacted).
func (m *model) SubmitToAgent(msg core.Message) tea.Cmd {
	return m.submit(pendingMessage{Message: msg, FromUser: true})
}

// submit is SubmitToAgent for any message, a harness one included.
func (m *model) submit(p pendingMessage) tea.Cmd {
	if m.deferFlowMainInput(p) {
		return tea.Batch(m.CommitMessages()...)
	}
	if p.Completion != nil {
		if m.env.LLMProvider == nil {
			closeAutopilot(p.Completion)
			return m.notifyNoProvider()
		}
		if !m.pendingMessages.CanDeliver(false) || m.pendingMessages.Len() != 0 || m.conv.Stream.Active || m.conv.Compact.Active || m.pendingBranchSummary != nil {
			closeAutopilot(p.Completion)
			return nil
		}
		startCmd, err := m.ensureAgentRuntime()
		if err != nil {
			closeAutopilot(p.Completion)
			m.conv.AddNotice("Failed to start agent: " + err.Error())
			return tea.Batch(m.CommitMessages()...)
		}
		m.pendingStopHook = nil
		m.pendingMessages.Enqueue(p)
		m.env.DetectThinkingKeywords(p.Text())
		return tea.Batch(startCmd, m.sendPendingMessages())
	}
	m.pendingStopHook = nil
	m.pendingMessages.Enqueue(p)
	if !m.pendingMessages.CanDeliver(false) {
		return tea.Batch(m.CommitMessages()...)
	}
	content := p.Text()
	log.Logger().Sugar().Debugf("SubmitToAgent: %q", widgets.TruncateText(content, 60))
	if m.env.LLMProvider == nil {
		return m.notifyNoProvider()
	}

	startCmd, err := m.ensureAgentRuntime()
	if err != nil {
		m.conv.AddNotice("Failed to start agent: " + err.Error())
		return tea.Batch(m.CommitMessages()...)
	}

	m.env.DetectThinkingKeywords(content)

	sendCmd := m.sendPendingMessages()
	if startCmd != nil {
		return tea.Batch(startCmd, sendCmd)
	}
	return sendCmd
}

// notifyNoProvider posts the standard "no provider connected" notice
// and returns a commit cmd.
func (m *model) notifyNoProvider() tea.Cmd {
	m.conv.AddNotice(input.NoProviderMsg)
	return tea.Batch(m.CommitMessages()...)
}

// HandleSkillInvocation runs the agent against the pending skill
// invocation: consume → append to conv → SubmitToAgent. Plugin root
// (if the skill came from a plugin) is set on the agent so hooks/tools
// fired during the turn see PLUGIN_ROOT pointing at that plugin.
func (m *model) HandleSkillInvocation() tea.Cmd {
	displayMsg, fullMsg, pluginRoot := m.userInput.Skill.ConsumeInvocation()
	if m.env.LLMProvider == nil {
		return m.notifyNoProvider()
	}
	msg, _ := m.conv.Append(core.ChatMessage{Role: core.ChatUser, Content: fullMsg, DisplayContent: displayMsg}).ToMessage()
	if pluginRoot != "" {
		if m.pendingMessages.Cancelling() != nil {
			m.pendingPluginRoot = pluginRoot
		} else {
			m.features.Agent.SetPluginRoot(pluginRoot)
		}
	}
	return m.SubmitToAgent(msg)
}
