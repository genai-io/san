package agent

import (
	"context"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

const maxAgentNameRunes = 80

func validateAgentName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("name is required")
	}
	if utf8.RuneCountInString(name) > maxAgentNameRunes {
		return "", fmt.Errorf("name must be at most %d characters", maxAgentNameRunes)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("name must not contain control characters")
		}
	}
	return name, nil
}

func agentOwnedBySession(info task.TaskInfo, owner string) bool {
	return owner == "" || info.ParentSessionID == "" || info.ParentSessionID == owner
}

func newerAgentInfo(cand, best task.TaskInfo) bool {
	if cand.CreatedSeq != best.CreatedSeq {
		return cand.CreatedSeq > best.CreatedSeq
	}
	return cand.StartTime.After(best.StartTime)
}

func findOwnedAgentByName(ctx context.Context, name string) (task.BackgroundTask, bool) {
	owner := task.SessionIDFromContext(ctx)
	var bestMatch task.BackgroundTask
	var bestInfo task.TaskInfo
	var fallback task.BackgroundTask
	for _, bgTask := range task.FromContext(ctx).List() {
		if bgTask.GetType() != task.TaskTypeAgent {
			continue
		}
		info := bgTask.GetStatus()
		if !agentOwnedBySession(info, owner) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(info.AgentName), name) {
			if bestMatch == nil || newerAgentInfo(info, bestInfo) {
				bestMatch = bgTask
				bestInfo = info
			}
			continue
		}
		if info.ID == name {
			fallback = bgTask
		}
	}
	if bestMatch != nil {
		return bestMatch, true
	}
	if fallback != nil {
		return fallback, true
	}
	return nil, false
}

func lookupOwnedAgentByName(ctx context.Context, name string) (task.BackgroundTask, error) {
	if worker, ok := findOwnedAgentByName(ctx, name); ok {
		return worker, nil
	}
	owner := task.SessionIDFromContext(ctx)
	for _, bgTask := range task.FromContext(ctx).List() {
		info := bgTask.GetStatus()
		if bgTask.GetType() == task.TaskTypeAgent && strings.EqualFold(strings.TrimSpace(info.AgentName), name) && !agentOwnedBySession(info, owner) {
			return nil, fmt.Errorf("agent %q belongs to a different parent session", name)
		}
		if bgTask.GetType() != task.TaskTypeAgent && info.ID == name {
			if bgTask.GetType() == task.TaskTypeBash {
				return nil, fmt.Errorf("task %s is a background Bash command; manage its process group with Bash instead", name)
			}
			return nil, fmt.Errorf("task %s is a background %s task, not an agent", name, bgTask.GetType())
		}
	}
	return nil, fmt.Errorf("agent not found: %s", name)
}

