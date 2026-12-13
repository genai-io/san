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

// CompactBranchRequest snapshots the inputs needed to summarize an abandoned
// branch and attach a branch.compact node onto Target.
type CompactBranchRequest struct {
	Ctx         context.Context
	Owner       *session.Session
	Client      *llm.Client
	Target      uint64
	From        uint64
	Focus       string
	TokenBudget int
}

// CompactBranchResult reports the committed branch summary node and new projection.
type CompactBranchResult struct {
	Summary    core.Message
	Projection session.Projection
	Details    *session.CompactDetails
}

// Run collects abandoned branch entries, summarizes them uncached, and commits
// branch.compact atomically with its inference.finish.
func (r CompactBranchRequest) Run() (CompactBranchResult, error) {
	if r.Owner == nil {
		return CompactBranchResult{}, fmt.Errorf("branch compaction requires an opened session")
	}
	if r.Client == nil {
		return CompactBranchResult{}, fmt.Errorf("branch compaction requires an llm client")
	}
	if err := r.Ctx.Err(); err != nil {
		return CompactBranchResult{}, err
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
			return CompactBranchResult{}, err
		}
		return CompactBranchResult{Projection: r.Owner.Snapshot()}, nil
	}

	budget := r.TokenBudget
	if budget <= 0 {
		budget = core.KeepRecentTokens
	}
	input := core.PrepareBranchCompact(msgs, prevRead, prevMod, budget)
	promptText := core.BuildBranchCompactText(input, r.Focus)

	comp := r.Owner.Completion(session.PurposeBranchCompaction)
	response, err := r.Client.CompleteUncached(
		r.Ctx,
		core.BranchCompactPrompt,
		[]core.Message{core.UserMessage(promptText, nil)},
		nil,
		core.CompactMaxTokens,
		comp.Admission(),
	)
	if err != nil {
		return CompactBranchResult{}, errors.Join(fmt.Errorf("branch compact failed: %w", err), comp.Close())
	}
	text := strings.TrimSpace(response.Content.Text())
	if text == "" {
		return CompactBranchResult{}, errors.Join(fmt.Errorf("branch compact produced empty output"), comp.Close())
	}

	formatted := core.FormatBranchCompact(text, input.ReadFiles, input.ModifiedFiles)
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
		Type:   session.EventBranchCompact,
		Payload: session.BranchCompactPayload{
			From:    from,
			Summary: summaryMsg,
			Details: details,
		},
	})
	if err != nil {
		return CompactBranchResult{}, errors.Join(err, comp.Close())
	}
	return CompactBranchResult{
		Summary:    summaryMsg,
		Projection: r.Owner.Snapshot(),
		Details:    details,
	}, nil
}

func abandonedBranchMessages(events []session.Event) (msgs []core.Message, prevRead, prevMod []string) {
	// Honor latest context.update within the abandoned span.
	updates := map[string]session.ContextUpdatePayload{}
	for _, e := range events {
		if upd, ok := e.Payload.(*session.ContextUpdatePayload); ok {
			updates[upd.MessageID] = *upd
		}
	}
	applyUpdate := func(m ai.Message) (ai.Message, bool) {
		upd, ok := updates[m.ID]
		if !ok {
			return m, true
		}
		if upd.Content.Value == nil {
			return ai.Message{}, false
		}
		m.Content = upd.Content.Value.Clone()
		return m, true
	}
	for _, e := range events {
		switch p := e.Payload.(type) {
		case *session.MessageAppendPayload:
			for _, m := range p.Messages {
				if out, keep := applyUpdate(m); keep {
					msgs = append(msgs, out)
				}
			}
		case *session.ContextCompactPayload:
			if p.Details != nil {
				prevRead = append(prevRead, p.Details.ReadFiles...)
				prevMod = append(prevMod, p.Details.ModifiedFiles...)
			}
			if out, keep := applyUpdate(p.Summary); keep {
				msgs = append(msgs, out)
			}
		case *session.BranchCompactPayload:
			if p.Details != nil {
				prevRead = append(prevRead, p.Details.ReadFiles...)
				prevMod = append(prevMod, p.Details.ModifiedFiles...)
			}
			if out, keep := applyUpdate(p.Summary); keep {
				msgs = append(msgs, out)
			}
		}
	}
	return msgs, prevRead, prevMod
}
