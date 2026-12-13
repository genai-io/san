package chat

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"strings"

	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/genai-io/sdk-go/pkg/ai"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// MaxInlineImageCols bounds inline preview width so images fit cleanly
	// without overwhelming wide terminals or wrapping on moderate resizes.
	MaxInlineImageCols = 60
	// MaxInlineImageRows bounds inline preview height in terminal rows.
	MaxInlineImageRows = 16

	maxInlineImagePixels = 20 * 1000 * 1000
	kittyMaxChunkSize    = 4096
)

// ImageProtocol identifies the terminal inline graphics protocol to use.
type ImageProtocol int

const (
	ImageProtocolNone ImageProtocol = iota
	// ImageProtocolKitty uses Kitty Unicode placeholders (a=T,U=1 + U+10EEEE),
	// which flow natively through ultraviolet's cell-grid renderer and scrollback.
	ImageProtocolKitty
)

// ImagePreviewFunc looks up a pre-encoded terminal placeholder grid for img at
// the given terminal width, returning "" when inline previews are unavailable.
type ImagePreviewFunc func(img ai.Image, width int) string

// DetectImageProtocol inspects terminal environment variables and returns
// ImageProtocolKitty only for terminals known to support Kitty Unicode
// placeholders (Kitty and Ghostty), degrading to ImageProtocolNone elsewhere.
func DetectImageProtocol(getenv func(string) string) ImageProtocol {
	if getenv == nil {
		return ImageProtocolNone
	}
	if getenv("NO_COLOR") != "" || strings.EqualFold(getenv("TERM"), "dumb") {
		return ImageProtocolNone
	}
	if override := strings.ToLower(strings.TrimSpace(getenv("SAN_IMAGE_PROTOCOL"))); override != "" {
		switch override {
		case "kitty":
			return ImageProtocolKitty
		case "none", "0", "off", "false":
			return ImageProtocolNone
		}
	}

	term := strings.ToLower(getenv("TERM"))
	if getenv("TMUX") != "" || strings.HasPrefix(term, "tmux") {
		return ImageProtocolNone
	}
	if getenv("STY") != "" || strings.HasPrefix(term, "screen") {
		return ImageProtocolNone
	}

	termProgram := strings.ToLower(getenv("TERM_PROGRAM"))
	if getenv("KITTY_WINDOW_ID") != "" || term == "xterm-kitty" || termProgram == "kitty" {
		return ImageProtocolKitty
	}
	if getenv("GHOSTTY_RESOURCES_DIR") != "" || strings.Contains(term, "ghostty") || termProgram == "ghostty" {
		return ImageProtocolKitty
	}
	return ImageProtocolNone
}

