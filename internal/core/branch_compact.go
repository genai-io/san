package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/genai-io/sdk-go/pkg/ai"
)

// BranchCompactPrefix marks a user message carrying an abandoned branch summary.
const BranchCompactPrefix = "Branch exploration summary:\n"

// BranchCompactInput holds the token-budgeted messages and cumulative file
// footprint collected from an abandoned branch before summarization.
type BranchCompactInput struct {
	Messages      []Message
	ReadFiles     []string
	ModifiedFiles []string
	Tokens        int
}

// PrepareBranchCompact performs a two-pass collection over abandoned branch
// messages:
//  1. Scans ALL messages to extract cumulative read/modified file operations
//     (merged with prevRead/prevModified from nested branch compactions) so
//     file tracking is preserved even if older messages exceed tokenBudget.
//  2. Walks newest-to-oldest within tokenBudget, skipping raw toolResult
//     bodies (intent is carried by assistant tool calls) and keeping prior
//     summary messages with priority.
func PrepareBranchCompact(msgs []Message, prevRead, prevModified []string, tokenBudget int) BranchCompactInput {
	readSet := map[string]bool{}
	modSet := map[string]bool{}
	for _, f := range prevRead {
		if f != "" {
			readSet[f] = true
		}
	}
	for _, f := range prevModified {
		if f != "" {
			modSet[f] = true
		}
	}

	// Pass 1: collect file operations across the entire abandoned branch.
	for _, m := range msgs {
		extractFileOps(m, readSet, modSet)
	}
	// Files that were modified belong only in ModifiedFiles to avoid duplication.
	for f := range modSet {
		delete(readSet, f)
	}

	// Pass 2: collect messages from newest to oldest within tokenBudget.
	var selected []Message
	totalTokens := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == ai.RoleUser && len(m.ToolResults()) > 0 {
			continue // tool call intent is already on the assistant message
		}
		tokens := (&ai.Request{Messages: []Message{m}}).EstimateTokens()
		if tokenBudget > 0 && totalTokens+tokens > tokenBudget {
			text := strings.TrimSpace(m.Text())
			if IsCompactSummary(text) || IsBranchCompact(text) {
				if totalTokens < tokenBudget*9/10 {
					selected = append(selected, m)
					totalTokens += tokens
				}
			}
			break
		}
		selected = append(selected, m)
		totalTokens += tokens
	}
	slices.Reverse(selected)

	return BranchCompactInput{
		Messages:      selected,
		ReadFiles:     sortedKeys(readSet),
		ModifiedFiles: sortedKeys(modSet),
		Tokens:        totalTokens,
	}
}

func extractFileOps(m Message, readSet, modSet map[string]bool) {
	if m.Role != ai.RoleAssistant {
		return
	}
	for _, tc := range m.ToolCalls() {
		var args map[string]any
		if err := json.Unmarshal([]byte(tc.Input), &args); err != nil {
			continue
		}
		path, _ := args["path"].(string)
		if path == "" {
			path, _ = args["file_path"].(string)
		}
		if path == "" {
			continue
		}
		switch strings.ToLower(tc.Name) {
		case "read":
			readSet[path] = true
		case "edit", "write":
			modSet[path] = true
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// BranchCompactPrompt guides the model to produce a concise, structured
// summary of an abandoned branch before switching to another tree node.
const BranchCompactPrompt = `Summarize the abandoned conversation branch so work can continue from another point in the session tree without losing key findings.

Use this exact structure:

## Goal
[What this branch tried to accomplish]

## Findings & Decisions
- [Concrete discoveries, decisions, or dead ends]

## Progress
- Done: [completed steps, or "(none)"]
- Open: [unresolved items, or "(none)"]

## Next Steps
- [Recommended next actions if relevant]`

// BuildBranchCompactText formats selected branch messages for summarization.
func BuildBranchCompactText(input BranchCompactInput, focus string) string {
	text := BuildCompactionText(input.Messages)
	if focus != "" {
		text += fmt.Sprintf("\n\n**Important**: Focus the summary on: %s", focus)
	}
	return text
}

// FormatBranchCompact wraps a branch summary and appends tracked file lists.
func FormatBranchCompact(summary string, readFiles, modifiedFiles []string) string {
	var b strings.Builder
	b.WriteString(BranchCompactPrefix)
	b.WriteString(strings.TrimSpace(summary))
	if len(readFiles) > 0 {
		b.WriteString("\n\n<read-files>\n")
		b.WriteString(strings.Join(readFiles, "\n"))
		b.WriteString("\n</read-files>")
	}
	if len(modifiedFiles) > 0 {
		b.WriteString("\n\n<modified-files>\n")
		b.WriteString(strings.Join(modifiedFiles, "\n"))
		b.WriteString("\n</modified-files>")
	}
	return b.String()
}

// IsBranchCompact reports whether content came from FormatBranchCompact.
func IsBranchCompact(content string) bool {
	return strings.HasPrefix(content, BranchCompactPrefix)
}
