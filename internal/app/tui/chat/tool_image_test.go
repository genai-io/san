package chat

import (
	"bytes"
	"encoding/base64"
	stdimage "image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/infra/launcher"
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

func TestToolImageCardRenderingAndClickActions(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), ImageProtocol: ansi.ImageProtocolNone}

	tc := NewToolCall("img-1", tool.ToolGenerateImage, `{"prompt":"A minimalist watercolor fox in winter snow","output_path":"assets/fox.png","aspect_ratio":"16:9","size":"2K"}`, 4, 4)
	running := strings.Join(tc.Render(ctx, 100), "\n")
	if !strings.Contains(ansi.Strip(running), "GenerateImage(assets/fox.png)") || !strings.Contains(ansi.Strip(running), "16:9") {
		t.Fatalf("unexpected running render:\n%s", ansi.Strip(running))
	}

	var opened, revealed, copied string
	tc.onImageOpen = func(p string) error { opened = p; return nil }
	tc.onImageReveal = func(p string) error { revealed = p; return nil }
	tc.SetOnImageCopy(func(p string) {
		copied = p
		tc.SetImageCopyStatus("copied")
	})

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
		"GenerateImage  assets/fox.png",
		"1536×1024 PNG",
		"gpt-image-1",
		"Open",
		launcher.FileManagerLabel(),
		"Copy",
	} {
		if !strings.Contains(settled, want) {
			t.Fatalf("settled render missing %q:\n%s", want, settled)
		}
	}
	if strings.Count(settled, "assets/fox.png") != 1 {
		t.Fatalf("expected assets/fox.png once (no duplication), got:\n%s", settled)
	}
	if !strings.Contains(settledRaw, "file:///tmp/work/assets/fox.png") {
		t.Fatalf("expected OSC-8 file:// hyperlink in raw output:\n%q", settledRaw)
	}

	// Click each registered action button (Open, Finder/Folder, Copy) and verify callbacks.
	for _, hit := range tc.imageActions {
		if !tc.HandleClick(tui.MouseEvent{Button: tui.MouseLeft, X: hit.x0, Y: hit.row, Height: 6}) {
			t.Fatalf("HandleClick missed action %+v", hit)
		}
	}
	if opened != "/tmp/work/assets/fox.png" || revealed != "/tmp/work/assets/fox.png" || copied != "/tmp/work/assets/fox.png" {
		t.Fatalf("actions: opened=%q revealed=%q copied=%q", opened, revealed, copied)
	}

	afterCopy := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n"))
	if !strings.Contains(afterCopy, "✓ Copied") {
		t.Fatalf("expected ✓ Copied feedback after Copy click:\n%s", afterCopy)
	}

	// Expanded view reveals full prompt and revised note.
	tc.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n"))
	if !strings.Contains(expanded, "Prompt:") || !strings.Contains(expanded, "Minimalist watercolor red fox") {
		t.Fatalf("expanded render missing prompt/note:\n%s", expanded)
	}
}

func TestToolImageCardNarrowWidthHitboxesAndAsyncCopy(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), ImageProtocol: ansi.ImageProtocolNone}

	tc := NewToolCall("img-narrow", tool.ToolGenerateImage, `{"prompt":"fox","aspect_ratio":"16:9","size":"2K"}`, 4, 4)
	longPath := "/var/folders/aa/bb/T/san-images/generated-banner-final-v2.png"
	tc.SetResult("Generated image saved to "+longPath, false, toolresult.ImageGenDetails{
		Path:        longPath,
		DisplayPath: longPath,
		Width:       1536,
		Height:      1024,
		Bytes:       2097152,
		MediaType:   "image/png",
		Model:       "black-forest-labs/flux.2-pro-ultra-preview",
		AspectRatio: "16:9",
		Size:        "2K",
	})

	var opened, revealed, copied string
	tc.onImageOpen = func(p string) error { opened = p; return nil }
	tc.onImageReveal = func(p string) error { revealed = p; return nil }
	tc.SetOnImageCopy(func(p string) {
		copied = p
		tc.SetImageCopyStatus("copied")
	})

	// Render at a narrow terminal width (54 cols): no header/action line may wrap,
	// and every action hit coordinate must still resolve accurately.
	const cols = 54
	lines := tc.Render(ctx, cols)
	for i, line := range lines {
		if w := ansi.Width(line); w > cols-1 {
			t.Fatalf("row %d exceeds effCols (%d > %d): %q", i, w, cols-1, ansi.Strip(line))
		}
	}
	if len(tc.imageActions) < 4 {
		t.Fatalf("expected path + Open + Reveal + Copy hitboxes, got %+v", tc.imageActions)
	}
	for _, hit := range tc.imageActions {
		if hit.row < 0 || hit.row >= len(lines) {
			t.Fatalf("hitbox row out of range: %+v (lines=%d)", hit, len(lines))
		}
		if !tc.HandleClick(tui.MouseEvent{Button: tui.MouseLeft, X: hit.x0, Y: hit.row, Height: len(lines)}) {
			t.Fatalf("narrow HandleClick missed %+v", hit)
		}
	}
	if opened != longPath || revealed != longPath || copied != longPath {
		t.Fatalf("narrow click actions: opened=%q revealed=%q copied=%q", opened, revealed, copied)
	}

	// Host-driven copy status transitions: copying -> copied (and ignores duplicate clicks while copying).
	copyCalls := 0
	tc.SetImageCopyStatus("")
	tc.SetOnImageCopy(func(p string) {
		copyCalls++
		tc.SetImageCopyStatus("copying")
	})
	tc.Render(ctx, 100)
	var copyHit imageActionHit
	for _, h := range tc.imageActions {
		if h.kind == imageActionCopy {
			copyHit = h
		}
	}
	if !tc.HandleClick(tui.MouseEvent{Button: tui.MouseLeft, X: copyHit.x0, Y: copyHit.row, Height: 6}) {
		t.Fatal("copy click missed")
	}
	if tc.imageCopyStatus != "copying" || copyCalls != 1 {
		t.Fatalf("status=%q calls=%d, want copying / 1", tc.imageCopyStatus, copyCalls)
	}
	if copyingView := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n")); !strings.Contains(copyingView, "Copying…") {
		t.Fatalf("expected Copying… indicator:\n%s", copyingView)
	}
	tc.HandleClick(tui.MouseEvent{Button: tui.MouseLeft, X: copyHit.x0, Y: copyHit.row, Height: 6})
	if copyCalls != 1 {
		t.Fatalf("duplicate click while copying invoked callback %d times, want 1", copyCalls)
	}
	tc.SetImageCopyStatus("copied")
	if copiedView := ansi.Strip(strings.Join(tc.Render(ctx, 100), "\n")); !strings.Contains(copiedView, "✓ Copied") {
		t.Fatalf("expected ✓ Copied indicator:\n%s", copiedView)
	}
}

func TestExtractSavedImagePathWithParensInFilename(t *testing.T) {
	full, disp := extractSavedImagePath("Generated image saved to assets/banner (v2).png (1024x1024, PNG, 1.2 MB, model: gpt-image-1)")
	if disp != "assets/banner (v2).png" || full != "assets/banner (v2).png" {
		t.Fatalf("got full=%q disp=%q, want assets/banner (v2).png", full, disp)
	}
}
