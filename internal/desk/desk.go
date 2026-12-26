package desk

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/process"
)

const (
	DeskName        = "desk"
	DefaultStaleAge = 24 * time.Hour

	OriginUser   = "user"
	OriginDeskAI = "desk-ai"
	OriginPeer   = "peer"

	TransportNative = "native"
	TransportMCP    = "mcp"

	CapReport     = "report"
	CapPoll       = "poll"
	CapRename     = "rename"
	CapGroup      = "group"
	CapConfigure  = "configure"
	CapAbort      = "abort"
	CapApproval   = "approval"
	CapTranscript = "transcript"
	CapRecap      = "recap"
)

// State is what a session is doing so peers and Desk know when a message will
// be read or when a user approval is blocking progress.
type State string

const (
	Idle     State = "idle"
	Working  State = "working"
	Approval State = "approval"
)

// Status is how this process's local session registration stands on disk.
type Status int

const (
	NotJoined Status = iota
	Joined
	Removed
)

type Outcome string

const (
	OutcomeOK        Outcome = "ok"
	OutcomeError     Outcome = "error"
	OutcomeCancelled Outcome = "cancelled"
)

type ControlAction string

const (
	ActionConfigure        ControlAction = "configure"
	ActionApprovalDecision ControlAction = "approval.decision"
	ActionAbort            ControlAction = "abort"
	ActionRecap            ControlAction = "recap"
)

const MaxRecentFiles = 12

type BroadcastMeta struct {
	ID           string `json:"id"`
	RequireReply bool   `json:"requireReply,omitempty"`
}

type Message struct {
	From         string         `json:"from"`
	Origin       string         `json:"origin,omitempty"`
	Subject      string         `json:"subject,omitempty"`
	Content      string         `json:"content"`
	RequireReply bool           `json:"requireReply,omitempty"`
	Broadcast    *BroadcastMeta `json:"broadcast,omitempty"`
	SentAt       time.Time      `json:"sentAt"`
	File         string         `json:"-"`
}

