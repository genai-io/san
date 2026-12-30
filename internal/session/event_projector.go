package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/genai-io/sdk-go/pkg/ai"
)

type projectionData struct {
	SessionID string
	// All committed events in the session, indexed by seq-1.
	Events []Event
	// Current active branch tip (1 <= Head <= len(Events)).
	Head uint64
	// Ancestor seqs on the active branch from root (1) to Head.
	BranchSeqs []uint64
	BranchSet  map[uint64]bool
	// Session-wide accounting & inference liveness across all branches.
	LiveInferences map[uint64]bool
	TotalUsage     ai.Usage

	// Branch-scoped state projected strictly along 1 -> ... -> Head.
	Identity             SessionCreatePayload
	Messages             []ai.Message
	ActiveIDs            []string
	MessageSeq           map[string]uint64             // message ID -> seq of the event that appended it
	Accepted             map[string]uint64             // queued input ID -> original acceptance event
	ContextEdits         map[string]ContextEditPayload // message ID -> latest branch-local context.edit
	ToolCalls            map[string]toolCall           // by tool call ID
	Config               EventConfig
	State                EventState
	Instructions         map[string]InstructionSection
	Tools                map[string]ai.Schema
	Skills               map[string]string
	UnfinishedInferences map[uint64]bool // inference.start seq on active branch, until closed
}

// toolCall follows one native tool call from the message that carries it,
// through the permission gate, to its tool.finish.
type toolCall struct {
	Seq      uint64 // event whose message carries the call
	Decision string // permission.decide result; empty until decided
	Finish   uint64 // seq of tool.finish; zero until finished
}

// Projection is an immutable validated state. Accessors return independent
// copies; applying a batch never modifies the input, including on failure.
// Audit facts (including unfinished operations) remain in Events, not live handles.
type Projection struct {
	data         projectionData
	messageIndex map[string]int
}

// UserTurnsSinceAnnotation counts settled user submissions on the active branch
// after the most recent matching annotation, or from the start if none was displayed.
func (p *Projection) UserTurnsSinceAnnotation(prefix string) int {
	if p.data.State.UserTurns == nil {
		return 0
	}
	total := *p.data.State.UserTurns
	found := false
	for i := len(p.data.BranchSeqs) - 1; i >= 0; i-- {
		ev := p.event(p.data.BranchSeqs[i])
		if ev == nil {
			continue
		}
		switch payload := ev.Payload.(type) {
		case *AnnotationAddPayload:
			found = found || !payload.ByAgent && strings.HasPrefix(payload.Text, prefix)
		case *SessionUpdatePayload:
			if found && payload.State != nil && payload.State.UserTurns.Value != nil {
				return total - *payload.State.UserTurns.Value
			}
		}
	}
	return total
}

func (p *Projection) SessionID() string              { return p.data.SessionID }
func (p *Projection) Head() uint64                   { return p.data.Head }
func (p *Projection) Events() []Event                { return cloneEvents(p.data.Events) }
func (p *Projection) HasMessages() bool              { return len(p.data.Messages) > 0 }
func (p *Projection) AllMessages() []ai.Message      { return cloneMessages(p.data.Messages) }
func (p *Projection) Identity() SessionCreatePayload { return cloneSessionCreate(p.data.Identity) }
func (p *Projection) Config() EventConfig            { return cloneEventConfig(p.data.Config) }
func (p *Projection) State() EventState              { return cloneEventState(p.data.State) }
func (p *Projection) Skills() map[string]string      { return maps.Clone(p.data.Skills) }
func (p *Projection) TotalUsage() ai.Usage           { return p.data.TotalUsage }

// BranchCount returns the number of branch tips (leaf nodes) in the session
// tree without cloning events.
func (p *Projection) BranchCount() int {
	if p == nil || len(p.data.Events) == 0 {
		return 0
	}
	hasChild := make([]bool, len(p.data.Events)+1)
	for _, e := range p.data.Events {
		if e.Seq != 1 && e.Parent == 0 {
			continue
		}
		if e.Parent > 0 && int(e.Parent) < len(hasChild) {
			hasChild[e.Parent] = true
		}
	}
	leaves := 0
	for _, e := range p.data.Events {
		if e.Seq != 1 && e.Parent == 0 {
			continue
		}
		if !hasChild[e.Seq] {
			leaves++
		}
	}
	return leaves
}

