package auto

import (
	"context"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
)

const audioOutputMaxTokens = 1024

// AudioDecision holds the combined verbatim transcript and System 1 decision
// returned by a single-hop multimodal audio request.
type AudioDecision struct {
	Transcript string
	Decision   Decision
	Parsed     bool
}

// AudioDecider executes single-hop audio transcription + System 1 triage.
type AudioDecider interface {
	DecideIdleAudio(ctx context.Context, req IdleRequest, audio []byte, mimeType string) (AudioDecision, error)
	DecideBusyAudio(ctx context.Context, req BusyRequest, audio []byte, mimeType string) (AudioDecision, error)
}

// GeminiAudioBackend performs single-hop multimodal audio transcription and
// System 1 triage via the configured audio-capable models.fast Gemini endpoint.
type GeminiAudioBackend struct {
	Target   func() (llm.ResolvedModel, bool)
	Settings func() *setting.Data
	Session  *session.Session
}

func (g *GeminiAudioBackend) DecideIdleAudio(ctx context.Context, req IdleRequest, audio []byte, mimeType string) (AudioDecision, error) {
	sysPrompt, userPrompt := BuildIdleAudioPrompts(req)
	maxPool := 0
	if req.AutoPlan != nil {
		maxPool = len(req.AutoPlan.Candidates)
	}
	return g.runAudio(ctx, modeIdle, maxPool, sysPrompt, userPrompt, audio, mimeType)
}

func (g *GeminiAudioBackend) DecideBusyAudio(ctx context.Context, req BusyRequest, audio []byte, mimeType string) (AudioDecision, error) {
	sysPrompt, userPrompt := BuildBusyAudioPrompts(req)
	return g.runAudio(ctx, modeBusy, 0, sysPrompt, userPrompt, audio, mimeType)
}

func (g *GeminiAudioBackend) runAudio(ctx context.Context, mode streamMode, maxPool int, sysPrompt, userPrompt string, audio []byte, mimeType string) (AudioDecision, error) {
	var recording *session.Completion
	var admission []llm.CompletionAdmission
	if g != nil && g.Session != nil {
		recording = g.Session.Completion(session.PurposeFast)
		if adm := recording.Admission(); adm != nil {
			admission = append(admission, adm)
		}
	}
	handedOff := false
	defer func() {
		if recording != nil && !handedOff {
			_ = recording.Close()
		}
	}()

	var (
		res llm.AudioTranscription
		err error
	)
	if g != nil && g.Target != nil {
		if resolved, ok := g.Target(); ok {
			target, terr := llm.ResolveAudioTarget(resolved)
			if terr != nil {
				return AudioDecision{}, terr
			}
			res, err = llm.CompleteAudioPromptWithTarget(ctx, target, sysPrompt, userPrompt, audio, mimeType, audioOutputMaxTokens, admission...)
		} else {
			var cfg *setting.Data
			if g.Settings != nil {
				cfg = g.Settings()
			}
			res, err = llm.CompleteAudioPrompt(ctx, cfg, sysPrompt, userPrompt, audio, mimeType, audioOutputMaxTokens, admission...)
		}
	} else {
		var cfg *setting.Data
		if g != nil && g.Settings != nil {
			cfg = g.Settings()
		}
		res, err = llm.CompleteAudioPrompt(ctx, cfg, sysPrompt, userPrompt, audio, mimeType, audioOutputMaxTokens, admission...)
	}
	if err != nil {
		return AudioDecision{}, err
	}
	out := ParseAudioDecision(res.Text, mode, maxPool)
	out.Decision.Elapsed = res.Elapsed
	out.Decision.ModelID = res.Target.ModelID
	if recording != nil && out.Parsed && out.Transcript != "" && (out.Decision.Action == ActionReply || out.Decision.Action == ActionClarify) {
		out.Decision.Recording = recording
		handedOff = true
	}
	return out, nil
}

// BuildIdleAudioPrompts builds single-hop multimodal prompts for an idle turn
// with mode-specific directives and unambiguous line numbering.
func BuildIdleAudioPrompts(req IdleRequest) (sysPrompt, userPrompt string) {
	var sb strings.Builder
	sb.WriteString("You are San's fast System 1 triage and quick-response front-end.\n")
	sb.WriteString("You have NO tools and NO direct repository access. Never fabricate file contents, line numbers, or command outputs.\n\n")
	sb.WriteString("The user message is provided as spoken audio. Output in this exact format (no markdown fences):\n")
	sb.WriteString("- Line 1: TRANSCRIPT: <exact verbatim transcription preserving code identifiers, CLI commands, file paths, and mixed Chinese/English technical terms; if only silence or unintelligible noise, output \"TRANSCRIPT:\" empty and stop>\n")
	sb.WriteString("- Line 2: choose exactly ONE action:\n")
	sb.WriteString("  - REPLY\n    Follow on line 3+ with a concise direct answer (1-4 sentences, same language as the user). Use ONLY for general knowledge, quick concepts, or status questions answerable purely from the session snapshot.\n")
	sb.WriteString("  - CLARIFY\n    Follow on line 3+ with one crisp clarifying question ONLY when the request is genuinely ambiguous and acting without clarification would waste significant work.\n")
	appendIdlePoolSection(&sb, req)
	sb.WriteString("\nIf the spoken message is a slash command (starts with \"/\") or an @-mention, transcribe it verbatim on Line 1 and choose DELEGATE on Line 2.\n")
	sb.WriteString("When in doubt, ALWAYS choose DELEGATE. Start immediately with \"TRANSCRIPT:\" on Line 1 with no markdown fences.")

	var ub strings.Builder
	if snap := FormatSnapshot(req.Snapshot); snap != "" {
		ub.WriteString(snap)
		ub.WriteString("\n\n")
	}
	ub.WriteString("Transcribe the attached spoken user message on Line 1 (TRANSCRIPT: ...) and output the idle action directive on Line 2.")
	return sb.String(), ub.String()
}

