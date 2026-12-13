package tui

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func testPNGImage(t *testing.T, w, h int) ai.Image {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 50, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return ai.Image{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(buf.Bytes())}
}

func TestTermImageCacheDeduplicatesAndBounds(t *testing.T) {
	cache := newTermImageCache(chat.ImageProtocolKitty)
	if !cache.Enabled() {
		t.Fatal("kitty cache should be enabled")
	}

	img := testPNGImage(t, 180, 90)
	cmd, ok := cache.Prepare(img, 80)
	if !ok || cmd == nil {
		t.Fatalf("first Prepare should return tea.Raw cmd, got ok=%v cmd=%v", ok, cmd)
	}
	grid := cache.Lookup(img, 80)
	if !strings.Contains(grid, string(kitty.Placeholder)) {
		t.Fatalf("Lookup missing placeholder grid: %q", grid)
	}

	// Second Prepare at same width hits cache and does not re-transmit.
	cmd2, ok := cache.Prepare(img, 80)
	if !ok || cmd2 != nil {
		t.Fatalf("cached Prepare should return nil cmd, got ok=%v cmd=%v", ok, cmd2)
	}

	// Different terminal width below MaxInlineImageCols produces a separate entry.
	cmd3, ok := cache.Prepare(img, 20)
	if !ok || cmd3 == nil {
		t.Fatalf("narrower width should prepare a resized placement, got ok=%v cmd=%v", ok, cmd3)
	}

	// Nil cache is safe and disabled.
	var nilCache *termImageCache
	if nilCache.Enabled() || nilCache.Lookup(img, 80) != "" {
		t.Fatal("nil cache must stay disabled")
	}
}

func TestScrollbackPreservesKittyPlaceholders(t *testing.T) {
	m := newBaseModel()
	m.termImages = newTermImageCache(chat.ImageProtocolKitty)
	m.env.Ready = true
	m.env.Width = 80
	m.env.Height = 30

	img := testPNGImage(t, 180, 90)
	call := core.ToolCall{ID: "read-img-1", Name: "Read", Input: `{"file_path":"shot.png"}`}
	m.conv.Append(core.ChatMessage{
		ID:        "asst-1",
		Role:      core.ChatAssistant,
		ToolCalls: []core.ToolCall{call},
	})
	m.conv.Append(core.ChatMessage{
		ID:   "res-1",
		Role: core.ChatUser,
		ToolResult: &core.ToolResult{
			ToolCallID: call.ID,
			ToolName:   "Read",
			Content: ai.Content{
				ai.TextBlock("image file: shot.png (1.0 KB, image/png)"),
				ai.ImageBlock(img),
			},
		},
	})

	cmds := m.CommitMessages()
	if len(cmds) == 0 {
		t.Fatal("CommitMessages should emit transmit command for tool-result image")
	}
	if len(m.flush.visible) < 2 {
		t.Fatalf("expected heading + image placeholder rows in flush.visible, got %d rows", len(m.flush.visible))
	}

	rendered := renderScrollbackLines(m.flush.visible)
	if !strings.Contains(rendered, "Read shot.png") {
		t.Fatalf("missing Read heading in scrollback rows: %q", rendered)
	}
	if !strings.Contains(rendered, string(kitty.Placeholder)) {
		t.Fatalf("Kitty placeholder glyphs lost through ultraviolet scrollback buffer: %q", rendered)
	}
	if !strings.Contains(rendered, "\x1b[38;2;") {
		t.Fatalf("Kitty 24-bit RGB image ID color lost through ultraviolet scrollback buffer: %q", rendered)
	}
}
