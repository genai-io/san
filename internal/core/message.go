package core

import (
	"github.com/genai-io/sdk-go/pkg/ai"

	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// NewMessageID returns a fresh short hex identifier for a Message.
// 8 bytes (16 hex chars) — collision space is large enough for the
// per-session message volume we ever see; brevity matters because the
// ID appears in every transcript record's id field.
func NewMessageID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ChatRole says who put a row on the screen, which is a different question
// from who spoke in the conversation and has a different answer set.
//
// The conversation has two producers, the person and the model, and that is
// ai.Role. The interface has three: San writes rows of its own — a notice, a
// status line, the summary shown after a compaction — that the model must
// never see. Modelling that as a third ai.Role would put messages the model
// cannot be shown into the type the model is sent, and leave every consumer
// remembering that a role might not be one.
//
// A tool result is a ChatUser row carrying a non-nil ToolResult, which is the
// wire shape every provider expects. Tell it from a typed turn by
// ToolResult != nil, never by the role.
type ChatRole string

const (
	ChatUser      ChatRole = "user"
	ChatAssistant ChatRole = "assistant"
	// ChatAnnotation is San talking to the person. It never reaches a model.
	ChatAnnotation ChatRole = "annotation"
)

// AIRole is the conversation role this row maps to. An annotation has none: it is
// not a turn, which is why ToAI drops it rather than translating it.
func (r ChatRole) AIRole() (ai.Role, bool) {
	switch r {
	case ChatUser:
		return ai.RoleUser, true
	case ChatAssistant:
		return ai.RoleAssistant, true
	}
	return "", false
}

// Inbound is a control signal on an agent's inbox, acted on between turns on
// the agent's own goroutine. Messages do not ride here: Append queues them.
//
// Whole-run shutdown uses SigStop or Run's context; Cancel only cancels a turn.
type Inbound struct {
	Signal Signal
	// Compaction carries SigCompact's deferred replacement.
	Compaction *Compaction
}

// Signal represents control signals sent through channels.
type Signal string

const (
	SigStop Signal = "stop"
	// SigCompact asks the agent to compact in place using a precomputed
	// summary carried in the message Content. Handled at a phase boundary on
	// the agent's own goroutine, so it never races the conversation chain.
	SigCompact Signal = "compact"
)

// Message is the conversation, and it is the SDK's — one ordered sequence of
// blocks, in the order the model produced them, which is the order every
// protocol wants them replayed. San's own flat fields live on ChatMessage,
// where the interface reads them; the conversion between the two is ToMessage.
type Message = ai.Message

// JudgeDecision is the autopilot judge's display-only outcome for one
// gray-zone tool call: whether it was auto-approved (vs. escalated to the user)
// and the judge's one-sentence reason. Rendered inline under the tool call it
// annotates; never persisted or sent to the provider.
type JudgeDecision struct {
	Approved bool
	Reason   string
}

// AutoMemoryRecallAnnotation is display-only context for a delivered Auto Memory recall.
type AutoMemoryRecallAnnotation struct {
	AfterMessageID string   `json:"afterMessageId"`
	Titles         []string `json:"titles"`
	Compact        bool     `json:"compact,omitempty"`
}

// ChatMessage is the TUI view-model for one conversation entry: the same
// content as Message plus transient display state (the expand/collapse
// toggles). The app layer renders ChatMessages and converts them back to
// Message before sending to the provider — see
// conv.ConversationModel.ConvertToProvider.
//
// The tool's name lives on ToolResult.ToolName (the single source of truth),
// not on the ChatMessage itself.
type ChatMessage struct {
	// ID is a stable per-message identifier assigned once at construction.
	// The session.Save path uses it to dedupe appends, so it must not change
	// across saves of the same message — empty IDs would trigger re-appends
	// of the entire conversation on every persist.
	ID                string
	Role              ChatRole
	Content           string
	DisplayContent    string
	Thinking          string
	ThinkingSignature string
	// Reasoning is the opaque state a Responses model must have echoed back.
	// It is unreadable and never drawn — it is here because a conversation
	// that goes through the view and back must come out whole, and before
	// this field it did not.
	Reasoning         []ReasoningItem
	Images            []Attachment
	ToolCalls         []ToolCall
	ToolResult        *ToolResult
	ToolCallsExpanded bool // UI: the assistant's tool-call block is expanded
	Expanded          bool // UI: the tool-result block is expanded

	// ToolDetails is the structured form of what a tool produced — the diff
	// behind an edit, the exit code behind a command — kept so the interface
	// can draw more than the text the model was given. The model never sees
	// it, which is why it is here and not on ToolResult: a field the
	// conversation carries is a field a provider is sent.
	ToolDetails any

	// Decision is the autopilot judge's decision for the tool call this message
	// carries the result of — set only on a ai.RoleUser/ToolResult message whose
	// call was judged, so the renderer can draw the decision inline under the
	// tool call. Display-only: dropped by ToMessage, never persisted.
	Decision *JudgeDecision

	// AutopilotNote, when set, marks a user message the copilot produced — a
	// continuation ("2/5") or a rewrite ("refined") — or the /goal echo that
	// handed it the wheel ("goal set"), and the renderer hangs a
	// green "⎿ autopilot · <note>" annotation under its "❭" line to show the
	// copilot typed it. Display-only: dropped by ToMessage, never persisted.
	AutopilotNote string

	// AgentAnnotation marks a ChatAnnotation carrying a message from a background
	// agent (a subagent completion or an interim report) rather than a plain
	// system annotation, so the renderer styles it distinctly. Display-only.
	AgentAnnotation            bool
	AutoMemoryUpdated          bool
	AutoMemoryRecallAnnotation *AutoMemoryRecallAnnotation

	// Streaming-commit progress. While an assistant message streams, completed
	// markdown blocks are flushed to native scrollback (tea.Println) as they
	// finish, so the live view and the turn-end commit render only the
	// not-yet-committed remainder. These track how much is already in
	// scrollback. Non-zero only on the in-flight trailing message — reset to 0
	// once it is fully committed, so a later full rebuild (resize reflow,
	// compact reprint) renders it whole. Transient UI state, never persisted.
	ContentCommittedLen  int  // bytes of Content already flushed to scrollback
	ThinkingCommittedLen int  // bytes of Thinking already flushed to scrollback
	BulletEmitted        bool // the "● " content marker has already been emitted
	ThinkingEmitted      bool // the "✦ " thinking marker has already been emitted

	// Reasoning time, first thinking delta to latest (see AppendThinking).
	// Shown as "Thought for 3.2s" in collapsed mode. Not persisted.
	ThinkingStartedAt time.Time
	ThinkingDuration  time.Duration
}

// AppendThinking appends a reasoning delta and updates the reasoning time, so
// no caller has to stop a timer when reasoning ends.
func (m *ChatMessage) AppendThinking(delta string, now time.Time) {
	if m.ThinkingStartedAt.IsZero() {
		m.ThinkingStartedAt = now
	}
	m.Thinking += delta
	m.ThinkingDuration = now.Sub(m.ThinkingStartedAt)
}

// ResetStreamCommit clears the streaming-commit progress so the message renders
// whole again — used once it is fully committed, or when a full rebuild reprints
// scrollback from scratch.
func (m *ChatMessage) ResetStreamCommit() {
	m.ContentCommittedLen = 0
	m.ThinkingCommittedLen = 0
	m.BulletEmitted = false
	m.ThinkingEmitted = false
}

// ToMessage returns the wire/agent Message underlying this view-model, dropping
// the transient display state. The ToolResult is deep-copied so a provider can
// consume the result without aliasing conv's copy. This is the single Chat →
// Message field mapping — every converter (provider, transcript) routes through
// it so a new field can never be forgotten in one path.
//
// A notice is not a turn and has no conversation role, so it converts to
// nothing and says so. Callers that were filtering notices by role now ask
// here instead, which is the one place that knows.
func (c ChatMessage) ToMessage() (Message, bool) {
	role, ok := c.Role.AIRole()
	if !ok {
		return Message{}, false
	}
	if c.ToolResult != nil {
		msg := ToolResultMessage(*c.ToolResult)
		msg.ID = c.ID
		return msg, true
	}
	msg := Message{ID: c.ID, Role: role}
	if role == ai.RoleAssistant {
		msg.Content = c.assistantContent()
	} else {
		msg.Content = c.userContent()
	}
	return msg, true
}

// userContent keeps text and pictures in the order they were typed where the
// row records one, which the [Image #N] tokens in DisplayContent are.
func (c ChatMessage) userContent() ai.Content {
	parts := InterleavedContentParts(c)
	if parts == nil {
		content := ai.TextContent(c.Content)
		for _, img := range c.Images {
			content = append(content, ai.ImageBlock(img.Image))
		}
		return content
	}
	content := make(ai.Content, 0, len(parts)+1)
	matchedImages := 0
	for _, part := range parts {
		switch part.Type {
		case ContentPartText:
			if part.Text != "" {
				content = append(content, ai.TextBlock(part.Text))
			}
		case ContentPartImage:
			if part.Image != nil {
				content = append(content, ai.ImageBlock(part.Image.Image))
				matchedImages++
			}
		}
	}
	// DisplayContent positions the pasted images; Content may have extra model
	// context (such as persistent image paths) that is intentionally not shown
	// in the UI. Preserve that suffix when converting the row to a message.
	plain := strings.TrimSpace(InlineImageTokenRe.ReplaceAllString(c.DisplayContent, ""))
	if strings.HasPrefix(c.Content, plain) {
		if suffix := c.Content[len(plain):]; suffix != "" {
			content = append(content, ai.TextBlock(suffix))
		}
	}
	// File references have no inline token, but still belong in the message.
	for _, img := range c.Images[matchedImages:] {
		content = append(content, ai.ImageBlock(img.Image))
	}
	return content
}

// assistantContent lays a model turn down in replay order: reasoning first —
// Anthropic rejects a thinking block that does not lead, and a Responses call
// whose reasoning item does not precede it — then the answer, then the calls.
// Which of the reasoning the endpoint can take back is ai.Model's to decide.
func (c ChatMessage) assistantContent() ai.Content {
	content := make(ai.Content, 0, 2+len(c.Reasoning)+len(c.ToolCalls))
	if c.Thinking != "" {
		content = append(content, ai.ThinkingBlock(c.Thinking, c.ThinkingSignature))
	}
	for _, item := range c.Reasoning {
		content = append(content, ai.ReasoningBlock(ai.ReasoningItem(item)))
	}
	if c.Content != "" {
		content = append(content, ai.TextBlock(c.Content))
	}
	for _, call := range c.ToolCalls {
		content = append(content, ai.ToolCallBlock(call))
	}
	return content
}

// ChatOf projects a conversation turn onto the flat fields the interface
// reads, with no display state set. The mirror of ToMessage, and the reason
// both live here: a block kind that gains a field has one place to gain it.
//
// A ChatMessage holds one tool result, so a turn answering several parallel
// calls does not fit in one; ChatOf keeps the last result and ChatRowsOf is
// the projection that keeps them all.
func ChatOf(m Message) ChatMessage {
	c := ChatMessage{ID: m.ID, Role: ChatRole(m.Role), Content: m.Text()}
	for _, block := range m.Content {
		switch block.Type {
		case ai.BlockThinking:
			c.Thinking += block.Text
			if block.Signature != "" {
				c.ThinkingSignature = block.Signature
			}
		case ai.BlockReasoning:
			if block.Reasoning != nil {
				c.Reasoning = append(c.Reasoning, ReasoningItem(*block.Reasoning))
			}
		case ai.BlockImage:
			if block.Image != nil {
				c.Images = append(c.Images, Attachment{Image: *block.Image})
			}
		case ai.BlockToolCall:
			if block.ToolCall != nil {
				c.ToolCalls = append(c.ToolCalls, *block.ToolCall)
			}
		case ai.BlockToolResult:
			if block.ToolResult != nil {
				tr := *block.ToolResult
				c.ToolResult = &tr
			}
		}
	}
	return c
}

// ChatRowsOf projects a turn onto conversation rows: one per tool result, all
// carrying the turn's ID, so a parallel-call answer is shown and persisted
// whole. Every other turn is the single row ChatOf gives.
func ChatRowsOf(m Message) []ChatMessage {
	results := m.ToolResults()
	if len(results) <= 1 {
		return []ChatMessage{ChatOf(m)}
	}
	rows := make([]ChatMessage, 0, len(results))
	for i := range results {
		rows = append(rows, ChatMessage{ID: m.ID, Role: ChatRole(m.Role), ToolResult: &results[i]})
	}
	return rows
}

// Attachment is a picture a person attached, and where it came from.
//
// The picture itself is ai.Image — bytes and a media type — and that is all the
// model is ever sent. Path is San's: the absolute source path when the file
// came from disk, empty for a clipboard paste. It is provenance, a fact about
// the act of attaching rather than about the image, which is why it lives out
// here and not on the conversation.
//
// It buys two things. A model that cannot see pictures is handed a path to
// open instead, and a pasted image is not written to a temp file twice.
type Attachment struct {
	ai.Image
	Path string `json:"path,omitempty"`
}

// ToolCall represents a tool call from the model.
type ToolCall = ai.ToolCall

// ReasoningItem is the SDK's: opaque provider reasoning state, replayed
// untouched or a reasoning model starts over.
type ReasoningItem = ai.ReasoningItem

// ToolResult is what a tool call came to say, as the model is told it. It is
// ai.ToolResult: the same four things, with Content an ordered sequence rather
// than a string, so a tool that looked at something can answer with it — a
// screenshot, a rendered chart — on the protocols that carry one.
type ToolResult = ai.ToolResult

// --- Constructors ---

// UserMessage creates a user turn: the text, then any pictures attached to it.
func UserMessage(text string, images []Attachment) Message {
	content := ai.TextContent(text)
	for _, img := range images {
		content = append(content, ai.ImageBlock(img.Image))
	}
	return Message{Role: ai.RoleUser, Content: content}
}

// AssistantMessage creates a model turn in replay order: what it thought,
// what it said, then what it asked to run.
func AssistantMessage(text, thinking string, calls []ToolCall) Message {
	content := make(ai.Content, 0, 2+len(calls))
	if thinking != "" {
		content = append(content, ai.ThinkingBlock(thinking, ""))
	}
	if text != "" {
		content = append(content, ai.TextBlock(text))
	}
	for _, call := range calls {
		content = append(content, ai.ToolCallBlock(call))
	}
	return Message{Role: ai.RoleAssistant, Content: content}
}

// ToolResultMessage creates a tool result message.
func ToolResultMessage(result ToolResult) Message {
	return ai.ToolResultsMessage(result)
}

// --- Utilities ---

// ParseToolInput deserializes JSON tool input into a params map.
func ParseToolInput(input string) (map[string]any, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return map[string]any{}, nil
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(input), &params); err != nil {
		return nil, err
	}
	return params, nil
}

