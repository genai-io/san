package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	sanimage "github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type imageActionKind uint8

const (
	imageActionOpen imageActionKind = iota + 1
	imageActionReveal
	imageActionCopy
)

type imageActionHit struct {
	row  int
	x0   int
	x1   int
	kind imageActionKind
	path string
}

type imageGenInput struct {
	Prompt          string   `json:"prompt"`
	OutputPath      string   `json:"output_path"`
	AspectRatio     string   `json:"aspect_ratio"`
	Size            string   `json:"size"`
	Quality         string   `json:"quality"`
	Model           string   `json:"model"`
	ReferenceImages []string `json:"reference_images"`
}

func parseImageGenInput(raw string) imageGenInput {
	var in imageGenInput
	_ = json.Unmarshal([]byte(raw), &in)
	return in
}

// extractSavedImagePath recovers the saved file path from GenerateImage's
// text output when typed Details are unavailable (e.g. after /resume).
func extractSavedImagePath(content string) (fullPath, displayPath string) {
	for line := range strings.SplitSeq(strings.TrimSpace(content), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "Full path: "); ok {
			fullPath = strings.TrimSpace(rest)
		} else if rest, ok := strings.CutPrefix(line, "Generated image saved to "); ok {
			if idx := strings.LastIndex(rest, " ("); idx >= 0 {
				displayPath = strings.TrimSpace(rest[:idx])
			} else {
				displayPath = strings.TrimSpace(rest)
			}
		}
	}
	if fullPath == "" {
		fullPath = displayPath
	}
	if displayPath == "" {
		displayPath = fullPath
	}
	return fullPath, displayPath
}

func truncatePathTail(path string, maxW int) string {
	if maxW <= 0 || ansi.Width(path) <= maxW {
		return path
	}
	if maxW <= 3 {
		return ansi.Truncate(path, maxW, "…")
	}
	runes := []rune(path)
	budget := maxW - 1 // reserve 1 cell for leading "…"
	used := 0
	start := len(runes)
	for i := len(runes) - 1; i >= 0; i-- {
		rw := ansi.Width(string(runes[i]))
		if used+rw > budget {
			break
		}
		used += rw
		start = i
	}
	if start >= len(runes) {
		return "…"
	}
	return "…" + string(runes[start:])
}

func (t *ToolCall) handleImageCardClick(e tui.MouseEvent) bool {
	if (e.Button != tui.MouseNone && e.Button != tui.MouseLeft) || e.Y < 0 {
		return false
	}
	for _, hit := range t.imageActions {
		if e.Y == hit.row && e.X >= hit.x0 && e.X < hit.x1 {
			t.runImageAction(hit.kind, hit.path)
			return true
		}
	}
	// Clicking directly on the inline image reveals it in Finder / File Manager.
	if t.imageSavedPath != "" && t.imageStartRow >= 0 && e.Y >= t.imageStartRow && e.Y < t.imageEndRow {
		t.runImageAction(imageActionReveal, t.imageSavedPath)
		return true
	}
	return false
}

func (t *ToolCall) runImageAction(kind imageActionKind, path string) {
	if path == "" {
		return
	}
	switch kind {
	case imageActionOpen:
		if t.onImageOpen != nil {
			_ = t.onImageOpen(path)
			return
		}
		if u := launcher.FileURL(path); u != "" {
			_ = launcher.OpenURL(u)
		}
	case imageActionReveal:
		if t.onImageReveal != nil {
			_ = t.onImageReveal(path)
			return
		}
		_ = launcher.RevealInFileManager(path)
	case imageActionCopy:
		if t.imageCopyStatus == "copying" {
			return
		}
		copyFn := sanimage.CopyFileToClipboard
		if t.onImageCopy != nil {
			copyFn = t.onImageCopy
		}
		if t.onAsync != nil {
			t.imageCopyStatus = "copying"
			t.Changed()
			dispatch := t.onAsync
			go func() {
				err := copyFn(path)
				dispatch(func() {
					if err != nil {
						t.imageCopyStatus = "error"
					} else {
						t.imageCopyStatus = "copied"
					}
					t.Changed()
				})
			}()
			return
		}
		if err := copyFn(path); err != nil {
			t.imageCopyStatus = "error"
		} else {
			t.imageCopyStatus = "copied"
		}
		t.Changed()
	}
}