type ConfigurePatch struct {
	NewName  string `json:"newName,omitempty"`
	Role     string `json:"role,omitempty"`
	Group    string `json:"group,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

type ApprovalDecision struct {
	ID       string `json:"id"`
	Decision string `json:"decision"`
}

type RecapControl struct {
	Kind    string `json:"kind"`
	TurnSeq uint64 `json:"turnSeq,omitempty"`
}

type Control struct {
	From      string            `json:"from"`
	Action    ControlAction     `json:"action"`
	Configure *ConfigurePatch   `json:"configure,omitempty"`
	Approval  *ApprovalDecision `json:"approval,omitempty"`
	Recap     *RecapControl     `json:"recap,omitempty"`
	SentAt    time.Time         `json:"sentAt"`
	File      string            `json:"-"`
}

type PendingApproval struct {
	ID               string   `json:"id"`
	ToolName         string   `json:"toolName"`
	FilePath         string   `json:"filePath,omitempty"`
	Description      string   `json:"description,omitempty"`
	Command          string   `json:"command,omitempty"`
	WorkingDirectory string   `json:"workingDirectory,omitempty"`
	AllowRules       []string `json:"allowRules,omitempty"`
	OnceOnly         bool     `json:"onceOnly,omitempty"`
}

func (p *PendingApproval) clone() *PendingApproval {
	if p == nil {
		return nil
	}
	cp := *p
	cp.AllowRules = slices.Clone(p.AllowRules)
	return &cp
}

type hostRecord struct {
	PID       int    `json:"pid"`
	ProcStart string `json:"procStart"`
}

func (h hostRecord) online() bool {
	if h.PID <= 0 {
		return false
	}
	start, ok := process.StartTime(h.PID)
	return ok && start == h.ProcStart
}

type Member struct {
	Name            string           `json:"name"`
	Role            string           `json:"role"`
	Agent           string           `json:"agent,omitempty"`
	Transport       string           `json:"transport,omitempty"`
	Capabilities    []string         `json:"capabilities,omitempty"`
	Hold            bool             `json:"hold,omitempty"`
	SessionID       string           `json:"sessionID"`
	SessionPath     string           `json:"sessionPath,omitempty"`
	PID             int              `json:"pid"`
	ProcStart       string           `json:"procStart"`
	Cwd             string           `json:"cwd"`
	RepoRoot        string           `json:"repoRoot,omitempty"`
	Branch          string           `json:"branch,omitempty"`
	State           State            `json:"state,omitempty"`
	JoinedAt        time.Time        `json:"joinedAt,omitempty"`
	StateSince      time.Time        `json:"stateSince,omitempty"`
	TurnSeq         uint64           `json:"turnSeq,omitempty"`
	LastOutcome     Outcome          `json:"lastOutcome,omitempty"`
	LastPrompt      string           `json:"lastPrompt,omitempty"`
	StatusText      string           `json:"statusText,omitempty"`
	Group           string           `json:"group,omitempty"`
	Mode            string           `json:"mode,omitempty"`
	Model           string           `json:"model,omitempty"`
	RecentFiles     []string         `json:"recentFiles,omitempty"`
	PendingApproval *PendingApproval `json:"pendingApproval,omitempty"`
}

func (m Member) clone() Member {
	m.Capabilities = slices.Clone(m.Capabilities)
	m.RecentFiles = slices.Clone(m.RecentFiles)
	m.PendingApproval = m.PendingApproval.clone()
	return m
}

func (m Member) ResolvedAgent() string {
	if a := strings.TrimSpace(m.Agent); a != "" {
		return a
	}
	return "san"
}

func (m Member) IsExternal() bool {
	if strings.EqualFold(strings.TrimSpace(m.Transport), TransportMCP) {
		return true
	}
	a := strings.TrimSpace(m.Agent)
	return a != "" && !strings.EqualFold(a, "san")
}

func (m Member) Supports(cap string) bool {
	if !m.IsExternal() && len(m.Capabilities) == 0 {
		return true
	}
	return slices.Contains(m.Capabilities, cap)
}

func (m Member) Online() bool {
	if m.PID <= 0 {
		return false
	}
	start, ok := process.StartTime(m.PID)
	return ok && start == m.ProcStart
}

type BroadcastOptions struct {
	Origin         string
	Subject        string
	Content        string
	RequireReply   bool
	IncludeOffline bool
	Group          string
	Except         []string
}

type BroadcastResult struct {
	BroadcastID    string
	Delivered      []string
	Held           []string
	Awaiting       []string
	OfflineQueued  []string
	SkippedOffline []string
}

var (
	ErrDeskOnline      = errors.New("another san desk is already running")
	ErrOnlineElsewhere = errors.New("this session is online in another san process")
	ErrNameTaken       = errors.New("already taken on desk")
	errNotJoined       = errors.New("this session is not joined to desk")

	root = func() string {
		home, _ := os.UserHomeDir()
		return filepath.Join(confdir.Dir(home), "desk")
	}

	mu          sync.Mutex
	inboxSeq    atomic.Uint64
	sessionIDFn = func() string { return "" }
	current     struct {
		joined bool
		self   Member
	}
	deskHost struct {
		active bool
		rec    hostRecord
	}
)

func deskDir() string               { return root() }
func deskRecordFile() string        { return filepath.Join(deskDir(), "desk.json") }
func deskInboxDir() string          { return filepath.Join(deskDir(), "inbox") }
func sessionsDir() string           { return filepath.Join(deskDir(), "sessions") }
func sessionDir(name string) string { return filepath.Join(sessionsDir(), name) }
func stateFile(name string) string  { return filepath.Join(sessionDir(name), "state.json") }
func liveFile(name string) string   { return filepath.Join(sessionDir(name), "live.json") }
func recapFile(name string) string  { return filepath.Join(sessionDir(name), "recap.json") }
func inboxDir(name string) string   { return filepath.Join(sessionDir(name), "inbox") }
func ctrlDir(name string) string    { return filepath.Join(sessionDir(name), "ctrl") }

func isDataFile(name string) bool {
	return strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".")
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func homeRelative(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home); ok && (rest == "" || rest[0] == filepath.Separator) {
		return "~" + rest
	}
	return path
}

func claimFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".claim-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Link(tmp, path)
}

func BindSession(id func() string) {
	if id == nil {
		id = func() string { return "" }
	}
	mu.Lock()
	sessionIDFn = id
	mu.Unlock()
}

func currentSession() string {
	mu.Lock()
	fn := sessionIDFn
	mu.Unlock()
	if fn == nil {
		return ""
	}
	return fn()
}

func setCurrent(joined bool, self Member) {
	mu.Lock()
	current.joined, current.self = joined, self.clone()
	mu.Unlock()
}

func Current() (Member, bool) {
	mu.Lock()
	defer mu.Unlock()
	return current.self.clone(), current.joined
}

var (
	validNameRE  = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}_-]{0,39}$`)
	nonNameChars = regexp.MustCompile(`[^\p{L}\p{N}_-]+`)
)

