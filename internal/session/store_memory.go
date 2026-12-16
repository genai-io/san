package session

import (
	"context"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	sdksession "github.com/genai-io/sdk-go/pkg/session"
)

// memoryStore holds all session state in RAM for ephemeral runs (--no-session)
// and fast unit tests, matching the single-writer and projection semantics of
// a disk-backed Store without touching the filesystem.
type memoryStore struct {
	mu       sync.Mutex
	sessions map[string]*memoryRecord
	trashed  map[string]*memoryRecord
	writers  map[string]bool
}

type memoryRecord struct {
	projection *Projection
	attrs      Attrs
	blobs      map[string][]byte
	deletedAt  time.Time
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		sessions: map[string]*memoryRecord{},
		trashed:  map[string]*memoryRecord{},
		writers:  map[string]bool{},
	}
}

// OpenMemoryStore returns an ephemeral Store that never writes to disk.
// Useful for --no-session runs and fast tests.
func OpenMemoryStore(projectID, workspace, cwd string) *Store {
	if projectID == "" {
		projectID = "memory"
	}
	if workspace == "" {
		workspace = "/memory"
	}
	if cwd == "" {
		cwd = workspace
	}
	return &Store{
		cwd:       cwd,
		projectID: projectID,
		workspace: workspace,
		memory:    newMemoryStore(),
	}
}

func (s *Store) isMemory() bool { return s.memory != nil }

func (m *memoryStore) create(id string, p *Projection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.sessions[id]; exists {
		return fmt.Errorf("session %s already exists", id)
	}
	m.sessions[id] = &memoryRecord{
		projection: p,
		blobs:      map[string][]byte{},
	}
	m.writers[id] = true
	return nil
}

func (m *memoryStore) open(id string) (*Projection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	if m.writers[id] {
		return nil, sdksession.ErrBusy
	}
	m.writers[id] = true
	return rec.projection, nil
}

func (m *memoryStore) release(id string) {
	m.mu.Lock()
	delete(m.writers, id)
	m.mu.Unlock()
}

func (m *memoryStore) discard(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	delete(m.writers, id)
	m.mu.Unlock()
}

func (m *memoryStore) commit(id string, p *Projection) {
	m.mu.Lock()
	if rec, ok := m.sessions[id]; ok {
		rec.projection = p
	}
	m.mu.Unlock()
}

func (m *memoryStore) read(id string) (*Projection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return rec.projection, nil
}

func (m *memoryStore) putBlob(id string, data []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return "", os.ErrNotExist
	}
	digest := blobDigest(data)
	cp := make([]byte, len(data))
	copy(cp, data)
	rec.blobs[digest] = cp
	return digest, nil
}

func (m *memoryStore) getBlob(id, digest string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	data, ok := rec.blobs[digest]
	if !ok {
		return nil, os.ErrNotExist
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	return cp, nil
}

func (m *memoryStore) readRequest(id, digest string) (StandaloneRequest, error) {
	data, err := m.getBlob(id, digest)
	if err != nil {
		return StandaloneRequest{}, err
	}
	var req StandaloneRequest
	if err := strictEventJSON(data, &req); err != nil {
		return StandaloneRequest{}, err
	}
	return req, nil
}

func (m *memoryStore) attrs(id string) (Attrs, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return Attrs{}, os.ErrNotExist
	}
	return rec.attrs.clone(), nil
}

func (m *memoryStore) setAttrs(id string, patch AttrsPatch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return os.ErrNotExist
	}
	next := rec.attrs.apply(patch)
	if !next.valid() {
		return fmt.Errorf("invalid session attributes")
	}
	rec.attrs = next
	return nil
}

func (m *memoryStore) trash(id string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[id]
	if !ok {
		return os.ErrNotExist
	}
	if m.writers[id] {
		return sdksession.ErrBusy
	}
	if rec.attrs.Pinned {
		return ErrPinned
	}
	if _, exists := m.trashed[id]; exists {
		return fmt.Errorf("session %s is already in the trash: %w", id, ErrExists)
	}
	rec.deletedAt = now
	m.trashed[id] = rec
	delete(m.sessions, id)
	return nil
}

func (m *memoryStore) restore(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.trashed[id]
	if !ok {
		return os.ErrNotExist
	}
	if _, exists := m.sessions[id]; exists {
		return ErrExists
	}
	rec.deletedAt = time.Time{}
	m.sessions[id] = rec
	delete(m.trashed, id)
	return nil
}

