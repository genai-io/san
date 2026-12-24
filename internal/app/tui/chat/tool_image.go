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
			if p, _, ok := strings.Cut(rest, " ("); ok {
				displayPath = strings.TrimSpace(p)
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
		copyFn := sanimage.CopyFileToClipboard
		if t.onImageCopy != nil {
			copyFn = t.onImageCopy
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
	t.imageSavedPath = savedPath

	var badges []string
	ar := details.AspectRatio
	if ar == "" {
		ar = in.AspectRatio
	}
	if ar != "" {
		badges = append(badges, ar)
	}
	sz := details.Size
	if sz == "" {
		sz = in.Size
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
		target := strings.TrimSpace(in.OutputPath)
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
		target := strings.TrimSpace(in.OutputPath)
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
	t.foldable = true

	var headBuilder strings.Builder
	headPrefix := th.Fg(th.Muted, icon) + " " + th.Style().Fg(th.TextBright).Bold().Render(ToolDisplayName(tool.ToolGenerateImage))
	headBuilder.WriteString(headPrefix)
	col := ansi.Width(headPrefix)

	if displayPath != "" {
		headBuilder.WriteString("  ")
		col += 2
		pathStyled := th.Style().Fg(th.Accent).Underline().Render(displayPath)
		if savedPath != "" {
			if u := launcher.FileURL(savedPath); u != "" {
				pathStyled = ansi.Hyperlink(pathStyled, u)
			}
			wPath := ansi.Width(displayPath)
			t.imageActions = append(t.imageActions, imageActionHit{
				row: 0, x0: col, x1: col + wPath, kind: imageActionOpen, path: savedPath,
			})
		}
		headBuilder.WriteString(pathStyled)
	}
	if len(badges) > 0 {
		headBuilder.WriteString(th.Fg(th.Dim, "  · "+strings.Join(badges, " · ")))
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
			meta = append(meta, details.Model)
		}
	} else if firstLine, _, _ := strings.Cut(strings.TrimSpace(t.resultData.Content), "\n"); firstLine != "" {
		// Replayed session fallback: extract parenthetical metadata if present.
		if _, after, ok := strings.Cut(firstLine, " ("); ok {
			meta = append(meta, strings.TrimSuffix(after, ")"))
		}
	}

	var sub strings.Builder
	subPrefix := th.Fg(th.Dim, "  └ ")
	sub.WriteString(subPrefix)
	subCol := ansi.Width(subPrefix)

	if len(meta) > 0 {
		metaText := strings.Join(meta, " · ")
		sub.WriteString(th.Fg(th.Dim, metaText))
		subCol += ansi.Width(metaText)
	}

	if savedPath != "" {
		if len(meta) > 0 {
			sep := "  ·  "
			sub.WriteString(th.Fg(th.Dim, sep))
			subCol += ansi.Width(sep)
		}

		addAction := func(label string, style theme.Style, kind imageActionKind, needSep bool) {
			if needSep {
				sub.WriteString(th.Fg(th.Dim, " · "))
				subCol += 3
			}
			wLbl := ansi.Width(label)
			t.imageActions = append(t.imageActions, imageActionHit{
				row: 1, x0: subCol, x1: subCol + wLbl, kind: kind, path: savedPath,
			})
			sub.WriteString(style.Render(label))
			subCol += wLbl
		}

		actionStyle := th.Style().Fg(th.Accent)
		addAction("Open", actionStyle, imageActionOpen, false)
		addAction(launcher.FileManagerLabel(), actionStyle, imageActionReveal, true)

		copyLabel := "Copy"
		copyStyle := actionStyle
		switch t.imageCopyStatus {
		case "copied":
			copyLabel = "✓ Copied"
			copyStyle = th.Style().Fg(th.Success)
		case "error":
			copyLabel = "✗ Copy failed"
			copyStyle = th.Style().Fg(th.Error)
		}
		addAction(copyLabel, copyStyle, imageActionCopy, true)
	}
	rows = append(rows, sub.String())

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
