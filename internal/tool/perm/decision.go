package perm

import (
	"context"
	"encoding/json"
)

type Decider string

const (
	ByPolicy Decider = "policy"
	ByHook   Decider = "hook"
	ByJudge  Decider = "judge"
	ByUser   Decider = "user"
)

func (d Decider) Valid() bool {
	switch d {
	case ByPolicy, ByHook, ByJudge, ByUser:
		return true
	default:
		return false
	}
}

// Resolution is the final authorization verdict, independent of audit storage.
type Resolution struct {
	CallID   string
	Decision string // allow, deny, or cancelled
	By       Decider
	Scope    string
	Reason   string
	Asked    *Asked
	Err      error
	Finish   RecordDecision // commits this resolution with its judge inference
}

// Asked captures the immutable question actually shown to the user.
type Asked struct {
	Options []string
	Detail  json.RawMessage
	At      int64 // Unix milliseconds
}

// RecordDecision synchronously records a final verdict before execution.
type RecordDecision func(context.Context, Resolution) error

// Decision represents a permission decision.
type Decision int

const (
	Permit Decision = iota
	Reject
	Prompt
)

// String renders the decision for logs and audit records.
func (d Decision) String() string {
	switch d {
	case Permit:
		return "permit"
	case Reject:
		return "reject"
	case Prompt:
		return "prompt"
	default:
		return "unknown"
	}
}

// IsEditTool reports whether the tool mutates files (vs. shell exec or
// other side effects). Used to gate `acceptEdits`-mode auto-approval.
func IsEditTool(name string) bool {
	switch name {
	case "Edit", "Write", "NotebookEdit":
		return true
	}
	return false
}

// --- Tool classification ---

var readOnlyTools = map[string]bool{
	"Read":       true,
	"WebFetch":   true,
	"WebSearch":  true,
	"LSP":        true,
	"Skill":      true,
	"ToolSearch": true,
}

var safeTools = func() map[string]bool {
	m := map[string]bool{
		"AskUserQuestion": true,
		"ToolScript":      true,
	}
	for name := range readOnlyTools {
		m[name] = true
	}
	return m
}()

// IsSafeTool reports whether the tool is on the safe allowlist.
// Safe tools auto-allow under every mode (subject to deny rules and
// confirmation safety checks).
func IsSafeTool(name string) bool {
	return safeTools[name]
}

// PermissionFunc gates tool execution. Called with the tool name and
// parsed input. May block (e.g., to wait for TUI approval).
type PermissionFunc func(ctx context.Context, name string, input map[string]any) (allow bool, reason string)
