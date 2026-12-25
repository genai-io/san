package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/skill"
)

// noProviderMsg is the canonical notice shown when a prompt or command needs
// an LLM provider before one is connected.
const noProviderMsg = "No provider connected. Use /models to connect."

var (
	imageRefPattern = regexp.MustCompile(`(?i)@([^\s]+\.(png|jpg|jpeg|gif|webp))`)
	bareImagePathRe = regexp.MustCompile(`(?i)((?:/[^\s]+|[^\s]+[/\\][^\s]*)\.(png|jpg|jpeg|gif|webp))`)
)

// fileQueryStart returns the byte offset of the @ starting the final input
// token, or -1. An embedded @ (such as plugin@marketplace) is not a trigger.
func fileQueryStart(input string) int {
	start := 0
	if space := strings.LastIndexFunc(input, unicode.IsSpace); space >= 0 {
		_, size := utf8.DecodeRuneInString(input[space:])
		start = space + size
	}
	if start < len(input) && input[start] == '@' {
		return start
	}
	return -1
}

// isExitRequest recognizes plain "exit"/"quit" as well as "/exit"/"/quit".
func isExitRequest(raw string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "exit" || trimmed == "quit" {
		return true
	}
	if cmdName, _, ok := command.ParseCommand(raw); ok {
		return cmdName == "exit" || cmdName == "quit"
	}
	return false
}

// isSideCommand reports whether input is a side-channel slash command that may
// run while a main turn is active.
func isSideCommand(input string) bool {
	name, _, ok := command.ParseCommand(input)
	return ok && (name == "btw" || name == "recap" || name == "group" || name == "desk" || name == "link" || name == "unlink" || name == "all" || name == "all?" || name == "brief" || name == "drop" || name == "stop" || name == "autonomy")
}

// skillCommandInfos projects enabled skills into slash-command completion rows.
func skillCommandInfos() []command.Info {
	svc := skill.DefaultIfInit()
	if svc == nil {
		return nil
	}
	enabled := svc.ListEnabled()
	infos := make([]command.Info, 0, len(enabled))
	for _, sk := range enabled {
		description := sk.Description
		if sk.ArgumentHint != "" {
			description += " " + sk.ArgumentHint
		}
		infos = append(infos, command.Info{Name: sk.FullName(), Description: description})
	}
	return infos
}

// mcpPromptCommandInfos projects MCP server prompts into slash-command
// completion rows (/mcp__<server>__<prompt>), matching the user-controlled
// MCP Prompts specification.
func mcpPromptCommandInfos() []command.Info {
	servers := mcp.Default()
	if servers == nil {
		return nil
	}
	prompts := servers.Prompts()
	infos := make([]command.Info, 0, len(prompts))
	for _, p := range prompts {
		desc := strings.TrimSpace(p.Description)
		if hint := formatMCPPromptArgHint(p.Arguments); hint != "" {
			if desc != "" {
				desc += " " + hint
			} else {
				desc = hint
			}
		}
		if desc == "" {
			desc = fmt.Sprintf("MCP prompt from %s", p.Server)
		}
		infos = append(infos, command.Info{
			Name:        mcp.FormatPromptCommand(p.Server, p.Name),
			Description: desc,
		})
	}
	return infos
}

func formatMCPPromptArgHint(args []mcp.MCPPromptArgument) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a.Required {
			parts = append(parts, "<"+a.Name+">")
		} else {
			parts = append(parts, "["+a.Name+"]")
		}
	}
	return strings.Join(parts, " ")
}

// parseMCPPromptSlashArgs maps slash-command arguments onto an MCP prompt's
// declared arguments. Supports both `key=value` pairs and positional values
// (in declared argument order).
func parseMCPPromptSlashArgs(specs []mcp.MCPPromptArgument, raw string) (map[string]string, []string, error) {
	parsed := make(map[string]string)
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" {
		tokens, err := command.SplitArguments(trimmed)
		if err != nil {
			return nil, nil, err
		}
		posIdx := 0
		for _, tok := range tokens {
			if k, v, ok := strings.Cut(tok, "="); ok && k != "" {
				parsed[k] = v
				continue
			}
			for posIdx < len(specs) {
				name := specs[posIdx].Name
				posIdx++
				if _, exists := parsed[name]; !exists {
					parsed[name] = tok
					break
				}
			}
		}
	}

	var missing []string
	for _, s := range specs {
		if s.Required && strings.TrimSpace(parsed[s.Name]) == "" {
			missing = append(missing, s.Name)
		}
	}
	return parsed, missing, nil
}

