package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// SwitchBranch moves the opened session's active head to target and reloads
// the live agent's message list from the target branch's ActiveMessages.
func (s *Runtime) SwitchBranch(ctx context.Context, owner *session.Session, target uint64) (session.Projection, error) {
	if owner == nil {
		return session.Projection{}, fmt.Errorf("branch switch requires an opened session")
	}
	if err := owner.SwitchBranch(ctx, target); err != nil {
		return session.Projection{}, err
	}
	proj := owner.Snapshot()
	s.SetMessages(proj.ActiveMessages())
	return proj, nil
}

// SummarizeBranchRequest snapshots the inputs needed to summarize an abandoned
// branch and attach a branch.summarize node onto Target.
type SummarizeBranchRequest struct {
	Ctx         context.Context
	Owner       *session.Session
	Client      *llm.Client
	Target      uint64
	From        uint64
	Focus       string
	TokenBudget int
}

// SummarizeBranchResult reports the committed branch summary node and new projection.
type SummarizeBranchResult struct {
	Summary    core.Message
	Projection session.Projection
	Details    *session.CompactDetails
}

// Run collects abandoned branch entries, summarizes them uncached, and commits
// branch.summarize atomically with its inference.finish.
func (r SummarizeBranchRequest) Run() (SummarizeBranchResult, error) {
	if r.Owner == nil {
		return SummarizeBranchResult{}, fmt.Errorf("branch summary requires an opened session")
	}
	if r.Client == nil {
		return SummarizeBranchResult{}, fmt.Errorf("branch summary requires an llm client")
	}
	if err := r.Ctx.Err(); err != nil {
		return SummarizeBranchResult{}, err
	}

	tree := r.Owner.Tree()
	from := r.From
	if from == 0 {
		from = tree.Head()
	}
	abandoned := tree.Abandoned(from, r.Target)
	msgs, prevRead, prevMod := abandonedBranchMessages(abandoned)
	if len(msgs) == 0 {
		if err := r.Owner.SwitchBranch(r.Ctx, r.Target); err != nil {
			return SummarizeBranchResult{}, err
		}
		return SummarizeBranchResult{Projection: r.Owner.Snapshot()}, nil
	}

	budget := r.TokenBudget
	if budget <= 0 {
		budget = core.KeepRecentTokens
	}
	input := core.PrepareBranchSummary(msgs, prevRead, prevMod, budget)
	promptText := core.BuildBranchSummaryText(input, r.Focus)

	comp := r.Owner.Completion(session.PurposeBranchSummary)
	response, err := r.Client.CompleteUncached(
		r.Ctx,
		core.BranchSummaryPrompt,
		[]core.Message{core.UserMessage(promptText, nil)},
		nil,
		core.CompactMaxTokens,
		comp.Admission(),
	)
	if err != nil {
		return SummarizeBranchResult{}, errors.Join(fmt.Errorf("branch summary failed: %w", err), comp.Close())
	}
	text := strings.TrimSpace(response.Content.Text())
	if text == "" {
		return SummarizeBranchResult{}, errors.Join(fmt.Errorf("branch summary produced empty output"), comp.Close())
	}

	formatted := core.FormatBranchSummary(text, input.ReadFiles, input.ModifiedFiles)
	summaryMsg := core.UserMessage(formatted, nil)
	summaryMsg.ID = core.NewMessageID()
	var details *session.CompactDetails
	if len(input.ReadFiles) > 0 || len(input.ModifiedFiles) > 0 {
		details = &session.CompactDetails{
			ReadFiles:     input.ReadFiles,
			ModifiedFiles: input.ModifiedFiles,
		}
	}
	err = comp.Finish(r.Ctx, session.Event{
		Parent: r.Target,
		Type:   session.EventBranchSummarize,
		Payload: session.BranchSummarizePayload{
			From:    from,
			Summary: summaryMsg,
			Details: details,
		},
	})
	if err != nil {
		return SummarizeBranchResult{}, errors.Join(err, comp.Close())
	}
	return SummarizeBranchResult{
		Summary:    summaryMsg,
		Projection: r.Owner.Snapshot(),
		Details:    details,
	}, nil
}

func abandonedBranchMessages(events []session.Event) (msgs []core.Message, prevRead, prevMod []string) {
	// Honor latest context.edit within the abandoned span.
	edits := map[string]session.ContextEditPayload{}
	for _, e := range events {
		if edit, ok := e.Payload.(*session.ContextEditPayload); ok {
			edits[edit.MessageID] = *edit
		}
	}
	applyEdit := func(m ai.Message) (ai.Message, bool) {
		edit, ok := edits[m.ID]
		if !ok {
			return m, true
		}
		if edit.Content.Value == nil {
			return ai.Message{}, false
		}
		m.Content = edit.Content.Value.Clone()
		return m, true
	}
	for _, e := range events {
		switch p := e.Payload.(type) {
		case *session.MessageAppendPayload:
			for _, m := range p.Messages {
				if out, keep := applyEdit(m); keep {
					msgs = append(msgs, out)
				}
			}
		case *session.ContextCompactPayload:
			if p.Details != nil {
				prevRead = append(prevRead, p.Details.ReadFiles...)
				prevMod = append(prevMod, p.Details.ModifiedFiles...)
			}
			if out, keep := applyEdit(p.Summary); keep {
				msgs = append(msgs, out)
			}
		case *session.BranchSummarizePayload:
			if p.Details != nil {
				prevRead = append(prevRead, p.Details.ReadFiles...)
				prevMod = append(prevMod, p.Details.ModifiedFiles...)
			}
			if out, keep := applyEdit(p.Summary); keep {
				msgs = append(msgs, out)
			}
		}
	}
	return msgs, prevRead, prevMod
}