// EncodeKittyInlineImage prepares a Kitty virtual placement (a=T,f=100,U=1,q=2)
// and its matching Unicode placeholder cell grid for img. id must be a non-zero
// 24-bit integer (1..0xFFFFFF) so it fits in a truecolor RGB foreground value.
func EncodeKittyInlineImage(img ai.Image, id uint32, maxCols, maxRows int) (transmitSeq, placeholderGrid string, cols, rows int, ok bool) {
	if id == 0 || id > 0xFFFFFF || img.Data == "" || maxCols <= 0 || maxRows <= 0 {
		return "", "", 0, 0, false
	}
	raw, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil || len(raw) == 0 {
		return "", "", 0, 0, false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxInlineImagePixels {
		return "", "", 0, 0, false
	}

	cols, rows = inlineImageCells(cfg.Width, cfg.Height, maxCols, maxRows)
	pngBytes, err := encodeKittyPNG(raw, format, cfg.Width, cfg.Height, cols, rows)
	if err != nil || len(pngBytes) == 0 {
		return "", "", 0, 0, false
	}

	transmitSeq = encodeKittyTransmit(pngBytes, id, cols, rows)
	placeholderGrid = buildKittyPlaceholderGrid(id, cols, rows)
	return transmitSeq, placeholderGrid, cols, rows, true
}

func inlineImageCells(imgW, imgH, maxCols, maxRows int) (cols, rows int) {
	maxCols = min(maxCols, MaxInlineImageCols)
	maxRows = min(maxRows, MaxInlineImageRows)

	// Avoid upscaling tiny icons beyond roughly 1:1 cell width (~9px per cell).
	nativeCols := max(1, (imgW+8)/9)
	cols = min(maxCols, nativeCols)

	// Terminal cells are roughly 1:2 (width:height).
	const cellAspect = 0.5
	rows = max(1, int(math.Round(float64(cols)*float64(imgH)/float64(imgW)*cellAspect)))
	if rows > maxRows {
		rows = maxRows
		cols = max(1, int(math.Round(float64(rows)*float64(imgW)/float64(imgH)/cellAspect)))
		cols = min(cols, maxCols)
	}
	return cols, rows
}

func encodeKittyPNG(raw []byte, format string, imgW, imgH, cols, rows int) ([]byte, error) {
	// Target ~2x Retina pixel density for crisp thumbnails with small payloads.
	maxPxW := max(1, min(imgW, cols*20))
	maxPxH := max(1, min(imgH, rows*40))
	if format == "png" && imgW <= maxPxW && imgH <= maxPxH && len(raw) <= 512*1024 {
		return raw, nil
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var out image.Image = src
	if imgW > maxPxW || imgH > maxPxH {
		scale := math.Min(float64(maxPxW)/float64(imgW), float64(maxPxH)/float64(imgH))
		dstW := max(1, int(math.Round(float64(imgW)*scale)))
		dstH := max(1, int(math.Round(float64(imgH)*scale)))
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
		out = dst
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeKittyTransmit(pngBytes []byte, id uint32, cols, rows int) string {
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	var sb strings.Builder
	sb.Grow(len(b64) + 128)
	for offset := 0; offset < len(b64); offset += kittyMaxChunkSize {
		end := min(offset+kittyMaxChunkSize, len(b64))
		more := 0
		if end < len(b64) {
			more = 1
		}
		if offset == 0 {
			fmt.Fprintf(&sb, "\x1b_Ga=T,f=100,t=d,U=1,q=2,i=%d,c=%d,r=%d,m=%d;%s\x1b\\",
				id, cols, rows, more, b64[offset:end])
		} else {
			fmt.Fprintf(&sb, "\x1b_Gm=%d;%s\x1b\\", more, b64[offset:end])
		}
	}
	return sb.String()
}

func buildKittyPlaceholderGrid(id uint32, cols, rows int) string {
	r := byte((id >> 16) & 0xFF)
	g := byte((id >> 8) & 0xFF)
	b := byte(id & 0xFF)
	fg := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r, g, b)

	var sb strings.Builder
	for row := range rows {
		rowMark := kitty.Diacritic(row)
		sb.WriteString("  ")
		sb.WriteString(fg)
		for col := range cols {
			sb.WriteRune(kitty.Placeholder)
			sb.WriteRune(rowMark)
			sb.WriteRune(kitty.Diacritic(col))
		}
		sb.WriteString("\x1b[39m\n")
	}
	return sb.String()
}

func extractResultImages(content ai.Content) []ai.Image {
	var images []ai.Image
	for _, block := range content {
		if block.Type == ai.BlockImage && block.Image != nil && block.Image.Data != "" {
			images = append(images, *block.Image)
		}
	}
	return images
}

func renderToolResultImages(images []ai.Image, preview ImagePreviewFunc, width int) string {
	if preview == nil || len(images) == 0 {
		return ""
	}
	var sb strings.Builder
	emitted := 0
	for _, img := range images {
		grid := preview(img, width)
		if grid == "" {
			continue
		}
		if emitted > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(grid)
		emitted++
	}
	return sb.String()
}
