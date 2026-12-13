package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/todo"
)

// forkSession creates an independent session newID from live session srcID.
//
// When fullTree is false (the default), it extracts only the active ancestor
// path 1 -> ... -> targetSeq (defaulting targetSeq to the source's Head),
// renumbering seq 1..K with contiguous parents and remapping local references.
// Abandoned sibling branches are omitted, only blobs referenced by the
// extracted path are copied, and Attrs.Labels on extracted nodes are carried
// over with remapped seqs.
//
// When fullTree is true, it copies the full committed prefix 1..atSeq
// (defaulting atSeq to len(all)), preserving all branches, seq/parent links
// and matching Attrs.Labels unchanged.
func (s *Store) forkSession(ctx context.Context, srcID, newID string, atSeq uint64, fullTree bool, now time.Time) (*eventSession, error) {
	if err := ValidateStorageID(newID); err != nil {
		return nil, err
	}
	src, err := s.readEvents(ctx, srcID, nil)
	if err != nil {
		return nil, err
	}
	srcAttrs, err := readAttrs(s.sessionDir(srcID))
	if err != nil {
		return nil, err
	}

	prefix, forkSeq, remap, err := buildForkEvents(src.projection, srcID, atSeq, fullTree, now)
	if err != nil {
		return nil, err
	}
	forkLabels := remapLabels(srcAttrs.Labels, remap)

	opened := &eventSession{id: newID, path: s.eventsPath(newID), state: newEventState()}
	return s.publishSession(ctx, opened, func(stage string) error {
		if err := s.copyForkBlobs(srcID, stage, prefix); err != nil {
			return err
		}
		if len(forkLabels) > 0 {
			data, err := json.Marshal(Attrs{Labels: forkLabels})
			if err != nil {
				return err
			}
			if err := atomicfile.Write(filepath.Join(stage, attrsFile), data, 0o600); err != nil {
				return err
			}
		}
		// Carry the evidence the copied events were accepted under.
		validation := EventValidationContext{
			ForeignEvents: src.validation.ForeignEvents,
			ForkPrefixes:  map[string]uint64{srcID: uint64(len(src.projection.data.Events))},
		}
		commit := func(id string, events []Event, validation EventValidationContext) error {
			p, err := opened.prepareEventBatch(id, events, validation)
			if err != nil {
				return err
			}
			_, err = opened.commitEventBatch(ctx, p)
			return err
		}
		if err := commit("fork-create", prefix[:1], validation); err != nil {
			return err
		}
		if len(prefix) > 1 {
			if err := commit("fork-copy", prefix[1:], EventValidationContext{}); err != nil {
				return err
			}
		}
		state := opened.state.projection.State()
		var patch StatePatch
		if state.GroupHint != nil {
			patch.GroupHint = ClearField[GroupHint]()
		}
		if state.Todos != nil {
			for i := range *state.Todos {
				item := &(*state.Todos)[i]
				if todo.BackgroundTaskID(item) == "" || (item.Status != todo.StatusInProgress && item.Status != todo.StatusPending) {
					continue
				}
				// The fork does not own the worker. Keep a tombstone so a new
				// task cannot reuse the tracker ID from the copied history.
				item.Status = todo.StatusDeleted
				item.UpdatedAt, item.StatusChangedAt = now, now
				patch.Todos = SetField(*state.Todos)
			}
		}
		if patch.GroupHint.Present || patch.Todos.Present {
			head := opened.state.projection.Head()
			if forkSeq == 0 {
				forkSeq = head
			}
			update := Event{
				Seq:           uint64(len(prefix)) + 1,
				Parent:        head,
				Type:          EventSessionUpdate,
				SchemaVersion: 1,
				Time:          now.UnixMilli(),
				Payload:       SessionUpdatePayload{State: &patch},
			}
			return commit("fork-state", []Event{update}, EventValidationContext{})
		}
		return nil
	})
}