// BranchEvents returns events strictly along the active branch (root -> Head).
func (p *Projection) BranchEvents() []Event {
	out := make([]Event, 0, len(p.data.BranchSeqs))
	for _, seq := range p.data.BranchSeqs {
		if e := p.event(seq); e != nil {
			out = append(out, cloneEvent(*e))
		}
	}
	return out
}

// IsOmitted reports whether messageID is omitted from model context on
// the active branch by a context.edit event.
func (p *Projection) IsOmitted(messageID string) bool {
	upd, ok := p.data.ContextEdits[messageID]
	return ok && upd.Content.Value == nil
}

// MessageSeq returns the event seq that appended messageID on the active
// branch, or 0 if messageID is not on the active branch.
func (p *Projection) MessageSeq(messageID string) uint64 {
	return p.data.MessageSeq[messageID]
}

// ExecutionCWD returns the last saved execution directory, or the initial one
// when no directory change was recorded.
func (p *Projection) ExecutionCWD() string {
	if saved := p.data.State.ExecutionCWD; saved != nil {
		return *saved
	}
	return p.data.Identity.InitialCWD
}

// ToolCallSource identifies the committed native message carrying a tool call.
// Session is explicit so the reference stays foreign when delivered elsewhere.
func (p *Projection) ToolCallSource(callID string) (EventRef, bool) {
	call, ok := p.data.ToolCalls[callID]
	if !ok || call.Seq == 0 || p.data.SessionID == "" {
		return EventRef{}, false
	}
	return EventRef{Session: p.data.SessionID, Seq: call.Seq}, true
}

// effectiveContent returns the model-visible content of message id on the
// active branch, or (nil, false) when omitted by a context.edit event.
func (p *Projection) effectiveContent(id string) (ai.Content, bool) {
	if upd, ok := p.data.ContextEdits[id]; ok {
		if upd.Content.Value == nil {
			return nil, false
		}
		return *upd.Content.Value, true
	}
	return p.message(id).Content, true
}

// Messages is the context sent to the model on the active branch,
// with branch-local context.edit patches applied.
func (p *Projection) Messages() []ai.Message {
	out := make([]ai.Message, 0, len(p.data.ActiveIDs))
	for _, id := range p.data.ActiveIDs {
		content, visible := p.effectiveContent(id)
		if !visible {
			continue
		}
		msg := p.message(id)
		msg.Content = cloneContent(content)
		out = append(out, msg)
	}
	return out
}

type NamedInstruction struct {
	Name string `json:"name"`
	InstructionSection
}

