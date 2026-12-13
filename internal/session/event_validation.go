package session

import (
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	maxReason  = 4096
	maxDetails = 1 << 20
)

// ForeignEventEvidence is acceptance-time provenance supplied by a trusted
// adapter, not permission to execute anything. Keep this evidence alongside the
// committed prefix for replay: replay must not consult a surviving foreign session.
type ForeignEventEvidence struct {
	Type       EventType
	MessageIDs []string
}

// foreignKey addresses an event of another session in EventValidationContext.
func foreignKey(session string, seq uint64) string {
	return session + "#" + strconv.FormatUint(seq, 10)
}
func parseForeignKey(key string) (string, uint64, bool) {
	i := strings.LastIndexByte(key, '#')
	if i < 1 {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(key[i+1:], 10, 64)
	return key[:i], seq, err == nil && seq > 0
}

// EventValidationContext contains only caller-validated facts. The caller owns
// project/trust/asset validation and persistence of this acceptance evidence.
// ForeignEvents is keyed by foreignKey. ParentAncestors must include the parent
// itself; ForkPrefixes binds source session IDs to verified prefix lengths.
// This projector neither obtains evidence nor manufactures missing events.
type EventValidationContext struct {
	ForeignEvents   map[string]ForeignEventEvidence
	ParentAncestors map[string][]string
	ForkPrefixes    map[string]uint64
}

// mergeValidation retains acceptance data, never permission or live foreign IO.
// Each merge sees only the committed prefix and the current batch, without
// modifying either input.
func mergeValidation(prior, current EventValidationContext) (EventValidationContext, error) {
	out := EventValidationContext{ForeignEvents: maps.Clone(prior.ForeignEvents), ParentAncestors: maps.Clone(prior.ParentAncestors), ForkPrefixes: maps.Clone(prior.ForkPrefixes)}
	return mergeReplayValidation(out, current)
}

// mergeReplayValidation requires exclusively owned output, discarded on any error.
func mergeReplayValidation(out, current EventValidationContext) (EventValidationContext, error) {
	if out.ForeignEvents == nil {
		out.ForeignEvents = map[string]ForeignEventEvidence{}
	}
	if out.ParentAncestors == nil {
		out.ParentAncestors = map[string][]string{}
	}
	if out.ForkPrefixes == nil {
		out.ForkPrefixes = map[string]uint64{}
	}
	validID := func(id string) bool { return ValidateStorageID(id) == nil }
	uniqueIDs := func(ids []string) bool {
		seen := map[string]bool{}
		for _, id := range ids {
			if !validID(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
		return true
	}
	for key, fact := range current.ForeignEvents {
		session, _, ok := parseForeignKey(key)
		if !ok || !validID(session) || !knownEventType(fact.Type) || !uniqueIDs(fact.MessageIDs) {
			return out, fmt.Errorf("malformed foreign evidence %q", key)
		}
		if len(fact.MessageIDs) > 0 && fact.Type != EventMessageAppend {
			return out, fmt.Errorf("non-message evidence has messages")
		}
		if old, ok := out.ForeignEvents[key]; ok && !reflect.DeepEqual(old, fact) {
			return out, fmt.Errorf("contradictory foreign evidence %q", key)
		}
		fact.MessageIDs = slices.Clone(fact.MessageIDs)
		out.ForeignEvents[key] = fact
	}
	for id, ancestors := range current.ParentAncestors {
		if !validID(id) || len(ancestors) == 0 || !uniqueIDs(ancestors) || !slices.Contains(ancestors, id) {
			return out, fmt.Errorf("malformed ancestor evidence %q", id)
		}
		if old, ok := out.ParentAncestors[id]; ok && !reflect.DeepEqual(old, ancestors) {
			return out, fmt.Errorf("contradictory ancestor evidence %q", id)
		}
		out.ParentAncestors[id] = slices.Clone(ancestors)
	}
	for id, seq := range current.ForkPrefixes {
		if !validID(id) || seq == 0 {
			return out, fmt.Errorf("malformed fork evidence %q", id)
		}
		if old, ok := out.ForkPrefixes[id]; ok && old != seq {
			return out, fmt.Errorf("contradictory fork evidence %q", id)
		}
		out.ForkPrefixes[id] = seq
	}
	return out, nil
}

func invalidEvent(format string, args ...any) error { return fmt.Errorf(format, args...) }

// source resolves an event's provenance link to the type and message IDs it names.
func (p *Projection) source(e Event, validation EventValidationContext) (EventType, []string, bool, error) {
	if e.Source == nil {
		return "", nil, false, nil
	}
	if e.Source.Seq == 0 {
		return "", nil, false, invalidEvent("source needs a seq")
	}
	if e.Source.Session == "" {
		src := p.event(e.Source.Seq)
		if src == nil {
			return "", nil, false, invalidEvent("unresolved source")
		}
		return src.Type, p.messageIDsOf(src), true, nil
	}
	if e.Source.Session == p.data.SessionID {
		return "", nil, false, invalidEvent("source names its own session explicitly")
	}
	f, ok := validation.ForeignEvents[foreignKey(e.Source.Session, e.Source.Seq)]
	if !ok {
		return "", nil, false, invalidEvent("unresolved foreign source")
	}
	return f.Type, f.MessageIDs, true, nil
}
func (p *Projection) messageIDsOf(e *Event) []string {
	switch v := e.Payload.(type) {
	case *MessageAppendPayload:
		ids := make([]string, len(v.Messages))
		for i, m := range v.Messages {
			ids[i] = m.ID
		}
		return ids
	case *ContextCompactPayload:
		return []string{v.Summary.ID}
	case *BranchCompactPayload:
		return []string{v.Summary.ID}
	}
	return nil
}

// closeInference ties an inference.finish to its unfinished local start.
func (p *Projection) closeInference(e Event, replaying bool) (*InferenceStartPayload, error) {
	if e.Source == nil || e.Source.Session != "" {
		return nil, invalidEvent("finish needs a local source")
	}
	start := p.event(e.Source.Seq)
	if start == nil || start.Type != EventInferenceStart {
		return nil, invalidEvent("finish source must be inference.start")
	}
	if replaying {
		delete(p.data.UnfinishedInferences, start.Seq)
		return start.Payload.(*InferenceStartPayload), nil
	}
	if !p.data.SessionUnfinished[start.Seq] {
		return nil, invalidEvent("duplicate terminal result")
	}
	delete(p.data.SessionUnfinished, start.Seq)
	delete(p.data.UnfinishedInferences, start.Seq)
	return start.Payload.(*InferenceStartPayload), nil
}

func (p *Projection) apply(e *Event, validation EventValidationContext) error {
	if e.Seq != uint64(len(p.data.Events))+1 {
		return invalidEvent("noncontiguous sequence")
	}
	if e.SchemaVersion != 1 {
		return invalidEvent("unsupported schema version %d", e.SchemaVersion)
	}
	if e.Time < 0 {
		return invalidEvent("negative time")
	}
	if (e.Seq == 1) != (e.Type == EventSessionCreate) {
		return invalidEvent("session.create must be exactly the first event")
	}
	if e.Seq == 1 {
		if e.Parent != 0 {
			return invalidEvent("session.create cannot have a parent")
		}
		if err := p.applyBranchPayload(*e, validation, false); err != nil {
			return err
		}
		p.data.Head = 1
		p.data.BranchSeqs = []uint64{1}
		p.data.BranchSet[1] = true
		return nil
	}

	// Session-wide meta event: branch.update moves active head without adding a tree node.
	if e.Type == EventBranchUpdate {
		if e.Parent != 0 {
			return invalidEvent("branch.update must have parent 0")
		}
		if e.Source != nil {
			return invalidEvent("branch.update cannot carry a source")
		}
		v := e.Payload.(*BranchUpdatePayload)
		if v.Head == 0 || v.Head >= e.Seq || !p.isTreeEvent(v.Head) {
			return invalidEvent("branch.update head %d must name an earlier tree node", v.Head)
		}
		return p.rebuildBranch(v.Head, validation)
	}

	// Detached inference.finish: closes an inference started on another branch
	// without disturbing the active branch's head or messages.
	if e.Type == EventInferenceFinish && e.Parent == 0 && e.Source != nil && e.Source.Session == "" && p.data.SessionUnfinished[e.Source.Seq] && !p.data.UnfinishedInferences[e.Source.Seq] {
		return p.applyInferenceFinish(*e, e.Payload.(*InferenceFinishPayload), false)
	}

	// Tree node event: assign active head when omitted by direct callers, then
	// validate parent and switch branch if parent differs from current head.
	if e.Parent == 0 {
		e.Parent = p.data.Head
	}
	if e.Parent == 0 || e.Parent >= e.Seq || !p.isTreeEvent(e.Parent) {
		return invalidEvent("parent %d must name an earlier tree node", e.Parent)
	}
	if e.Parent != p.data.Head {
		if err := p.rebuildBranch(e.Parent, validation); err != nil {
			return err
		}
	}
	if err := p.applyBranchPayload(*e, validation, false); err != nil {
		return err
	}
	p.data.Head = e.Seq
	p.data.BranchSeqs = append(p.data.BranchSeqs, e.Seq)
	p.data.BranchSet[e.Seq] = true
	return nil
}

func (p *Projection) applyInferenceFinish(e Event, v *InferenceFinishPayload, replaying bool) error {
	start, err := p.closeInference(e, replaying)
	if err != nil {
		return err
	}
	if v.Output != nil && (start.Purpose == PurposeTurn || v.Outcome != OutcomeSuccess || len(v.Output.Text) > maxInferenceOutput) {
		return invalidEvent("invalid model output")
	}
	if err := validateTerminal(v.Outcome, v.Error, v.Reason, v.DurationMS); err != nil {
		return err
	}
	if !replaying && v.Usage != nil {
		p.data.TotalUsage.Add(*v.Usage)
	}
	return nil
}

func (p *Projection) applyBranchPayload(e Event, validation EventValidationContext, replaying bool) error {
	var srcType EventType
	var srcLocal bool
	if !replaying {
		var err error
		srcType, _, srcLocal, err = p.source(e, validation)
		if err != nil {
			return err
		}
	}
	switch v := e.Payload.(type) {
	case *SessionCreatePayload:
		if v.ProjectID == "" || v.AgentID == "" || !filepath.IsAbs(v.Workspace) || !filepath.IsAbs(v.InitialCWD) {
			return invalidEvent("invalid creation identity")
		}
		if !replaying {
			if v.Parent != nil {
				ancestors, ok := validation.ParentAncestors[v.Parent.Session]
				if !ok || !slices.Contains(ancestors, v.Parent.Session) || slices.Contains(ancestors, p.data.SessionID) {
					return invalidEvent("unvalidated or cyclic parent")
				}
			}
			if f := v.Fork; f != nil && (f.Session == p.data.SessionID || f.Seq == 0 || validation.ForkPrefixes[f.Session] < f.Seq) {
				return invalidEvent("unvalidated fork prefix")
			}
		}
		if v.Config != nil {
			if err := validateEventConfig(*v.Config); err != nil {
				return err
			}
			p.data.Config = cloneEventConfig(*v.Config)
		}
		p.data.Identity = cloneSessionCreate(*v)
		cwd := v.InitialCWD
		p.data.State.ExecutionCWD = &cwd
	case *SessionUpdatePayload:
		if v.Config == nil && v.State == nil {
			return invalidEvent("empty session update")
		}
		beforeConfig, beforeState := cloneEventConfig(p.data.Config), cloneEventState(p.data.State)
		if v.Config != nil {
			applyConfigPatch(&p.data.Config, *v.Config)
		}
		if v.State != nil {
			applyStatePatch(&p.data.State, *v.State)
		}
		if !replaying && reflect.DeepEqual(beforeConfig, p.data.Config) && reflect.DeepEqual(beforeState, p.data.State) {
			return invalidEvent("unchanged session update")
		}
		if err := validateEventConfig(p.data.Config); err != nil {
			return err
		}
		return validateEventState(p.data.State)
	case *BranchCompactPayload:
		if !replaying {
			if v.From == 0 || v.From >= e.Seq || !p.isTreeEvent(v.From) {
				return invalidEvent("branch.compact from %d must name an earlier tree node", v.From)
			}
			if e.Source != nil {
				if !srcLocal || e.Source.Session != "" {
					return invalidEvent("branch summary source must be a local compaction inference.start")
				}
				source := p.event(e.Source.Seq)
				start, ok := source.Payload.(*InferenceStartPayload)
				if !ok || (start.Purpose != PurposeBranchCompaction && start.Purpose != PurposeCompaction) {
					return invalidEvent("branch summary source must be a local compaction inference.start")
				}
			}
		}
		if err := p.addMessage(v.Summary, e.Seq); err != nil {
			return err
		}
		at := len(p.data.ActiveIDs)
		if len(p.data.Accepted) != 0 {
			if pending := slices.IndexFunc(p.data.ActiveIDs, func(id string) bool { return p.data.Accepted[id] != 0 }); pending >= 0 {
				at = pending
			}
		}
		p.data.ActiveIDs = slices.Insert(p.data.ActiveIDs, at, v.Summary.ID)
		p.orderHistoryMessage(v.Summary.ID, false)
	case *MessageAppendPayload:
		if len(v.Messages) == 0 {
			return invalidEvent("empty message batch")
		}
		if !replaying && e.Source != nil && srcType != EventInferenceStart && srcType != EventMessageAppend && srcType != EventContextCompact && srcType != EventBranchCompact {
			return invalidEvent("invalid message source family")
		}
		for _, m := range v.Messages {
			if v.Accepted && (m.Role != ai.RoleUser || len(m.ToolResults()) != 0) {
				return invalidEvent("accepted input must be a native user message")
			}
			if accepted := p.data.Accepted[m.ID]; accepted != 0 {
				if v.Accepted || e.Source == nil || e.Source.Session != "" || e.Source.Seq != accepted || (!replaying && !sameJSON(p.message(m.ID), m)) {
					return invalidEvent("consumption must exactly match its accepted input")
				}
				delete(p.data.Accepted, m.ID)
				p.data.MessageSeq[m.ID] = e.Seq
				p.data.ActiveIDs = slices.DeleteFunc(p.data.ActiveIDs, func(id string) bool { return id == m.ID })
			} else {
				if !replaying && m.Role == ai.RoleAssistant && e.Source == nil {
					return invalidEvent("assistant message needs explicit provenance")
				}
				if err := p.addMessage(m, e.Seq); err != nil {
					return err
				}
			}
			if v.Accepted {
				p.data.Accepted[m.ID] = e.Seq
				p.data.ActiveIDs = append(p.data.ActiveIDs, m.ID)
			} else {
				at := len(p.data.ActiveIDs)
				if len(p.data.Accepted) != 0 {
					if pending := slices.IndexFunc(p.data.ActiveIDs, func(id string) bool { return p.data.Accepted[id] != 0 }); pending >= 0 {
						at = pending
					}
				}
				p.data.ActiveIDs = slices.Insert(p.data.ActiveIDs, at, m.ID)
			}
			p.orderHistoryMessage(m.ID, v.Accepted)
		}
	case *ContextCompactPayload:
		if v.Through == 0 || v.Through >= e.Seq || !p.onBranch(v.Through) {
			return invalidEvent("compaction through must name a committed event on the active branch")
		}
		if v.TokensBefore < 0 {
			return invalidEvent("negative tokens_before")
		}
		if !replaying && e.Source != nil {
			if !srcLocal || e.Source.Session != "" {
				return invalidEvent("summary source must be a local compaction inference.start")
			}
			source := p.event(e.Source.Seq)
			start, ok := source.Payload.(*InferenceStartPayload)
			if !ok || start.Purpose != PurposeCompaction {
				return invalidEvent("summary source must be a local compaction inference.start")
			}
		}
		if err := p.addMessage(v.Summary, e.Seq); err != nil {
			return err
		}
		p.orderHistoryMessage(v.Summary.ID, false)
		active := []string{v.Summary.ID}
		for _, id := range p.data.ActiveIDs {
			seq := p.data.MessageSeq[id]
			if ev := p.event(seq); ev != nil && ev.Type == EventContextCompact {
				continue // newer compaction always supersedes prior summaries
			}
			if seq > v.Through || p.data.Accepted[id] != 0 {
				active = append(active, id)
			}
		}
		if err := p.validateToolPairs(active); err != nil {
			return err
		}
		p.data.ActiveIDs = active
	case *ContextUpdatePayload:
		if v.Target == 0 || v.Target >= e.Seq || !p.onBranch(v.Target) {
			return invalidEvent("context.update target %d must be on the active branch", v.Target)
		}
		if v.MessageID == "" || p.data.MessageSeq[v.MessageID] != v.Target {
			return invalidEvent("context.update message %q does not belong to event %d", v.MessageID, v.Target)
		}
		if !v.Content.Present {
			return invalidEvent("context.update requires content patch")
		}
		if len(v.Reason) > maxReason {
			return invalidEvent("unbounded context.update reason")
		}
		cp := *v
		if v.Content.Value != nil {
			blocks := cloneContent(*v.Content.Value)
			cp.Content.Value = &blocks
		}
		p.data.ContextUpdates[v.MessageID] = cp
	case *InferenceStartPayload:
		if !replaying {
			if err := p.validateInferenceStart(*v); err != nil {
				return err
			}
			p.data.SessionUnfinished[e.Seq] = true
		}
		p.data.UnfinishedInferences[e.Seq] = true
	case *InferenceFinishPayload:
		return p.applyInferenceFinish(e, v, replaying)
	case *PermissionDecidePayload:
		call, ok := p.data.ToolCalls[v.CallID]
		if !ok {
			return invalidEvent("decision for unknown tool call")
		}
		if call.Decision != "" {
			return invalidEvent("tool call already decided")
		}
		if v.Decision != "allow" && v.Decision != "deny" && v.Decision != "cancelled" {
			return invalidEvent("invalid permission decision")
		}
		switch v.By {
		case ByConfig, ByMode, ByGrant, ByUser, ByHook, ByJudge:
		default:
			return invalidEvent("invalid decider")
		}
		if v.Decision == "cancelled" && v.Reason == "" || len(v.Reason) > maxReason || len(v.Scope) > 1024 {
			return invalidEvent("invalid decision reason or scope")
		}
		if v.Asked != nil && (len(v.Asked.Detail) > maxDetails || v.Asked.At < 0) {
			return invalidEvent("invalid asked record")
		}
		call.Decision = v.Decision
		p.data.ToolCalls[v.CallID] = call
	case *ToolFinishPayload:
		call, ok := p.data.ToolCalls[v.CallID]
		if !ok {
			return invalidEvent("finish for unknown tool call")
		}
		if call.Decision != "allow" {
			return invalidEvent("tool.finish needs an allow decision")
		}
		if call.Finish != 0 {
			return invalidEvent("duplicate tool.finish")
		}
		if len(v.Details) > maxDetails || (v.ChildSession != "" && ValidateStorageID(v.ChildSession) != nil) || v.ChildSession == p.data.SessionID {
			return invalidEvent("invalid tool details or child session")
		}
		call.Finish = e.Seq
		p.data.ToolCalls[v.CallID] = call
		return validateTerminal(v.Outcome, v.Error, v.Reason, v.DurationMS)
	case *InstructionsUpdatePayload:
		return updateCatalogue(p.data.Instructions, v.Set, v.Remove, v.Cause, func(name string, s InstructionSection) error {
			if s.Content == "" || s.Slot < 0 {
				return invalidEvent("invalid instruction section %q", name)
			}
			return nil
		})
	case *ToolsetUpdatePayload:
		return updateCatalogue(p.data.Tools, v.Set, v.Remove, v.Cause, func(name string, s ai.Schema) error {
			if s.Name != name {
				return invalidEvent("tool schema name must equal its key %q", name)
			}
			return nil
		})
	case *SkillsUpdatePayload:
		return updateCatalogue(p.data.Skills, v.Set, v.Remove, v.Cause, func(name, state string) error {
			if state != SkillDisabled && state != SkillEnabled && state != SkillActive {
				return invalidEvent("invalid skill state %q", name)
			}
			return nil
		})
	case *HookFinishPayload:
		if v.Hook == "" || v.Trigger == "" || (v.DurationMS != nil && *v.DurationMS < 0) || len(v.Reason) > maxReason {
			return invalidEvent("invalid hook finish")
		}
		if v.Outcome != HookRan && v.Outcome != HookBlocked && v.Outcome != HookError {
			return invalidEvent("invalid hook outcome")
		}
		if v.Outcome != HookRan && v.Reason == "" {
			return invalidEvent("blocked or failed hook needs reason")
		}
	case *AnnotationAddPayload:
		if v.Text == "" {
			return invalidEvent("empty annotation")
		}
		if v.AfterMessage != "" && p.message(v.AfterMessage).ID == "" {
			return invalidEvent("unknown anchor message")
		}
	default:
		return invalidEvent("unsupported payload")
	}
	return nil
}

func (p *Projection) validateInferenceStart(v InferenceStartPayload) error {
	switch v.Purpose {
	case PurposeTurn, PurposeFlow, PurposeBtw, PurposeRecap, PurposeSuggest, PurposeCompaction, PurposeBranchCompaction, PurposeJudge, PurposeHook, PurposeAutopilot, PurposeGroup, PurposeRecall, PurposeMemoryUpdate, PurposeAutoSkill:
	default:
		return invalidEvent("unknown inference purpose %q", v.Purpose)
	}
	if v.Purpose == PurposeTurn && v.TurnID == "" {
		return invalidEvent("missing turn ID")
	}
	if err := validateEventConfig(v.Request); err != nil {
		return err
	}
	if v.Request.Provider == nil || v.Request.Model == nil {
		return invalidEvent("actual request provider/model required")
	}
	in := v.Input
	if (in.Conversation == nil) == (in.Standalone == "") {
		return invalidEvent("input must be exactly one of conversation or standalone")
	}
	if in.Conversation != nil {
		instructions, tools := p.CatalogueDigests()
		if v.InstructionsDigest != instructions || v.ToolsetDigest != tools {
			return invalidEvent("conversation call must match projected catalogues; record it as standalone")
		}
		seen := map[string]bool{}
		for _, m := range in.Conversation.Append {
			if m.ID == "" || seen[m.ID] || (m.Role != ai.RoleUser && m.Role != ai.RoleAssistant) {
				return invalidEvent("invalid appended message")
			}
			seen[m.ID] = true
		}
		return nil
	}
	if b, err := hex.DecodeString(in.Standalone); err != nil || len(b) != 32 {
		return invalidEvent("standalone input must be a SHA-256 digest")
	}
	return nil
}

// updateCatalogue applies a set/remove change to a named catalogue. Each name
// appears once across set and remove, removals must exist, and a change that
// leaves the catalogue as it was is rejected.
func updateCatalogue[T any](cat map[string]T, set map[string]T, remove []string, cause string, check func(string, T) error) error {
	if cause == "" || len(set)+len(remove) == 0 {
		return invalidEvent("empty catalogue change or missing cause")
	}
	seen := map[string]bool{}
	for name, v := range set {
		if name == "" {
			return invalidEvent("empty catalogue name")
		}
		if err := check(name, v); err != nil {
			return err
		}
		seen[name] = true
	}
	for _, name := range remove {
		if name == "" || seen[name] {
			return invalidEvent("duplicate/overlapping/empty catalogue name")
		}
		if _, ok := cat[name]; !ok {
			return invalidEvent("unknown catalogue removal %q", name)
		}
		seen[name] = true
	}
	changed := false
	for name, v := range set {
		if old, ok := cat[name]; !ok || !reflect.DeepEqual(old, v) {
			changed = true
		}
		cat[name] = v
	}
	for _, name := range remove {
		delete(cat, name)
		changed = true
	}
	if !changed {
		return invalidEvent("unchanged catalogue")
	}
	return nil
}

func validateTerminal(outcome EventOutcome, err *EventError, reason string, duration *int64) error {
	if outcome != OutcomeSuccess && outcome != OutcomeFailure && outcome != OutcomeCancelled {
		return invalidEvent("invalid outcome")
	}
	if duration != nil && *duration < 0 || len(reason) > maxReason {
		return invalidEvent("invalid duration or unbounded reason")
	}
	if err != nil && (err.Message == "" || len(err.Message) > maxReason) {
		return invalidEvent("invalid structured error")
	}
	if outcome == OutcomeFailure && err == nil {
		return invalidEvent("failure needs structured error")
	}
	if outcome == OutcomeCancelled && reason == "" {
		return invalidEvent("cancellation needs reason")
	}
	if outcome == OutcomeSuccess && err != nil {
		return invalidEvent("successful finish has error")
	}
	return nil
}
func validateEventConfig(c EventConfig) error {
	if c.GenerationOptions != nil {
		g := c.GenerationOptions
		if g.Version != 1 || (g.MaxTokens != nil && *g.MaxTokens < 0) || (g.Temperature != nil && (math.IsNaN(*g.Temperature) || math.IsInf(*g.Temperature, 0) || *g.Temperature < 0)) {
			return invalidEvent("invalid generation options")
		}
	}
	if c.AutopilotPolicy != nil && (c.AutopilotPolicy.Version != 1 || c.AutopilotPolicy.Settings.MissionState != "") {
		return invalidEvent("invalid autopilot policy")
	}
	return nil
}
func validateEventState(s EventState) error {
	if s.ExecutionCWD != nil && !filepath.IsAbs(*s.ExecutionCWD) {
		return invalidEvent("execution cwd must be absolute")
	}
	if s.GroupHint != nil && (s.GroupHint.GroupID == "" || s.GroupHint.MemberID == "") {
		return invalidEvent("incomplete group hint")
	}
	if s.AutopilotProgress != nil && s.AutopilotProgress.CompletedTurns < 0 ||
		s.UserTurns != nil && *s.UserTurns < 0 {
		return invalidEvent("negative completed turns")
	}
	if s.Todos != nil {
		seen := map[string]bool{}
		for _, todo := range *s.Todos {
			if todo.ID == "" || seen[todo.ID] || todo.Subject == "" || (todo.Status != "pending" && todo.Status != "in_progress" && todo.Status != "completed" && todo.Status != "deleted") {
				return invalidEvent("invalid todo")
			}
			seen[todo.ID] = true
		}
	}
	return nil
}

// addMessage registers a native message appended by the event at seq.
func (p *Projection) addMessage(m ai.Message, seq uint64) error {
	if m.ID == "" || p.message(m.ID).ID != "" {
		return invalidEvent("empty or duplicate native message ID")
	}
	if m.Role != ai.RoleUser && m.Role != ai.RoleAssistant {
		return invalidEvent("invalid native message role")
	}
	calls := map[string]bool{}
	results := map[string]bool{}
	for _, b := range m.Content {
		if b.Type == ai.BlockToolCall {
			if m.Role != ai.RoleAssistant || b.ToolCall == nil || b.ToolCall.ID == "" || b.ToolCall.Name == "" || calls[b.ToolCall.ID] {
				return invalidEvent("invalid or ambiguous native tool call")
			}
			if _, dup := p.data.ToolCalls[b.ToolCall.ID]; dup {
				return invalidEvent("tool call ID reused in session")
			}
			calls[b.ToolCall.ID] = true
		}
		if b.Type == ai.BlockToolResult {
			if m.Role != ai.RoleUser || b.ToolResult == nil || b.ToolResult.ToolCallID == "" || results[b.ToolResult.ToolCallID] {
				return invalidEvent("invalid or duplicate native tool result")
			}
			results[b.ToolResult.ToolCallID] = true
		}
	}
	for id := range calls {
		p.data.ToolCalls[id] = toolCall{Seq: seq}
	}
	p.messageIndex[m.ID] = len(p.data.Messages)
	p.data.Messages = append(p.data.Messages, m)
	p.data.MessageSeq[m.ID] = seq
	return nil
}
func (p *Projection) validateToolPairs(ids []string) error {
	calls := map[string]string{}
	done := map[string]bool{}
	for _, id := range ids {
		if upd, ok := p.data.ContextUpdates[id]; ok && upd.Content.Value == nil {
			continue
		}
		content := p.message(id).Content
		if upd, ok := p.data.ContextUpdates[id]; ok && upd.Content.Value != nil {
			content = *upd.Content.Value
		}
		for _, b := range content {
			if b.Type == ai.BlockToolCall {
				if b.ToolCall == nil || calls[b.ToolCall.ID] != "" {
					return invalidEvent("duplicate tool call in active context")
				}
				calls[b.ToolCall.ID] = b.ToolCall.Name
			}
			if b.Type == ai.BlockToolResult {
				if b.ToolResult == nil || calls[b.ToolResult.ToolCallID] == "" || done[b.ToolResult.ToolCallID] || (b.ToolResult.ToolName != "" && b.ToolResult.ToolName != calls[b.ToolResult.ToolCallID]) {
					return invalidEvent("unpaired tool result in active context")
				}
				done[b.ToolResult.ToolCallID] = true
			}
		}
	}
	for id := range calls {
		if !done[id] {
			return invalidEvent("unpaired tool call in compacted context")
		}
	}
	return nil
}
