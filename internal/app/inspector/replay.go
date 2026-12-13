package inspector

import (
	"context"
	"fmt"

	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type nativeState struct {
	Seq      uint64                       `json:"seq"`
	Head     uint64                       `json:"head,omitempty"`
	Branches int                          `json:"branches,omitempty"`
	Event    *session.Event               `json:"event,omitempty"`
	Identity session.SessionCreatePayload `json:"identity"`
	Context  *ai.Request                  `json:"context"`
	Request  *ai.Request                  `json:"request,omitempty"`
	History  []ai.Message                 `json:"history,omitempty"`
}

type treeNodeView struct {
	Seq      uint64            `json:"seq"`
	Parent   uint64            `json:"parent"`
	Type     session.EventType `json:"type"`
	Time     int64             `json:"time"`
	Label    string            `json:"label,omitempty"`
	OnBranch bool              `json:"onBranch"`
	Children []uint64          `json:"children,omitempty"`
}

type treeView struct {
	Head       uint64            `json:"head"`
	Branches   int               `json:"branches"`
	Leaves     []uint64          `json:"leaves"`
	Labels     map[uint64]string `json:"labels,omitempty"`
	TotalUsage ai.Usage          `json:"totalUsage"`
	Nodes      []treeNodeView    `json:"nodes"`
}

func (s *Server) readState(ctx context.Context, id string, seq uint64) (nativeState, error) {
	p, err := s.store.Read(ctx, id)
	if err != nil {
		return nativeState{}, err
	}
	events := p.Events()
	tree := p.Tree()
	st := nativeState{
		Seq:      seq,
		Head:     p.Head(),
		Branches: tree.BranchCount(),
		Identity: p.Identity(),
	}
	contextSeq := seq
	if seq == 0 {
		st.Seq = p.Head()
		contextSeq = p.Head()
		st.History = p.Messages()
	} else {
		if seq > uint64(len(events)) {
			return nativeState{}, fmt.Errorf("event sequence out of range")
		}
		event := events[seq-1]
		st.Event = &event
		if event.Type == session.EventBranchUpdate {
			contextSeq = event.Payload.(*session.BranchUpdatePayload).Head
		} else if event.Seq != 1 && event.Parent == 0 {
			contextSeq = p.Head()
		}
	}
	st.Context, err = s.store.ContextRequest(ctx, id, contextSeq)
	if err != nil {
		return nativeState{}, err
	}
	if st.Event != nil && st.Event.Type == session.EventInferenceStart {
		st.Request, err = s.store.InferenceRequest(ctx, id, seq)
	}
	return st, err
}

func (s *Server) readTree(ctx context.Context, id string) (treeView, error) {
	tree, err := s.store.ReadTree(ctx, id)
	if err != nil {
		return treeView{}, err
	}
	attrs, err := s.store.Attrs(ctx, id)
	if err != nil {
		return treeView{}, err
	}
	head := tree.Head()
	onBranch := map[uint64]bool{}
	for _, e := range tree.Path(head) {
		onBranch[e.Seq] = true
	}
	proj := tree.Projection()
	events := proj.Events()
	nodes := make([]treeNodeView, 0, len(events))
	for _, e := range events {
		n, ok := tree.Node(e.Seq)
		if !ok {
			continue
		}
		var kids []uint64
		for _, c := range n.Children {
			kids = append(kids, c.Seq)
		}
		nodes = append(nodes, treeNodeView{
			Seq:      n.Seq,
			Parent:   n.Parent,
			Type:     n.Event.Type,
			Time:     n.Event.Time,
			Label:    n.Label,
			OnBranch: onBranch[n.Seq],
			Children: kids,
		})
	}
	return treeView{
		Head:       head,
		Branches:   tree.BranchCount(),
		Leaves:     tree.Leaves(),
		Labels:     attrs.Labels,
		TotalUsage: tree.TotalUsage(),
		Nodes:      nodes,
	}, nil
}
