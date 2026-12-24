package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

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

func (t *ToolCall) renderImageGenCall(ctx tui.RenderContext, th *theme.Theme, width int) []string {
	in := parseImageGenInput(t.call.Input)
	var details toolresult.ImageGenDetails
	hasDetails := false
	if t.resultData != nil {
		if d, ok := t.resultData.Details.(toolresult.ImageGenDetails); ok {
			details = d
			hasDetails = true
		}
	}

	// Build concise header label: target path (when known) or prompt snippet.
	labelTarget := strings.TrimSpace(details.DisplayPath)
	if labelTarget == "" {
		labelTarget = strings.TrimSpace(in.OutputPath)
	}
	if labelTarget == "" {
		prompt := strings.Join(strings.Fields(strings.TrimSpace(in.Prompt)), " ")
		if prompt != "" {
			labelTarget = fmt.Sprintf("%q", TruncateText(prompt, 44))
		}
	}

	headerLabel := ToolDisplayName(tool.ToolGenerateImage)
	if labelTarget != "" {
		headerLabel = fmt.Sprintf("%s(%s)", headerLabel, labelTarget)
	}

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

	var headerDetail string
	if len(badges) > 0 {
		headerDetail = th.Fg(th.Dim, " · "+strings.Join(badges, " · "))
	}
	if t.resultData == nil {
		headerDetail += t.runningDetail(th)
	}

	icon := t.callIcon(th)
	if t.resultData != nil && t.resultData.IsError {
		t.foldable = true
		head := renderCompactToolRow(th, headerLabel, th.Fg(th.Error, " · failed"), width, icon)
		rows := []string{head}
		rows = append(rows, renderNestedFailureLines(th, *t.resultData, width)...)
		return rows
	}

	head := renderCompactToolRow(th, headerLabel, headerDetail, width, icon)
	if t.resultData == nil {
		return []string{head}
	}

	t.foldable = true
	rows := []string{head}

	// Build polished receipt line with clickable OSC-8 file:// path.
	if hasDetails && details.Path != "" {
		dispPath := details.DisplayPath
		if dispPath == "" {
			dispPath = details.Path
		}
		pathStyled := th.Style().Fg(th.Accent).Underline().Render(dispPath)
		if fileURL := launcher.FileURL(details.Path); fileURL != "" {
			pathStyled = ansi.Hyperlink(pathStyled, fileURL)
		}

		var meta []string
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

		receipt := th.Fg(th.Dim, "  ⎿  Saved ") + pathStyled
		if len(meta) > 0 {
			receipt += th.Fg(th.Dim, " · "+strings.Join(meta, " · "))
		}
		rows = append(rows, receipt)
	} else if firstLine, _, _ := strings.Cut(strings.TrimSpace(t.resultData.Content), "\n"); firstLine != "" {
		// Replay path when typed Details are absent (e.g. resumed session).
		rows = append(rows, th.Fg(th.Dim, "  ⎿  "+TruncateText(firstLine, max(1, width-5))))
	}

	if ctx.ImageProtocol == ansi.ImageProtocolNone && len(t.images) > 0 {
		rows = append(rows, th.Fg(th.Dim, "     Click path to open full image (or use /export / san inspector)"))
	}

	if t.expanded {
		dimStyle := th.Style().Fg(th.Dim)
		prompt := details.Prompt
		if prompt == "" {
			prompt = in.Prompt
		}
		if strings.TrimSpace(prompt) != "" {
			rows = append(rows, renderGutteredLines("     Prompt: ", "             ", dimStyle, strings.TrimSpace(prompt), width)...)
		}
		refs := details.ReferencePaths
		if len(refs) == 0 {
			refs = in.ReferenceImages
		}
		if len(refs) > 0 {
			rows = append(rows, renderGutteredLines("     Refs:   ", "             ", dimStyle, strings.Join(refs, ", "), width)...)
		}
		if strings.TrimSpace(details.RevisedPrompt) != "" {
			rows = append(rows, renderGutteredLines("     Note:   ", "             ", dimStyle, strings.TrimSpace(details.RevisedPrompt), width)...)
		}
	}

	return rows
}
