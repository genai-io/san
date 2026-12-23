package session

import (
	"maps"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// Node is one tree-participating event and its ordered child branches.
// Children are ordered by Seq (chronological creation order).
type Node struct {
	Seq      uint64
	Parent   uint64
	Event    Event
	Children []*Node
	Label    string
}

// BranchTarget is the navigation outcome of selecting a node in a session tree.
// Selecting a user message moves Head to its parent and pre-fills EditorText
// so editing and submitting forks a sibling branch cleanly. Selecting any
// other node moves Head to that node with an empty editor.
type BranchTarget struct {
	Head       uint64
	EditorText string
}

// Tree is an immutable structural view over all committed tree nodes in a
// session, paired with its active Head, Labels and branch projection.
type Tree struct {
	projection Projection
	root       *Node
	nodes      map[uint64]*Node
	leaves     []uint64
	labels     map[uint64]string
}

// Tree builds a structural view over this projection's committed events.
// Optional labels attach user bookmarks from Attrs.Labels without mutating events.
func (p *Projection) Tree(labels ...map[uint64]string) Tree {
	var lbls map[uint64]string
	if len(labels) > 0 && len(labels[0]) > 0 {
		lbls = maps.Clone(labels[0])
	}
	t := Tree{
		projection: *p,
		nodes:      make(map[uint64]*Node, len(p.data.Events)),
		labels:     lbls,
	}
	for _, e := range p.data.Events {
		if e.Seq != 1 && e.Parent == 0 {
			continue // session-wide meta event (branch.switch / detached inference.finish)
		}
		node := &Node{
			Seq:    e.Seq,
			Parent: e.Parent,
			Event:  cloneEvent(e),
			Label:  lbls[e.Seq],
		}
		t.nodes[e.Seq] = node
		if e.Seq == 1 {
			t.root = node
		} else if parent := t.nodes[e.Parent]; parent != nil {
			parent.Children = append(parent.Children, node)
		}
	}
	for _, e := range p.data.Events {
		if n := t.nodes[e.Seq]; n != nil && len(n.Children) == 0 {
			t.leaves = append(t.leaves, e.Seq)
		}
	}
	return t
}

func (t Tree) Head() uint64         { return t.projection.Head() }
func (t Tree) Root() *Node          { return t.root }
func (t Tree) TotalUsage() ai.Usage { return t.projection.TotalUsage() }
func (t Tree) Snapshot() Projection { return t.projection }
func (t Tree) Label(seq uint64) string {
	return t.labels[seq]
}

// Node returns the tree node at seq.
func (t Tree) Node(seq uint64) (*Node, bool) {
	n, ok := t.nodes[seq]
	return n, ok
}

// Children returns the direct children of seq in Seq order.
func (t Tree) Children(seq uint64) []*Node {
	n, ok := t.nodes[seq]
	if !ok {
		return nil
	}
	return slices.Clone(n.Children)
}

// Leaves returns all branch tip seqs in creation order.
func (t Tree) Leaves() []uint64 {
	return slices.Clone(t.leaves)
}

// BranchCount returns the number of branch tips (1 for a linear session).
func (t Tree) BranchCount() int {
	return len(t.leaves)
}

// Path returns the ancestor events from root (1) to seq inclusive.
func (t Tree) Path(seq uint64) []Event {
	var chain []Event
	for cur := seq; cur != 0; {
		n := t.nodes[cur]
		if n == nil {
			return nil
		}
		chain = append(chain, cloneEvent(n.Event))
		if cur == 1 {
			break
		}
		cur = n.Parent
	}
	slices.Reverse(chain)
	return chain
}

// CommonAncestor returns the deepest shared ancestor seq of a and b, or 0 if invalid.
func (t Tree) CommonAncestor(a, b uint64) uint64 {
	if t.nodes[a] == nil || t.nodes[b] == nil {
		return 0
	}
	seen := map[uint64]bool{}
	for cur := a; cur != 0; {
		seen[cur] = true
		if cur == 1 {
			break
		}
		n := t.nodes[cur]
		if n == nil {
			break
		}
		cur = n.Parent
	}
	for cur := b; cur != 0; {
		if seen[cur] {
			return cur
		}
		if cur == 1 {
			break
		}
		n := t.nodes[cur]
		if n == nil {
			break
		}
		cur = n.Parent
	}
	return 0
}

// Abandoned returns events on the branch being left when navigating from
// from to target: strictly (CommonAncestor(from, target) .. from] in
// chronological order.
func (t Tree) Abandoned(from, target uint64) []Event {
	if from == 0 || t.nodes[from] == nil {
		return nil
	}
	lca := t.CommonAncestor(from, target)
	var out []Event
	for cur := from; cur != 0 && cur != lca; {
		n := t.nodes[cur]
		if n == nil {
			break
		}
		out = append(out, cloneEvent(n.Event))
		if cur == 1 {
			break
		}
		cur = n.Parent
	}
	slices.Reverse(out)
	return out
}

// SnapshotAt projects the branch state at any committed tree node seq without
// mutating the tree or re-replaying unrelated sibling branches.
func (t Tree) SnapshotAt(seq uint64) (Projection, error) {
	return t.projection.SnapshotAt(seq)
}

// ResolveTarget maps a selected tree node to its navigation destination.
// Selecting a non-tool-result user message targets its parent and returns the
// prompt text for the editor; selecting any other node targets that node with
// an empty editor.
func (t Tree) ResolveTarget(seq uint64) (BranchTarget, bool) {
	n, ok := t.nodes[seq]
	if !ok {
		return BranchTarget{}, false
	}
	if appendPayload, ok := n.Event.Payload.(*MessageAppendPayload); ok && len(appendPayload.Messages) > 0 {
		m := appendPayload.Messages[0]
		if m.Role == ai.RoleUser && len(m.ToolResults()) == 0 && !core.IsOutputLimitResumePrompt(m.Text()) {
			head := n.Parent
			if head == 0 {
				head = 1
			}
			return BranchTarget{Head: head, EditorText: strings.TrimSpace(harnessInjectedRe.ReplaceAllString(m.Text(), ""))}, true
		}
	}
	return BranchTarget{Head: n.Seq}, true
}
