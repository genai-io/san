package session

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

// Store is one project's typed sessions: a directory per session under
// sessions/, with their trash, cache and listings. It knows the project it
// belongs to and nothing about the runtime or the current selection.
type Store struct {
	cwd        string
	projectID  string
	projectDir string
	project    *projectIdentity
	workspace  string
	memory     *memoryStore
	closed     atomic.Bool
}

// OpenStore identifies the project containing startDir and opens its store.
func OpenStore(ctx context.Context, startDir string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}
	project, err := resolveProject(ctx, home, startDir)
	if err != nil {
		return nil, err
	}
	store := &Store{cwd: project.InitialCwd, projectID: project.ID, projectDir: project.Root, project: &project, workspace: project.Workspace}
	return store.initPathLock()
}

// Initialize the project's stable lock once so readers never add files to a store.
func (s *Store) initPathLock() (*Store, error) {
	if err := (library{root: s.projectDir}).withPathLock(func() error { return nil }); err != nil {
		return nil, err
	}
	return s, nil
}

// Close prevents new operations. Sessions opened from the store must be closed first.
func (s *Store) Close() error {
	s.closed.Store(true)
	return nil
}

func (s *Store) withLock(ctx context.Context, id string, fn func() error) error {
	if s.isMemory() {
		return fn()
	}
	return (library{root: s.projectDir}).withLock(ctx, id, fn)
}

func (s *Store) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed.Load() {
		return ErrClosed
	}
	return nil
}

func (s *Store) checkID(ctx context.Context, id string) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	return ValidateStorageID(id)
}

// CreateOptions fixes a session's identity. Omitted values use the store's
// workspace and startup directory, agent "main", and a generated ID.
type CreateOptions struct {
	ID         string
	Workspace  string
	InitialCWD string
	AgentID    string
	Config     *EventConfig
	Parent     *ParentLink
	CreatedAt  time.Time
}

// Create commits the identity before returning its writer handle.
func (s *Store) Create(ctx context.Context, opts CreateOptions) (*Session, error) {
	return s.create(ctx, opts, false)
}

// CreateChild publishes the parent if needed and creates a linked session.
func (s *Session) CreateChild(ctx context.Context, callID string, opts CreateOptions) (*Session, error) {
	if err := s.Save(ctx); err != nil {
		return nil, err
	}
	opts.Parent = &ParentLink{Session: s.ID(), CallID: callID}
	return s.store.Create(ctx, opts)
}

// NewDraft opens a fresh session without a transcript on disk. State and
// annotations stay in memory until an activity is recorded or Save is called.
func (s *Store) NewDraft(ctx context.Context, opts CreateOptions) (*Session, error) {
	return s.create(ctx, opts, true)
}

