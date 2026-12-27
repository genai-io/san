package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// Overview is one session's row in a list, projected from its events. It is
// derived data: never authoritative, always rebuildable, and cached only to
// avoid replaying every session just to draw a picker.
type Overview struct {
	SessionID  string `json:"session"`
	AgentID    string `json:"agent_id"`
	Workspace  string `json:"workspace"`
	InitialCWD string `json:"initial_cwd"`
	Parent     string `json:"parent,omitempty"`
	ForkedFrom string `json:"forked_from,omitempty"`
	Title      string `json:"title,omitempty"` // generated; a renamed title lives in Attrs
	LastPrompt string `json:"last_prompt,omitempty"`
	Model      string `json:"model,omitempty"`
	Messages   int    `json:"messages"`
	Head       uint64 `json:"head,omitempty"`
	Branches   int    `json:"branches,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	// LastActive is the later of creation and the last message.append. Catalogue,
	// state and annotation events, opening and reading do not count.
	LastActive int64 `json:"last_active"`
}

const lastPromptRunes = 200

func overviewOf(sessionID string, p *Projection) Overview {
	id, state, cfg := p.Identity(), p.State(), p.Config()
	s := Overview{
		SessionID:  sessionID,
		AgentID:    id.AgentID,
		Workspace:  id.Workspace,
		InitialCWD: id.InitialCWD,
		Messages:   len(p.data.Messages),
		Head:       p.Head(),
		Branches:   p.BranchCount(),
		CreatedAt:  p.data.Events[0].Time,
	}
	if id.Parent != nil {
		s.Parent = id.Parent.Session
	}
	if id.Fork != nil {
		s.ForkedFrom = id.Fork.Session
	}
	if state.Title != nil {
		s.Title = *state.Title
	}
	if cfg.Model != nil {
		s.Model = *cfg.Model
	}
	// Creating a session is activity too: a fork keeps its source's message
	// times but is new now.
	s.LastActive = s.CreatedAt
	for i := len(p.data.Events) - 1; i >= 0; i-- {
		if p.data.Events[i].Type == EventMessageAppend {
			s.LastActive = max(s.LastActive, p.data.Events[i].Time)
			break
		}
	}
	// Only what a person typed: tool results, notices injected by workers or
	// other sessions, and reminder blocks would preview as raw envelopes.
	s.LastPrompt = p.LastUserPrompt()
	return s
}

// LastUserPrompt returns a short display title from the latest user message.
func (p *Projection) LastUserPrompt() string { return p.userPrompt(true) }

// FirstUserPrompt returns a short display title from the first user message.
func (p *Projection) FirstUserPrompt() string { return p.userPrompt(false) }

func (p *Projection) userPrompt(latest bool) string {
	for i := range p.data.Messages {
		if latest {
			i = len(p.data.Messages) - 1 - i
		}
		m := p.data.Messages[i]
		if m.Role != ai.RoleUser || len(m.ToolResults()) != 0 {
			continue
		}
		e := p.event(p.data.MessageSeq[m.ID])
		if e == nil || e.Type != EventMessageAppend {
			continue
		}
		if e.Source != nil {
			if source := p.event(e.Source.Seq); e.Source.Session != "" || source != nil && source.Type == EventInferenceStart {
				continue
			}
		}
		text := strings.TrimSpace(m.Text())
		for _, b := range slices.Backward(reminder.Blocks(text)) {
			prefix, ok := strings.CutSuffix(text, b.Text)
			if !ok || prefix != "" && !strings.HasSuffix(prefix, "\n\n") {
				break
			}
			text = strings.TrimSpace(prefix)
		}
		if deskPrompt := extractDeskUserPrompt(text); deskPrompt != "" {
			return truncateRunes(deskPrompt, lastPromptRunes)
		}
		if text != "" && !isEnvelope(text) && !core.IsOutputLimitResumePrompt(text) {
			return truncateRunes(strings.Join(strings.Fields(text), " "), lastPromptRunes)
		}
	}
	return ""
}

func extractDeskUserPrompt(text string) string {
	if !strings.HasPrefix(text, "<desk-message") {
		return ""
	}
	tag, rest, ok := strings.Cut(text, ">")
	if !ok || !strings.Contains(tag, `origin="user"`) {
		return ""
	}
	end := strings.Index(rest, "</desk-message>")
	if end < 0 {
		return ""
	}
	body := html.UnescapeString(strings.TrimSpace(rest[:end]))
	return strings.Join(strings.Fields(body), " ")
}

// envelopePattern matches a message that is one machine envelope from end to
// end — <subagent-result …>…</subagent-result>, <shell-result …>…, <subagent-message …>…, and
// the like — which some delivery paths append as a user message without an
// event source.
var envelopePattern = regexp.MustCompile(`^<([a-z][a-z0-9]*(?:-[a-z0-9]+)+)[\s>][\s\S]*</([a-z][a-z0-9-]*)>$`)

func isEnvelope(text string) bool {
	m := envelopePattern.FindStringSubmatch(text)
	return m != nil && m[1] == m[2]
}

func truncateRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// stamp identifies the committed content of an events file without
// reading it all: the length of its complete lines and a digest of the last
// one. Each batch line carries a hash chained to every earlier batch, so equal
// stamps mean equal committed history. An unfinished last line, which
// readers ignore and the next writer cuts off, is not part of it.
type stamp struct {
	Size     int64  `json:"size"`
	LastLine string `json:"last_line"`
}

func stampOf(path string) (stamp, error) {
	f, err := os.Open(path)
	if err != nil {
		return stamp{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return stamp{}, err
	}
	const chunk = 64 << 10
	var tail []byte // bytes from the current position to the end of the file
	end := int64(-1)
	for pos := info.Size(); pos > 0; {
		n := int64(chunk)
		if pos < n {
			n = pos
		}
		pos -= n
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, pos); err != nil && !errors.Is(err, io.EOF) {
			return stamp{}, err
		}
		tail = append(buf, tail...)
		if end < 0 {
			// The complete part ends at the last newline.
			i := bytes.LastIndexByte(tail, '\n')
			if i < 0 {
				continue
			}
			end = pos + int64(i) + 1
			tail = tail[:i] // drop the unfinished line and the final newline
		}
		if i := bytes.LastIndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
			break
		}
	}
	if end < 0 {
		return stamp{}, nil // no complete line: nothing committed
	}
	sum := sha256.Sum256(tail)
	return stamp{Size: end, LastLine: hex.EncodeToString(sum[:])}, nil
}

// overviewCacheVersion changes whenever overviewOf derives a field
// differently, so entries built by an older binary rebuild instead of serving
// stale rows.
const overviewCacheVersion = 4

type overviewCacheFile struct {
	Version  int      `json:"version,omitempty"`
	Stamp    stamp    `json:"stamp"`
	Overview Overview `json:"overview"`
}

// overviewCache keeps one derived file per session. A cache entry is valid only
// while the events file still has the stamp it was built from, so it can
// lag behind a commit but never lead it; any doubt rebuilds.
type overviewCache struct{ dir string }

func (c overviewCache) path(id string) string { return filepath.Join(c.dir, id+".json") }

func (c overviewCache) load(id string, st stamp) (Overview, bool) {
	data, err := os.ReadFile(c.path(id))
	if err != nil {
		return Overview{}, false
	}
	var f overviewCacheFile
	if strictEventJSON(data, &f) != nil || f.Version != overviewCacheVersion || f.Stamp != st || f.Overview.SessionID != id {
		return Overview{}, false
	}
	return f.Overview, true
}

func (c overviewCache) store(id string, st stamp, s Overview) error {
	data, err := json.Marshal(overviewCacheFile{overviewCacheVersion, st, s})
	if err != nil {
		return err
	}
	return atomicfile.Write(c.path(id), data, 0o600)
}

// overview returns the overview of a live session, cached while its events file
// is unchanged. A failed cache write never fails the read: the cache is an
// optimisation, not a record.
func (s *Store) overview(ctx context.Context, id string) (Overview, error) {
	return s.overviewAt(ctx, s.sessionDir(id), id, true)
}

// overviewAt reads the session in dir, replaying it unless a valid cache entry
// exists. Trashed sessions pass cached=false: they are rare to list and their
// cache is dropped on trash.
func (s *Store) overviewAt(ctx context.Context, dir, id string, cached bool) (Overview, error) {
	path := filepath.Join(dir, eventsFileName)
	cache := overviewCache{dir: filepath.Join(s.projectDir, "cache")}
	st, err := stampOf(path)
	if err != nil {
		return Overview{}, err
	}
	if cached && st != (stamp{}) {
		if hit, ok := cache.load(id, st); ok {
			return hit, nil
		}
	}
	state, err := s.readEventsIn(ctx, dir, id, nil)
	if err != nil {
		return Overview{}, err
	}
	ov := overviewOf(id, state.projection)
	// Cache only if the file did not change since the first stamp: then
	// the replay saw exactly the committed history the stamp names.
	if after, err := stampOf(path); cached && err == nil && after == st {
		_ = cache.store(id, st, ov)
	}
	return ov, nil
}
