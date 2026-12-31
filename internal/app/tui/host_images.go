package tui

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func (h *Host) attachPendingImage(att core.Attachment) {
	h.nextImageID++
	id := h.nextImageID
	if h.pendingImages == nil {
		h.pendingImages = make(map[int]core.Attachment)
	}
	h.pendingImages[id] = att
	token := fmt.Sprintf("[Image #%d] ", id)
	h.view.Composer.InsertText(token)
	h.redraw()
}

// pasteImageFromClipboard reads the OS clipboard: attaches an image when
// present (or a pasted image file path), otherwise falls back to pasting text.
func (h *Host) pasteImageFromClipboard() bool {
	att, text, err := image.ReadClipboardContent()
	if err != nil {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Clipboard error: %v", err))
		return true
	}
	if att != nil {
		if !h.imagesAllowed() {
			h.addAnnotation(chat.AnnotationWarning, "Image input is disabled by policy.")
			return true
		}
		h.attachPendingImage(*att)
		return true
	}
	if text == "" {
		return false
	}
	if h.pasteImageFromPath(text) {
		return true
	}
	h.view.Composer.InsertText(text)
	h.redraw()
	return true
}

// pasteImageFromPath intercepts a pasted/dragged single image file path (such
// as a Windows or WSL path with quotes or spaces) and attaches it directly.
func (h *Host) pasteImageFromPath(raw string) bool {
	if !h.imagesAllowed() {
		return false
	}
	path, ok := resolvePastedImagePath(raw, h.cwd, image.IsWSL())
	if !ok {
		return false
	}
	att, err := image.Load(path)
	if err != nil {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Image error: %v", err))
		return true
	}
	h.attachPendingImage(att)
	return true
}

func resolvePastedImagePath(raw, cwd string, wsl bool) (string, bool) {
	candidate, winDrive, ok := normalizePastedImagePath(raw, wsl)
	if !ok {
		return "", false
	}
	if path, ok := existingImageFile(candidate, cwd); ok {
		return path, true
	}
	if runtime.GOOS != "windows" && !winDrive && strings.ContainsRune(candidate, '\\') {
		unescaped := unescapePOSIXPath(candidate)
		if path, ok := existingImageFile(unescaped, cwd); ok {
			return path, true
		}
	}
	return "", false
}

func normalizePastedImagePath(raw string, wsl bool) (candidate string, winDrive bool, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", false, false
	}
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = s[1 : len(s)-1]
	}
	if len(s) >= len("file://") && strings.EqualFold(s[:len("file://")], "file://") {
		decoded, valid := parseFileURI(s)
		if !valid {
			return "", false, false
		}
		s = decoded
	}
	candidate = s
	winDrive = isWindowsDrivePath(candidate)
	if winDrive && wsl {
		drive := strings.ToLower(candidate[:1])
		rest := strings.ReplaceAll(candidate[2:], "\\", "/")
		candidate = "/mnt/" + drive + rest
	}
	if !hasSupportedImageExt(candidate) {
		return "", false, false
	}
	return candidate, winDrive, true
}

func parseFileURI(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", false
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		if len(u.Host) == 2 && isASCIIAlpha(u.Host[0]) && u.Host[1] == ':' && strings.HasPrefix(u.Path, "/") {
			return u.Host + u.Path, true
		}
		return "", false
	}
	p := u.Path
	if len(p) >= 4 && p[0] == '/' && isWindowsDrivePath(p[1:]) {
		p = p[1:]
	}
	return p, p != ""
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isWindowsDrivePath(s string) bool {
	if len(s) < 3 {
		return false
	}
	return isASCIIAlpha(s[0]) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}

func hasSupportedImageExt(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

func existingImageFile(path, cwd string) (string, bool) {
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) && cwd != "" {
		path = filepath.Join(cwd, path)
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	return path, true
}

func unescapePOSIXPath(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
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
	if !h.imagesAllowed() {
		h.clearPendingImages()
		return raw, raw, nil, true
	}
	cleaned, fileImages, err := processImageRefs(h.cwd, raw)
	if err != nil {
		h.addAnnotation(chat.AnnotationError, "Image error: "+err.Error())
		return "", "", nil, false
	}
	cleaned, inlineImages := h.extractInlinePendingImages(cleaned)
	if len(fileImages) == 0 && len(inlineImages) == 0 {
		return raw, raw, nil, true
	}
	display, attachments = imageDisplay(h.cwd, raw, inlineImages, fileImages)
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

func (h *Host) bindImageCardActions(tc *chat.ToolCall) {
	if tc == nil || tc.Name() != tool.ToolGenerateImage || h.engine == nil {
		return
	}
	tc.SetOnImageCopy(func(path string) {
		tc.SetImageCopyStatus("copying")
		go func() {
			err := image.CopyFileToClipboard(path)
			h.engine.Update(func() {
				if err != nil {
					tc.SetImageCopyStatus("error")
				} else {
					tc.SetImageCopyStatus("copied")
				}
				h.engine.RequestRender()
			})
		}()
	})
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