func (s *Store) create(ctx context.Context, opts CreateOptions, draft bool) (*Session, error) {
	if opts.ID == "" {
		opts.ID = NewSessionID()
	}
	if err := s.checkID(ctx, opts.ID); err != nil {
		return nil, err
	}
	if opts.Workspace == "" {
		opts.Workspace = s.workspace
	}
	if opts.InitialCWD == "" {
		opts.InitialCWD = s.cwd
	}
	if opts.AgentID == "" {
		opts.AgentID = "main"
	}
	if opts.CreatedAt.IsZero() {
		opts.CreatedAt = time.Now()
	}
	if opts.Parent != nil {
		if err := ValidateStorageID(opts.Parent.Session); err != nil {
			return nil, err
		}
		if opts.Parent.Session == opts.ID {
			return nil, fmt.Errorf("cyclic parent session %q", opts.ID)
		}
		// Walk parent chain to confirm the parent exists and cannot form a cycle.
		seen := map[string]bool{opts.ID: true}
		for cur := opts.Parent.Session; cur != ""; {
			if seen[cur] {
				return nil, fmt.Errorf("cyclic parent session %q", cur)
			}
			seen[cur] = true
			proj, err := s.Read(ctx, cur)
			if err != nil {
				return nil, err
			}
			if link := proj.Identity().Parent; link != nil {
				cur = link.Session
			} else {
				break
			}
		}
	}
	create := Event{Seq: 1, Type: EventSessionCreate, SchemaVersion: 1, Time: opts.CreatedAt.UnixMilli(),
		Payload: SessionCreatePayload{ProjectID: s.projectID, Workspace: opts.Workspace,
			InitialCWD: opts.InitialCWD, AgentID: opts.AgentID, Config: opts.Config, Parent: opts.Parent}}
	if draft {
		prepared, err := s.prepareSession(ctx, "create", opts.ID, create)
		if err != nil {
			return nil, err
		}
		writer := prepared.owner
		writer.memory = s.memory
		writer.state.projection = prepared.projection
		return &Session{store: s, writer: writer, draft: true}, nil
	}
	if s.isMemory() {
		prepared, err := s.prepareSession(ctx, "create", opts.ID, create)
		if err != nil {
			return nil, err
		}
		writer := prepared.owner
		writer.memory = s.memory
		writer.state.projection = prepared.projection
		if err := s.memory.create(opts.ID, prepared.projection); err != nil {
			return nil, err
		}
		return &Session{store: s, writer: writer}, nil
	}
	var writer *eventSession
	err := (library{root: s.projectDir}).withLock(ctx, opts.ID, func() error {
		var err error
		writer, err = s.createSession(ctx, "create", opts.ID, create)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Session{store: s, writer: writer}, nil
}

// Open validates the committed prefix, then claims the existing writer.
// It preserves stored identity and never restores permissions or executes work.
func (s *Store) Open(ctx context.Context, id string) (*Session, error) {
	if err := s.checkID(ctx, id); err != nil {
		return nil, err
	}
	if s.isMemory() {
		proj, err := s.memory.openWriter(id)
		if err != nil {
			return nil, err
		}
		st := newEventState()
		st.projection = proj
		writer := &eventSession{id: id, path: "", memory: s.memory, state: st}
		return &Session{store: s, writer: writer}, nil
	}
	var writer *eventSession
	err := (library{root: s.projectDir}).withLock(ctx, id, func() error {
		var err error
		writer, err = s.openSession(ctx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Session{store: s, writer: writer}, nil
}

// ForkOptions selects a fork point. Seq zero defaults to the active Head
// (or all events when FullTree is true). By default FullTree is false and Fork
// extracts only the clean ancestor path 1 -> ... -> Seq.
type ForkOptions struct {
	ID       string // generated when omitted
	Seq      uint64
	FullTree bool
}

// Fork publishes the current session if needed, then copies its committed history.
func (s *Session) Fork(ctx context.Context, opts ForkOptions) (*Session, error) {
	if err := s.Save(ctx); err != nil {
		return nil, err
	}
	return s.store.Fork(ctx, s.ID(), opts)
}

func (s *Store) Fork(ctx context.Context, id string, opts ForkOptions) (*Session, error) {
	if err := s.checkID(ctx, id); err != nil {
		return nil, err
	}
	if opts.ID == "" {
		opts.ID = NewSessionID()
	}
	if s.isMemory() {
		return s.forkMemorySession(ctx, id, opts)
	}
	var writer *eventSession
	err := (library{root: s.projectDir}).withLock(ctx, opts.ID, func() error {
		var err error
		writer, err = s.forkSession(ctx, id, opts.ID, opts.Seq, opts.FullTree, time.Now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Session{store: s, writer: writer}, nil
}

func (s *Store) forkMemorySession(ctx context.Context, srcID string, opts ForkOptions) (*Session, error) {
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
	// Copy referenced blobs and remapped labels.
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

// Get reads a live session's generated overview without taking its writer.
// User-chosen titles and other attributes are available on ListItem.
func (s *Store) Get(ctx context.Context, id string) (Overview, error) {
	if err := s.checkID(ctx, id); err != nil {
		return Overview{}, err
	}
	if s.isMemory() {
		proj, err := s.memory.read(id)
		if err != nil {
			return Overview{}, err
		}
		return overviewOf(id, proj), nil
	}
	return s.overview(ctx, id)
}

func (s *Store) List(ctx context.Context, query ListQuery) (ListPage, error) {
	if err := s.check(ctx); err != nil {
		return ListPage{}, err
	}
	if s.isMemory() {
		return s.listMemoryOverviews(ctx, query)
	}
	return s.listOverviews(ctx, query)
}

// SetAttrs publishes the current session if needed and changes its attributes.
func (s *Session) SetAttrs(ctx context.Context, patch AttrsPatch) error {
	if err := s.Save(ctx); err != nil {
		return err
	}
	return s.store.SetAttrs(ctx, s.ID(), patch)
}

// SetAttrs changes user intent without taking the conversation's writer lock.
func (s *Store) SetAttrs(ctx context.Context, id string, patch AttrsPatch) error {
	if err := s.checkID(ctx, id); err != nil {
		return err
	}
	if s.isMemory() {
		return s.memory.setAttrs(id, patch)
	}
	return (library{root: s.projectDir}).withLock(ctx, id, func() error {
		if _, err := os.Stat(s.eventsPath(id)); err != nil {
			return err
		}
		_, err := updateAttrs(s.sessionDir(id), patch)
		return err
	})
}

// Delete moves a closed, unpinned session to trash; it does not purge it.
func (s *Store) Delete(ctx context.Context, id string) error {
	if err := s.checkID(ctx, id); err != nil {
		return err
	}
	if s.isMemory() {
		return s.memory.trash(id, time.Now())
	}
	return (library{root: s.projectDir}).trash(ctx, id, time.Now())
}

func (s *Store) Restore(ctx context.Context, id string) error {
	if err := s.checkID(ctx, id); err != nil {
		return err
	}
	if s.isMemory() {
		return s.memory.restore(id)
	}
	return (library{root: s.projectDir}).restore(ctx, id)
}

func (s *Store) Clean(ctx context.Context, opts CleanOptions) (CleanResult, error) {
	if err := s.check(ctx); err != nil {
		return CleanResult{}, err
	}
	for _, id := range opts.IDs {
		if err := ValidateStorageID(id); err != nil {
			return CleanResult{}, err
		}
	}
	return s.clean(ctx, opts)
}