const (
	systemReminderOpen  = "<system-reminder"
	systemReminderClose = "</system-reminder>"
)

// stripSystemReminders removes the trailing run of harness <system-reminder>
// blocks from flattened user message text. Reminders follow the user's own
// text, so we peel whole blocks off the end: while the right-trimmed content
// ends with a closing tag, cut back to the last opening tag.
//
// Anchoring on the last *opening* tag (not a regex over the merged text) is
// what makes this robust. A closing tag "</system-reminder>" never contains
// the opening-tag prefix "<system-reminder", so a reminder body that happens
// to include the literal "</system-reminder>" is still removed in full; and a
// <system-reminder> the user typed mid-message (followed by their own prose)
// is left untouched, because once the trailing block is peeled the remaining
// text no longer ends in a closing tag and the loop stops.
//
// Reminders (skills, memory, one-time notices) re-emit fresh after compaction,
// so the summary should capture only real conversation turns.
func stripSystemReminders(content string) string {
	for {
		trimmed := strings.TrimRight(content, " \t\r\n")
		if !strings.HasSuffix(trimmed, systemReminderClose) {
			break
		}
		open := strings.LastIndex(trimmed, systemReminderOpen)
		if open < 0 {
			break
		}
		content = trimmed[:open]
	}
	return strings.TrimSpace(content)
}

