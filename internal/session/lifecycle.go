package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
)

const (
	trashDirName   = "trash"
	deletedFile    = "deleted.json"
	purgingPrefix  = ".purging-"
	trashRetention = 7 * 24 * time.Hour
)

var (
	// ErrPinned means a pinned session was asked to leave the live set.
	ErrPinned = errors.New("session: pinned; unpin it first")
	// ErrExists means restoring would overwrite a live session.
	ErrExists = errors.New("session: a live session already has this ID")
)

// library is a project's collection of sessions. Each session is a directory,
// so leaving the live set, coming back and being removed are renames of that
// directory: a crash leaves a session live or trashed, never split.
type library struct{ root string }

func (l library) sessionsRoot() string        { return filepath.Join(l.root, sessionsDirName) }
func (l library) sessionDir(id string) string { return filepath.Join(l.sessionsRoot(), id) }
func (l library) trashRoot() string           { return filepath.Join(l.root, trashDirName) }
func (l library) trashDir(id string) string   { return filepath.Join(l.trashRoot(), id) }
func (l library) cacheFile(id string) string  { return filepath.Join(l.root, "cache", id+".json") }

// withLock serializes short mutations across directory moves. Unlike the writer
// lease or attrs lock inside the session, this path never moves with the data.
func (l library) withLock(ctx context.Context, id string, fn func() error) error {
	if err := ValidateStorageID(id); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return atomicfile.WithLock(filepath.Join(l.root, ".locks", id), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn()
	})
}

// withPathLock serializes SDK reader setup with project directory moves. It is
// separate from lifecycle locks: forking and appending can read another ID
// while holding one. Never replay, yield, or take a lifecycle lock inside it.
func (l library) withPathLock(fn func() error) error {
	return atomicfile.WithLock(filepath.Join(l.root, ".session-paths.lock"), fn)
}

func (l library) move(src, dst string) error {
	return l.withPathLock(func() error { return os.Rename(src, dst) })
}

type deletedRecord struct {
	DeletedAt int64 `json:"deleted_at"` // Unix ms
}

// Trashed is a session waiting in the trash. DeletedAt is zero when its marker
// is missing or damaged; such a session is never purged automatically.
type Trashed struct {
	ID        string
	DeletedAt time.Time
}

// Deadline is when the session becomes eligible for purge, or zero if unknown.
func (t Trashed) Deadline() time.Time {
	if t.DeletedAt.IsZero() {
		return time.Time{}
	}
	return t.DeletedAt.Add(trashRetention)
}

// trash moves a live session to the trash. It needs the writer claim, so a
// session open anywhere (ErrBusy) cannot be trashed, and it refuses a pinned one.
// The claim is held across the rename, so nothing can open the session midway.
func (l library) trash(ctx context.Context, id string, now time.Time) error {
	return l.trashChecked(ctx, id, now, nil)
}

// trashChecked is trash with a last look: guard runs once the writer claim is
// held, so a caller that chose the session earlier can confirm it is still the
// session it meant to move. A non-nil error from guard cancels the move.
func (l library) trashChecked(ctx context.Context, id string, now time.Time, guard func(dir string) error) error {
	return l.withLock(ctx, id, func() error {
		return l.trashLocked(ctx, id, now, guard)
	})
}

func (l library) trashLocked(ctx context.Context, id string, now time.Time, guard func(dir string) error) error {
	dir := l.sessionDir(id)
	if _, err := os.Stat(filepath.Join(dir, eventsFileName)); err != nil {
		return err
	}
	log, err := openEventLog(ctx, dir)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = log.close()
		}
	}()
	attrs, err := readAttrs(dir)
	if err != nil {
		return err
	}
	if attrs.Pinned {
		return ErrPinned
	}
	if guard != nil {
		if err := guard(dir); err != nil {
			return err
		}
	}
	target := l.trashDir(id)
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("session %s is already in the trash: %w", id, ErrExists)
	}
	data, err := json.Marshal(deletedRecord{DeletedAt: now.UnixMilli()})
	if err != nil {
		return err
	}
	marker := filepath.Join(dir, deletedFile)
	if err := atomicfile.Write(marker, data, 0o600); err != nil {
		return err
	}
	if err := os.MkdirAll(l.trashRoot(), 0o700); err != nil {
		_ = os.Remove(marker)
		return err
	}
	if err := l.move(dir, target); err != nil {
		_ = os.Remove(marker)
		return err
	}
	closed = true
	err = log.close()
	// The writer lock file moved with the directory; its lease is released.
	_ = os.Remove(filepath.Join(target, eventsFileName+".lock"))
	_ = os.Remove(l.cacheFile(id))
	return err
}

// restore moves a trashed session back, never overwriting a live one.
func (l library) restore(ctx context.Context, id string) error {
	return l.withLock(ctx, id, func() error { return l.restoreLocked(id) })
}

