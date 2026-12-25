package mcp

import (
	"bytes"
	"encoding/base64"
	stdimage "image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func testPNGData(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 12, G: 180, B: 220, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestBuildAgentContentPreservesTextAndImagesInOrder(t *testing.T) {
	pngB64 := testPNGData(t)
	blocks := buildAgentContent([]ToolResultContent{
		{Type: "text", Text: "Generated preview"},
		{Type: "image", Data: pngB64, MimeType: "image/png"},
		{Type: "text", Text: "Saved to /tmp/out.png"},
	})

	if len(blocks) != 3 {
		t.Fatalf("len(blocks) = %d, want 3: %+v", len(blocks), blocks)
	}
	if blocks[0].Type != ai.BlockText || blocks[0].Text != "Generated preview" {
		t.Fatalf("block[0] = %+v, want text", blocks[0])
	}
	if blocks[1].Type != ai.BlockImage || blocks[1].Image == nil || blocks[1].Image.MediaType != "image/png" || blocks[1].Image.Data == "" {
		t.Fatalf("block[1] = %+v, want png image block", blocks[1])
	}
	if blocks[2].Type != ai.BlockText || blocks[2].Text != "Saved to /tmp/out.png" {
		t.Fatalf("block[2] = %+v, want trailing text", blocks[2])
	}
}

func TestBuildAgentContentOmitsCorruptImageWithoutFailingText(t *testing.T) {
	blocks := buildAgentContent([]ToolResultContent{
		{Type: "text", Text: "before"},
		{Type: "image", Data: base64.StdEncoding.EncodeToString([]byte("<svg/>")), MimeType: "image/svg+xml"},
		{Type: "text", Text: "after"},
	})

	if blocks.HasImages() {
		t.Fatalf("corrupt/SVG image should be omitted, got %+v", blocks)
	}
	text := blocks.Text()
	if !strings.Contains(text, "before") || !strings.Contains(text, "[image omitted:") || !strings.Contains(text, "after") {
		t.Fatalf("unexpected text output: %q", text)
	}
}