// compactionUserText renders native user blocks in their original order. The
// image bytes do not go to the summarizer, but the numbered markers preserve
// which part of a request each picture belonged to; source paths in adjacent
// text survive as well. Older image-only turns still get a marker.
func compactionUserText(msg Message) string {
	var sb strings.Builder
	images := 0
	for _, block := range msg.Content {
		switch block.Type {
		case ai.BlockText:
			text := block.Text
			// A harness reminder may be the last text block before an
			// image, not the final block in the native message.
			if strings.HasSuffix(strings.TrimSpace(text), systemReminderClose) {
				text = stripSystemReminders(text)
			}
			sb.WriteString(text)
		case ai.BlockImage:
			images++
			text := sb.String()
			if len(text) > 0 && !strings.ContainsAny(text[len(text)-1:], " \t\r\n") {
				sb.WriteByte(' ')
			}
			fmt.Fprintf(&sb, "[Image #%d]", images)
		}
	}
	return stripSystemReminders(sb.String())
}

// CompactionTextOptions configures how PrepareCompactionText frames a
// conversation for summarization.
type CompactionTextOptions struct {
	SplitTurn bool   // trailing messages in msgs are the prefix of an ongoing split turn
	Focus     string // optional focus instruction (e.g. /compact <focus> or PreCompact hook)
}