func (p *Projection) Instructions() []NamedInstruction {
	out := make([]NamedInstruction, 0, len(p.data.Instructions))
	for k, v := range p.data.Instructions {
		out = append(out, NamedInstruction{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
func (p *Projection) Tools() []ai.Schema {
	out := make([]ai.Schema, 0, len(p.data.Tools))
	for _, v := range p.data.Tools {
		out = append(out, cloneSchema(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LastCompactionDetails returns a copy of the most recent compaction's
// structured details on the active branch, or nil when none exist.
func (p *Projection) LastCompactionDetails() *CompactDetails {
	for i := len(p.data.BranchSeqs) - 1; i >= 0; i-- {
		ev := p.event(p.data.BranchSeqs[i])
		if ev == nil || ev.Type != EventContextCompact {
			continue
		}
		switch payload := ev.Payload.(type) {
		case *ContextCompactPayload:
			return cloneCompactDetails(payload.Details)
		case ContextCompactPayload:
			return cloneCompactDetails(payload.Details)
		}
	}
	return nil
}

// CompactionThrough returns the event seq cut that drops summarized and keeps
// kept when committed via ContextCompactPayload. Prior compaction summaries in
// summarized are superseded regardless of seq. Returns (0, false) when no
// single seq boundary cleanly separates the two slices.
func (p *Projection) CompactionThrough(summarized, kept []ai.Message) (uint64, bool) {
	if len(summarized) == 0 || len(kept) == 0 {
		return 0, false
	}
	var maxSummarized uint64
	for _, m := range summarized {
		seq := p.data.MessageSeq[m.ID]
		if seq == 0 {
			return 0, false
		}
		if ev := p.event(seq); ev != nil && ev.Type == EventContextCompact {
			continue
		}
		maxSummarized = max(maxSummarized, seq)
	}
	if maxSummarized == 0 {
		return 0, false
	}
	for _, m := range kept {
		seq := p.data.MessageSeq[m.ID]
		if seq == 0 || seq <= maxSummarized {
			return 0, false
		}
		if ev := p.event(seq); ev != nil && ev.Type == EventContextCompact {
			return 0, false
		}
	}
	return maxSummarized, true
}

// CatalogueDigests includes known empty catalogues. Digests are SHA-256 of the
// deterministic, name-sorted native JSON definitions, not runtime installation.
func (p *Projection) CatalogueDigests() (instructions, tools string) {
	return eventDigest(p.Instructions()), eventDigest(p.Tools())
}
func eventDigest(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Unfinished lists what a resume must report and never retry or complete:
// inference.start seqs without a finish, tool calls that never passed the gate
// (never ran), and allowed calls without tool.finish (unknown outcome).
type Unfinished struct {
	Inferences []uint64
	NeverRan   []string
	Unknown    []string
}

func (p *Projection) Unfinished() Unfinished {
	var u Unfinished
	for seq := range p.data.UnfinishedInferences {
		u.Inferences = append(u.Inferences, seq)
	}
	for id, c := range p.data.ToolCalls {
		switch {
		case c.Decision == "":
			u.NeverRan = append(u.NeverRan, id)
		case c.Decision == "allow" && c.Finish == 0:
			u.Unknown = append(u.Unknown, id)
		}
	}
	slices.Sort(u.Inferences)
	sort.Strings(u.NeverRan)
	sort.Strings(u.Unknown)
	return u
}

func isBackgroundUtilityPurpose(purpose string) bool {
	switch purpose {
	case PurposeBtw, PurposeSuggest, PurposeRecap, PurposeRecall, PurposeMemoryUpdate, PurposeAutoSkill, PurposeBlink:
		return true
	default:
		return false
	}
}

// UnfinishedOnResume filters Unfinished to interrupted work at the active
// branch tail worth surfacing on resume, omitting silent background helpers
// and historical interruptions superseded by later committed turns.
func (p *Projection) UnfinishedOnResume() Unfinished {
	raw := p.Unfinished()
	if len(raw.Inferences)+len(raw.NeverRan)+len(raw.Unknown) == 0 {
		return raw
	}
	var tailSeq, tailSourceSeq uint64
	for i := len(p.data.BranchSeqs) - 1; i >= 0; i-- {
		ev := p.event(p.data.BranchSeqs[i])
		if ev == nil {
			continue
		}
		switch payload := ev.Payload.(type) {
		case *MessageAppendPayload:
			if payload.Accepted {
				continue
			}
		case *ContextCompactPayload, *BranchSummarizePayload:
		default:
			continue
		}
		tailSeq = ev.Seq
		if ev.Source != nil && ev.Source.Session == "" {
			tailSourceSeq = ev.Source.Seq
		}
		break
	}

	var out Unfinished
	for _, seq := range raw.Inferences {
		if seq <= tailSeq && seq != tailSourceSeq {
			continue
		}
		if ev := p.event(seq); ev != nil {
			if start, ok := ev.Payload.(*InferenceStartPayload); ok && isBackgroundUtilityPurpose(start.Purpose) {
				continue
			}
		}
		out.Inferences = append(out.Inferences, seq)
	}
	for _, id := range raw.NeverRan {
		if c, ok := p.data.ToolCalls[id]; ok && c.Seq >= tailSeq {
			out.NeverRan = append(out.NeverRan, id)
		}
	}
	for _, id := range raw.Unknown {
		if c, ok := p.data.ToolCalls[id]; ok && c.Seq >= tailSeq {
			out.Unknown = append(out.Unknown, id)
		}
	}
	return out
}

// eventCopy is used for strict JSON detachment on arbitrary untyped maps.
func eventCopy[T any](v T) T {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out T
	if err = strictEventJSON(b, &out); err != nil {
		panic(err)
	}
	return out
}
func (p *Projection) event(seq uint64) *Event {
	if seq >= 1 && seq <= uint64(len(p.data.Events)) {
		return &p.data.Events[seq-1]
	}
	return nil
}
func (p *Projection) onBranch(seq uint64) bool {
	return p.data.BranchSet[seq]
}
func (p *Projection) isTreeNode(seq uint64) bool {
	e := p.event(seq)
	if e == nil {
		return false
	}
	if e.Seq == 1 {
		return true
	}
	return e.Parent != 0
}
func (p *Projection) message(id string) ai.Message {
	if i, ok := p.messageIndex[id]; ok {
		return p.data.Messages[i]
	}
	return ai.Message{}
}

// ReplayEventBatches replays committed batches of one session. No IO or runtime
// callbacks occur.
func ReplayEventBatches(sessionID string, batches [][]Event) (*Projection, error) {
	var p *Projection
	var err error
	for _, batch := range batches {
		p, err = applyReplayEventBatch(p, sessionID, batch)
		if err != nil {
			return nil, err
		}
	}
	if p == nil {
		return nil, fmt.Errorf("missing session.create")
	}
	return p, nil
}

// ApplyEventBatch validates all events before returning a replacement projection.
// It does not commit to storage. The durable owner must publish the replacement
// only after its atomic persistence boundary.
func ApplyEventBatch(base *Projection, sessionID string, events []Event) (*Projection, error) {
	var p *Projection
	if base != nil {
		// Accepted payloads and their nested native values are immutable. Only
		// containers modified by apply need copying; patches replace pointers,
		// never mutate their targets. Index maps belong to each branch too.
		copy := *base
		p = &copy
		p.data.Events = slices.Clone(base.data.Events)
		p.data.BranchSeqs = slices.Clone(base.data.BranchSeqs)
		p.data.BranchSet = maps.Clone(base.data.BranchSet)
		p.data.LiveInferences = maps.Clone(base.data.LiveInferences)
		p.data.Messages = slices.Clone(base.data.Messages)
		p.data.ActiveIDs = slices.Clone(base.data.ActiveIDs)
		p.data.MessageSeq = maps.Clone(base.data.MessageSeq)
		p.data.Accepted = maps.Clone(base.data.Accepted)
		p.data.ContextEdits = maps.Clone(base.data.ContextEdits)
		p.data.ToolCalls = maps.Clone(base.data.ToolCalls)
		p.data.Instructions = maps.Clone(base.data.Instructions)
		p.data.Tools = maps.Clone(base.data.Tools)
		p.data.Skills = maps.Clone(base.data.Skills)
		p.data.UnfinishedInferences = maps.Clone(base.data.UnfinishedInferences)
		p.messageIndex = maps.Clone(base.messageIndex)
	}
	return applyReplayEventBatch(p, sessionID, events)
}

// applyReplayEventBatch mutates an exclusively owned, unpublished builder.
// The caller must discard the whole builder on error, not publish a partial
// batch. A nil builder starts a new prefix. Never pass a published projection.
func applyReplayEventBatch(p *Projection, sessionID string, events []Event) (*Projection, error) {
	return applyEventBatch(p, sessionID, events, false)
}

// applyDecodedEventBatch takes ownership of events freshly accepted by
// decodeEventBatchPayload. Neither the builder nor the events may be published
// or reused; discard the builder on error. JSON validation has already run.
func applyDecodedEventBatch(p *Projection, sessionID string, events []Event) (*Projection, error) {
	return applyEventBatch(p, sessionID, events, true)
}

func newProjection(sessionID string) *Projection {
	return &Projection{
		data: projectionData{
			SessionID:            sessionID,
			BranchSet:            map[uint64]bool{},
			LiveInferences:       map[uint64]bool{},
			MessageSeq:           map[string]uint64{},
			Accepted:             map[string]uint64{},
			ContextEdits:         map[string]ContextEditPayload{},
			ToolCalls:            map[string]toolCall{},
			Instructions:         map[string]InstructionSection{},
			Tools:                map[string]ai.Schema{},
			Skills:               map[string]string{},
			UnfinishedInferences: map[uint64]bool{},
		},
		messageIndex: map[string]int{},
	}
}

func (p *Projection) resetBranchState() {
	p.data.Head = 0
	p.data.BranchSeqs = nil
	p.data.BranchSet = map[uint64]bool{}
	p.data.Identity = SessionCreatePayload{}
	p.data.Messages = nil
	p.data.ActiveIDs = nil
	p.data.MessageSeq = map[string]uint64{}
	p.data.Accepted = map[string]uint64{}
	p.data.ContextEdits = map[string]ContextEditPayload{}
	p.data.ToolCalls = map[string]toolCall{}
	p.data.Config = EventConfig{}
	p.data.State = EventState{}
	p.data.Instructions = map[string]InstructionSection{}
	p.data.Tools = map[string]ai.Schema{}
	p.data.Skills = map[string]string{}
	p.data.UnfinishedInferences = map[uint64]bool{}
	p.messageIndex = map[string]int{}
}

// rebuildBranch re-projects strictly the ancestor chain 1 -> ... -> head.
// Only called on branch switches or SnapshotAt; sequential appends stay O(batch).
func (p *Projection) rebuildBranch(head uint64) error {
	if !p.isTreeNode(head) {
		return invalidEvent("branch target %d is not a tree node", head)
	}
	var chain []uint64
	for cur := head; cur != 0; {
		e := p.event(cur)
		if e == nil {
			return invalidEvent("broken parent chain at %d", cur)
		}
		chain = append(chain, cur)
		if cur == 1 {
			break
		}
		cur = e.Parent
	}
	slices.Reverse(chain)
	if len(chain) == 0 || chain[0] != 1 {
		return invalidEvent("branch target %d does not reach root", head)
	}
	p.resetBranchState()
	for _, seq := range chain {
		e := p.data.Events[seq-1]
		if err := p.applyPayload(e, true); err != nil {
			return err
		}
		p.data.Head = e.Seq
		p.data.BranchSeqs = append(p.data.BranchSeqs, e.Seq)
		p.data.BranchSet[e.Seq] = true
	}
	// Intersect branch unfinished inferences with session-wide liveness so
	// detached finishes written while on another branch remain reflected.
	for seq := range p.data.UnfinishedInferences {
		if !p.data.LiveInferences[seq] {
			delete(p.data.UnfinishedInferences, seq)
		}
	}
	return nil
}

// SnapshotAt returns the branch projection at any committed tree node seq
// without modifying the receiver or re-replaying unrelated sibling branches.
func (p *Projection) SnapshotAt(seq uint64) (Projection, error) {
	if p == nil || len(p.data.Events) == 0 {
		return Projection{}, fmt.Errorf("empty projection")
	}
	if seq == 0 {
		seq = p.data.Head
	}
	if !p.isTreeNode(seq) {
		return Projection{}, fmt.Errorf("event %d is not a tree node", seq)
	}
	// Only events committed up through seq existed at time seq.
	sub := newProjection(p.data.SessionID)
	sub.data.Events = p.data.Events[:seq]
	// Compute inference liveness & usage up to seq.
	for _, e := range sub.data.Events {
		switch v := e.Payload.(type) {
		case *InferenceStartPayload:
			sub.data.LiveInferences[e.Seq] = true
		case *InferenceFinishPayload:
			if e.Source != nil && e.Source.Session == "" {
				delete(sub.data.LiveInferences, e.Source.Seq)
			}
			if v.Usage != nil {
				sub.data.TotalUsage.Add(*v.Usage)
			}
		}
	}
	if err := sub.rebuildBranch(seq); err != nil {
		return Projection{}, err
	}
	return *sub, nil
}

func applyEventBatch(p *Projection, sessionID string, events []Event, decoded bool) (*Projection, error) {
	if p == nil {
		p = newProjection(sessionID)
	}
	if p.data.SessionID != sessionID {
		return nil, fmt.Errorf("session mismatch")
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("empty event batch")
	}
	for _, incoming := range events {
		if incoming.Payload == nil || (reflect.ValueOf(incoming.Payload).Kind() == reflect.Pointer && reflect.ValueOf(incoming.Payload).IsNil()) {
			return nil, fmt.Errorf("nil payload")
		}
		if incoming.Type != incoming.Payload.eventType() {
			return nil, fmt.Errorf("payload/type mismatch")
		}
		var e Event
		if decoded {
			e = incoming
		} else {
			b, err := json.Marshal(incoming)
			if err != nil {
				return nil, err
			}
			if err = json.Unmarshal(b, &e); err != nil {
				return nil, err
			}
		}
		if err := p.apply(&e); err != nil {
			return nil, fmt.Errorf("event %d (%s): %w", e.Seq, e.Type, err)
		}
		p.data.Events = append(p.data.Events, e)
	}
	return p, nil
}
func patchValue[T any](dst **T, field PatchField[T]) {
	if field.Present {
		*dst = field.Value
	}
}
func applyConfigPatch(c *EventConfig, p ConfigPatch) {
	patchValue(&c.Provider, p.Provider)
	patchValue(&c.Model, p.Model)
	patchValue(&c.GenerationOptions, p.GenerationOptions)
	patchValue(&c.Mode, p.Mode)
	patchValue(&c.AutopilotPolicy, p.AutopilotPolicy)
}
func applyStatePatch(s *EventState, p StatePatch) {
	patchValue(&s.Title, p.Title)
	patchValue(&s.Todos, p.Todos)
	patchValue(&s.AutopilotProgress, p.AutopilotProgress)
	patchValue(&s.ExecutionCWD, p.ExecutionCWD)
	patchValue(&s.GroupHint, p.GroupHint)
	patchValue(&s.UserTurns, p.UserTurns)
}
