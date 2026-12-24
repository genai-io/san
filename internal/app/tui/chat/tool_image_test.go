package chat

import (
	"bytes"
	"encoding/base64"
	stdimage "image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

func testSmallPNG(t *testing.T) ai.Image {
	t.Helper()
	var buf bytes.Buffer
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 100, G: 200, B: 255, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return ai.Image{
		MediaType: "image/png",
		Data:      base64.StdEncoding.EncodeToString(buf.Bytes()),
		FileName:  "fox.png",
	}
}

func TestToolImageCardRendering(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), ImageProtocol: ansi.ImageProtocolNone}

	tc := NewToolCall("img-1", tool.ToolGenerateImage, `{"prompt":"A minimalist watercolor fox in winter snow","output_path":"assets/fox.png","aspect_ratio":"16:9","size":"2K"}`, 4, 4)
	running := strings.Join(tc.Render(ctx, 100), "\n")
	if !strings.Contains(ansi.Strip(running), "GenerateImage(assets/fox.png)") || !strings.Contains(ansi.Strip(running), "16:9") {
		t.Fatalf("unexpected running render:\n%s", ansi.Strip(running))
	}

	tc.SetResult("Generated image saved to assets/fox.png", false, toolresult.ImageGenDetails{
		Path:          "/tmp/work/assets/fox.png",
		DisplayPath:   "assets/fox.png",
		Width:         1536,
		Height:        1024,
		Bytes:         1048576,
		MediaType:     "image/png",
		Model:         "gpt-image-1",
		AspectRatio:   "16:9",
		Size:          "2K",
		Prompt:        "A minimalist watercolor fox in winter snow",
		RevisedPrompt: "Minimalist watercolor red fox standing in soft snow",
	})
	tc.SetImages([]ai.Image{testSmallPNG(t)})

	settledRaw := strings.Join(tc.Render(ctx, 100), "\n")
	settled := ansi.Strip(settledRaw)
	for _, want := range []string{
		"GenerateImage(assets/fox.png)",
		"Saved assets/fox.png",
		"1536×1024 PNG",
		"gpt-image-1",
		"Click path to open full image",
	} {
		if !strings.Contains(settled, want) {
			t.Fatalf("settled render missing %q:\n%s", want, settled)
		}
	}
	if !strings.Contains(settledRaw, "file:///tmp/work/assets/fox.png") {
		t.Fatalf("expected OSC-8 file:// hyperlink in raw output:\n%q", settledRaw)
	}

	// Expanded view reveals full prompt and revised note.
	tc.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n"))
	if !strings.Contains(expanded, "Prompt:") || !strings.Contains(expanded, "Minimalist watercolor red fox") {
		t.Fatalf("expanded render missing prompt/note:\n%s", expanded)
	}
}
