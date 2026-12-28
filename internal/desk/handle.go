package desk

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/process"
)

// Handle owns one Desk member lifecycle independent of the process-global
// singleton used by interactive San TUI sessions. External bridges such as
// "san desk mcp serve" can hold multiple Handles concurrently within one IDE
// process.
type Handle struct {
	mu     sync.Mutex
	joined bool
	self   Member
}

// JoinHandle registers a new member on Desk and returns a dedicated Handle for
// it. If m.SessionID is empty, a random session ID is generated.
func JoinHandle(self Member) (*Handle, error) {
	if !ValidName(self.Name) {
		return nil, fmt.Errorf("invalid desk member name %q", self.Name)
	}
	if strings.TrimSpace(self.SessionID) == "" {
		self.SessionID = randomHandleSessionID()
	}
	self.PID = os.Getpid()
	self.ProcStart, _ = process.StartTime(self.PID)
	if self.RepoRoot == "" && self.Cwd != "" {
		self.RepoRoot = ResolveRepoRoot(self.Cwd)
	}
	self.Cwd = homeRelative(self.Cwd)
	if self.State == "" {
		self.State = Idle
	}
	now := time.Now().Round(0)
	if self.JoinedAt.IsZero() {
		self.JoinedAt = now
	}
	if self.StateSince.IsZero() {
		self.StateSince = now
	}
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		return nil, err
	}
	dir := sessionDir(self.Name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("%q is %w", self.Name, ErrNameTaken)
		}
		return nil, err
	}
	if err := atomicfile.WriteJSON(stateFile(self.Name), self, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := os.MkdirAll(inboxDir(self.Name), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := os.MkdirAll(ctrlDir(self.Name), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &Handle{joined: true, self: self.clone()}, nil
}

func randomHandleSessionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ext-" + hex.EncodeToString(b[:])
}

func (h *Handle) Name() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.self.Name
}

func (h *Handle) Member() (Member, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.self.clone(), h.joined
}

func (h *Handle) CheckMembership() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.joined {
		return NotJoined
	}
	var onDisk Member
	err := readJSON(stateFile(h.self.Name), &onDisk)
	if errors.Is(err, os.ErrNotExist) || (err == nil && onDisk.SessionID != h.self.SessionID) {
		h.joined, h.self = false, Member{}
		return Removed
	}
	return Joined
}

func (h *Handle) verifyOwnershipLocked() (Member, error) {
	if !h.joined {
		return Member{}, errNotJoined
	}
	self := h.self.clone()
	var onDisk Member
	if err := readJSON(stateFile(self.Name), &onDisk); err != nil || onDisk.SessionID != self.SessionID {
		h.joined, h.self = false, Member{}
		return Member{}, errNotJoined
	}
	return self, nil
}

func (h *Handle) Update(fn func(*Member)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return err
	}
	prevCwd := self.Cwd
	fn(&self)
	if self.Cwd != prevCwd {
		if self.Cwd != "" {
			self.RepoRoot = ResolveRepoRoot(self.Cwd)
		}
		self.Cwd = homeRelative(self.Cwd)
	}
	if err := atomicfile.WriteJSON(stateFile(self.Name), self, 0o600); err != nil {
		return err
	}
	h.self = self.clone()
	return nil
}

func (h *Handle) Rename(newName string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return "", err
	}
	newName = strings.TrimPrefix(strings.TrimSpace(newName), "@")
	if !ValidName(newName) {
		return "", fmt.Errorf("invalid desk member name %q", newName)
	}
	if newName == self.Name {
		return self.Name, nil
	}
	old := self.Name
	self.Name = newName
	if err := renameSessionDir(old, newName, self); err != nil {
		return "", err
	}
	h.self = self.clone()
	return newName, nil
}