func ValidName(s string) bool {
	return validNameRE.MatchString(s) && !strings.EqualFold(s, DeskName)
}

// NameFrom turns free text into a valid member slug, or "" when nothing remains.
func NameFrom(s string) string {
	s = strings.Trim(nonNameChars.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-"), "-_")
	if r := []rune(s); len(r) > 30 {
		s = strings.TrimRight(string(r[:30]), "-_")
	}
	if !ValidName(s) {
		return ""
	}
	return s
}

func FreeName(base, branch string) string {
	name := NameFrom(base)
	if name == "" || name == DeskName {
		name = "session"
	}
	taken := map[string]bool{DeskName: true}
	if entries, err := os.ReadDir(sessionsDir()); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				taken[e.Name()] = true
			}
		}
	}
	for _, m := range Members() {
		taken[m.Name] = true
	}
	if !taken[name] {
		return name
	}
	if b := branchSlug(branch); b != "" {
		candidate := NameFrom(name + "-" + b)
		if candidate != "" && !taken[candidate] {
			return candidate
		}
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", name, i)
		if !taken[candidate] {
			return candidate
		}
	}
}

func branchSlug(branch string) string {
	branch = strings.TrimSpace(branch)
	if branch == "" || branch == "main" || branch == "master" || branch == "HEAD" {
		return ""
	}
	if i := strings.LastIndex(branch, "/"); i >= 0 && i+1 < len(branch) {
		branch = branch[i+1:]
	}
	return NameFrom(branch)
}

func Join(self Member) (Member, error) {
	if !ValidName(self.Name) {
		return Member{}, fmt.Errorf("invalid desk member name %q", self.Name)
	}
	if cur, ok := Current(); ok {
		return Member{}, fmt.Errorf("already joined desk as %s", cur.Name)
	}
	self.SessionID = currentSession()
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
		return Member{}, err
	}
	if self.SessionID != "" {
		pruneOfflineDuplicates(self.SessionID)
	}
	dir := sessionDir(self.Name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return Member{}, fmt.Errorf("%q is %w", self.Name, ErrNameTaken)
		}
		return Member{}, err
	}
	if err := atomicfile.WriteJSON(stateFile(self.Name), self, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return Member{}, err
	}
	if err := os.MkdirAll(inboxDir(self.Name), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return Member{}, err
	}
	if err := os.MkdirAll(ctrlDir(self.Name), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return Member{}, err
	}
	setCurrent(true, self)
	return self.clone(), nil
}

func Reclaim(name string) (Member, error) {
	if !ValidName(name) {
		return Member{}, fmt.Errorf("invalid desk member name %q", name)
	}
	if cur, ok := Current(); ok && cur.Name != name {
		return Member{}, fmt.Errorf("already joined desk as %s", cur.Name)
	}
	var self Member
	if err := readJSON(stateFile(name), &self); err != nil {
		return Member{}, fmt.Errorf("this session is no longer registered on desk")
	}
	if self.SessionID != currentSession() {
		return Member{}, fmt.Errorf("%q on desk now belongs to another session", name)
	}
	if self.PID != os.Getpid() && self.Online() {
		return Member{}, ErrOnlineElsewhere
	}
	now := time.Now().Round(0)
	self.PID = os.Getpid()
	self.ProcStart, _ = process.StartTime(self.PID)
	if self.RepoRoot == "" && self.Cwd != "" {
		self.RepoRoot = ResolveRepoRoot(self.Cwd)
	}
	self.State = Idle
	self.JoinedAt = now
	self.StateSince = now
	self.PendingApproval = nil
	_ = os.Remove(liveFile(name))
	if err := atomicfile.WriteJSON(stateFile(name), self, 0o600); err != nil {
		return Member{}, err
	}
	_ = os.MkdirAll(inboxDir(name), 0o700)
	_ = os.MkdirAll(ctrlDir(name), 0o700)
	setCurrent(true, self)
	return self.clone(), nil
}

func Release() {
	mu.Lock()
	if !current.joined {
		mu.Unlock()
		return
	}
	self := current.self.clone()
	current.joined, current.self = false, Member{}
	mu.Unlock()

	var onDisk Member
	if err := readJSON(stateFile(self.Name), &onDisk); err != nil || onDisk.SessionID != self.SessionID {
		return
	}
	_ = os.Remove(liveFile(self.Name))
	self.PID, self.ProcStart, self.State, self.PendingApproval = 0, "", "", nil
	self.StateSince = time.Now()
	_ = atomicfile.WriteJSON(stateFile(self.Name), self, 0o600)
}