func listAgents(ctx context.Context) toolresult.ToolResult {
	pool := task.FromContext(ctx)
	owner := task.SessionIDFromContext(ctx)
	latestByName := make(map[string]task.TaskInfo)
	for _, bgTask := range pool.List() {
		if bgTask.GetType() != task.TaskTypeAgent {
			continue
		}
		info := bgTask.GetStatus()
		if !agentOwnedBySession(info, owner) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(info.AgentName))
		if key == "" {
			key = info.ID
		}
		if prev, exists := latestByName[key]; !exists || newerAgentInfo(info, prev) {
			latestByName[key] = info
		}
	}
	lines := make([]string, 0, len(latestByName))
	for _, info := range latestByName {
		label := displayAgentLabel(info.AgentName)
		line := fmt.Sprintf("%s [%s]", label, info.Status)
		if info.Description != "" {
			line += " — " + info.Description
		}
		if info.StepCount > 0 {
			line += fmt.Sprintf(" (%d steps)", info.StepCount)
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	if len(lines) == 0 {
		return toolresult.ToolResult{Success: true, Output: "No agents in this session."}
	}
	return toolresult.ToolResult{Success: true, Output: strings.Join(lines, "\n")}
}

func inspectAgent(ctx context.Context, name string) toolresult.ToolResult {
	const maxInlineOutput = 8_192
	worker, err := lookupOwnedAgentByName(ctx, name)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	info := worker.GetStatus()
	var b strings.Builder
	fmt.Fprintf(&b, "Agent: %s\nStatus: %s\nSteps: %d", displayAgentLabel(info.AgentName), info.Status, info.StepCount)
	if info.Description != "" {
		fmt.Fprintf(&b, "\nDescription: %s", info.Description)
	}
	if info.OutputFile != "" {
		fmt.Fprintf(&b, "\nTranscript: %s", info.OutputFile)
	}
	if info.Error != "" {
		fmt.Fprintf(&b, "\nError: %s", info.Error)
	}
	if out := strings.TrimSpace(info.Output); out != "" {
		if len(out) > maxInlineOutput {
			out = core.UTF8Suffix(out, maxInlineOutput)
			fmt.Fprintf(&b, "\n\nOutput (tail %d of %d bytes):\n%s", len(out), len(info.Output), out)
		} else {
			fmt.Fprintf(&b, "\n\nOutput:\n%s", out)
		}
	}
	return toolresult.ToolResult{Success: true, Output: b.String()}
}

func killAgent(ctx context.Context, bgTask task.BackgroundTask, name string, pinnedAttempt int, pinned bool) toolresult.ToolResult {
	attempt := pinnedAttempt
	if !pinned {
		attempt = bgTask.GetStatus().Attempt
	}
	if err := task.FromContext(ctx).KillAttempt(bgTask.GetID(), attempt); err != nil {
		return toolresult.NewErrorResult(fmt.Sprintf("failed to kill agent %q: %v", name, err))
	}

	info := bgTask.GetStatus()
	output := fmt.Sprintf("Agent killed.\nAgent: %s\nSteps: %d\nStatus: %s",
		displayAgentLabel(info.AgentName), info.StepCount, info.Status)
	if info.Output != "" {
		output += fmt.Sprintf("\n\nOutput before kill:\n%s", info.Output)
	}
	return toolresult.ToolResult{
		Success: true,
		Output:  output,
	}
}

type continuationApproval struct {
	TaskID     string `json:"task_id"`
	Name       string `json:"name"`
	Attempt    int    `json:"attempt"`
	WasRunning bool   `json:"was_running,omitempty"`
}

func deliverOrResumeAgent(ctx context.Context, executor tool.AgentExecutor, toolName, name, subject, message string, approvedCont *continuationApproval) toolresult.ToolResult {
	bgTask, err := lookupOwnedAgentByName(ctx, name)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	info := bgTask.GetStatus()
	if approvedCont != nil && (approvedCont.TaskID != info.ID || approvedCont.Attempt != info.Attempt) {
		return toolresult.NewErrorResult("agent execution changed after continuation approval; inspect its latest state before retrying")
	}

	observedWorker, _ := bgTask.(*task.AgentTask)
	observedAttempt := info.Attempt
	if info.Status != task.StatusRunning {
		if observedWorker != nil && (info.Status == task.StatusCompleted || info.Status == task.StatusFailed) {
			return handoffClosingWorker(ctx, executor, toolName, observedWorker, observedAttempt, subject, message, approvedCont, false)
		}
		return continueWorker(ctx, executor, toolName, info, subject, message, approvedCont, false)
	}

	display := agentMessageSubject(subject)
	sourceSession, sourceSeq := tool.MessageSourceFromContext(ctx)
	sendErr := mail.SendErr(mail.Message{
		SourceSession: sourceSession,
		SourceSeq:     sourceSeq,
		SessionID:     task.SessionIDFromContext(ctx),
		From:          mail.Main,
		To:            info.ID,
		Subject:       display,
		Content:       wrapAgentMessage(mail.Main, display, message),
	})
	if sendErr != nil {
		if errors.Is(sendErr, mail.ErrInboxClosing) && observedWorker != nil {
			return handoffClosingWorker(ctx, executor, toolName, observedWorker, observedAttempt, subject, message, approvedCont, true)
		}
		if errors.Is(sendErr, mail.ErrNoRecipient) && observedWorker != nil {
			current, found := task.FromContext(ctx).Get(info.ID)
			curInfo := observedWorker.GetStatus()
			if found && current == observedWorker && curInfo.Attempt == observedAttempt &&
				(curInfo.Status == task.StatusCompleted || curInfo.Status == task.StatusFailed) &&
				tool.AgentIDFromContext(ctx) == "" && task.SessionIDFromContext(ctx) != "" && task.SessionIDFromContext(ctx) == curInfo.ParentSessionID {
				return handoffClosingWorker(ctx, executor, toolName, observedWorker, observedAttempt, subject, message, approvedCont, true)
			}
		}
		return toolresult.NewErrorResult(undeliverableAgentReason(name, bgTask.GetStatus(), sendErr))
	}

	return toolresult.ToolResult{
		Success: true,
		Output:  toolresult.SendMessageQueuedPrefix + displayAgentLabel(info.AgentName) + "; the agent reads queued messages at its next step. This is not an acknowledgment or completion. Continue with your task.",
	}
}

func handoffClosingWorker(ctx context.Context, executor tool.AgentExecutor, toolName string, worker *task.AgentTask, attempt int, subject, message string, approvedCont *continuationApproval, escalatedFromRunning bool) toolresult.ToolResult {
	fail := func(reason string) toolresult.ToolResult { return toolresult.NewErrorResult(reason) }
	info := worker.GetStatus()
	owner := task.SessionIDFromContext(ctx)
	if tool.AgentIDFromContext(ctx) != "" || owner == "" || owner != info.ParentSessionID {
		return fail("only the owning main conversation can continue a closing agent; this message was not queued")
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := worker.WaitForAttemptCompletionContext(waitCtx, attempt); err != nil {
		return fail(fmt.Sprintf("agent %q is closing; this message was not queued and no continuation was started: %v", displayAgentLabel(info.AgentName), err))
	}
	current, found := task.FromContext(ctx).Get(info.ID)
	info = worker.GetStatus()
	if !found || current != worker || info.Attempt != attempt || info.ParentSessionID != owner {
		return fail("selected agent execution changed during closing; this message was not queued and no continuation was started")
	}
	return continueWorker(ctx, executor, toolName, info, subject, message, approvedCont, escalatedFromRunning)
}

func continueWorker(ctx context.Context, executor tool.AgentExecutor, toolName string, info task.TaskInfo, subject, message string, approvedCont *continuationApproval, escalatedFromRunning bool) toolresult.ToolResult {
	fail := func(reason string) toolresult.ToolResult { return toolresult.NewErrorResult(reason) }
	if tool.AgentIDFromContext(ctx) != "" || task.SessionIDFromContext(ctx) == "" || task.SessionIDFromContext(ctx) != info.ParentSessionID {
		return fail("only the owning main conversation can continue an idle agent")
	}
	if info.Status == task.StatusStopped || info.Status == task.StatusKilled {
		return fail(terminalMessageReason(displayAgentLabel(info.AgentName), info.Status))
	}
	if !task.RecoveryBudgetAvailable(info.Attempts) {
		return fail("agent exhausted its corrective recovery budget; inspect existing results and report the blocker")
	}
	if executor == nil {
		return fail("agent executor unavailable; no new conversation was started")
	}
	alreadyApproved := false
	if approvedCont != nil {
		if approvedCont.TaskID != info.ID || approvedCont.Attempt != info.Attempt {
			return fail("agent execution changed after continuation approval; inspect its latest state before retrying")
		}
		if !approvedCont.WasRunning {
			alreadyApproved = true
		}
	} else if !escalatedFromRunning && tool.ConsumePreAuthorized(ctx, tool.ToolSubagent) {
		alreadyApproved = true
	}
	if !alreadyApproved {
		targetName := strings.TrimSpace(info.AgentName)
		if targetName == "" {
			targetName = info.ID
		}
		input := map[string]any{
			"action":        agentActionContinue,
			"name":          targetName,
			"prompt":        message,
			"description":   subject,
			"_continuation": continuationApproval{TaskID: info.ID, Name: targetName, Attempt: info.Attempt},
		}
		if allowed, reason := tool.CheckPermission(ctx, tool.ToolSubagent, input); !allowed {
			return fail(reason)
		}
	}
	if err := ctx.Err(); err != nil {
		return fail(err.Error())
	}
	sourceSession, sourceSeq := tool.MessageSourceFromContext(ctx)
	next, err := executor.RunBackground(tool.AgentExecRequest{
		SourceSession:    sourceSession,
		SourceSeq:        sourceSeq,
		ResumeTaskID:     info.ID,
		ResumeAttempt:    info.Attempt,
		Prompt:           wrapAgentMessage(mail.Main, subject, message),
		ParentToolCallID: core.ToolCallIDFromContext(ctx),
		Background:       true,
	})
	if err != nil {
		return fail(err.Error())
	}
	return toolresult.ToolResult{
		Success: true,
		Output:  toolresult.SendMessageResumedPrefix + displayAgentLabel(info.AgentName) + " started its next execution in the original session. Completion will be notified separately.",
		Details: toolresult.AgentDetails{TaskID: info.ID, Identity: next.Identity},
		HookResponse: map[string]any{
			"backgroundTask": map[string]any{
				"taskId": info.ID, "agentName": info.AgentName,
				"description": info.Description, "outputFile": next.OutputFile, "toolName": toolName,
			},
		},
	}
}

func agentMessageSubject(subject string) string {
	if subject == "" {
		return "Message from main"
	}
	return "From main: " + subject
}

func undeliverableAgentReason(name string, info task.TaskInfo, sendErr error) string {
	if errors.Is(sendErr, mail.ErrInboxFull) {
		return fmt.Sprintf("agent %q already has the maximum number of unread messages; this message was not queued and will not be retried automatically — do not retry or poll in a loop", name)
	}
	if info.Status == task.StatusRunning {
		return fmt.Sprintf("agent %q is still marked running, but message delivery failed: %v", name, sendErr)
	}
	if info.Status == task.StatusStopped || info.Status == task.StatusKilled {
		return terminalMessageReason(name, info.Status)
	}
	return fmt.Sprintf("agent %q (status %s) did not accept the message: %v", name, info.Status, sendErr)
}

func terminalMessageReason(name string, status task.TaskStatus) string {
	if status == task.StatusStopped || status == task.StatusKilled {
		return fmt.Sprintf("agent %q was terminated (status %s) and cannot be resumed; use action=\"start\" to launch a fresh agent", name, status)
	}
	return fmt.Sprintf("agent %q has no active execution (status %s); use Subagent(action=\"continue\", name=%q, prompt=...) from main to resume it", name, status, name)
}

func wrapAgentMessage(from, subject, text string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<subagent-message from=\"%s\" subject=\"%s\">\n", html.EscapeString(from), html.EscapeString(subject))
	b.WriteString(tool.EscapeXMLText(text))
	b.WriteString("\n</subagent-message>")
	return b.String()
}