// leadingImagePath returns the first token of input when it is an existing
// image file path (relative to cwd or absolute), or "".
func leadingImagePath(cwd, input string) string {
	trimmed := strings.TrimSpace(input)
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ""
	}
	first := fields[0]
	m := bareImagePathRe.FindStringSubmatch(first)
	if m == nil || m[1] != first {
		return ""
	}
	absPath := first
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(cwd, absPath)
	}
	if _, err := os.Stat(absPath); err != nil {
		return ""
	}
	return first
}

func stripLeadingPath(content, leadPath string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(content), leadPath))
}

// processImageRefs extracts @image.png references and bare image file paths
// from input, returning cleaned text and loaded attachments.
func processImageRefs(cwd, input string) (string, []core.Attachment, error) {
	content := input
	var images []core.Attachment

	matches := imageRefPattern.FindAllStringSubmatchIndex(content, -1)
	var cleaned strings.Builder
	last := 0
	survivingText := func() string {
		if last == 0 {
			return content
		}
		cleaned.WriteString(content[last:])
		return cleaned.String()
	}
	for _, match := range matches {
		path := content[match[2]:match[3]]
		absPath := path
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(cwd, absPath)
		}
		if _, err := os.Stat(absPath); os.IsNotExist(err) {
			continue
		}
		img, err := image.Load(absPath)
		if err != nil {
			return strings.TrimSpace(survivingText()), images, fmt.Errorf("loading image %s: %w", absPath, err)
		}
		images = append(images, img)
		cleaned.WriteString(content[last:match[0]])
		last = match[1]
	}
	content = survivingText()

	bareMatches := bareImagePathRe.FindAllStringSubmatch(content, -1)
	leadPath := leadingImagePath(cwd, content)
	leadingConsumed := false
	for _, match := range bareMatches {
		path := match[1]
		absPath := path
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(cwd, absPath)
		}
		if _, err := os.Stat(absPath); os.IsNotExist(err) {
			continue
		}
		img, err := image.Load(absPath)
		if err != nil {
			if !leadingConsumed && leadPath == path {
				return stripLeadingPath(content, leadPath), images, fmt.Errorf("loading image %s: %w", absPath, err)
			}
			continue
		}
		images = append(images, img)
		if !leadingConsumed && leadPath == path {
			leadingConsumed = true
		}
	}
	if leadingConsumed {
		content = stripLeadingPath(content, leadPath)
	}

	return strings.TrimSpace(content), images, nil
}

