package chat

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/widget"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxInlineImageCols   = 60
	maxInlineImageRows   = 16
	maxInlineImagePixels = 20 * 1000 * 1000
	maxThumbnailDimPx    = 1200 // Retina-density cap (~60 cells * 20px/cell)
)

// ExtractContentImages extracts all inline image blocks from a tool result or
// message content payload.
func ExtractContentImages(content ai.Content) []ai.Image {
	var imgs []ai.Image
	for _, blk := range content {
		if blk.Type == ai.BlockImage && blk.Image != nil && blk.Image.Data != "" {
			imgs = append(imgs, *blk.Image)
		}
	}
	return imgs
}

// NewInlineImage builds a native tui-go widget.Image for an ai.Image with
// WebP/JPEG/GIF decoding and Retina-density PNG downscaling for Kitty terminals.
func NewInlineImage(img ai.Image, indent string) *widget.Image {
	raw, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil || len(raw) == 0 {
		return nil
	}
	return widget.NewImage(raw, widget.ImageOptions{
		Filename:   img.FileName,
		MIMEType:   img.MediaType,
		Indent:     indent,
		MaxWidth:   maxInlineImageCols,
		MaxHeight:  maxInlineImageRows,
		CellSize:   ansi.DefaultCellSize,
		Transcoder: transcodeImageToPNG,
	})
}

func transcodeImageToPNG(raw []byte, _ string) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, errors.New("unsupported or invalid image")
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxInlineImagePixels {
		return nil, errors.New("image exceeds pixel limit")
	}
	// Already a reasonably sized PNG: transmit directly without re-encoding.
	if format == "png" && cfg.Width <= maxThumbnailDimPx && cfg.Height <= maxThumbnailDimPx {
		return raw, nil
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > maxThumbnailDimPx || h > maxThumbnailDimPx {
		if w >= h {
			h = max(1, h*maxThumbnailDimPx/w)
			w = maxThumbnailDimPx
		} else {
			w = max(1, w*maxThumbnailDimPx/h)
			h = maxThumbnailDimPx
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
		src = dst
	}
	var out bytes.Buffer
	if err := png.Encode(&out, src); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