func (t *ToolCall) renderImageGenCall(ctx tui.RenderContext, th *theme.Theme, width int) []string {
	t.imageActions = t.imageActions[:0]
	t.imageSavedPath = ""

	in := parseImageGenInput(t.call.Input)
	var details toolresult.ImageGenDetails
	hasDetails := false
	if t.resultData != nil {
		if d, ok := t.resultData.Details.(toolresult.ImageGenDetails); ok {
			details = d
			hasDetails = true
		}
	}

	savedPath := details.Path
	displayPath := details.DisplayPath
	if savedPath == "" && t.resultData != nil && !t.resultData.IsError {
		savedPath, displayPath = extractSavedImagePath(t.resultData.Content)
	}
	if displayPath == "" {
		displayPath = savedPath
	}
	displayPath = sanitizeSingleLine(ansi.Strip(displayPath))
	t.imageSavedPath = savedPath

	var badges []string
	ar := sanitizeSingleLine(ansi.Strip(details.AspectRatio))
	if ar == "" {
		ar = sanitizeSingleLine(ansi.Strip(in.AspectRatio))
	}
	if ar != "" {
		badges = append(badges, ar)
	}
	sz := sanitizeSingleLine(ansi.Strip(details.Size))
	if sz == "" {
		sz = sanitizeSingleLine(ansi.Strip(in.Size))
	}
	if sz != "" {
		badges = append(badges, sz)
	}
	refCount := len(details.ReferencePaths)
	if refCount == 0 {
		refCount = len(in.ReferenceImages)
	}
	if refCount == 1 {
		badges = append(badges, "1 ref")
	} else if refCount > 1 {
		badges = append(badges, fmt.Sprintf("%d refs", refCount))
	}

	icon := t.callIcon(th)
	if t.resultData != nil && t.resultData.IsError {
		t.foldable = true
		target := sanitizeSingleLine(ansi.Strip(strings.TrimSpace(in.OutputPath)))
		if target == "" {
			if p := strings.Join(strings.Fields(strings.TrimSpace(in.Prompt)), " "); p != "" {
				target = fmt.Sprintf("%q", TruncateText(p, 44))
			}
		}
		label := ToolDisplayName(tool.ToolGenerateImage)
		if target != "" {
			label = fmt.Sprintf("%s(%s)", label, target)
		}
		head := renderCompactToolRow(th, label, th.Fg(th.Error, " · failed"), width, icon)
		rows := []string{head}
		rows = append(rows, renderNestedFailureLines(th, *t.resultData, width)...)
		return rows
	}

	// Running state: show target path or prompt snippet + badges + elapsed timer.
	if t.resultData == nil {
		target := sanitizeSingleLine(ansi.Strip(strings.TrimSpace(in.OutputPath)))
		if target == "" {
			if p := strings.Join(strings.Fields(strings.TrimSpace(in.Prompt)), " "); p != "" {
				target = fmt.Sprintf("%q", TruncateText(p, 44))
			}
		}
		label := ToolDisplayName(tool.ToolGenerateImage)
		if target != "" {
			label = fmt.Sprintf("%s(%s)", label, target)
		}
		var detail string
		if len(badges) > 0 {
			detail = th.Fg(th.Dim, " · "+strings.Join(badges, " · "))
		}
		detail += t.runningDetail(th)
		return []string{renderCompactToolRow(th, label, detail, width, icon)}
	}

	// Completed state:
	//   ● GenerateImage  tmp/fox.png  · 16:9
	//     └ 1344×768 PNG · 1.5 MB · gemini-2.5-flash-image · Open · Finder · Copy
	// Keep row 0 and the action row strictly within width so ToolCall.Render
	// never hard-wraps them and shifts click hitboxes.
	t.foldable = true

	var headBuilder strings.Builder
	headPrefix := th.Fg(th.Muted, icon) + " " + th.Style().Fg(th.TextBright).Bold().Render(ToolDisplayName(tool.ToolGenerateImage))
	headBuilder.WriteString(headPrefix)
	col := ansi.Width(headPrefix)

	badgeSuffix := ""
	if len(badges) > 0 {
		badgeSuffix = "  · " + strings.Join(badges, " · ")
	}
	badgeW := ansi.Width(badgeSuffix)

	if displayPath != "" {
		renderedPath := displayPath
		if width > 0 {
			availWithBadges := width - col - 2 - badgeW
			availNoBadges := width - col - 2
			switch {
			case availWithBadges >= ansi.Width(renderedPath):
				// Everything fits without truncation.
			case availWithBadges >= 12:
				renderedPath = truncatePathTail(renderedPath, availWithBadges)
			case availNoBadges >= 4:
				badgeSuffix = ""
				badgeW = 0
				renderedPath = truncatePathTail(renderedPath, availNoBadges)
			default:
				renderedPath = ""
				badgeSuffix = ""
				badgeW = 0
			}
		}
		if renderedPath != "" {
			headBuilder.WriteString("  ")
			col += 2
			pathStyled := th.Style().Fg(th.Accent).Underline().Render(renderedPath)
			if savedPath != "" {
				if u := launcher.FileURL(savedPath); u != "" {
					pathStyled = ansi.Hyperlink(pathStyled, u)
				}
				wPath := ansi.Width(renderedPath)
				t.imageActions = append(t.imageActions, imageActionHit{
					row: 0, x0: col, x1: col + wPath, kind: imageActionOpen, path: savedPath,
				})
			}
			headBuilder.WriteString(pathStyled)
			col += ansi.Width(renderedPath)
		}
	}
	if badgeSuffix != "" && (width <= 0 || col+badgeW <= width) {
		headBuilder.WriteString(th.Fg(th.Dim, badgeSuffix))
	}
	rows := []string{headBuilder.String()}

	// Row 1: compact metadata + clickable Open · Finder · Copy actions.
	var meta []string
	if hasDetails {
		if details.Width > 0 && details.Height > 0 {
			formatLabel := strings.ToUpper(strings.TrimPrefix(details.MediaType, "image/"))
			if formatLabel != "" {
				meta = append(meta, fmt.Sprintf("%d×%d %s", details.Width, details.Height, formatLabel))
			} else {
				meta = append(meta, fmt.Sprintf("%d×%d", details.Width, details.Height))
			}
		}
		if details.Bytes > 0 {
			meta = append(meta, toolresult.FormatSize(details.Bytes))
		}
		if details.Model != "" {
			meta = append(meta, sanitizeSingleLine(ansi.Strip(details.Model)))
		}
	} else if firstLine, _, _ := strings.Cut(strings.TrimSpace(t.resultData.Content), "\n"); firstLine != "" {
		// Replayed session fallback: extract parenthetical metadata if present.
		if idx := strings.LastIndex(firstLine, " ("); idx >= 0 {
			meta = append(meta, sanitizeSingleLine(ansi.Strip(strings.TrimSuffix(firstLine[idx+2:], ")"))))
		}
	}

	type actionSpec struct {
		label string
		style theme.Style
		kind  imageActionKind
	}
	var actions []actionSpec
	if savedPath != "" {
		actionStyle := th.Style().Fg(th.Accent)
		copyLabel := "Copy"
		copyStyle := actionStyle
		switch t.imageCopyStatus {
		case "copying":
			copyLabel = "Copying…"
			copyStyle = th.Style().Fg(th.Dim)
		case "copied":
			copyLabel = "✓ Copied"
			copyStyle = th.Style().Fg(th.Success)
		case "error":
			copyLabel = "✗ Copy failed"
			copyStyle = th.Style().Fg(th.Error)
		}
		actions = []actionSpec{
			{label: "Open", style: actionStyle, kind: imageActionOpen},
			{label: launcher.FileManagerLabel(), style: actionStyle, kind: imageActionReveal},
			{label: copyLabel, style: copyStyle, kind: imageActionCopy},
		}
	}
	actionsW := 0
	for i, a := range actions {
		if i > 0 {
			actionsW += 3 // " · "
		}
		actionsW += ansi.Width(a.label)
	}

	renderActions := func(b *strings.Builder, rowIdx, startCol int) {
		col := startCol
		for i, a := range actions {
			if i > 0 {
				b.WriteString(th.Fg(th.Dim, " · "))
				col += 3
			}
			wLbl := ansi.Width(a.label)
			if width <= 0 || col+wLbl <= width {
				t.imageActions = append(t.imageActions, imageActionHit{
					row: rowIdx, x0: col, x1: col + wLbl, kind: a.kind, path: savedPath,
				})
			}
			b.WriteString(a.style.Render(a.label))
			col += wLbl
		}
	}

	metaText := strings.Join(meta, " · ")
	subPrefix := th.Fg(th.Dim, "  └ ")
	subPrefixW := ansi.Width(subPrefix)
	const metaActionSep = "  ·  "
	sepW := ansi.Width(metaActionSep)

	splitActionsRow := false
	if len(actions) > 0 && metaText != "" && width > 0 {
		availMeta := width - subPrefixW - sepW - actionsW
		if availMeta < ansi.Width(metaText) {
			if availMeta >= 14 {
				metaText = ansi.Truncate(metaText, availMeta, "…")
			} else {
				splitActionsRow = true
			}
		}
	} else if len(actions) == 0 && metaText != "" && width > 0 {
		if availMeta := width - subPrefixW; availMeta > 0 && ansi.Width(metaText) > availMeta {
			metaText = ansi.Truncate(metaText, availMeta, "…")
		}
	}

	if splitActionsRow {
		metaRowText := metaText
		if avail := width - subPrefixW; avail > 0 && ansi.Width(metaRowText) > avail {
			metaRowText = ansi.Truncate(metaRowText, avail, "…")
		}
		rows = append(rows, subPrefix+th.Fg(th.Dim, metaRowText))

		var actRow strings.Builder
		actIndent := "    "
		actRow.WriteString(actIndent)
		renderActions(&actRow, len(rows), ansi.Width(actIndent))
		rows = append(rows, actRow.String())
	} else {
		var sub strings.Builder
		sub.WriteString(subPrefix)
		subCol := subPrefixW
		if metaText != "" {
			sub.WriteString(th.Fg(th.Dim, metaText))
			subCol += ansi.Width(metaText)
		}
		if len(actions) > 0 {
			if metaText != "" {
				sub.WriteString(th.Fg(th.Dim, metaActionSep))
				subCol += sepW
			}
			renderActions(&sub, len(rows), subCol)
		}
		rows = append(rows, sub.String())
	}

	if ctx.ImageProtocol == ansi.ImageProtocolNone && len(t.images) > 0 && savedPath != "" {
		rows = append(rows, th.Fg(th.Dim, "    Click Open / "+launcher.FileManagerLabel()+" / Copy above (or run /export)"))
	}

	if t.expanded {
		dimStyle := th.Style().Fg(th.Dim)
		prompt := details.Prompt
		if prompt == "" {
			prompt = in.Prompt
		}
		if strings.TrimSpace(prompt) != "" {
			rows = append(rows, renderGutteredLines("    Prompt: ", "            ", dimStyle, strings.TrimSpace(prompt), width)...)
		}
		refs := details.ReferencePaths
		if len(refs) == 0 {
			refs = in.ReferenceImages
		}
		if len(refs) > 0 {
			rows = append(rows, renderGutteredLines("    Refs:   ", "            ", dimStyle, strings.Join(refs, ", "), width)...)
		}
		if strings.TrimSpace(details.RevisedPrompt) != "" {
			rows = append(rows, renderGutteredLines("    Note:   ", "            ", dimStyle, strings.TrimSpace(details.RevisedPrompt), width)...)
		}
	}

	return rows
}