func (l library) restoreLocked(id string) error {
	src, dst := l.trashDir(id), l.sessionDir(id)
	if _, err := os.Stat(filepath.Join(src, eventsFileName)); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return ErrExists
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := l.move(src, dst); err != nil {
		return fmt.Errorf("%w: %v", ErrExists, err)
	}
	_ = os.Remove(filepath.Join(dst, deletedFile))
	return nil
}

// purgeNow permanently removes a closed, unpinned live session or a trashed
// session. It stages the directory under trash/.purging-<id> before removal so
// an interrupted delete never leaves a half-removed live session and can be
// finished by Clean.
func (l library) purgeNow(ctx context.Context, id string) error {
	return l.withLock(ctx, id, func() error {
		return l.purgeNowLocked(ctx, id)
	})
}

func (l library) purgeNowLocked(ctx context.Context, id string) error {
	dir := l.sessionDir(id)
	hidden := filepath.Join(l.trashRoot(), purgingPrefix+id)

	if _, err := os.Stat(filepath.Join(dir, eventsFileName)); err == nil {
		log, err := openEventLog(ctx, dir)
		if err != nil {
			return err
		}
		closed := false
		defer func() {
			if !closed {
				_ = log.close()
			}
		}()
		attrs, err := readAttrs(dir)
		if err != nil {
			return err
		}
		if attrs.Pinned {
			return ErrPinned
		}
		if err := os.MkdirAll(l.trashRoot(), 0o700); err != nil {
			return err
		}
		if err := os.RemoveAll(hidden); err != nil {
			return err
		}
		if err := l.move(dir, hidden); err != nil {
			return err
		}
		closed = true
		closeErr := log.close()
		_ = os.Remove(l.cacheFile(id))
		return errors.Join(closeErr, os.RemoveAll(hidden))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	trashed := l.trashDir(id)
	if _, err := os.Stat(trashed); err != nil {
		return err
	}
	if err := os.RemoveAll(hidden); err != nil {
		return err
	}
	if err := l.move(trashed, hidden); err != nil {
		return err
	}
	_ = os.Remove(l.cacheFile(id))
	return os.RemoveAll(hidden)
}

// trashed lists the trash, oldest first. Names starting with "." are staging.
func (l library) trashed(ctx context.Context) ([]Trashed, error) {
	entries, err := os.ReadDir(l.trashRoot())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Trashed
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		t := Trashed{ID: e.Name()}
		var rec deletedRecord
		if data, err := os.ReadFile(filepath.Join(l.trashDir(e.Name()), deletedFile)); err == nil && strictEventJSON(data, &rec) == nil && rec.DeletedAt > 0 {
			t.DeletedAt = time.UnixMilli(rec.DeletedAt)
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DeletedAt.Equal(out[j].DeletedAt) {
			return out[i].DeletedAt.Before(out[j].DeletedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// purge applies scope and the remaining action budget before any removal,
// including recovery of interrupted purges. A negative limit is unbounded.
func (l library) purge(ctx context.Context, now time.Time, dryRun bool, only map[string]bool, limit int) ([]string, bool, error) {
	list, err := l.trashed(ctx)
	if err != nil {
		return nil, false, err
	}
	entries, err := os.ReadDir(l.trashRoot())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	// Interrupted removals have already passed their deadline.
	pending := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), purgingPrefix) {
			id := strings.TrimPrefix(e.Name(), purgingPrefix)
			if ValidateStorageID(id) != nil {
				continue
			}
			pending[id] = true
			list = append(list, Trashed{ID: id})
		}
	}
	var purged []string
	seen := map[string]bool{}
	for _, t := range list {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		if err := ctx.Err(); err != nil {
			return purged, false, err
		}
		if len(only) > 0 && !only[t.ID] {
			continue
		}
		if d := t.Deadline(); !pending[t.ID] && (d.IsZero() || now.Before(d)) {
			continue
		}
		if limit >= 0 && len(purged) >= limit {
			return purged, true, nil
		}
		acted := false
		err := l.withLock(ctx, t.ID, func() error {
			hidden := filepath.Join(l.trashRoot(), purgingPrefix+t.ID)
			if pending[t.ID] {
				if _, err := os.Stat(hidden); errors.Is(err, os.ErrNotExist) {
					return nil
				} else if err != nil {
					return err
				}
			} else {
				// Restore, or delete followed by another delete, may have changed
				// the entry since discovery. Recheck its deadline under the lock.
				data, err := os.ReadFile(filepath.Join(l.trashDir(t.ID), deletedFile))
				var marker deletedRecord
				if err != nil || strictEventJSON(data, &marker) != nil || marker.DeletedAt <= 0 || now.Before(time.UnixMilli(marker.DeletedAt).Add(trashRetention)) {
					return nil
				}
				if !dryRun {
					if err := l.move(l.trashDir(t.ID), hidden); err != nil {
						return err
					}
				}
			}
			if !dryRun {
				if err := os.RemoveAll(hidden); err != nil {
					return err
				}
			}
			acted = true
			return nil
		})
		if err != nil {
			return purged, false, err
		}
		if acted {
			purged = append(purged, t.ID)
		}
	}
	return purged, false, nil
}
