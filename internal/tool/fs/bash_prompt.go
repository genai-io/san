package fs

import (
	"context"
	"regexp"
	"strings"

	"github.com/genai-io/san/internal/tool"
)

// BashPromptResponder is the shared credential responder, optionally extended
// with a human free-text responder or an Autopilot choice responder.
type BashPromptResponder = tool.BashPromptResponder

var bashChoiceSuffix = regexp.MustCompile(`(?i)(^|[\t ?:])(?:\[(y/n|yes/no)\]|\((y/n|yes/no)\))[?:]?$`)

var (
	installEvidence   = regexp.MustCompile(`(?i)^(?:(?:will |about to |need to )?install(?:ing)? (?:the )?(?:project )?dependencies|(?:the )?following (?:new |additional )?packages will be installed|need to install the following packages)[.:… ]*$`)
	overwriteEvidence = regexp.MustCompile(`(?i)\b(overwrit(e|es|ing|ten)|replac(e|es|ed|ing)|clobber|truncate|discard|reset|wipe|erase)\b`)
	deleteEvidence    = regexp.MustCompile(`(?i)\b(delet(e|es|ed|ing|ion)|remov(e|es|ed|ing|al)|purge|destroy|drop)\b`)
	credentialChoice  = regexp.MustCompile(`(?i)token|api[ _-]?key|bearer|secret|credential|private key|\bpin\b`)
	genericChoice     = regexp.MustCompile(`(?i)\b(continue|proceed|confirm|are you sure|go ahead)\b`)
)

func destructiveOutput(line string) bool {
	// APT includes the removal count even for a pure install.
	return overwriteEvidence.MatchString(line) || deleteEvidence.MatchString(strings.ReplaceAll(line, " 0 to remove", ""))
}

// Keep only normalized signals, not a transcript. Positive signals expire
// after eight lines; destructive warnings veto this prompt regardless of age.
type promptSignals struct {
	installTTL int
	unsafe     bool
}

func (s *promptSignals) observe(completed string) {
	for line := range strings.FieldsFuncSeq(completed, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if destructiveOutput(line) {
			s.unsafe = true
			return
		}
		if installEvidence.MatchString(line) {
			s.installTTL = 8
		} else if s.installTTL > 0 {
			s.installTTL--
		}
	}
}

// choose maps a typed decision to the exact form advertised by the prompt.
// An empty result means decline, never the default Enter response.
func (s promptSignals) choose(ctx context.Context, chooser tool.BashPromptChooser, command, prompt string, index int) string {
	match := bashChoiceSuffix.FindStringSubmatch(prompt)
	if match == nil || s.unsafe || destructiveOutput(prompt) || credentialChoice.MatchString(prompt) {
		return ""
	}
	p := tool.BashPrompt{Text: prompt, Index: index}
	if s.installTTL > 0 {
		p.Signals = []string{"install_dependencies"}
	} else if match[0] == prompt || genericChoice.MatchString(prompt) {
		return ""
	}
	short := strings.EqualFold(match[2]+match[3], "y/n")
	switch chooser.Choose(ctx, command, p) {
	case tool.BashPromptYes:
		if short {
			return "y"
		}
		return "yes"
	case tool.BashPromptNo:
		if short {
			return "n"
		}
		return "no"
	default:
		return ""
	}
}