// BuildBusyAudioPrompts builds single-hop multimodal prompts for a busy turn
// with mode-specific directives and unambiguous line numbering.
func BuildBusyAudioPrompts(req BusyRequest) (sysPrompt, userPrompt string) {
	var sb strings.Builder
	sb.WriteString("You are San's fast System 1 front-end while the main coding agent (System 2) is currently busy.\n")
	sb.WriteString("You have NO tools. Only state facts present in the live snapshot below.\n\n")
	sb.WriteString("The user message is provided as spoken audio. Output in this exact format (no markdown fences):\n")
	sb.WriteString("- Line 1: TRANSCRIPT: <exact verbatim transcription preserving code identifiers, CLI commands, file paths, and mixed Chinese/English technical terms; if only silence or unintelligible noise, output \"TRANSCRIPT:\" empty and stop>\n")
	sb.WriteString("- Line 2: choose exactly ONE action:\n")
	sb.WriteString("  - REPLY\n    Follow on line 3+ with a concise answer (1-3 sentences, same language as the user) WITHOUT interrupting the running agent. Use when the answer is already in the live snapshot below or is general knowledge.\n")
	sb.WriteString("  - INSPECT\n    Launch a read-only side lookup (no edits, no interruption to the running agent). Use ONLY when the user asks a pure read-only question about files, code, or symbols that is NOT in the snapshot. NEVER use for edits, running tests/commands, or course changes.\n")
	sb.WriteString("  - STEER\n    Queue the user's message to inject at the agent's next step. Use when the user adds a constraint, edit request, follow-up requirement, or course adjustment that builds on the current work.\n")
	sb.WriteString("  - INTERRUPT\n    Immediately cancel the current turn and restart with the user's message. Use ONLY when the user explicitly tells the agent to stop, abort, undo direction, or switch to a conflicting task.\n")
	sb.WriteString("\nWhen unsure between INSPECT, STEER, and INTERRUPT, choose STEER. Start immediately with \"TRANSCRIPT:\" on Line 1 with no markdown fences.")

	var ub strings.Builder
	if snap := FormatSnapshot(req.Snapshot); snap != "" {
		ub.WriteString(snap)
		ub.WriteString("\n\n")
	}
	ub.WriteString("The main agent is currently busy. Transcribe the attached spoken user message on Line 1 (TRANSCRIPT: ...) and output the busy action directive on Line 2.")
	return sb.String(), ub.String()
}

// ParseAudioDecision extracts the verbatim TRANSCRIPT line and parses the
// subsequent directive/body using the standard System 1 stream protocol.
func ParseAudioDecision(raw string, mode streamMode, maxPool int) AudioDecision {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	idx := 0
	fenced := false
	for idx < len(lines) {
		trimmed := strings.TrimSpace(lines[idx])
		if trimmed == "" {
			idx++
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			fenced = true
			idx++
			continue
		}
		break
	}
	if idx >= len(lines) {
		return AudioDecision{Parsed: true}
	}

	first := strings.TrimSpace(lines[idx])
	rawTranscript, hasPrefix := trimTranscriptPrefix(first)
	if !hasPrefix {
		return AudioDecision{Parsed: false}
	}
	nextIdx := idx + 1
	transcript := llm.CleanTranscript(rawTranscript)
	if transcript == "" {
		// Some models place the spoken text on the line immediately after "TRANSCRIPT:".
		for nextIdx < len(lines) && strings.TrimSpace(lines[nextIdx]) == "" {
			nextIdx++
		}
		if nextIdx < len(lines) {
			candidate := strings.TrimSpace(lines[nextIdx])
			if !strings.HasPrefix(candidate, "```") && !looksLikeDirectiveLine(candidate) {
				if cleaned := llm.CleanTranscript(candidate); cleaned != "" {
					transcript = cleaned
					nextIdx++
				}
			}
		}
	}
	if transcript == "" {
		return AudioDecision{Transcript: "", Parsed: true}
	}

	rest := strings.Join(lines[nextIdx:], "\n")
	if fenced {
		rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
	}
	parser := newStreamParser(mode, maxPool, StreamCallbacks{})
	parser.Feed(rest)
	dec := parser.Finish()
	return AudioDecision{
		Transcript: transcript,
		Decision:   dec,
		Parsed:     !dec.Fallback,
	}
}

func trimTranscriptPrefix(line string) (string, bool) {
	lower := strings.ToLower(line)
	if strings.HasPrefix(lower, "transcript:") {
		return line[len("transcript:"):], true
	}
	if strings.HasPrefix(lower, "transcript：") {
		return line[len("transcript："):], true
	}
	return "", false
}

func looksLikeDirectiveLine(line string) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	switch strings.ToUpper(strings.TrimRight(fields[0], ":.")) {
	case "REPLY", "CLARIFY", "INSPECT", "DELEGATE", "STEER", "INTERRUPT":
		return true
	}
	return false
}
