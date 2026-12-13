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
	SessionID            string
	Events               []Event
	Identity             SessionCreatePayload
	Messages             []ai.Message
	ActiveIDs            []string
	MessageSeq           map[string]uint64   // message ID -> seq of the event that appended it
	Accepted             map[string]uint64   // queued input ID -> original acceptance event
	ToolCalls            map[string]toolCall // by tool call ID
	Config               EventConfig
	State                EventState
	Instructions         map[string]InstructionSection
	Tools                map[string]ai.Schema
	Skills               map[string]string
	UnfinishedInferences map[uint64]bool // inference.start seq, until its inference.finish
}

// toolCall follows one native tool call from the message that carries it,
// through the permission gate, to its tool.finish.
type toolCall struct {
	Seq      uint64 // event whose message carries the call
	Decision string // permission.decide result; empty until decided
	Finish   uint64 // seq of tool.finish; zero until finished
}

// Projection is an immutable validated prefix. Accessors return independent
// copies; applying a batch never modifies the input, including on failure.
// Audit facts (including unfinished operations) remain in Events, not live handles.
type Projection struct {
	data         projectionData
	messageIndex map[string]int
}

// UserTurnsSinceNotice counts settled user submissions after the
// most recent matching annotation, or from the start if none was displayed.
func (p *Projection) UserTurnsSinceNotice(prefix string) int {
	if p.data.State.UserTurns == nil {
		return 0
	}
	total := *p.data.State.UserTurns
	found := false
	for i := len(p.data.Events) - 1; i >= 0; i-- {
		switch payload := p.data.Events[i].Payload.(type) {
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
func (p *Projection) Events() []Event                { return eventCopy(p.data.Events) }
func (p *Projection) HasMessages() bool              { return len(p.data.Messages) > 0 }
func (p *Projection) Messages() []ai.Message         { return eventCopy(p.data.Messages) }
func (p *Projection) Identity() SessionCreatePayload { return eventCopy(p.data.Identity) }
func (p *Projection) Config() EventConfig            { return eventCopy(p.data.Config) }
func (p *Projection) State() EventState              { return eventCopy(p.data.State) }
func (p *Projection) Skills() map[string]string      { return maps.Clone(p.data.Skills) }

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

// ActiveMessages is the context sent to the model.
func (p *Projection) ActiveMessages() []ai.Message {
	out := make([]ai.Message, 0, len(p.data.ActiveIDs))
	for _, id := range p.data.ActiveIDs {
		out = append(out, p.message(id))
	}
	return eventCopy(out)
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
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return eventCopy(out)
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

// eventCopy is only used on data already accepted through the native JSON codec.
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
func (p *Projection) message(id string) ai.Message {
	if i, ok := p.messageIndex[id]; ok {
		return p.data.Messages[i]
	}
	return ai.Message{}
}

// ReplayEventBatches replays committed batches of one session. No IO or runtime
// callbacks occur.
func ReplayEventBatches(sessionID string, batches [][]Event, validation EventValidationContext) (*Projection, error) {
	var p *Projection
	var err error
	for _, batch := range batches {
		p, err = applyReplayEventBatch(p, sessionID, batch, validation)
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
func ApplyEventBatch(base *Projection, sessionID string, events []Event, validation EventValidationContext) (*Projection, error) {
	var p *Projection
	if base != nil {
		// Accepted payloads and their nested native values are immutable. Only
		// containers modified by apply need copying; patches replace pointers,
		// never mutate their targets. Index maps belong to each branch too.
		copy := *base
		p = &copy
		p.data.Events = slices.Clone(base.data.Events)
		p.data.Messages = slices.Clone(base.data.Messages)
		p.data.ActiveIDs = slices.Clone(base.data.ActiveIDs)
		p.data.MessageSeq = maps.Clone(base.data.MessageSeq)
		p.data.Accepted = maps.Clone(base.data.Accepted)
		p.data.ToolCalls = maps.Clone(base.data.ToolCalls)
		p.data.Instructions = maps.Clone(base.data.Instructions)
		p.data.Tools = maps.Clone(base.data.Tools)
		p.data.Skills = maps.Clone(base.data.Skills)
		p.data.UnfinishedInferences = maps.Clone(base.data.UnfinishedInferences)
		p.messageIndex = maps.Clone(base.messageIndex)
	}
	return applyReplayEventBatch(p, sessionID, events, validation)
}

// applyReplayEventBatch mutates an exclusively owned, unpublished builder.
// The caller must discard the whole builder on error, not publish a partial
// batch. A nil builder starts a new prefix. Never pass a published projection.
func applyReplayEventBatch(p *Projection, sessionID string, events []Event, validation EventValidationContext) (*Projection, error) {
	return applyEventBatch(p, sessionID, events, validation, false)
}

// applyDecodedEventBatch takes ownership of events freshly accepted by
// decodeEventBatchPayload. Neither the builder nor the events may be published
// or reused; discard the builder on error. JSON validation has already run.
func applyDecodedEventBatch(p *Projection, sessionID string, events []Event, validation EventValidationContext) (*Projection, error) {
	return applyEventBatch(p, sessionID, events, validation, true)
}

func applyEventBatch(p *Projection, sessionID string, events []Event, validation EventValidationContext, decoded bool) (*Projection, error) {
	if p == nil {
		p = &Projection{
			data: projectionData{
				SessionID: sessionID, MessageSeq: map[string]uint64{}, Accepted: map[string]uint64{}, ToolCalls: map[string]toolCall{},
				Instructions: map[string]InstructionSection{}, Tools: map[string]ai.Schema{}, Skills: map[string]string{},
				UnfinishedInferences: map[uint64]bool{},
			},
			messageIndex: map[string]int{},
		}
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
		if err := p.apply(e, validation); err != nil {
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
