package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/infra/filecache"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ErrNothingToCompact avoids summarizing a chain already below the native floor.
var ErrNothingToCompact = errors.New("the conversation is already too short to shorten")

// CompactRequest snapshots manual summarization input before asynchronous work.
// Messages must already be adapted to the selected provider's capabilities.
type CompactRequest struct {
	Ctx          context.Context
	Client       *llm.Client
	Messages     []core.Message
	SummaryFocus string
	PromptText   string // blank uses the built-in prompt
	PreCompact   func(context.Context) hook.HookOutcome
	Trigger      string
	Completion   *session.Completion
	Err          error
}

type CompactResult struct {
	Summary       string
	OriginalCount int
	TokensBefore  int
	Details       *session.CompactDetails
	Trigger       string
	Completion    *session.Completion
	Err           error
}

// Compaction builds the deferred core.Compaction carrying this result's
// summary and structured compaction metadata (TokensBefore, Details).
func (r CompactResult) Compaction() core.Compaction {
	return r.Completion.Compaction(r.Summary, session.CompactionOptions{
		TokensBefore: r.TokensBefore,
		Details:      r.Details,
	})
}

// Run preserves PreCompact's advisory context, including on a hook block or error.
// The caller's context owns both hook execution and the model request.
func (r CompactRequest) Run() (result CompactResult) {
	result.Trigger, result.Completion = r.Trigger, r.Completion
	defer func() {
		if result.Err != nil {
			result.Err = errors.Join(result.Err, r.Completion.Close())
		}
	}()
	if r.Err != nil {
		result.Err = r.Err
		return result
	}
	if err := r.Ctx.Err(); err != nil {
		result.Err = err
		return result
	}
	focus := r.SummaryFocus
	if r.PreCompact != nil {
		outcome := r.PreCompact(r.Ctx)
		var recording *hook.RecordingError
		if errors.As(outcome.Error, &recording) {
			result.Err = outcome.Error
			return result
		}
		if outcome.AdditionalContext != "" {
			if focus != "" {
				focus += "\n"
			}
			focus += outcome.AdditionalContext
		}
	}
	if err := r.Ctx.Err(); err != nil {
		result.Err = err
		return result
	}
	var prevRead, prevMod []string
	if prev := r.Completion.LastCompactionDetails(); prev != nil {
		prevRead, prevMod = prev.ReadFiles, prev.ModifiedFiles
	}
	result.Summary, result.OriginalCount, result.TokensBefore, result.Details, result.Err = compactConversation(r.Ctx, r.Client, r.Messages, focus, r.PromptText, prevRead, prevMod, r.Completion.Admission())
	if result.Err == nil {
		result.Err = r.Ctx.Err()
	}
	return result
}

func CompactConversation(ctx context.Context, c *llm.Client, msgs []core.Message, focus string, admission llm.CompletionAdmission) (summary string, count int, err error) {
	summary, count, _, _, err = compactConversation(ctx, c, msgs, focus, "", nil, nil, admission)
	return summary, count, err
}

func compactConversation(ctx context.Context, c *llm.Client, msgs []core.Message, focus, prompt string, prevRead, prevMod []string, admission llm.CompletionAdmission) (summary string, count, tokensBefore int, details *session.CompactDetails, err error) {
	count = len(msgs)
	if count < core.MinMessagesToCompact {
		return "", count, 0, nil, ErrNothingToCompact
	}
	tokensBefore = (&ai.Request{Messages: msgs}).EstimateTokens()
	readFiles, modifiedFiles := core.TrackedFilesForCompaction(msgs, prevRead, prevMod)
	if len(readFiles) > 0 || len(modifiedFiles) > 0 {
		details = &session.CompactDetails{
			ReadFiles:     readFiles,
			ModifiedFiles: modifiedFiles,
		}
	}
	conversationText, incremental := core.PrepareCompactionText(msgs, core.CompactionTextOptions{Focus: focus})
	if prompt == "" {
		prompt = system.ResolveCompactPrompt(nil, incremental)
	}
	response, err := c.CompleteUncached(ctx, prompt, []core.Message{core.UserMessage(conversationText, nil)}, nil, core.CompactMaxTokens, admission)
	if err != nil {
		return "", count, tokensBefore, details, fmt.Errorf("failed to generate summary: %w", err)
	}
	summary, err = core.ValidateSummaryResponse(response, "compaction")
	if err != nil {
		return "", count, tokensBefore, details, err
	}
	summary = core.WithTrackedFiles(summary, readFiles, modifiedFiles)
	return core.WithRecentRequests(summary, msgs, c.ContextBudget()), count, tokensBefore, details, nil
}

// RecordManualCompaction persists the native boundary for a conversation with no
// running agent. The caller replaces its chain only after this succeeds.
func RecordManualCompaction(opened *session.Session, result CompactResult) (core.Message, core.Compacted, error) {
	if opened == nil || !result.Completion.OwnedBy(opened) {
		return core.Message{}, core.Compacted{}, fmt.Errorf("compaction requires its original session completion")
	}
	summary := core.UserMessage(core.FormatCompactSummary(result.Summary), nil)
	summary.ID = core.NewMessageID()
	info := core.Compacted{Summary: result.Summary, OriginalCount: result.OriginalCount, SummaryMessageID: summary.ID, Trigger: "manual"}
	return summary, info, result.Compaction().Finish(context.Background(), summary)
}

// PostCompact refreshes context in native order. refreshMemory updates the
// caller's instruction cache; the return value is only a presentation count.
func PostCompact(info core.Compacted, hooks hook.Handler, reminders *reminder.Queue, files *filecache.Cache, refreshMemory func()) int {
	trigger := info.Trigger
	if trigger == "" {
		trigger = "auto"
	}
	if hooks != nil {
		hooks.ExecuteAsync(hook.PostCompact, hook.HookInput{Trigger: trigger})
	}
	if refreshMemory != nil {
		refreshMemory()
	}
	if reminders == nil {
		return 0
	}
	reminders.ResetConversation()
	if len(info.Reminders) != 0 {
		msg := core.UserMessage("", nil)
		msg.Content = reminder.AppendBlocks(msg.Content, info.Reminders...)
		reminders.RestoreHistory([]core.Message{msg})
	}
	if trigger == "manual" && files != nil {
		if restored, _ := files.RestoreRecent(); len(restored) > 0 {
			reminders.EnqueueWithSource(filecache.FormatRestoredFiles(restored), reminder.SourceRestoredFiles)
			return len(restored)
		}
	}
	return 0
}
