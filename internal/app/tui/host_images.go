package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/input"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// pasteImageFromClipboard reads an image from the OS clipboard, stores it as a
// pending attachment, and inserts an inline [Image #N] token into the composer.
func (h *Host) pasteImageFromClipboard() bool {
	att, err := image.ReadClipboard()
	if err != nil {
		h.addNotice(chat.NoticeWarning, fmt.Sprintf("Clipboard image error: %v", err))
		return true
	}
	if att == nil {
		return false
	}
	h.nextImageID++
	id := h.nextImageID
	if h.pendingImages == nil {
		h.pendingImages = make(map[int]core.Attachment)
	}
	h.pendingImages[id] = *att
	token := fmt.Sprintf("[Image #%d] ", id)
	h.layout.Composer.InsertText(token)
	h.showToast(fmt.Sprintf("Pasted image #%d", id))
	return true
}

func (h *Host) clearPendingImages() {
	clear(h.pendingImages)
	h.nextImageID = 0
}

// capturePendingImages moves any [Image #N] attachments referenced in text out
// of h.pendingImages so they survive composer clears while the prompt is queued.
func (h *Host) capturePendingImages(text string) map[int]core.Attachment {
	if len(h.pendingImages) == 0 {
		return nil
	}
	matches := core.InlineImageTokenRe.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	var out map[int]core.Attachment
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		id, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if att, ok := h.pendingImages[id]; ok {
			if out == nil {
				out = make(map[int]core.Attachment)
			}
			out[id] = att
			delete(h.pendingImages, id)
		}
	}
	return out
}

func (h *Host) restoreQueuedImages(captured map[int]core.Attachment) {
	if len(captured) == 0 {
		return
	}
	if h.pendingImages == nil {
		h.pendingImages = make(map[int]core.Attachment, len(captured))
	}
	for id, att := range captured {
		h.pendingImages[id] = att
		if id > h.nextImageID {
			h.nextImageID = id
		}
	}
}

// extractInlinePendingImages extracts [Image #N] tokens referenced in content,
// returning the cleaned content and matched pending attachments in order.
func (h *Host) extractInlinePendingImages(content string) (string, []core.Attachment) {
	if len(h.pendingImages) == 0 {
		return content, nil
	}
	matches := core.InlineImageTokenRe.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return content, nil
	}
	var out []core.Attachment
	seen := make(map[int]bool, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		id, err := strconv.Atoi(m[1])
		if err != nil || seen[id] {
			continue
		}
		if att, ok := h.pendingImages[id]; ok {
			out = append(out, att)
			seen[id] = true
			delete(h.pendingImages, id)
		}
	}
	cleaned := strings.TrimSpace(core.InlineImageTokenRe.ReplaceAllString(content, ""))
	return cleaned, out
}

// resolveUserImages parses @path / bare image paths and inline clipboard tokens
// into model content, display content, and ordered attachments.
func (h *Host) resolveUserImages(raw string) (content, display string, attachments []core.Attachment, ok bool) {
	cleaned, fileImages, err := input.ProcessImageRefs(h.cwd, raw)
	if err != nil {
		h.addNotice(chat.NoticeError, "Image error: "+err.Error())
		return "", "", nil, false
	}
	cleaned, inlineImages := h.extractInlinePendingImages(cleaned)
	if len(fileImages) == 0 && len(inlineImages) == 0 {
		return raw, raw, nil, true
	}
	display, attachments = input.ImageDisplay(h.cwd, raw, inlineImages, fileImages)
	content = h.describeImages(cleaned, attachments)
	return content, display, attachments, true
}

// describeImages preserves inspectable source paths alongside image attachments
// so they survive compaction and can be inspected by text-only models.
func (h *Host) describeImages(content string, images []core.Attachment) string {
	if len(images) == 0 {
		return content
	}
	modelID := ""
	if h.currentModel != nil {
		modelID = h.currentModel.ModelID
	}
	vision := llm.SupportsImages(h.provider, modelID)
	var sb strings.Builder
	if content != "" {
		sb.WriteString(content)
		sb.WriteString("\n\n")
	}
	if !vision {
		sb.WriteString("[Attached image(s) — this model cannot view images directly. The files are on disk; use an available tool (e.g. an MCP image-description tool) to inspect them if you need their contents.]\n")
	}
	var imagesDir string
	for i, img := range images {
		path := img.Path
		if path == "" {
			if imagesDir == "" && h.session != nil {
				imagesDir, _ = h.session.ImagesDir(context.Background())
			}
			if imagesDir != "" {
				path, _ = image.EnsureFilePath(img, imagesDir)
			}
		}
		if path == "" {
			path = "file unavailable"
		}
		fmt.Fprintf(&sb, "[Image #%d: %s]\n", i+1, path)
	}
	return strings.TrimSpace(sb.String())
}

func attachmentsToAIImages(atts []core.Attachment) []ai.Image {
	if len(atts) == 0 {
		return nil
	}
	out := make([]ai.Image, 0, len(atts))
	for _, att := range atts {
		im := att.Image
		if im.FileName == "" {
			im.FileName = att.Path
		}
		out = append(out, im)
	}
	return out
}