func (h *Handle) RecordTouchedFiles(cwd string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	cleaned := make([]string, 0, len(paths))
	for _, raw := range paths {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if !filepath.IsAbs(clean) && strings.TrimSpace(cwd) != "" {
			clean = filepath.Join(cwd, clean)
		}
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
		clean = filepath.Clean(clean)
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			clean = filepath.Clean(resolved)
		}
		cleaned = append(cleaned, clean)
	}
	if len(cleaned) == 0 {
		return nil
	}
	return h.Update(func(m *Member) {
		seen := make(map[string]bool, MaxRecentFiles)
		next := make([]string, 0, MaxRecentFiles)
		for _, p := range cleaned {
			if seen[p] {
				continue
			}
			seen[p] = true
			next = append(next, p)
			if len(next) >= MaxRecentFiles {
				break
			}
		}
		for _, existing := range m.RecentFiles {
			if len(next) >= MaxRecentFiles {
				break
			}
			if seen[existing] {
				continue
			}
			seen[existing] = true
			next = append(next, existing)
		}
		m.RecentFiles = next
	})
}

func (h *Handle) WriteLive(live Live) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return err
	}
	live.Phase = sanitizeInlineAttr(live.Phase, 32)
	live.Tool = sanitizeInlineAttr(live.Tool, 64)
	if len(live.ToolArgs) > maxLiveArgsBytes {
		live.ToolArgs = ""
	}
	live.Detail = sanitizeInlineAttr(live.Detail, maxLiveDetailRunes)
	live.Snippet = trimTailBytes(sanitizeInlineAttr(live.Snippet, 0), maxLiveSnippetBytes)
	if live.UpdatedAt.IsZero() {
		live.UpdatedAt = time.Now()
	}
	return atomicfile.WriteJSON(liveFile(self.Name), live, 0o600)
}

func (h *Handle) ClearLive() {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return
	}
	_ = os.Remove(liveFile(self.Name))
}

func (h *Handle) WriteRecap(r Recap) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return err
	}
	r.Kind = sanitizeInlineAttr(r.Kind, 32)
	r.Summary = strings.TrimSpace(r.Summary)
	r.RootCause = strings.TrimSpace(r.RootCause)
	r.NextAction = strings.TrimSpace(r.NextAction)
	r.NextPrompt = strings.TrimSpace(r.NextPrompt)
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now()
	}
	return atomicfile.WriteJSON(recapFile(self.Name), r, 0o600)
}

func (h *Handle) Report(subject, content, broadcastID string) (hostOnline bool, err error) {
	h.mu.Lock()
	self, err := h.verifyOwnershipLocked()
	h.mu.Unlock()
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(deskInboxDir(), 0o700); err != nil {
		return false, err
	}
	msg := Message{
		From:    self.Name,
		Subject: subject,
		Content: content,
		SentAt:  time.Now(),
	}
	if bid := strings.TrimSpace(broadcastID); bid != "" {
		msg.Broadcast = &BroadcastMeta{ID: bid}
	}
	file := nextQueueFilename(msg.SentAt, self.Name)
	if err := atomicfile.WriteJSON(filepath.Join(deskInboxDir(), file), msg, 0o600); err != nil {
		return false, err
	}
	return HostOnline(), nil
}

// ClaimInbox atomically claims unread messages via os.Remove so concurrent
// pollers never deliver the same message twice.
func (h *Handle) ClaimInbox() []Message {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return nil
	}
	msgs := readMessages(inboxDir(self.Name))
	if len(msgs) == 0 {
		return nil
	}
	claimed := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if m.File != "" && os.Remove(m.File) == nil {
			claimed = append(claimed, m)
		}
	}
	return claimed
}

// ClaimControls atomically claims pending control commands via os.Remove.
func (h *Handle) ClaimControls() []Control {
	h.mu.Lock()
	defer h.mu.Unlock()
	self, err := h.verifyOwnershipLocked()
	if err != nil {
		return nil
	}
	ctrls := readControls(ctrlDir(self.Name))
	if len(ctrls) == 0 {
		return nil
	}
	claimed := make([]Control, 0, len(ctrls))
	for _, c := range ctrls {
		if c.File != "" && os.Remove(c.File) == nil {
			claimed = append(claimed, c)
		}
	}
	return claimed
}

func (h *Handle) Leave() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.joined {
		return
	}
	self := h.self.clone()
	h.joined, h.self = false, Member{}

	var onDisk Member
	if err := readJSON(stateFile(self.Name), &onDisk); err != nil || onDisk.SessionID != self.SessionID {
		return
	}
	_ = os.RemoveAll(sessionDir(self.Name))
}
