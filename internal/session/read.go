package session

import (
	"context"
	"fmt"
	"iter"
	"os"
	"path/filepath"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
	sdksession "github.com/genai-io/sdk-go/pkg/session"
)

// ProjectDir is the registered project's storage root, not its workspace.
func (s *Store) ProjectDir() string { return s.projectDir }

// Attrs reads authoritative user intent without locks or cache writes.
// Missing attributes mean defaults; malformed attributes remain an error.
func (s *Store) Attrs(ctx context.Context, id string) (Attrs, error) {
	if err := s.checkID(ctx, id); err != nil {
		return Attrs{}, err
	}
	if s.isMemory() {
		return s.memory.attrs(id)
	}
	if _, err := os.Stat(s.eventsPath(id)); err != nil {
		return Attrs{}, err
	}
	return readAttrs(s.sessionDir(id))
}

// Read projects the committed prefix without claiming a writer or repairing files.
func (s *Store) Read(ctx context.Context, id string) (Projection, error) {
	if err := s.checkID(ctx, id); err != nil {
		return Projection{}, err
	}
	if s.isMemory() {
		proj, err := s.memory.read(id)
		if err != nil {
			return Projection{}, err
		}
		return *proj, nil
	}
	state, err := s.readEvents(ctx, id, nil)
	if err != nil {
		return Projection{}, err
	}
	return *state.projection, nil
}

// ReadTree returns the immutable session tree (with Attrs.Labels attached)
// without claiming a writer or repairing files.
func (s *Store) ReadTree(ctx context.Context, id string) (Tree, error) {
	p, err := s.Read(ctx, id)
	if err != nil {
		return Tree{}, err
	}
	attrs, err := s.Attrs(ctx, id)
	if err != nil {
		return Tree{}, err
	}
	return p.Tree(attrs.Labels), nil
}

// RequestAt returns native model context at an inclusive tree node seq.
// Sequence zero selects the active Head. Full history is on Projection.AllMessages.
func (s *Store) RequestAt(ctx context.Context, id string, seq uint64) (*ai.Request, error) {
	if err := s.checkID(ctx, id); err != nil {
		return nil, err
	}
	p, err := s.Read(ctx, id)
	if err != nil {
		return nil, err
	}
	if seq != 0 {
		p, err = p.SnapshotAt(seq)
		if err != nil {
			return nil, err
		}
	}
	return conversationRequest(&p, nil), nil
}

// InferenceRequest rebuilds an admitted request without opening its session writer.
func (s *Store) InferenceRequest(ctx context.Context, id string, seq uint64) (*ai.Request, error) {
	if err := s.checkID(ctx, id); err != nil {
		return nil, err
	}
	p, err := s.Read(ctx, id)
	if err != nil {
		return nil, err
	}
	return reconstructInferenceRequest(p, seq, s.requestReader(id))
}

func (s *Store) requestReader(id string) func(string) (StandaloneRequest, error) {
	if s.isMemory() {
		return func(digest string) (StandaloneRequest, error) {
			return s.memory.readRequest(id, digest)
		}
	}
	return (blobStore{dir: filepath.Join(s.sessionDir(id), "blobs")}).Request
}

// ReadDir projects a committed session directory (…/sessions/<id>) without
// claiming a writer lock or touching disk caches.
func ReadDir(ctx context.Context, sessionDir string) (Projection, []core.ChatMessage, error) {
	return readDir(ctx, sessionDir, true)
}

// ReadDirPreview projects a committed session directory without hydrating
// persisted tool-result blobs off disk.
func ReadDirPreview(ctx context.Context, sessionDir string) (Projection, []core.ChatMessage, error) {
	return readDir(ctx, sessionDir, false)
}

func readDir(ctx context.Context, sessionDir string, hydrate bool) (Projection, []core.ChatMessage, error) {
	if err := ctx.Err(); err != nil {
		return Projection{}, nil, err
	}
	clean := filepath.Clean(sessionDir)
	if filepath.Base(clean) == "events.jsonl" {
		clean = filepath.Dir(clean)
	}
	id := filepath.Base(clean)
	sessionsParent := filepath.Dir(clean)
	if id == "" || filepath.Base(sessionsParent) != "sessions" {
		return Projection{}, nil, fmt.Errorf("invalid session directory %q", sessionDir)
	}
	projectDir := filepath.Dir(sessionsParent)
	store := &Store{projectID: filepath.Base(projectDir), projectDir: projectDir}
	proj, err := store.Read(ctx, id)
	if err != nil {
		return Projection{}, nil, err
	}
	if hydrate {
		return proj, store.ChatRows(proj), nil
	}
	return proj, store.ChatRowsPreview(proj), nil
}

// CommittedBatches exposes checked SDK batches even when their application payload
// is newer than this binary. It does not validate typed domain events or repair files.
func (s *Store) CommittedBatches(ctx context.Context, id string) iter.Seq2[sdksession.CommittedBatch, error] {
	return func(yield func(sdksession.CommittedBatch, error) bool) {
		if err := s.checkID(ctx, id); err != nil {
			yield(sdksession.CommittedBatch{}, err)
			return
		}
		s.readEventBatches(ctx, s.sessionDir(id))(yield)
	}
}
