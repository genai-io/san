package session

import (
	"context"
	"fmt"

	"github.com/genai-io/sdk-go/pkg/ai"
)

// Head returns the active branch tip seq of this session.
func (s *Session) Head() uint64 {
	p := s.Snapshot()
	return p.Head()
}

// Tree returns the immutable session tree with current Attrs.Labels attached.
func (s *Session) Tree() Tree {
	snapshot := s.Snapshot()
	var labels map[uint64]string
	if s.store != nil {
		if attrs, err := s.store.Attrs(context.Background(), s.ID()); err == nil && len(attrs.Labels) > 0 {
			labels = attrs.Labels
		}
	}
	return snapshot.Tree(labels)
}

// ProjectAt returns the branch projection at any committed tree node seq
// without switching the session's active head.
func (s *Session) ProjectAt(seq uint64) (Projection, error) {
	snapshot := s.Snapshot()
	return snapshot.ProjectAt(seq)
}

// SwitchBranch moves the active branch head to target without creating a tree
// node. Persists a session-wide branch.switch meta event so resuming restores
// the selected branch even before another turn is sent.
func (s *Session) SwitchBranch(ctx context.Context, head uint64) error {
	return s.write(ctx, func(p *Projection) ([]Event, error) {
		if head == 0 || !p.isTreeEvent(head) {
			return nil, fmt.Errorf("branch head %d is not a tree node", head)
		}
		if head == p.Head() {
			return nil, nil
		}
		return []Event{{
			Type:    EventBranchSwitch,
			Payload: BranchSwitchPayload{Head: head},
		}}, nil
	})
}

// SummarizeBranch switches to target by appending a branch.summarize summary of
// the abandoned branch rooted at from. The summary joins the new branch's
// active context and advances Head to the new summary node.
func (s *Session) SummarizeBranch(ctx context.Context, target, from uint64, summary ai.Message, src *EventRef, details *CompactDetails) error {
	return s.write(ctx, func(p *Projection) ([]Event, error) {
		if target == 0 || !p.isTreeEvent(target) {
			return nil, fmt.Errorf("branch target %d is not a tree node", target)
		}
		if from == 0 || !p.isTreeEvent(from) {
			return nil, fmt.Errorf("branch from %d is not a tree node", from)
		}
		return []Event{{
			Parent:  target,
			Type:    EventBranchSummarize,
			Source:  src,
			Payload: BranchSummarizePayload{From: from, Summary: summary, Details: details},
		}}, nil
	})
}

// EditContext appends a branch-local context.edit modifying the model-visible
// content of an earlier message on the active path (SetField replaces content
// blocks; ClearField omits the message from ActiveMessages). Raw history, UI
// display and usage accounting stay untouched.
func (s *Session) EditContext(ctx context.Context, edit ContextEditPayload) error {
	return s.Append(ctx, Event{
		Type:    EventContextEdit,
		Payload: edit,
	})
}