// imageDisplay puts [Image #N] markers where references appeared in raw and
// returns attachments in that same order.
func imageDisplay(cwd, raw string, inline, files []core.Attachment) (string, []core.Attachment) {
	type imageAt struct {
		start, end int
		image      core.Attachment
		keepPath   bool
	}
	var refs []imageAt
	usedInline := make([]bool, len(inline))
	used := make([]bool, len(files))
	fileAt := func(path string) (core.Attachment, bool) {
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		for i, img := range files {
			if !used[i] && filepath.Clean(img.Path) == filepath.Clean(path) {
				used[i] = true
				return img, true
			}
		}
		return core.Attachment{}, false
	}

	for i, match := range core.InlineImageTokenRe.FindAllStringIndex(raw, -1) {
		if i < len(inline) {
			usedInline[i] = true
			refs = append(refs, imageAt{start: match[0], end: match[1], image: inline[i]})
		}
	}
	for _, match := range imageRefPattern.FindAllStringSubmatchIndex(raw, -1) {
		if img, ok := fileAt(raw[match[2]:match[3]]); ok {
			refs = append(refs, imageAt{start: match[0], end: match[1], image: img})
		}
	}
	leading := leadingImagePath(cwd, raw)
	for _, match := range bareImagePathRe.FindAllStringSubmatchIndex(raw, -1) {
		overlap := false
		for _, ref := range refs {
			if match[0] < ref.end && ref.start < match[1] {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		path := raw[match[2]:match[3]]
		if img, ok := fileAt(path); ok {
			refs = append(refs, imageAt{
				start: match[0], end: match[1], image: img,
				keepPath: path != leading || strings.TrimSpace(raw[:match[0]]) != "",
			})
		}
	}
	slices.SortFunc(refs, func(a, b imageAt) int { return a.start - b.start })
	var display strings.Builder
	ordered := make([]core.Attachment, 0, len(inline)+len(files))
	last := 0
	for _, ref := range refs {
		if ref.start < last {
			continue
		}
		display.WriteString(raw[last:ref.start])
		if ref.keepPath {
			display.WriteString(raw[ref.start:ref.end])
		}
		ordered = append(ordered, ref.image)
		fmt.Fprintf(&display, "[Image #%d]", len(ordered))
		last = ref.end
	}
	display.WriteString(raw[last:])
	for i, img := range inline {
		if !usedInline[i] {
			ordered = append(ordered, img)
		}
	}
	for i, img := range files {
		if !used[i] {
			ordered = append(ordered, img)
		}
	}
	return strings.TrimSpace(display.String()), ordered
}

// handleInitCommand implements /init [local|rules].
func handleInitCommand(cwd, args string) (string, error) {
	args = strings.TrimSpace(args)
	parts := strings.Fields(args)

	subCmd := ""
	if len(parts) > 0 && !strings.HasPrefix(parts[0], "--") {
		subCmd = strings.ToLower(parts[0])
	}

	switch subCmd {
	case "local":
		return handleInitLocal(cwd)
	case "rules":
		return handleInitRules(cwd)
	default:
		return handleInitProject(cwd)
	}
}

func handleInitProject(cwd string) (string, error) {
	root := system.ProjectRoot(cwd)
	filePath := filepath.Join(root, system.InstructionFile)
	if _, err := os.Stat(filePath); err == nil {
		return fmt.Sprintf("File already exists: %s\nUse /memory edit to modify it.", filePath), nil
	}
	if err := os.WriteFile(filePath, []byte(initProjectTemplate(root)), 0o644); err != nil {
		return "", fmt.Errorf("failed to write file %s: %w", filePath, err)
	}
	return fmt.Sprintf("Created %s\n\nEdit with: /memory edit", filePath), nil
}

func handleInitLocal(cwd string) (string, error) {
	root := system.ProjectRoot(cwd)
	filePath := filepath.Join(root, system.LocalInstructionFile)
	if _, err := os.Stat(filePath); err == nil {
		return fmt.Sprintf("File already exists: %s\nUse /memory edit local to modify it.", filePath), nil
	}
	if err := os.WriteFile(filePath, []byte(initLocalTemplate()), 0o644); err != nil {
		return "", fmt.Errorf("failed to write file %s: %w", filePath, err)
	}
	addToGitignore(root, system.LocalInstructionFile)
	return fmt.Sprintf("Created %s (added to .gitignore)\n\nEdit with: /memory edit local", filePath), nil
}

func handleInitRules(cwd string) (string, error) {
	rulesDir := filepath.Join(confdir.Dir(cwd), "rules")
	if _, err := os.Stat(rulesDir); err == nil {
		return fmt.Sprintf("Directory already exists: %s", rulesDir), nil
	}
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create directory %s: %w", rulesDir, err)
	}
	examplePath := filepath.Join(rulesDir, "example.md")
	if err := os.WriteFile(examplePath, []byte(initRulesTemplate()), 0o644); err != nil {
		return "", fmt.Errorf("failed to write example rule: %w", err)
	}
	return fmt.Sprintf("Created %s\n\nAdd .md files to this directory to define rules.\nExample created: %s", rulesDir, examplePath), nil
}

func addToGitignore(cwd, entry string) {
	gitignorePath := filepath.Join(cwd, ".gitignore")
	data, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	content := string(data)
	for line := range strings.SplitSeq(content, "\n") {
		if strings.TrimSpace(line) == entry {
			return
		}
	}
	if len(content) > 0 && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += entry + "\n"
	_ = os.WriteFile(gitignorePath, []byte(content), 0o644)
}

func initProjectTemplate(root string) string {
	projectName := filepath.Base(root)
	return fmt.Sprintf(`# AGENTS.md

This file provides guidance to San and other coding agents working in this
repository.

## Project Overview

%s - Describe what this project does.

## Build & Run

`+"`"+`bash
# Add your build commands here
`+"`"+`

## Architecture

<!-- Key directories and their purpose -->

## Key Patterns

<!-- Important conventions to follow -->
`, projectName)
}

func initLocalTemplate() string {
	return `# AGENTS.local.md

Local instructions for this project (not committed to git).

Use this file for:
- Personal notes and reminders
- Environment-specific settings
- Credentials and secrets (keep these safe!)
- Work-in-progress ideas

## Notes

<!-- Your local notes here -->
`
}

func initRulesTemplate() string {
	return `# Example Rule

This file defines specific rules for San to follow.

## Guidelines

- Add specific guidelines here
- Each rule file should focus on one topic
- Rules are loaded alphabetically by filename

## Example

<!-- Remove this example and add your actual rules -->
`
}