// PrepareCompactionText formats msgs for a compaction call, separating any
// leading prior compaction summary into <previous-summary> so subsequent
// compactions merge incrementally instead of re-summarizing older summaries as
// ordinary user turns. When opts.SplitTurn is true, the ongoing turn's prefix
// is placed in <current-turn-prefix> so the summarizer does not speculate about
// preserved later messages.
func PrepareCompactionText(msgs []Message, opts CompactionTextOptions) (text string, incremental bool) {
	var prevSummary string
	rest := msgs
	if len(msgs) > 0 && msgs[0].Role == ai.RoleUser && len(msgs[0].ToolResults()) == 0 {
		first := strings.TrimSpace(compactionUserText(msgs[0]))
		if IsCompactSummary(first) {
			prevSummary = stripPriorSummaryTails(strings.TrimPrefix(first, CompactSummaryPrefix))
			if prevSummary != "" {
				incremental = true
				rest = msgs[1:]
			}
		}
	}

	var priorMsgs, turnPrefix []Message
	if opts.SplitTurn && len(rest) > 0 {
		if turnStart := lastUserTurnStart(rest); turnStart >= 0 {
			priorMsgs = rest[:turnStart]
			turnPrefix = rest[turnStart:]
		} else {
			turnPrefix = rest
		}
	} else {
		priorMsgs = rest
	}

	var sb strings.Builder
	if incremental {
		sb.WriteString("<previous-summary>\n")
		sb.WriteString(prevSummary)
		sb.WriteString("\n</previous-summary>\n\n")
	}
	if len(priorMsgs) > 0 || len(turnPrefix) == 0 {
		sb.WriteString("<conversation>\n")
		writeConversationEntries(&sb, priorMsgs)
		sb.WriteString("</conversation>\n\n")
	}
	if len(turnPrefix) > 0 {
		sb.WriteString("<current-turn-prefix>\n")
		writeConversationEntries(&sb, turnPrefix)
		sb.WriteString("</current-turn-prefix>\n\n")
	}

	if incremental {
		sb.WriteString("Update `<previous-summary>` with the new information above. Output ONLY the updated briefing.")
	} else {
		sb.WriteString("Summarize the conversation above into a structured briefing. Output ONLY the briefing.")
	}
	if len(turnPrefix) > 0 {
		sb.WriteString("\nNote: `<current-turn-prefix>` is the earlier portion of an ongoing turn whose later messages are preserved verbatim after this briefing. Summarize only what explicitly happened above; do not infer or recreate later messages.")
	}
	if focus := strings.TrimSpace(opts.Focus); focus != "" {
		fmt.Fprintf(&sb, "\n\n**Important**: Focus the summary on: %s", focus)
	}
	return sb.String(), incremental
}

