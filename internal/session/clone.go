package session

import (
	"maps"
	"slices"

	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// Typed cloning replaces JSON round-trips on hot Projection accessors.
// Only arbitrary untyped maps (such as SamplingParams) fall back to JSON.

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneMessage(m ai.Message) ai.Message {
	m.Content = m.Content.Clone()
	return m
}

func cloneMessages(src []ai.Message) []ai.Message {
	if src == nil {
		return nil
	}
	out := make([]ai.Message, len(src))
	for i, m := range src {
		out[i] = cloneMessage(m)
	}
	return out
}

func cloneCompactDetails(d *CompactDetails) *CompactDetails {
	if d == nil {
		return nil
	}
	return &CompactDetails{
		ReadFiles:     slices.Clone(d.ReadFiles),
		ModifiedFiles: slices.Clone(d.ModifiedFiles),
		SplitTurn:     d.SplitTurn,
	}
}

func cloneSchema(s ai.Schema) ai.Schema {
	if s.Definition != nil {
		s.Definition = eventCopy(s.Definition)
	}
	return s
}

func cloneGenerationOptions(g *GenerationOptions) *GenerationOptions {
	if g == nil {
		return nil
	}
	out := *g
	out.MaxTokens = clonePtr(g.MaxTokens)
	out.Temperature = clonePtr(g.Temperature)
	out.StopSequences = slices.Clone(g.StopSequences)
	if g.Schema != nil {
		sc := cloneSchema(*g.Schema)
		out.Schema = &sc
	}
	if g.SamplingParams != nil {
		out.SamplingParams = eventCopy(g.SamplingParams)
	}
	return &out
}

func cloneEventConfig(c EventConfig) EventConfig {
	out := EventConfig{
		Provider:          clonePtr(c.Provider),
		Model:             clonePtr(c.Model),
		GenerationOptions: cloneGenerationOptions(c.GenerationOptions),
		Mode:              clonePtr(c.Mode),
	}
	if c.AutopilotPolicy != nil {
		p := eventCopy(*c.AutopilotPolicy)
		out.AutopilotPolicy = &p
	}
	return out
}

func cloneTodoItem(item todo.Item) todo.Item {
	item.Blocks = slices.Clone(item.Blocks)
	item.BlockedBy = slices.Clone(item.BlockedBy)
	if item.Metadata != nil {
		item.Metadata = eventCopy(item.Metadata)
	}
	return item
}

func cloneEventState(s EventState) EventState {
	out := EventState{
		Title:             clonePtr(s.Title),
		AutopilotProgress: clonePtr(s.AutopilotProgress),
		ExecutionCWD:      clonePtr(s.ExecutionCWD),
		GroupHint:         clonePtr(s.GroupHint),
		UserTurns:         clonePtr(s.UserTurns),
	}
	if s.Todos != nil {
		items := make([]todo.Item, len(*s.Todos))
		for i, item := range *s.Todos {
			items[i] = cloneTodoItem(item)
		}
		out.Todos = &items
	}
	return out
}

func cloneSessionCreate(c SessionCreatePayload) SessionCreatePayload {
	out := c
	if c.Config != nil {
		cfg := cloneEventConfig(*c.Config)
		out.Config = &cfg
	}
	out.Parent = clonePtr(c.Parent)
	out.Fork = clonePtr(c.Fork)
	return out
}

func cloneContent(src ai.Content) ai.Content {
	if src == nil {
		return nil
	}
	return src.Clone()
}

func cloneEvent(e Event) Event {
	out := e
	out.Source = clonePtr(e.Source)
	switch p := e.Payload.(type) {
	case *SessionCreatePayload:
		cp := cloneSessionCreate(*p)
		out.Payload = &cp
	case *SessionUpdatePayload:
		cp := eventCopy(*p)
		out.Payload = &cp
	case *BranchSwitchPayload:
		cp := *p
		out.Payload = &cp
	case *BranchSummarizePayload:
		cp := BranchSummarizePayload{From: p.From, Summary: cloneMessage(p.Summary), Details: cloneCompactDetails(p.Details)}
		out.Payload = &cp
	case *MessageAppendPayload:
		cp := MessageAppendPayload{Messages: cloneMessages(p.Messages), Accepted: p.Accepted}
		out.Payload = &cp
	case *ContextCompactPayload:
		cp := ContextCompactPayload{Summary: cloneMessage(p.Summary), Through: p.Through, TokensBefore: p.TokensBefore, Details: cloneCompactDetails(p.Details)}
		out.Payload = &cp
	case *ContextEditPayload:
		cp := *p
		if p.Content.Value != nil {
			blocks := cloneContent(*p.Content.Value)
			cp.Content.Value = &blocks
		}
		out.Payload = &cp
	case *InferenceStartPayload:
		cp := *p
		cp.Request = cloneEventConfig(p.Request)
		cp.Route = clonePtr(p.Route)
		if p.Input.Conversation != nil {
			conv := ConversationInput{Append: cloneMessages(p.Input.Conversation.Append)}
			cp.Input.Conversation = &conv
		}
		out.Payload = &cp
	case *InferenceFinishPayload:
		cp := *p
		cp.Usage = clonePtr(p.Usage)
		cp.DurationMS = clonePtr(p.DurationMS)
		cp.Error = clonePtr(p.Error)
		cp.Output = clonePtr(p.Output)
		out.Payload = &cp
	case *PermissionDecidePayload:
		cp := *p
		if p.Asked != nil {
			a := Asked{Options: slices.Clone(p.Asked.Options), Detail: slices.Clone(p.Asked.Detail), At: p.Asked.At}
			cp.Asked = &a
		}
		out.Payload = &cp
	case *ToolFinishPayload:
		cp := *p
		cp.DurationMS = clonePtr(p.DurationMS)
		cp.Error = clonePtr(p.Error)
		cp.Details = slices.Clone(p.Details)
		out.Payload = &cp
	case *InstructionsUpdatePayload:
		cp := InstructionsUpdatePayload{Set: maps.Clone(p.Set), Remove: slices.Clone(p.Remove), Cause: p.Cause}
		out.Payload = &cp
	case *ToolsetUpdatePayload:
		var set map[string]ai.Schema
		if p.Set != nil {
			set = make(map[string]ai.Schema, len(p.Set))
			for k, v := range p.Set {
				set[k] = cloneSchema(v)
			}
		}
		cp := ToolsetUpdatePayload{Set: set, Remove: slices.Clone(p.Remove), Cause: p.Cause}
		out.Payload = &cp
	case *SkillsUpdatePayload:
		cp := SkillsUpdatePayload{Set: maps.Clone(p.Set), Remove: slices.Clone(p.Remove), Cause: p.Cause}
		out.Payload = &cp
	case *HookFinishPayload:
		cp := *p
		cp.DurationMS = clonePtr(p.DurationMS)
		out.Payload = &cp
	case *AnnotationAddPayload:
		cp := *p
		out.Payload = &cp
	default:
		out = eventCopy(e)
	}
	return out
}

func cloneEvents(src []Event) []Event {
	if src == nil {
		return nil
	}
	out := make([]Event, len(src))
	for i, e := range src {
		out[i] = cloneEvent(e)
	}
	return out
}
