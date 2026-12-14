package session

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"

	"github.com/genai-io/san/internal/infra/atomicfile"
)

// Attrs is user intent about a session: a title the person chose, archive,
// pin, and node labels (bookmarks). It is not derivable from events, so it is
// authoritative and lives beside them, changeable without the writer lock.
// A missing file means all defaults.
type Attrs struct {
	Title      string            `json:"title,omitempty"`
	ArchivedAt int64             `json:"archived_at,omitempty"` // Unix ms; 0 = not archived
	Pinned     bool              `json:"pinned,omitempty"`
	Labels     map[uint64]string `json:"labels,omitempty"`
}

// AttrsPatch changes named attributes; absent fields stay, cleared ones reset.
// Labels applies per-seq patches: SetField assigns a bookmark, ClearField deletes it.
type AttrsPatch struct {
	Title      PatchField[string]            `json:"title,omitzero"`
	ArchivedAt PatchField[int64]             `json:"archived_at,omitzero"`
	Pinned     PatchField[bool]              `json:"pinned,omitzero"`
	Labels     map[uint64]PatchField[string] `json:"labels,omitempty"`
}

const attrsFile = "attrs.json"

// patchTo sets *dst to the patched value, or to its zero value when cleared.
func patchTo[T any](dst *T, f PatchField[T]) {
	switch {
	case !f.Present:
	case f.Value != nil:
		*dst = *f.Value
	default:
		var zero T
		*dst = zero
	}
}

func (a Attrs) apply(p AttrsPatch) Attrs {
	patchTo(&a.Title, p.Title)
	patchTo(&a.ArchivedAt, p.ArchivedAt)
	patchTo(&a.Pinned, p.Pinned)
	if len(p.Labels) > 0 {
		next := make(map[uint64]string, len(a.Labels)+len(p.Labels))
		for k, v := range a.Labels {
			next[k] = v
		}
		for seq, field := range p.Labels {
			if !field.Present {
				continue
			}
			if field.Value == nil || *field.Value == "" {
				delete(next, seq)
			} else {
				next[seq] = *field.Value
			}
		}
		if len(next) == 0 {
			a.Labels = nil
		} else {
			a.Labels = next
		}
	}
	return a
}

func (a Attrs) clone() Attrs {
	if len(a.Labels) > 0 {
		a.Labels = maps.Clone(a.Labels)
	}
	return a
}

func (a Attrs) empty() bool {
	return a.Title == "" && a.ArchivedAt == 0 && !a.Pinned && len(a.Labels) == 0
}

func (a Attrs) valid() bool {
	if a.ArchivedAt < 0 || len(a.Title) > 1024 {
		return false
	}
	for seq, label := range a.Labels {
		if seq == 0 || label == "" || len(label) > 256 {
			return false
		}
	}
	return true
}

// readAttrs reads dir/attrs.json. Damaged content is an error: it holds user
// intent, so it is never silently reset.
func readAttrs(dir string) (Attrs, error) {
	var a Attrs
	data, err := os.ReadFile(filepath.Join(dir, attrsFile))
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err = strictEventJSON(data, &a); err != nil {
		return Attrs{}, err
	}
	return a, nil
}

// updateAttrs applies patch under a short cross-process lock and returns the
// result. Defaults are stored as no file, so most sessions never have one.
func updateAttrs(dir string, patch AttrsPatch) (Attrs, error) {
	var out Attrs
	err := atomicfile.WithLock(filepath.Join(dir, ".attrs.lock"), func() error {
		cur, err := readAttrs(dir)
		if err != nil {
			return err
		}
		out = cur.apply(patch)
		if !out.valid() {
			return errors.New("invalid session attributes")
		}
		path := filepath.Join(dir, attrsFile)
		if out.empty() {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		data, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return atomicfile.Write(path, data, 0o600)
	})
	return out, err
}