func (m *memoryStore) purge(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec, ok := m.sessions[id]; ok {
		if m.writers[id] {
			return sdksession.ErrBusy
		}
		if rec.attrs.Pinned {
			return ErrPinned
		}
		delete(m.sessions, id)
		return nil
	}
	if _, ok := m.trashed[id]; ok {
		delete(m.trashed, id)
		return nil
	}
	return os.ErrNotExist
}

func (s *Store) forkMemory(_ context.Context, srcID string, opts ForkOptions) (*Session, error) {
	if err := ValidateStorageID(opts.ID); err != nil {
		return nil, err
	}
	proj, err := s.memory.read(srcID)
	if err != nil {
		return nil, err
	}
	srcAttrs, err := s.memory.attrs(srcID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	prefix, _, remap, err := buildForkEvents(proj, srcID, opts.Seq, opts.FullTree, now)
	if err != nil {
		return nil, err
	}
	forkProj, err := ReplayEventBatches(opts.ID, [][]Event{prefix[:1]})
	if err != nil {
		return nil, err
	}
	if len(prefix) > 1 {
		forkProj, err = ApplyEventBatch(forkProj, opts.ID, prefix[1:])
		if err != nil {
			return nil, err
		}
	}
	if update, ok := forkDetachEvent(forkProj, uint64(len(prefix))+1, now); ok {
		forkProj, err = ApplyEventBatch(forkProj, opts.ID, []Event{update})
		if err != nil {
			return nil, err
		}
	}
	if err := s.memory.create(opts.ID, forkProj); err != nil {
		return nil, err
	}
	for _, e := range prefix {
		if in, ok := e.Payload.(*InferenceStartPayload); ok && in.Input.Standalone != "" {
			data, err := s.memory.getBlob(srcID, in.Input.Standalone)
			if err != nil {
				s.memory.discard(opts.ID)
				return nil, fmt.Errorf("fork needs request %s: %w", in.Input.Standalone, err)
			}
			if _, err := s.memory.putBlob(opts.ID, data); err != nil {
				s.memory.discard(opts.ID)
				return nil, err
			}
		}
	}
	if labels := remapLabels(srcAttrs.Labels, remap); len(labels) > 0 {
		patch := AttrsPatch{Labels: map[uint64]PatchField[string]{}}
		for seq, lbl := range labels {
			patch.Labels[seq] = SetField(lbl)
		}
		if err := s.memory.setAttrs(opts.ID, patch); err != nil {
			s.memory.discard(opts.ID)
			return nil, err
		}
	}
	st := newEventState()
	st.projection = forkProj
	return &Session{store: s, writer: &eventSession{id: opts.ID, memory: s.memory, state: st}}, nil
}

func (s *Store) listMemory(ctx context.Context, q ListQuery) (ListPage, error) {
	if err := ctx.Err(); err != nil {
		return ListPage{}, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = defaultListLimit
	}
	vis := q.Visibility
	if vis == "" {
		vis = VisibleLive
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now()
	}

	s.memory.mu.Lock()
	var items []ListItem
	if vis != VisibleTrash {
		for id, rec := range s.memory.sessions {
			ov := overviewOf(id, rec.projection)
			if q.WithMessages && ov.Messages == 0 {
				continue
			}
			items = append(items, ListItem{Overview: ov, Attrs: rec.attrs.clone()})
		}
	}
	if vis != VisibleLive {
		for id, rec := range s.memory.trashed {
			ov := overviewOf(id, rec.projection)
			if q.WithMessages && ov.Messages == 0 {
				continue
			}
			t := Trashed{ID: id, DeletedAt: rec.deletedAt}
			items = append(items, ListItem{Overview: ov, Attrs: rec.attrs.clone(), Trashed: &t})
		}
	}
	s.memory.mu.Unlock()

	kept := items[:0]
	for _, it := range items {
		if s.listed(it, q, now) {
			kept = append(kept, it)
		}
	}
	items = kept
	sort.Slice(items, func(i, j int) bool {
		if items[i].LastActive != items[j].LastActive {
			return items[i].LastActive > items[j].LastActive
		}
		return items[i].SessionID > items[j].SessionID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return ListPage{Items: items}, nil
}
