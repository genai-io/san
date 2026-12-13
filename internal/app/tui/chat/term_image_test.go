package chat

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func makeTestPNG(t *testing.T, w, h int) ai.Image {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return ai.Image{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(buf.Bytes())}
}

func makeTestJPEG(t *testing.T, w, h int) ai.Image {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 200, G: 80, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return ai.Image{MediaType: "image/jpeg", Data: base64.StdEncoding.EncodeToString(buf.Bytes())}
}

func TestDetectImageProtocol(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want ImageProtocol
	}{
		{"kitty window id", map[string]string{"KITTY_WINDOW_ID": "1"}, ImageProtocolKitty},
		{"kitty term", map[string]string{"TERM": "xterm-kitty"}, ImageProtocolKitty},
		{"ghostty dir", map[string]string{"GHOSTTY_RESOURCES_DIR": "/Applications/Ghostty.app"}, ImageProtocolKitty},
		{"ghostty term program", map[string]string{"TERM_PROGRAM": "ghostty"}, ImageProtocolKitty},
		{"tmux disables kitty", map[string]string{"KITTY_WINDOW_ID": "1", "TMUX": "/tmp/tmux-1"}, ImageProtocolNone},
		{"screen disables ghostty", map[string]string{"TERM_PROGRAM": "ghostty", "STY": "1234.pts"}, ImageProtocolNone},
		{"no color disables", map[string]string{"KITTY_WINDOW_ID": "1", "NO_COLOR": "1"}, ImageProtocolNone},
		{"dumb term disables", map[string]string{"KITTY_WINDOW_ID": "1", "TERM": "dumb"}, ImageProtocolNone},
		{"override none", map[string]string{"KITTY_WINDOW_ID": "1", "SAN_IMAGE_PROTOCOL": "none"}, ImageProtocolNone},
		{"override kitty", map[string]string{"TERM": "xterm-256color", "SAN_IMAGE_PROTOCOL": "kitty"}, ImageProtocolKitty},
		{"iterm unsupported for u1", map[string]string{"TERM_PROGRAM": "iTerm.app"}, ImageProtocolNone},
		{"wezterm unsupported for u1", map[string]string{"WEZTERM_PANE": "1"}, ImageProtocolNone},
		{"unknown", map[string]string{"TERM": "xterm-256color"}, ImageProtocolNone},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectImageProtocol(func(k string) string { return tc.env[k] })
			if got != tc.want {
				t.Fatalf("DetectImageProtocol(%v) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

func TestEncodeKittyInlineImage(t *testing.T) {
	banner := makeTestPNG(t, 1600, 500)
	const id = 0x123456
	seq, grid, cols, rows, ok := EncodeKittyInlineImage(banner, id, 60, 16)
	if !ok {
		t.Fatal("EncodeKittyInlineImage failed for valid PNG")
	}
	if cols != 60 || rows != 9 {
		t.Fatalf("banner cells = %dx%d, want 60x9", cols, rows)
	}
	wantPrefix := fmt.Sprintf("\x1b_Ga=T,f=100,t=d,U=1,q=2,i=%d,c=%d,r=%d,m=", id, cols, rows)
	if !strings.HasPrefix(seq, wantPrefix) {
		t.Fatalf("transmit sequence prefix mismatch: %q", seq[:min(len(seq), 80)])
	}
	if !strings.HasSuffix(seq, "\x1b\\") {
		t.Fatalf("transmit sequence missing ST terminator")
	}
	// Multi-chunk transmission must end with m=0.
	if !strings.Contains(seq, "m=0;") {
		t.Fatalf("transmit sequence missing final m=0 chunk")
	}

	lines := strings.Split(strings.TrimSuffix(grid, "\n"), "\n")
	if len(lines) != rows {
		t.Fatalf("grid lines = %d, want %d", len(lines), rows)
	}
	wantFG := "\x1b[38;2;18;52;86m"
	for r, line := range lines {
		if !strings.HasPrefix(line, "  "+wantFG) {
			t.Fatalf("row %d missing indent/RGB fg: %q", r, line[:min(len(line), 30)])
		}
		if gotW := xansi.StringWidth(line); gotW != 2+cols {
			t.Fatalf("row %d width = %d, want %d", r, gotW, 2+cols)
		}
		firstCell := string([]rune{kitty.Placeholder, kitty.Diacritic(r), kitty.Diacritic(0)})
		if !strings.Contains(line, firstCell) {
			t.Fatalf("row %d missing first cell placeholder", r)
		}
	}

	// Non-PNG JPEG is transcoded to PNG cleanly.
	jpg := makeTestJPEG(t, 400, 400)
	jpgSeq, _, jpgCols, jpgRows, ok := EncodeKittyInlineImage(jpg, 42, 60, 16)
	if !ok || !strings.Contains(jpgSeq, "f=100") || jpgCols != 32 || jpgRows != 16 {
		t.Fatalf("JPEG encode unexpected: ok=%v cols=%d rows=%d", ok, jpgCols, jpgRows)
	}

	// Tiny icons are not stretched to 60 columns.
	tiny := makeTestPNG(t, 16, 16)
	_, _, tinyCols, tinyRows, ok := EncodeKittyInlineImage(tiny, 7, 60, 16)
	if !ok || tinyCols > 3 || tinyRows > 2 {
		t.Fatalf("tiny icon stretched unexpectedly: %dx%d", tinyCols, tinyRows)
	}

	// Invalid inputs fail cleanly.
	if _, _, _, _, ok := EncodeKittyInlineImage(banner, 0, 60, 16); ok {
		t.Fatal("id=0 should fail")
	}
	if _, _, _, _, ok := EncodeKittyInlineImage(banner, 0x1000000, 60, 16); ok {
		t.Fatal("id>24bit should fail")
	}
	if _, _, _, _, ok := EncodeKittyInlineImage(ai.Image{MediaType: "image/png", Data: "not-valid-b64!!!"}, 1, 60, 16); ok {
		t.Fatal("invalid base64 should fail")
	}
}

func TestRenderToolCallsInlineImagePreview(t *testing.T) {
	img := makeTestPNG(t, 360, 180)
	_, grid, cols, rows, ok := EncodeKittyInlineImage(img, 0x010203, 60, 16)
	if !ok {
		t.Fatal("encode failed")
	}

	call := core.ToolCall{ID: "read-img", Name: "Read", Input: `{"file_path":"shot.png"}`}
	result := ToolResultData{
		ToolName: "Read",
		Content:  "image file: shot.png (1.2 KB, image/png)",
		Images:   []ai.Image{img},
	}

	// Without ImagePreview, output stays text-only.
	textOnly := xansi.Strip(RenderToolCalls(ToolCallsParams{
		ToolCalls: []core.ToolCall{call},
		ResultMap: map[string]ToolResultData{call.ID: result},
		Width:     80,
	}))
	if textOnly != "● Read shot.png · image file\n" {
		t.Fatalf("text-only Read output changed: %q", textOnly)
	}

	// With ImagePreview, Kitty placeholder rows appear directly under the compact Read heading.
	withImg := RenderToolCalls(ToolCallsParams{
		ToolCalls:    []core.ToolCall{call},
		ResultMap:    map[string]ToolResultData{call.ID: result},
		Width:        80,
		ImagePreview: func(ai.Image, int) string { return grid },
	})
	if !strings.Contains(withImg, "\x1b[38;2;1;2;3m") {
		t.Fatalf("expected Kitty RGB placeholder color in rendered Read output: %q", withImg)
	}
	renderedLines := strings.Split(strings.TrimSuffix(withImg, "\n"), "\n")
	if len(renderedLines) != 1+rows {
		t.Fatalf("expected 1 heading + %d image rows, got %d", rows, len(renderedLines))
	}
	if got := xansi.StringWidth(renderedLines[1]); got != 2+cols {
		t.Fatalf("image row width = %d, want %d", got, 2+cols)
	}

	// Generic (e.g. MCP) tool returning an image also displays its preview.
	mcpCall := core.ToolCall{ID: "mcp-1", Name: "mcp__browser__screenshot", Input: `{}`}
	mcpRes := ToolResultData{
		ToolName: "mcp__browser__screenshot",
		Content:  "screenshot captured",
		Images:   []ai.Image{img},
	}
	mcpOut := RenderToolCalls(ToolCallsParams{
		ToolCalls:    []core.ToolCall{mcpCall},
		ResultMap:    map[string]ToolResultData{mcpCall.ID: mcpRes},
		Width:        80,
		ImagePreview: func(ai.Image, int) string { return grid },
	})
	if !strings.Contains(mcpOut, string(kitty.Placeholder)) {
		t.Fatalf("MCP tool result image preview missing: %q", mcpOut)
	}
}
