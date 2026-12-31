package auto

import (
	"strconv"
	"strings"
)

type streamMode int

const (
	modeIdle streamMode = iota
	modeBusy
)

type streamParser struct {
	mode     streamMode
	maxPool  int
	cb       StreamCallbacks
	headered bool
	buf      strings.Builder
	body     strings.Builder

	action   Action
	choice   int
	reason   string
	fallback bool
}

func newStreamParser(mode streamMode, maxPool int, cb StreamCallbacks) *streamParser {
	return &streamParser{mode: mode, maxPool: maxPool, cb: cb}
}

func (p *streamParser) Feed(chunk string) {
	if chunk == "" {
		return
	}
	if p.headered {
		p.emitBody(chunk)
		return
	}
	p.buf.WriteString(chunk)
	s := p.buf.String()
	// Wait until we see a non-empty directive line terminated by '\n'.
	for {
		idx := strings.IndexByte(s, '\n')
		if idx < 0 {
			p.buf.Reset()
			p.buf.WriteString(s)
			return
		}
		line := strings.TrimSpace(strings.TrimSuffix(s[:idx], "\r"))
		rest := s[idx+1:]
		if line == "" || strings.HasPrefix(line, "```") {
			s = rest
			continue
		}
		p.resolveHeader(line)
		p.buf.Reset()
		if rest != "" {
			if p.body.Len() > 0 {
				p.emitBody("\n" + rest)
			} else {
				p.emitBody(rest)
			}
		}
		return
	}
}

func (p *streamParser) Finish() Decision {
	if !p.headered {
		line := strings.TrimSpace(p.buf.String())
		p.buf.Reset()
		if line == "" {
			p.markFallback()
		} else {
			p.resolveHeader(line)
		}
	}
	bodyText := strings.TrimSpace(p.body.String())
	if (p.action == ActionReply || p.action == ActionClarify) && bodyText == "" {
		p.markFallback()
	}
	return Decision{
		Action:   p.action,
		Text:     bodyText,
		Choice:   p.choice,
		Reason:   p.reason,
		Fallback: p.fallback,
	}
}

func (p *streamParser) emitBody(chunk string) {
	if p.action != ActionReply && p.action != ActionClarify {
		return
	}
	if p.body.Len() == 0 {
		chunk = strings.TrimLeft(chunk, "\r\n")
		if chunk == "" {
			return
		}
	}
	p.body.WriteString(chunk)
	if p.cb.OnDelta != nil {
		p.cb.OnDelta(chunk)
	}
}

func (p *streamParser) resolveHeader(line string) {
	p.headered = true
	action, choice, reason, inlineBody, ok := parseDirectiveLine(line, p.mode, p.maxPool)
	if !ok {
		p.markFallback()
		return
	}
	p.action = action
	p.choice = choice
	p.reason = reason
	if p.cb.OnDirective != nil {
		p.cb.OnDirective(p.action, p.choice, p.reason)
	}
	if inlineBody != "" {
		p.emitBody(inlineBody)
	}
}

func (p *streamParser) markFallback() {
	p.headered = true
	p.fallback = true
	p.choice = 0
	p.reason = "fallback"
	if p.mode == modeBusy {
		p.action = ActionSteer
	} else {
		p.action = ActionDelegate
	}
}

func parseDirectiveLine(line string, mode streamMode, maxPool int) (action Action, choice int, reason string, inlineBody string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", 0, "", "", false
	}
	head, rest, _ := strings.Cut(line, " ")
	head = strings.ToUpper(strings.TrimRight(strings.TrimSpace(head), ":"))
	rest = strings.TrimSpace(rest)

	switch head {
	case "REPLY":
		return ActionReply, 0, "", rest, true
	case "CLARIFY":
		if mode != modeIdle {
			return "", 0, "", "", false
		}
		return ActionClarify, 0, "", rest, true
	case "INSPECT":
		if mode != modeBusy {
			return "", 0, "", "", false
		}
		return ActionInspect, 0, sanitizeReason(rest), "", true
	case "STEER":
		if mode != modeBusy {
			return "", 0, "", "", false
		}
		return ActionSteer, 0, sanitizeReason(rest), "", true
	case "INTERRUPT":
		if mode != modeBusy {
			return "", 0, "", "", false
		}
		return ActionInterrupt, 0, sanitizeReason(rest), "", true
	case "DELEGATE":
		if mode != modeIdle {
			return "", 0, "", "", false
		}
		if rest != "" {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				if n, err := strconv.Atoi(strings.TrimPrefix(fields[0], "#")); err == nil {
					if maxPool > 0 && n >= 1 && n <= maxPool {
						choice = n
					}
					if len(fields) > 1 {
						reason = sanitizeReason(strings.Join(fields[1:], " "))
					}
				} else {
					reason = sanitizeReason(rest)
				}
			}
		}
		return ActionDelegate, choice, reason, "", true
	default:
		return "", 0, "", "", false
	}
}

func sanitizeReason(s string) string {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return ""
	}
	if len(fields) > 3 {
		fields = fields[:3]
	}
	return truncateRunes(strings.Join(fields, " "), 24)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}