func lastUserTurnStart(msgs []Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == ai.RoleUser && len(msgs[i].ToolResults()) == 0 {
			return i
		}
	}
	return -1
}

// BuildCompactionText renders the conversation for summarization, stripping
// the trailing <system-reminder> blocks from each user message and dropping
// messages that were nothing but reminders: reminders re-emit fresh after a
// compaction, so the summary should capture only real conversation turns.
func BuildCompactionText(msgs []Message) string {
	var sb strings.Builder
	sb.WriteString("<conversation>\n")
	writeConversationEntries(&sb, msgs)
	sb.WriteString("</conversation>")
	return sb.String()
}

const (
	compactToolResultMaxBytes  = 2000
	compactToolResultHeadBytes = 800
	compactToolCallMaxBytes    = 1000
)

// writeConversationEntries renders plain text entries for conversation summarization.
func writeConversationEntries(w io.Writer, msgs []Message) {
	for _, msg := range msgs {
		switch msg.Role {
		case ai.RoleUser:
			if results := msg.ToolResults(); len(results) > 0 {
				for _, tr := range results {
					fmt.Fprintf(w, "[Tool Result: %s]\n%s\n\n", tr.ToolName, clipHeadTail(tr.Content.Text(), compactToolResultMaxBytes, compactToolResultHeadBytes))
				}
			} else {
				content := compactionUserText(msg)
				if content == "" {
					continue
				}
				fmt.Fprintf(w, "User: %s\n\n", content)
			}

		case ai.RoleAssistant:
			if text := msg.Text(); text != "" {
				fmt.Fprintf(w, "Assistant: %s\n\n", text)
			}
			// The arguments carry what the summary must name exactly: the
			// files edited, the commands run.
			for _, tc := range msg.ToolCalls() {
				fmt.Fprintf(w, "[Tool Call: %s] %s\n\n", tc.Name, clip(tc.Input, compactToolCallMaxBytes))
			}
		}
	}
}