func buildForkEvents(proj *Projection, srcID string, atSeq uint64, fullTree bool, now time.Time) ([]Event, uint64, map[uint64]uint64, error) {
	all := proj.data.Events
	if len(all) == 0 {
		return nil, 0, nil, errors.New("empty source session")
	}

	if fullTree {
		if atSeq == 0 {
			atSeq = uint64(len(all))
		}
		if atSeq < 1 || atSeq > uint64(len(all)) {
			return nil, 0, nil, fmt.Errorf("fork point %d is outside the %d committed events", atSeq, len(all))
		}
		prefix := cloneEvents(all[:atSeq])
		create, ok := prefix[0].Payload.(*SessionCreatePayload)
		if !ok {
			return nil, 0, nil, errors.New("first event is not session.create")
		}
		create.Fork = &ForkLink{Session: srcID, Seq: atSeq}
		create.Parent = nil
		prefix[0].Time = now.UnixMilli()
		remap := make(map[uint64]uint64, atSeq)
		for i := uint64(1); i <= atSeq; i++ {
			remap[i] = i
		}
		return prefix, atSeq, remap, nil
	}

	// Default: extract clean active path 1 -> ... -> targetSeq.
	target := atSeq
	if target == 0 {
		target = proj.Head()
	}
	if target < 1 || target > uint64(len(all)) {
		return nil, 0, nil, fmt.Errorf("fork point %d is outside the %d committed events", target, len(all))
	}
	if !proj.isTreeEvent(target) {
		return nil, 0, nil, fmt.Errorf("fork point %d is not a tree node", target)
	}
	tree := proj.Tree()
	path := tree.Path(target)
	if len(path) == 0 {
		return nil, 0, nil, fmt.Errorf("fork point %d has no path to root", target)
	}

	// Also retain any detached inference.finish whose start lies on the
	// extracted path so unfinished status stays accurate in the fork.
	pathSet := make(map[uint64]bool, len(path))
	for _, e := range path {
		pathSet[e.Seq] = true
	}
	var detachedFinishes []Event
	for _, e := range all {
		if e.Type == EventInferenceFinish && e.Parent == 0 && e.Source != nil && e.Source.Session == "" && pathSet[e.Source.Seq] {
			detachedFinishes = append(detachedFinishes, cloneEvent(e))
		}
	}

	remap := make(map[uint64]uint64, len(path))
	out := make([]Event, 0, len(path)+len(detachedFinishes))
	for i, orig := range path {
		newSeq := uint64(i + 1)
		remap[orig.Seq] = newSeq
		e := cloneEvent(orig)
		e.Seq = newSeq
		if newSeq == 1 {
			e.Parent = 0
			create, ok := e.Payload.(*SessionCreatePayload)
			if !ok {
				return nil, 0, nil, errors.New("first event is not session.create")
			}
			create.Fork = &ForkLink{Session: srcID, Seq: target}
			create.Parent = nil
			e.Time = now.UnixMilli()
		} else {
			e.Parent = newSeq - 1
		}
		if e.Source != nil && e.Source.Session == "" {
			if mapped, ok := remap[e.Source.Seq]; ok {
				ref := EventRef{Seq: mapped}
				e.Source = &ref
			} else {
				// Source was on an abandoned sibling branch (e.g. compaction
				// inference started before switching). Clear local source so
				// extracted path stays self-contained.
				e.Source = nil
			}
		}
		switch p := e.Payload.(type) {
		case *ContextCompactPayload:
			if mapped, ok := remap[p.Through]; ok {
				p.Through = mapped
			}
		case *ContextUpdatePayload:
			if mapped, ok := remap[p.Target]; ok {
				p.Target = mapped
			}
		case *BranchCompactPayload:
			if mapped, ok := remap[p.From]; ok {
				p.From = mapped
			} else {
				// Abandoned branch was not copied; anchor From at the LCA on
				// the extracted path so the summary stays structurally valid.
				lca := tree.CommonAncestor(p.From, orig.Parent)
				if mapped, ok := remap[lca]; ok {
					p.From = mapped
				} else {
					p.From = 1
				}
			}
		}
		out = append(out, e)
	}
	for _, fin := range detachedFinishes {
		fin.Seq = uint64(len(out) + 1)
		fin.Parent = uint64(len(out))
		mapped := remap[fin.Source.Seq]
		ref := EventRef{Seq: mapped}
		fin.Source = &ref
		out = append(out, fin)
	}
	return out, target, remap, nil
}

func remapLabels(labels map[uint64]string, remap map[uint64]uint64) map[uint64]string {
	if len(labels) == 0 || len(remap) == 0 {
		return nil
	}
	out := map[uint64]string{}
	for oldSeq, label := range labels {
		if newSeq, ok := remap[oldSeq]; ok {
			out[newSeq] = label
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Store) copyForkBlobs(srcID, stage string, prefix []Event) error {
	srcBlobs := blobStore{dir: filepath.Join(s.sessionDir(srcID), "blobs")}
	dstBlobs := blobStore{dir: filepath.Join(stage, "blobs")}
	if err := copyDisplayAssets(srcBlobs.dir, dstBlobs.dir); err != nil {
		return err
	}
	for _, e := range prefix {
		in, ok := e.Payload.(*InferenceStartPayload)
		if !ok || in.Input.Standalone == "" {
			continue
		}
		data, err := srcBlobs.Get(in.Input.Standalone)
		if err != nil {
			return fmt.Errorf("fork needs request %s: %w", in.Input.Standalone, err)
		}
		if _, err := dstBlobs.Put(data); err != nil {
			return err
		}
	}
	return nil
}
