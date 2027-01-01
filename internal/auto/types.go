package auto

import (
	"context"
	"time"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
)

type Action string

const (
	ActionReply     Action = "reply"
	ActionClarify   Action = "clarify"
	ActionSteer     Action = "steer"
	ActionInterrupt Action = "interrupt"
	ActionDelegate  Action = "delegate"
)

type PeerSummary struct {
	Name   string
	Status string
	Branch string
	Detail string
}

type DeskAttentionSummary struct {
	Kind   string
	Member string
	Title  string
	Detail string
}

type DeskReportSummary struct {
	From    string
	Subject string
	Body    string
}

type TaskSummary struct {
	ID          string
	Kind        string
	Description string
	Status      string
	Progress    string
}

type TodoSummary struct {
	Subject string
	Status  string
}

type TurnDigest struct {
	User      string
	Assistant string
}

type Snapshot struct {
	Busy              bool
	ActivePhase       string
	ActiveTool        string
	ActiveToolDetail  string
	ActiveToolOutput  string
	BlockedPrompt     string
	LastError         string
	GitBranch         string
	GitSummary        string
	ContextTokens     int
	ContextWindow     int
	SessionCost       string
	ActiveTasks       []TaskSummary
	Peers             []PeerSummary
	DeskActive        bool
	DeskPage          string
	DeskAttention     []DeskAttentionSummary
	DeskReports       []DeskReportSummary
	RecentFiles       []string
	Todos             []TodoSummary
	RecentTurns       []TurnDigest
	WarmCache         bool
	WarmPrefixTokens  int
	FastModel         string
	ActiveModel       string
	RecentError       bool
	ConsecutiveErrors int
	RecentSteer       bool
}

type IdleRequest struct {
	Input             string
	HasImages         bool
	Snapshot          Snapshot
	AutoPlan          *llm.AutoPoolPlan
	SwitchInstruction string
}

type BusyRequest struct {
	Input    string
	Snapshot Snapshot
}

type Decision struct {
	Action    Action
	Text      string
	Choice    int // 1-based Auto pool choice when Action == ActionDelegate and AutoPlan != nil
	Reason    string
	Elapsed   time.Duration
	ModelID   string
	Fallback  bool
	Recording *session.Completion
}

// Exchange records one completed fast reply/clarify interaction so the next
// System 2 turn can receive a compact reminder without polluting its prefix.
type Exchange struct {
	Question string
	Answer   string
	Action   Action
}

// StreamCallbacks lets hosts react as soon as line 1 resolves (~200ms) and
// stream text deltas for REPLY/CLARIFY without flashing empty cards on DELEGATE.
type StreamCallbacks struct {
	OnDirective func(action Action, choice int, reason string)
	OnDelta     func(delta string)
}

// Backend abstracts the System 1 fast-brain transport (Phase 1 text model,
// Phase 2 voice pipeline, Phase 3 full-duplex realtime voice).
type Backend interface {
	DecideIdle(ctx context.Context, req IdleRequest, cb StreamCallbacks) (Decision, error)
	DecideBusy(ctx context.Context, req BusyRequest, cb StreamCallbacks) (Decision, error)
}