func Leave() error {
	self, ok := Current()
	if !ok {
		return errNotJoined
	}
	setCurrent(false, Member{})
	_ = os.RemoveAll(sessionDir(self.Name))
	return nil
}

func Update(fn func(*Member)) error {
	mu.Lock()
	defer mu.Unlock()
	if !current.joined {
		return errNotJoined
	}
	self := current.self.clone()
	var onDisk Member
	if err := readJSON(stateFile(self.Name), &onDisk); err != nil || onDisk.SessionID != self.SessionID {
		current.joined, current.self = false, Member{}
		return errNotJoined
	}
	fn(&self)
	if err := atomicfile.WriteJSON(stateFile(self.Name), self, 0o600); err != nil {
		return err
	}
	current.self = self.clone()
	return nil
}

func CheckMembership() Status {
	mu.Lock()
	defer mu.Unlock()
	if !current.joined {
		return NotJoined
	}
	self := current.self
	var onDisk Member
	err := readJSON(stateFile(self.Name), &onDisk)
	if errors.Is(err, os.ErrNotExist) || (err == nil && onDisk.SessionID != self.SessionID) {
		return Removed
	}
	return Joined
}

func Forget() { setCurrent(false, Member{}) }

func renameSessionDir(oldName, newName string, m Member) error {
	if _, err := os.Stat(sessionDir(newName)); err == nil {
		return fmt.Errorf("%q is %w", newName, ErrNameTaken)
	}
	if err := os.Rename(sessionDir(oldName), sessionDir(newName)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%q is %w", newName, ErrNameTaken)
		}
		if _, statErr := os.Stat(sessionDir(newName)); statErr == nil {
			return fmt.Errorf("%q is %w", newName, ErrNameTaken)
		}
		return err
	}
	m.Name = newName
	return atomicfile.WriteJSON(stateFile(newName), m, 0o600)
}

func Rename(newName string) error {
	mu.Lock()
	defer mu.Unlock()
	if !current.joined {
		return errNotJoined
	}
	newName = strings.TrimPrefix(strings.TrimSpace(newName), "@")
	if !ValidName(newName) {
		return fmt.Errorf("invalid desk member name %q", newName)
	}
	self := current.self.clone()
	if newName == self.Name {
		return nil
	}
	old := self.Name
	self.Name = newName
	if err := renameSessionDir(old, newName, self); err != nil {
		return err
	}
	current.self = self.clone()
	return nil
}

func SendConfigure(oldName string, patch ConfigurePatch) (online bool, err error) {
	oldName = strings.TrimPrefix(strings.TrimSpace(oldName), "@")
	patch.NewName = strings.TrimPrefix(strings.TrimSpace(patch.NewName), "@")
	patch.Role = strings.TrimSpace(patch.Role)
	patch.Group = strings.TrimSpace(patch.Group)
	patch.Mode = strings.TrimSpace(patch.Mode)
	patch.Model = strings.TrimSpace(patch.Model)
	patch.Thinking = strings.TrimSpace(patch.Thinking)
	if !ValidName(oldName) {
		return false, fmt.Errorf("invalid desk member name %q", oldName)
	}
	if patch.NewName != "" && !ValidName(patch.NewName) {
		return false, fmt.Errorf("invalid desk member name %q", patch.NewName)
	}
	if patch.Group != "" && patch.Group != "-" && !strings.EqualFold(patch.Group, "none") && !ValidName(patch.Group) {
		return false, fmt.Errorf("invalid group tag %q", patch.Group)
	}
	if patch.NewName == oldName {
		patch.NewName = ""
	}
	if patch == (ConfigurePatch{}) {
		return false, nil
	}
	var target Member
	if err := readJSON(stateFile(oldName), &target); err != nil {
		return false, fmt.Errorf("desk member %q not found", oldName)
	}
	if patch.NewName != "" {
		if _, err := os.Stat(sessionDir(patch.NewName)); err == nil {
			return false, fmt.Errorf("%q is already taken on desk", patch.NewName)
		}
	}
	if target.Online() {
		if (patch.Mode != "" || patch.Model != "" || patch.Thinking != "") && !target.Supports(CapConfigure) {
			return true, fmt.Errorf("%q (%s) does not support remote mode/model/thinking changes", oldName, target.ResolvedAgent())
		}
		if patch.Group != "" && !target.Supports(CapGroup) && !target.Supports(CapConfigure) {
			return true, fmt.Errorf("%q (%s) does not support group membership changes", oldName, target.ResolvedAgent())
		}
		if (patch.NewName != "" || patch.Role != "") && !target.Supports(CapRename) && !target.Supports(CapConfigure) {
			return true, fmt.Errorf("%q (%s) does not support remote rename/role updates", oldName, target.ResolvedAgent())
		}
		p := patch
		ctrl := Control{
			From:      DeskName,
			Action:    ActionConfigure,
			Configure: &p,
			SentAt:    time.Now(),
		}
		if err := writeControl(target.Name, ctrl); err != nil {
			return true, err
		}
		return true, nil
	}
	if patch.Mode != "" || patch.Model != "" || patch.Thinking != "" {
		return false, fmt.Errorf("cannot change mode/model/thinking while %q is offline", oldName)
	}
	if patch.Role != "" {
		target.Role = patch.Role
	}
	if patch.Group != "" {
		if patch.Group == "-" || strings.EqualFold(patch.Group, "none") {
			target.Group = ""
		} else {
			target.Group = patch.Group
		}
	}
	if patch.NewName == "" {
		return false, atomicfile.WriteJSON(stateFile(oldName), target, 0o600)
	}
	return false, renameSessionDir(oldName, patch.NewName, target)
}

