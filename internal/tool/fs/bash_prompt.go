package fs

import (
	"regexp"
	"strings"

	"github.com/genai-io/san/internal/tool"
)

// BashPromptResponder is the shared credential responder, optionally extended
// with a human free-text responder or an Autopilot choice responder.
type BashPromptResponder = tool.BashPromptResponder

var bashChoiceSuffix = regexp.MustCompile(`(?i)(^|[\t ?:])(?:\[(y/n|yes/no)\]|\((y/n|yes/no)\))[?:]?$`)

// bashChoiceInput maps a typed decision to the exact form advertised by the
// prompt. An empty result means decline, never the default Enter response.
func bashChoiceInput(prompt string) func(tool.BashPromptChoice) string {
	match := bashChoiceSuffix.FindStringSubmatch(prompt)
	if match == nil {
		return nil
	}
	short := strings.EqualFold(match[2]+match[3], "y/n")
	return func(choice tool.BashPromptChoice) string {
		switch choice {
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
}
