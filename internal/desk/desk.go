package desk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/process"
)

const DeskName = "desk"

type State = group.State

const (
	Idle     State = group.Idle
	Working  State = group.Working
	Approval State = group.Approval
)

type Outcome string

const (
	OutcomeNone      Outcome = ""
	OutcomeOK        Outcome = "ok"
	OutcomeError     Outcome = "error"
	OutcomeCancelled Outcome = "cancelled"
)

type MessageKind string

const (
	KindMessage   MessageKind = "message"
	KindBroadcast MessageKind = "broadcast"
	KindControl   MessageKind = "control"
)

type ReplyMode string

const (
	ReplyFYI    ReplyMode = "fyi"
	ReplyReport ReplyMode = "report"
)

type ControlAction string

const (
	ActionGroupJoin        ControlAction = "group.join"
	ActionGroupLeave       ControlAction = "group.leave"
	ActionConfigure        ControlAction = "configure"
	ActionApprovalDecision ControlAction = "approval.decision"
)

type ConfigurePatch struct {
	NewName  string
	Role     string
	Mode     string
	Model    string
	Thinking string
}

type PendingApproval struct {
	ID               string    `json:"id"`
	ToolName         string    `json:"toolName"`
	FilePath         string    `json:"filePath,omitempty"`
	Description      string    `json:"description,omitempty"`
	Command          string    `json:"command,omitempty"`
	WorkingDirectory string    `json:"workingDirectory,omitempty"`
	AllowRules       []string  `json:"allowRules,omitempty"`
	OnceOnly         bool      `json:"onceOnly,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

type DeskRecord struct {
	Name      string    `json:"name"`
	SessionID string    `json:"sessionID"`
	PID       int       `json:"pid"`
	ProcStart string    `json:"procStart"`
	StartedAt time.Time `json:"startedAt"`
}

func (d DeskRecord) Online() bool {
	if d.PID <= 0 {
		return false
	}
	start, ok := process.StartTime(d.PID)
	return ok && start == d.ProcStart
}

type Member struct {
	Name            string           `json:"name"`
	Role            string           `json:"role"`
	Hold            bool             `json:"hold,omitempty"`
	SessionID       string           `json:"sessionID"`
	SessionPath     string           `json:"sessionPath,omitempty"`
	PID             int              `json:"pid"`
	ProcStart       string           `json:"procStart"`
	Cwd             string           `json:"cwd"`
	Branch          string           `json:"branch,omitempty"`
	JoinedAt        time.Time        `json:"joinedAt"`
	LastSeenAt      time.Time        `json:"lastSeenAt,omitempty"`
	State           State            `json:"state,omitempty"`
	LastOutcome     Outcome          `json:"lastOutcome,omitempty"`
	StatusText      string           `json:"statusText,omitempty"`
	Group           string           `json:"group,omitempty"`
	Mode            string           `json:"mode,omitempty"`
	Model           string           `json:"model,omitempty"`
	Thinking        string           `json:"thinking,omitempty"`
	TmuxPane        string           `json:"tmuxPane,omitempty"`
	PendingApproval *PendingApproval `json:"pendingApproval,omitempty"`
}

func (m Member) Online() bool {
	if m.PID <= 0 {
		return false
	}
	start, ok := process.StartTime(m.PID)
	return ok && start == m.ProcStart
}

type Message struct {
	Kind        MessageKind   `json:"kind"`
	From        string        `json:"from"`
	To          string        `json:"to"`
	Subject     string        `json:"subject,omitempty"`
	Content     string        `json:"content,omitempty"`
	BroadcastID string        `json:"broadcastID,omitempty"`
	ReplyMode   ReplyMode     `json:"replyMode,omitempty"`
	Action      ControlAction `json:"action,omitempty"`
	Group       string        `json:"group,omitempty"`
	Move        bool          `json:"move,omitempty"`
	NewName     string        `json:"newName,omitempty"`
	Role        string        `json:"role,omitempty"`
	Mode        string        `json:"mode,omitempty"`
	Model       string        `json:"model,omitempty"`
	Thinking    string        `json:"thinking,omitempty"`
	ApprovalID  string        `json:"approvalID,omitempty"`
	Decision    string        `json:"decision,omitempty"`
	SentAt      time.Time     `json:"sentAt"`
	File        string        `json:"-"`
}

type Status int

const (
	NotJoined Status = iota
	Joined
	Removed
)

type BroadcastOptions struct {
	Subject        string
	Content        string
	ReplyMode      ReplyMode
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
	ErrDeskOnline      = errors.New("desk is already running in another terminal")
	ErrOnlineElsewhere = errors.New("this session is already online on desk elsewhere")
	errNotJoined       = errors.New("this session is not joined to desk")

	root = func() string {
		home, _ := os.UserHomeDir()
		return filepath.Join(confdir.Dir(home), "desk")
	}

	mu          sync.Mutex
	sessionIDFn = func() string { return "" }
	current     struct {
		joined bool
		self   Member
	}
	deskHost struct {
		active bool
		rec    DeskRecord
	}
)

func deskDir() string               { return root() }
func deskRecordFile() string        { return filepath.Join(deskDir(), DeskName+".json") }
func deskInboxDir() string          { return filepath.Join(deskDir(), DeskName+".inbox") }
func memberFile(name string) string { return filepath.Join(deskDir(), name+".json") }
func inboxDir(name string) string   { return filepath.Join(deskDir(), name+".inbox") }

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
	f, err := os.CreateTemp(filepath.Dir(path), ".claim-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Close()
	if err := atomicfile.WriteJSON(tmp, v, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	defer os.Remove(tmp)
	return os.Link(tmp, path)
}

func BindSession(id func() string) {
	mu.Lock()
	sessionIDFn = id
	mu.Unlock()
}

func currentSession() string {
	mu.Lock()
	fn := sessionIDFn
	mu.Unlock()
	return fn()
}

func setCurrent(joined bool, self Member) {
	mu.Lock()
	current.joined, current.self = joined, self
	mu.Unlock()
}

func Current() (Member, bool) {
	mu.Lock()
	defer mu.Unlock()
	return current.self, current.joined
}

func ValidName(s string) bool {
	return group.ValidName(s) && s != DeskName
}

func FreeName(base, branch string) string {
	name := group.NameFrom(base)
	if name == "" || name == DeskName {
		name = "session"
	}
	taken := map[string]bool{DeskName: true}
	for _, m := range Members() {
		taken[m.Name] = true
	}
	if !taken[name] {
		return name
	}
	if b := branchSlug(branch); b != "" {
		candidate := group.NameFrom(name + "-" + b)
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
	return group.NameFrom(branch)
}

func Join(self Member) (Member, error) {
	if !ValidName(self.Name) {
		return Member{}, fmt.Errorf("invalid desk member name %q", self.Name)
	}
	if cur, ok := Current(); ok {
		return Member{}, fmt.Errorf("already joined desk as %s", cur.Name)
	}
	now := time.Now()
	self.SessionID = currentSession()
	self.PID = os.Getpid()
	self.ProcStart, _ = process.StartTime(self.PID)
	self.Cwd = homeRelative(self.Cwd)
	self.JoinedAt = now
	self.LastSeenAt = now
	if self.State == "" {
		self.State = Idle
	}
	if self.TmuxPane == "" {
		self.TmuxPane = strings.TrimSpace(os.Getenv("TMUX_PANE"))
	}
	if err := os.MkdirAll(deskDir(), 0o700); err != nil {
		return Member{}, err
	}
	if err := claimFile(memberFile(self.Name), self); err != nil {
		if errors.Is(err, os.ErrExist) {
			return Member{}, fmt.Errorf("%q is already taken on desk", self.Name)
		}
		return Member{}, err
	}
	if err := os.MkdirAll(inboxDir(self.Name), 0o700); err != nil {
		_ = os.Remove(memberFile(self.Name))
		return Member{}, err
	}
	setCurrent(true, self)
	return self, nil
}

func Reclaim(name string) (Member, error) {
	var self Member
	if err := readJSON(memberFile(name), &self); err != nil {
		return Member{}, fmt.Errorf("this session is no longer registered on desk")
	}
	if self.SessionID != currentSession() {
		return Member{}, fmt.Errorf("%q on desk now belongs to another session", name)
	}
	if self.PID != os.Getpid() && self.Online() {
		return Member{}, ErrOnlineElsewhere
	}
	self.PID = os.Getpid()
	self.ProcStart, _ = process.StartTime(self.PID)
	self.LastSeenAt = time.Now()
	if pane := strings.TrimSpace(os.Getenv("TMUX_PANE")); pane != "" {
		self.TmuxPane = pane
	}
	if err := atomicfile.WriteJSON(memberFile(name), self, 0o600); err != nil {
		return Member{}, err
	}
	_ = os.MkdirAll(inboxDir(name), 0o700)
	setCurrent(true, self)
	return self, nil
}

func Release() {
	self, ok := Current()
	if !ok {
		return
	}
	still := CheckMembership() == Joined
	setCurrent(false, Member{})
	if !still {
		return
	}
	self.PID, self.ProcStart, self.State = 0, "", ""
	self.LastSeenAt = time.Now()
	_ = atomicfile.WriteJSON(memberFile(self.Name), self, 0o600)
}

func Leave() error {
	self, ok := Current()
	if !ok {
		return errNotJoined
	}
	setCurrent(false, Member{})
	_ = os.Remove(memberFile(self.Name))
	_ = os.RemoveAll(inboxDir(self.Name))
	return nil
}

func Update(change func(*Member)) error {
	self, ok := Current()
	if !ok {
		return errNotJoined
	}
	change(&self)
	self.LastSeenAt = time.Now()
	if err := atomicfile.WriteJSON(memberFile(self.Name), self, 0o600); err != nil {
		return err
	}
	setCurrent(true, self)
	return nil
}

func CheckMembership() Status {
	self, ok := Current()
	if !ok {
		return NotJoined
	}
	var onDisk Member
	err := readJSON(memberFile(self.Name), &onDisk)
	if errors.Is(err, os.ErrNotExist) || (err == nil && onDisk.SessionID != self.SessionID) {
		return Removed
	}
	return Joined
}

func Forget() { setCurrent(false, Member{}) }

func Rename(newName string) error {
	self, ok := Current()
	if !ok {
		return errNotJoined
	}
	newName = strings.TrimPrefix(strings.TrimSpace(newName), "@")
	if !ValidName(newName) {
		return fmt.Errorf("invalid desk member name %q", newName)
	}
	if newName == self.Name {
		return nil
	}
	old := self.Name
	self.Name = newName
	self.LastSeenAt = time.Now()
	if err := claimFile(memberFile(newName), self); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%q is already taken on desk", newName)
		}
		return err
	}
	if err := os.MkdirAll(inboxDir(newName), 0o700); err != nil {
		_ = os.Remove(memberFile(newName))
		return err
	}
	setCurrent(true, self)
	_ = os.Remove(memberFile(old))
	from := inboxDir(old)
	entries, _ := os.ReadDir(from)
	for _, e := range entries {
		_ = os.Rename(filepath.Join(from, e.Name()), filepath.Join(inboxDir(newName), e.Name()))
	}
	_ = os.RemoveAll(from)
	return nil
}

func SendConfigure(oldName string, patch ConfigurePatch) (online bool, err error) {
	oldName = strings.TrimPrefix(strings.TrimSpace(oldName), "@")
	patch.NewName = strings.TrimPrefix(strings.TrimSpace(patch.NewName), "@")
	patch.Role = strings.TrimSpace(patch.Role)
	patch.Mode = strings.TrimSpace(patch.Mode)
	patch.Model = strings.TrimSpace(patch.Model)
	patch.Thinking = strings.TrimSpace(patch.Thinking)
	if oldName == "" {
		return false, fmt.Errorf("member name is required")
	}
	if patch.NewName != "" && !ValidName(patch.NewName) {
		return false, fmt.Errorf("invalid desk member name %q", patch.NewName)
	}
	if patch.NewName == oldName {
		patch.NewName = ""
	}
	if patch.NewName == "" && patch.Role == "" && patch.Mode == "" && patch.Model == "" && patch.Thinking == "" {
		return false, nil
	}
	var target Member
	if err := readJSON(memberFile(oldName), &target); err != nil {
		return false, fmt.Errorf("desk member %q not found", oldName)
	}
	if patch.NewName != "" {
		if _, err := os.Stat(memberFile(patch.NewName)); err == nil {
			return false, fmt.Errorf("%q is already taken on desk", patch.NewName)
		}
	}
	if target.Online() {
		msg := Message{
			Kind:     KindControl,
			From:     DeskName,
			To:       target.Name,
			Action:   ActionConfigure,
			NewName:  patch.NewName,
			Role:     patch.Role,
			Mode:     patch.Mode,
			Model:    patch.Model,
			Thinking: patch.Thinking,
			SentAt:   time.Now(),
		}
		if err := writeInbox(target.Name, msg); err != nil {
			return true, err
		}
		return true, nil
	}
	if patch.Role != "" {
		target.Role = patch.Role
	}
	if patch.Mode != "" {
		target.Mode = patch.Mode
	}
	if patch.Model != "" {
		target.Model = patch.Model
	}
	if patch.Thinking != "" {
		target.Thinking = patch.Thinking
	}
	if patch.NewName == "" {
		return false, atomicfile.WriteJSON(memberFile(oldName), target, 0o600)
	}
	target.Name = patch.NewName
	if err := claimFile(memberFile(patch.NewName), target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, fmt.Errorf("%q is already taken on desk", patch.NewName)
		}
		return false, err
	}
	if err := os.MkdirAll(inboxDir(patch.NewName), 0o700); err != nil {
		_ = os.Remove(memberFile(patch.NewName))
		return false, err
	}
	_ = os.Remove(memberFile(oldName))
	from := inboxDir(oldName)
	entries, _ := os.ReadDir(from)
	for _, e := range entries {
		_ = os.Rename(filepath.Join(from, e.Name()), filepath.Join(inboxDir(patch.NewName), e.Name()))
	}
	_ = os.RemoveAll(from)
	return false, nil
}

func RemoveMember(name string) error {
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	if !ValidName(name) {
		return fmt.Errorf("invalid desk member name %q", name)
	}
	if _, err := os.Stat(memberFile(name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("desk member %q not found", name)
		}
		return err
	}
	_ = os.Remove(memberFile(name))
	_ = os.RemoveAll(inboxDir(name))
	return nil
}

func Report(subject, content, broadcastID string) (DeskRecord, error) {
	self, ok := Current()
	if !ok {
		return DeskRecord{}, errNotJoined
	}
	if err := os.MkdirAll(deskInboxDir(), 0o700); err != nil {
		return DeskRecord{}, err
	}
	msg := Message{
		Kind:        KindMessage,
		From:        self.Name,
		To:          DeskName,
		Subject:     subject,
		Content:     content,
		BroadcastID: broadcastID,
		SentAt:      time.Now(),
	}
	file := fmt.Sprintf("%020d-%s.json", msg.SentAt.UnixNano(), self.Name)
	if err := atomicfile.WriteJSON(filepath.Join(deskInboxDir(), file), msg, 0o600); err != nil {
		return DeskRecord{}, err
	}
	rec, _ := HostOnline()
	return rec, nil
}

func Inbox() []Message {
	self, ok := Current()
	if !ok {
		return nil
	}
	return readInbox(inboxDir(self.Name))
}

func Delivered(msgs []Message) {
	for _, m := range msgs {
		_ = os.Remove(m.File)
	}
}

// --- Desk host operations (used by `san desk`) ---

func ClaimDesk(sessionID string) (DeskRecord, error) {
	if err := os.MkdirAll(deskDir(), 0o700); err != nil {
		return DeskRecord{}, err
	}
	mu.Lock()
	alreadyActive := deskHost.active && deskHost.rec.SessionID != sessionID
	mu.Unlock()
	if alreadyActive {
		return DeskRecord{}, ErrDeskOnline
	}
	var existing DeskRecord
	if readJSON(deskRecordFile(), &existing) == nil {
		if existing.PID != os.Getpid() && existing.Online() {
			return DeskRecord{}, ErrDeskOnline
		}
	}
	pid := os.Getpid()
	procStart, _ := process.StartTime(pid)
	rec := DeskRecord{
		Name:      DeskName,
		SessionID: sessionID,
		PID:       pid,
		ProcStart: procStart,
		StartedAt: time.Now(),
	}
	if err := atomicfile.WriteJSON(deskRecordFile(), rec, 0o600); err != nil {
		return DeskRecord{}, err
	}
	if err := os.MkdirAll(deskInboxDir(), 0o700); err != nil {
		return DeskRecord{}, err
	}
	mu.Lock()
	deskHost.active, deskHost.rec = true, rec
	mu.Unlock()
	return rec, nil
}

func ReleaseDesk() {
	mu.Lock()
	active, rec := deskHost.active, deskHost.rec
	deskHost.active, deskHost.rec = false, DeskRecord{}
	mu.Unlock()
	if !active {
		return
	}
	rec.PID, rec.ProcStart = 0, ""
	_ = atomicfile.WriteJSON(deskRecordFile(), rec, 0o600)
}

func HostOnline() (DeskRecord, bool) {
	var rec DeskRecord
	if readJSON(deskRecordFile(), &rec) != nil {
		return DeskRecord{}, false
	}
	return rec, rec.Online()
}

func Members() []Member {
	entries, _ := os.ReadDir(deskDir())
	var members []Member
	for _, e := range entries {
		if e.IsDir() || !isDataFile(e.Name()) || e.Name() == DeskName+".json" {
			continue
		}
		var m Member
		if readJSON(filepath.Join(deskDir(), e.Name()), &m) == nil && m.Name != "" {
			members = append(members, m)
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
	return members
}

// MemberStamps stats every member metadata file directly so same-second state
// transitions are never missed on coarse-mtime filesystems.
func MemberStamps() map[string]time.Time {
	entries, _ := os.ReadDir(deskDir())
	stamps := make(map[string]time.Time, len(entries))
	for _, e := range entries {
		if e.IsDir() || !isDataFile(e.Name()) || e.Name() == DeskName+".json" {
			continue
		}
		if info, err := os.Stat(filepath.Join(deskDir(), e.Name())); err == nil {
			stamps[e.Name()] = info.ModTime()
		}
	}
	return stamps
}

func findMember(name string) (Member, error) {
	members := Members()
	idx := slices.IndexFunc(members, func(m Member) bool { return m.Name == name })
	if idx < 0 {
		names := make([]string, len(members))
		for i, m := range members {
			names[i] = m.Name
		}
		if len(names) == 0 {
			return Member{}, fmt.Errorf("no member named %q on desk (no sessions joined)", name)
		}
		return Member{}, fmt.Errorf("no member named %q on desk; members: %s", name, strings.Join(names, ", "))
	}
	return members[idx], nil
}

func SendTo(memberName, subject, content string) (Member, error) {
	m, err := findMember(memberName)
	if err != nil {
		return Member{}, err
	}
	msg := Message{
		Kind:    KindMessage,
		From:    DeskName,
		To:      m.Name,
		Subject: subject,
		Content: content,
		SentAt:  time.Now(),
	}
	return m, writeInbox(m.Name, msg)
}

func SendApprovalDecision(memberName, approvalID, decision string) error {
	m, err := findMember(memberName)
	if err != nil {
		return err
	}
	msg := Message{
		Kind:       KindControl,
		From:       DeskName,
		To:         m.Name,
		Action:     ActionApprovalDecision,
		ApprovalID: approvalID,
		Decision:   decision,
		SentAt:     time.Now(),
	}
	return writeInbox(m.Name, msg)
}

func SendControl(memberName string, action ControlAction, grp string, move bool) (Member, error) {
	if !group.ValidName(grp) {
		return Member{}, fmt.Errorf("invalid group name %q", grp)
	}
	m, err := findMember(memberName)
	if err != nil {
		return Member{}, err
	}
	msg := Message{
		Kind:   KindControl,
		From:   DeskName,
		To:     m.Name,
		Action: action,
		Group:  grp,
		Move:   move,
		SentAt: time.Now(),
	}
	return m, writeInbox(m.Name, msg)
}

func Broadcast(opts BroadcastOptions) (BroadcastResult, error) {
	if strings.TrimSpace(opts.Content) == "" {
		return BroadcastResult{}, errors.New("broadcast content is required")
	}
	mode := opts.ReplyMode
	if mode == "" {
		mode = ReplyFYI
	}
	except := make(map[string]bool, len(opts.Except))
	for _, name := range opts.Except {
		except[strings.TrimSpace(name)] = true
	}

	now := time.Now()
	id := fmt.Sprintf("bc-%04x", now.UnixNano()&0xffff)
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
			Kind:        KindBroadcast,
			From:        DeskName,
			To:          m.Name,
			Subject:     opts.Subject,
			Content:     opts.Content,
			BroadcastID: id,
			ReplyMode:   mode,
			SentAt:      now,
		}
		if err := writeInbox(m.Name, msg); err != nil {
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
	return readInbox(deskInboxDir())
}

// PruneStale deletes offline desk registrations whose inbox is empty and whose
// last seen time exceeds maxAge. It never touches session history on disk.
func PruneStale(maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, m := range Members() {
		if m.Online() {
			continue
		}
		last := m.LastSeenAt
		if last.IsZero() {
			last = m.JoinedAt
		}
		if last.After(cutoff) {
			continue
		}
		if len(readInbox(inboxDir(m.Name))) > 0 {
			continue
		}
		_ = os.Remove(memberFile(m.Name))
		_ = os.RemoveAll(inboxDir(m.Name))
		removed++
	}
	return removed
}

func writeInbox(to string, msg Message) error {
	dir := inboxDir(to)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%s.json", msg.SentAt.UnixNano(), msg.From)
	return atomicfile.WriteJSON(filepath.Join(dir, name), msg, 0o600)
}

func readInbox(dir string) []Message {
	entries, _ := os.ReadDir(dir)
	var msgs []Message
	for _, e := range entries {
		if !isDataFile(e.Name()) {
			continue
		}
		var m Message
		path := filepath.Join(dir, e.Name())
		if readJSON(path, &m) == nil {
			m.File = path
			msgs = append(msgs, m)
		}
	}
	return msgs
}