// clip cuts s to at most n bytes without splitting a rune.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "...[truncated]"
}

// clipHeadTail keeps the head and tail of oversized tool output (so command
// context at the top and compiler/test errors at the bottom both survive) on
// valid UTF-8 boundaries.
func clipHeadTail(s string, maxBytes, headBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if headBytes <= 0 || headBytes >= maxBytes {
		return clip(s, maxBytes)
	}
	tailBytes := maxBytes - headBytes
	head := strings.ToValidUTF8(s[:headBytes], "")
	tailStart := len(s) - tailBytes
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	tail := strings.ToValidUTF8(s[tailStart:], "")
	omitted := max(0, tailStart-len(head))
	return fmt.Sprintf("%s\n...[truncated %d bytes]...\n%s", head, omitted, tail)
}

// LastAssistantChatContent returns the most recent non-empty assistant content from chat messages.
func LastAssistantChatContent(msgs []ChatMessage) string {
	for _, msg := range slices.Backward(msgs) {
		if msg.Role == ChatAssistant && msg.Content != "" {
			return msg.Content
		}
	}
	return ""
}

// NeedsCompaction reports whether a prompt has reached the budget — the window
// less the reply's room. promptTokens must be the FULL prompt, cached prefix
// included (ai.Usage.TotalInput), not just the uncached delta.
func NeedsCompaction(promptTokens, budget int) bool {
	return budget > 0 && promptTokens >= budget
}

// --- Content Parts ---

// ContentPartType distinguishes text from image in interleaved content.
type ContentPartType string

const (
	ContentPartText  ContentPartType = "text"
	ContentPartImage ContentPartType = "image"
)

// ContentPart represents a text or image segment in interleaved content.
type ContentPart struct {
	Type  ContentPartType
	Text  string
	Image *Attachment
}

// InlineImageTokenRe matches the "[Image #N]" placeholder tokens that stand in
// for image attachments in a message's DisplayContent. It is the single
// definition of that wire token format, shared by the display and persistence
// layers so they parse it identically.
var InlineImageTokenRe = regexp.MustCompile(`\[Image #(\d+)\]`)

// InterleavedContentParts parses [Image #N] tokens from display content and returns
// interleaved text and image parts.
func InterleavedContentParts(msg ChatMessage) []ContentPart {
	if len(msg.Images) == 0 || msg.DisplayContent == "" || !InlineImageTokenRe.MatchString(msg.DisplayContent) {
		return nil
	}

	idToIdx := BuildImageIDMap(msg.DisplayContent, len(msg.Images))

	var parts []ContentPart
	last := 0
	matches := InlineImageTokenRe.FindAllStringSubmatchIndex(msg.DisplayContent, -1)
	if len(matches) > 0 {
		parts = make([]ContentPart, 0, len(matches)*2+1)
	}
	for _, match := range matches {
		start, end := match[0], match[1]
		idStart, idEnd := match[2], match[3]

		if text := msg.DisplayContent[last:start]; text != "" {
			parts = append(parts, ContentPart{Type: ContentPartText, Text: text})
		}

		id, err := strconv.Atoi(msg.DisplayContent[idStart:idEnd])
		if err == nil {
			if idx, ok := idToIdx[id]; ok && idx < len(msg.Images) {
				img := msg.Images[idx]
				parts = append(parts, ContentPart{Type: ContentPartImage, Image: &img})
				delete(idToIdx, id)
			}
		}

		last = end
	}

	if tail := msg.DisplayContent[last:]; tail != "" {
		parts = append(parts, ContentPart{Type: ContentPartText, Text: tail})
	}

	if len(parts) == 0 {
		return nil
	}
	return parts
}

// BuildImageIDMap parses [Image #N] tokens from displayContent and returns a map
// from token ID to sequential index (0-based). imageCount caps the number of entries.
func BuildImageIDMap(displayContent string, imageCount int) map[int]int {
	m := make(map[int]int, imageCount)
	matches := InlineImageTokenRe.FindAllStringSubmatch(displayContent, -1)
	idx := 0
	for _, match := range matches {
		id, err := strconv.Atoi(match[1])
		if err == nil && idx < imageCount {
			if _, exists := m[id]; !exists {
				m[id] = idx
				idx++
			}
		}
	}
	return m
}