func RemoveMember(name string) error {
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	if !ValidName(name) {
		return fmt.Errorf("invalid desk member name %q", name)
	}
	if _, err := os.Stat(stateFile(name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("desk member %q not found", name)
		}
		return err
	}
	_ = os.RemoveAll(sessionDir(name))
	return nil
}

func nextQueueFilename(sentAt time.Time, from string) string {
	seq := inboxSeq.Add(1)
	return fmt.Sprintf("%020d-%06d-%s.json", sentAt.UnixNano(), seq, from)
}

func Report(subject, content, broadcastID string) (hostOnline bool, err error) {
	self, ok := Current()
	if !ok {
		return false, errNotJoined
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

func Inbox() []Message {
	self, ok := Current()
	if !ok {
		return nil
	}
	return readMessages(inboxDir(self.Name))
}

func Delivered(msgs []Message) {
	for _, m := range msgs {
		_ = os.Remove(m.File)
	}
}

func Controls() []Control {
	self, ok := Current()
	if !ok {
		return nil
	}
	return readControls(ctrlDir(self.Name))
}

func ControlDone(ctrls []Control) {
	for _, c := range ctrls {
		_ = os.Remove(c.File)
	}
}

func ClaimDesk() error {
	if err := os.MkdirAll(deskDir(), 0o700); err != nil {
		return err
	}
	mu.Lock()
	if deskHost.active {
		mu.Unlock()
		return ErrDeskOnline
	}
	mu.Unlock()

	pid := os.Getpid()
	procStart, _ := process.StartTime(pid)
	rec := hostRecord{PID: pid, ProcStart: procStart}

	for attempt := 0; attempt < 2; attempt++ {
		err := claimFile(deskRecordFile(), rec)
		if err == nil {
			if err := os.MkdirAll(deskInboxDir(), 0o700); err != nil {
				_ = os.Remove(deskRecordFile())
				return err
			}
			mu.Lock()
			deskHost.active, deskHost.rec = true, rec
			mu.Unlock()
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		var existing hostRecord
		if readJSON(deskRecordFile(), &existing) == nil && existing.online() {
			return ErrDeskOnline
		}
		_ = os.Remove(deskRecordFile())
	}
	return ErrDeskOnline
}

func ReleaseDesk() {
	mu.Lock()
	active, rec := deskHost.active, deskHost.rec
	deskHost.active, deskHost.rec = false, hostRecord{}
	mu.Unlock()
	if !active {
		return
	}
	var onDisk hostRecord
	if readJSON(deskRecordFile(), &onDisk) != nil || onDisk.PID != rec.PID || onDisk.ProcStart != rec.ProcStart {
		return
	}
	_ = os.Remove(deskRecordFile())
}

func HostOnline() bool {
	var rec hostRecord
	return readJSON(deskRecordFile(), &rec) == nil && rec.online()
}

func membersInDir(dir string) []Member {
	entries, _ := os.ReadDir(dir)
	var out []Member
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		var m Member
		if readJSON(filepath.Join(dir, e.Name(), "state.json"), &m) == nil && m.Name != "" {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func Members() []Member {
	return membersInDir(sessionsDir())
}

// FindMember looks up a registered local session by name (exact first, then
// case-insensitive), ignoring a leading "@".
func FindMember(name string) (Member, bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "@")
	if clean == "" {
		return Member{}, false
	}
	members := Members()
	for _, m := range members {
		if m.Name == clean {
			return m, true
		}
	}
	for _, m := range members {
		if strings.EqualFold(m.Name, clean) {
			return m, true
		}
	}
	return Member{}, false
}

func findMember(name string) (Member, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "@")
	if m, ok := FindMember(clean); ok {
		return m, nil
	}
	members := Members()
	names := make([]string, len(members))
	for i, m := range members {
		names[i] = m.Name
	}
	if len(names) == 0 {
		return Member{}, fmt.Errorf("no peer session named %q (no local sessions registered)", clean)
	}
	return Member{}, fmt.Errorf("no peer session named %q; available: %s", clean, strings.Join(names, ", "))
}

// ResolveRepoRoot maps cwd to the shared Git repository root (resolving
// worktrees via commondir to the main repo root), or canonical cwd outside Git.
func ResolveRepoRoot(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	if strings.HasPrefix(cwd, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			cwd = filepath.Join(home, cwd[2:])
		}
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return filepath.Clean(cwd)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	for dir := abs; ; {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			if info.IsDir() {
				return dir
			}
			if root := resolveWorktreeCommonRoot(dir, dotGit); root != "" {
				return root
			}
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return abs
}

func resolveWorktreeCommonRoot(wtDir, dotGitFile string) string {
	raw, err := os.ReadFile(dotGitFile)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	gitDir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ""
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(wtDir, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	commonRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	common := strings.TrimSpace(string(commonRaw))
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	common = filepath.Clean(common)
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return common
}

// SamePeerScope reports whether two sessions may discover and message each
// other via Peer: they share either the same Git repository/worktree root or
// the same explicit group tag.
func SamePeerScope(a, b Member) bool {
	if a.Group != "" && a.Group == b.Group {
		return true
	}
	if a.RepoRoot != "" && b.RepoRoot != "" {
		return a.RepoRoot == b.RepoRoot
	}
	return a.Cwd != "" && a.Cwd == b.Cwd
}

// FindPeer resolves an online peer session within the current session's scope
// (same repo/worktree or same group tag). Out-of-scope sessions are hidden.
func FindPeer(name string) (Member, error) {
	self, ok := Current()
	if !ok {
		return Member{}, errNotJoined
	}
	clean := strings.TrimPrefix(strings.TrimSpace(name), "@")
	if clean == "" {
		return Member{}, fmt.Errorf("peer name is required")
	}
	m, ok := FindMember(clean)
	if !ok || !SamePeerScope(self, m) {
		return Member{}, fmt.Errorf("no peer session named %q in this repo/group (use /desk group <tag> to bridge across repos)", clean)
	}
	if !m.Online() {
		return Member{}, fmt.Errorf("peer @%s is offline", m.Name)
	}
	return m, nil
}

// SendPeer delivers a direct peer-to-peer message from the current session to
// an online peer in the same repo/worktree or group tag.
func SendPeer(targetName, subject, content string) (Member, error) {
	self, ok := Current()
	if !ok {
		return Member{}, errNotJoined
	}
	clean := strings.TrimPrefix(strings.TrimSpace(targetName), "@")
	if strings.EqualFold(clean, self.Name) {
		return Member{}, fmt.Errorf("cannot send a message to yourself (@%s)", self.Name)
	}
	m, err := FindPeer(clean)
	if err != nil {
		return Member{}, err
	}
	if m.SessionID != "" && self.SessionID != "" && m.SessionID == self.SessionID {
		return Member{}, fmt.Errorf("cannot send a message to yourself (@%s)", self.Name)
	}
	msg := Message{
		From:    self.Name,
		Origin:  OriginPeer,
		Subject: subject,
		Content: content,
		SentAt:  time.Now(),
	}
	return m, writeMessage(m.Name, msg)
}

func SendTo(memberName, subject, content string) (Member, error) {
	return SendToWithOrigin(memberName, "", subject, content)
}

func SendToWithOrigin(memberName, origin, subject, content string) (Member, error) {
	return SendToWithReply(memberName, origin, subject, content, false)
}

func SendToWithReply(memberName, origin, subject, content string, requireReply bool) (Member, error) {
	m, err := findMember(memberName)
	if err != nil {
		return Member{}, err
	}
	msg := Message{
		From:         DeskName,
		Origin:       origin,
		Subject:      subject,
		Content:      content,
		RequireReply: requireReply,
		SentAt:       time.Now(),
	}
	return m, writeMessage(m.Name, msg)
}

func SendRecapRequest(memberName, kind string, turnSeq uint64) error {
	m, err := findMember(memberName)
	if err != nil {
		return err
	}
	if !m.Online() {
		return fmt.Errorf("session %q is offline", m.Name)
	}
	if !m.Supports(CapRecap) {
		return fmt.Errorf("%q (%s) does not support remote recap requests", m.Name, m.ResolvedAgent())
	}
	if strings.TrimSpace(kind) == "" {
		kind = "manual"
	}
	ctrl := Control{
		From:   DeskName,
		Action: ActionRecap,
		Recap:  &RecapControl{Kind: kind, TurnSeq: turnSeq},
		SentAt: time.Now(),
	}
	return writeControl(m.Name, ctrl)
}

func SendApprovalDecision(memberName, approvalID, decision string) error {
	m, err := findMember(memberName)
	if err != nil {
		return err
	}
	if !m.Supports(CapApproval) {
		return fmt.Errorf("%q (%s) does not support remote approval decisions", m.Name, m.ResolvedAgent())
	}
	ctrl := Control{
		From:     DeskName,
		Action:   ActionApprovalDecision,
		Approval: &ApprovalDecision{ID: approvalID, Decision: decision},
		SentAt:   time.Now(),
	}
	return writeControl(m.Name, ctrl)
}

func SendAbort(memberName string) (Member, error) {
	m, err := findMember(memberName)
	if err != nil {
		return Member{}, err
	}
	if !m.Online() {
		return m, fmt.Errorf("session %q is offline", m.Name)
	}
	if !m.Supports(CapAbort) {
		return m, fmt.Errorf("%q (%s) does not support remote interrupt", m.Name, m.ResolvedAgent())
	}
	ctrl := Control{
		From:   DeskName,
		Action: ActionAbort,
		SentAt: time.Now(),
	}
	return m, writeControl(m.Name, ctrl)
}

func RecordTouchedFile(cwd, path string) error {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return nil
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
	return Update(func(m *Member) {
		next := make([]string, 0, min(len(m.RecentFiles)+1, MaxRecentFiles))
		next = append(next, clean)
		for _, existing := range m.RecentFiles {
			if existing == clean {
				continue
			}
			next = append(next, existing)
			if len(next) >= MaxRecentFiles {
				break
			}
		}
		m.RecentFiles = next
	})
}

type FileOverlap struct {
	Path    string
	Members []string
}

func FindFileOverlaps(members []Member) []FileOverlap {
	byFile := map[string][]string{}
	for _, m := range members {
		if !m.Online() || len(m.RecentFiles) == 0 {
			continue
		}
		seen := map[string]bool{}
		for _, f := range m.RecentFiles {
			if f == "" || seen[f] {
				continue
			}
			seen[f] = true
			byFile[f] = append(byFile[f], m.Name)
		}
	}
	var out []FileOverlap
	for path, names := range byFile {
		if len(names) < 2 {
			continue
		}
		sort.Strings(names)
		out = append(out, FileOverlap{Path: path, Members: names})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func newBroadcastID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "bc-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("bc-%08x", time.Now().UnixNano()&0xffffffff)
}

func Broadcast(opts BroadcastOptions) (BroadcastResult, error) {
	except := make(map[string]bool, len(opts.Except))
	for _, n := range opts.Except {
		except[strings.TrimPrefix(strings.TrimSpace(n), "@")] = true
	}
	now := time.Now()
	id := newBroadcastID()
	res := BroadcastResult{BroadcastID: id}
	for _, m := range Members() {
		if except[m.Name] {
			continue
		}
		if opts.Group != "" && m.Group != opts.Group {
			continue
		}
		online := m.Online()
		if !online && !opts.IncludeOffline {
			res.SkippedOffline = append(res.SkippedOffline, m.Name)
			continue
		}
		msg := Message{
			From:      DeskName,
			Origin:    opts.Origin,
			Subject:   opts.Subject,
			Content:   opts.Content,
			Broadcast: &BroadcastMeta{ID: id, RequireReply: opts.RequireReply},
			SentAt:    now,
		}
		if err := writeMessage(m.Name, msg); err != nil {
			return res, err
		}
		switch {
		case !online:
			res.OfflineQueued = append(res.OfflineQueued, m.Name)
		case m.Hold:
			res.Held = append(res.Held, m.Name)
		case m.State == Approval:
			res.Awaiting = append(res.Awaiting, m.Name)
		default:
			res.Delivered = append(res.Delivered, m.Name)
		}
	}
	return res, nil
}

func DeskInbox() []Message {
	return readMessages(deskInboxDir())
}

func memberQueuesEmpty(name string) bool {
	if entries, err := os.ReadDir(inboxDir(name)); err == nil && len(entries) > 0 {
		return false
	}
	if entries, err := os.ReadDir(ctrlDir(name)); err == nil && len(entries) > 0 {
		return false
	}
	return true
}

func pruneOfflineDuplicates(sessionID string) {
	if sessionID == "" {
		return
	}
	for _, m := range Members() {
		if m.Online() || m.SessionID != sessionID || !memberQueuesEmpty(m.Name) {
			continue
		}
		_ = os.RemoveAll(sessionDir(m.Name))
	}
}

func sessionsDirForHome(homeDir string) string {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" {
		return sessionsDir()
	}
	return filepath.Join(confdir.Dir(homeDir), "desk", "sessions")
}

// OfflineAgentMembersIn lists offline Desk member names belonging to a specific
// external agent under homeDir (or the current user's home if empty).
func OfflineAgentMembersIn(homeDir, agent string) []string {
	agent = strings.TrimSpace(agent)
	if agent == "" || strings.EqualFold(agent, "san") {
		return nil
	}
	var names []string
	for _, m := range membersInDir(sessionsDirForHome(homeDir)) {
		if !ValidName(m.Name) || m.Online() || !strings.EqualFold(m.ResolvedAgent(), agent) {
			continue
		}
		names = append(names, m.Name)
	}
	return names
}

// PruneAgentIn removes offline Desk session directories belonging to a specific
// external agent under homeDir (or the current user's home if empty).
func PruneAgentIn(homeDir, agent string) []string {
	sessDir := sessionsDirForHome(homeDir)
	names := OfflineAgentMembersIn(homeDir, agent)
	for _, name := range names {
		_ = os.RemoveAll(filepath.Join(sessDir, name))
	}
	return names
}

// PruneAgent removes offline Desk session directories belonging to a specific
// external agent (such as "antigravity"). Online sessions and native "san"
// sessions are never removed.
func PruneAgent(agent string) []string {
	return PruneAgentIn("", agent)
}
func PruneStale(maxAge time.Duration) []string {
	if maxAge <= 0 {
		maxAge = DefaultStaleAge
	}
	cutoff := time.Now().Add(-maxAge)
	members := Members()
	onlineSessions := make(map[string]bool, len(members))
	for _, m := range members {
		if m.Online() && m.SessionID != "" {
			onlineSessions[m.SessionID] = true
		}
	}
	var pruned []string
	for _, m := range members {
		if m.Online() || !memberQueuesEmpty(m.Name) {
			continue
		}
		dupOnline := m.SessionID != "" && onlineSessions[m.SessionID]
		emptyGhost := m.SessionPath == ""
		if !dupOnline && !emptyGhost {
			info, err := os.Stat(stateFile(m.Name))
			if err != nil || info.ModTime().After(cutoff) {
				continue
			}
		}
		_ = os.RemoveAll(sessionDir(m.Name))
		pruned = append(pruned, m.Name)
	}
	return pruned
}

func writeMessage(memberName string, msg Message) error {
	dir := inboxDir(memberName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file := nextQueueFilename(msg.SentAt, msg.From)
	return atomicfile.WriteJSON(filepath.Join(dir, file), msg, 0o600)
}

func writeControl(memberName string, ctrl Control) error {
	dir := ctrlDir(memberName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file := nextQueueFilename(ctrl.SentAt, ctrl.From)
	return atomicfile.WriteJSON(filepath.Join(dir, file), ctrl, 0o600)
}

func readMessages(dir string) []Message {
	entries, _ := os.ReadDir(dir)
	var out []Message
	for _, e := range entries {
		if e.IsDir() || !isDataFile(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		var msg Message
		if readJSON(path, &msg) == nil {
			msg.File = path
			out = append(out, msg)
		}
	}
	return out
}

func readControls(dir string) []Control {
	entries, _ := os.ReadDir(dir)
	var out []Control
	for _, e := range entries {
		if e.IsDir() || !isDataFile(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		var ctrl Control
		if readJSON(path, &ctrl) == nil {
			ctrl.File = path
			out = append(out, ctrl)
		}
	}
	return out
}
