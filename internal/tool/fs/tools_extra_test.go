package fs

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// TestRead_LineLimit_LargeFile verifies that Read respects the limit parameter
// and returns at most limit lines even when the file has many more.
func TestRead_LineLimit_LargeFile(t *testing.T) {
	// Create a temp file with 200 lines
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "large.txt")

	var sb strings.Builder
	for i := 1; i <= 200; i++ {
		sb.WriteString(fmt.Sprintf("line %d\n", i))
	}
	if err := os.WriteFile(filePath, []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}

	tool := &ReadTool{}
	ctx := context.Background()

	t.Run("reads all lines by default (up to maxReadLines)", func(t *testing.T) {
		result := tool.Execute(ctx, map[string]any{
			"file_path": filePath,
		}, tmpDir)

		if !result.Success {
			t.Fatalf("Expected success, got error: %s", result.Output)
		}
		lines := readOutputLines(result.Output)
		if len(lines) != 200 {
			t.Errorf("Expected 200 lines, got %d", len(lines))
		}
		if strings.Contains(result.Output, "output truncated at line") {
			t.Error("Expected non-truncated output for 200-line file with default limit")
		}
	})

	t.Run("limit parameter restricts number of lines returned", func(t *testing.T) {
		limit := 50
		result := tool.Execute(ctx, map[string]any{
			"file_path": filePath,
			"limit":     float64(limit), // JSON numbers come as float64
		}, tmpDir)

		if !result.Success {
			t.Fatalf("Expected success, got error: %s", result.Output)
		}
		numLines := result.HookResponse.(map[string]any)["file"].(map[string]any)["numLines"].(int)
		if numLines != limit {
			t.Errorf("Expected %d lines, got %d", limit, numLines)
		}
		if !strings.Contains(result.Output, "output truncated at line 50") {
			t.Error("Expected truncation note when limit < total lines")
		}
	})

	t.Run("limit=1 returns exactly one line", func(t *testing.T) {
		result := tool.Execute(ctx, map[string]any{
			"file_path": filePath,
			"limit":     float64(1),
		}, tmpDir)

		if !result.Success {
			t.Fatalf("Expected success, got error: %s", result.Output)
		}
		numLines := result.HookResponse.(map[string]any)["file"].(map[string]any)["numLines"].(int)
		if numLines != 1 {
			t.Errorf("Expected 1 line, got %d", numLines)
		}
		if lines := readOutputLines(result.Output); len(lines) == 0 || lines[0] != "line 1" {
			t.Errorf("Expected first line text 'line 1', got %q", lines)
		}
	})

	t.Run("offset skips lines before reading", func(t *testing.T) {
		result := tool.Execute(ctx, map[string]any{
			"file_path": filePath,
			"offset":    float64(100),
			"limit":     float64(10),
		}, tmpDir)

		if !result.Success {
			t.Fatalf("Expected success, got error: %s", result.Output)
		}
		numLines := result.HookResponse.(map[string]any)["file"].(map[string]any)["numLines"].(int)
		if numLines != 10 {
			t.Errorf("Expected 10 lines, got %d", numLines)
		}
		if lines := readOutputLines(result.Output); len(lines) == 0 || !strings.HasPrefix(lines[0], "line ") {
			t.Errorf("Unexpected first line text: %q", lines)
		}
	})
}

func TestReadPastEndReportsFileLength(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	for text, length := range map[string]string{"one": "1 line", "one\ntwo\n": "2 lines"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		result := (&ReadTool{}).Execute(t.Context(), map[string]any{"file_path": path, "offset": float64(3)}, dir)
		if !result.Success || result.Output != "no lines at offset 3: "+path+" has "+length {
			t.Errorf("%s file: %q", length, result.Output)
		}
	}
}

func TestReadCapsTotalOutput(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "huge.txt")
	// 100 lines x ~1KB each = ~100KB, above the 50KB output cap but far
	// below the 2000-line cap.
	line := strings.Repeat("x", 1024)
	var sb strings.Builder
	for range 100 {
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(filePath, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	result := (&ReadTool{}).Execute(context.Background(), map[string]any{"file_path": filePath}, tmpDir)
	if !result.Success {
		t.Fatalf("read failed: %s", result.Error)
	}
	numLines := result.HookResponse.(map[string]any)["file"].(map[string]any)["numLines"].(int)
	if numLines >= 100 {
		t.Fatalf("read should stop at the byte cap, got %d lines", numLines)
	}
	out := result.FormatForLLM()
	if len(out) >= 100_000 {
		t.Fatalf("read output (%d bytes) should stay well below the 100KB spillover threshold", len(out))
	}
	if !strings.Contains(out, "output truncated at line") || !strings.Contains(out, "continue with offset=") {
		t.Fatalf("truncated read must tell the model where to continue, got tail %q", out[len(out)-120:])
	}
}

func TestReadImageFile(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "shot.png")
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	readTool := &ReadTool{}
	result := readTool.Execute(context.Background(), map[string]any{"file_path": filePath}, tmpDir)
	if !result.Success {
		t.Fatalf("read failed: %s", result.Error)
	}
	if len(result.Images) != 1 || result.Images[0].MediaType != "image/png" || result.Images[0].Data == "" {
		t.Fatalf("expected one png attachment, got %+v", result.Images)
	}
	out := result.FormatForLLM()
	if !strings.HasPrefix(out, "image file: ") || !strings.Contains(out, "image/png") {
		t.Fatalf("unexpected image summary: %q", out)
	}

	// Verify toolAdapter forwards both the text label and the image block.
	adapted := tool.AdaptTool(readTool, readTool.Schema(), func() string { return tmpDir })
	res, err := adapted.Run(context.Background(), ai.ToolCall{ID: "call-img", Name: "Read", Input: `{"file_path":"shot.png"}`})
	if err != nil {
		t.Fatalf("adapted read failed: %v", err)
	}
	if !res.Content.Has(ai.BlockText) || !res.Content.Has(ai.BlockImage) {
		t.Fatalf("adapted result missing text or image block: %+v", res.Content)
	}

	// Corrupt image files return a clear error rather than raw binary garbage.
	corrupt := filepath.Join(tmpDir, "bad.png")
	if err := os.WriteFile(corrupt, []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}, 0o644); err != nil {
		t.Fatal(err)
	}
	badRes := readTool.Execute(context.Background(), map[string]any{"file_path": corrupt}, tmpDir)
	if badRes.Success || !strings.Contains(badRes.Error, "failed to read image") {
		t.Fatalf("corrupt image should fail cleanly, got %+v", badRes)
	}

	if !strings.Contains(readTool.SchemaWithImages(true).Description, "Supports image files") {
		t.Fatal("Read schema with image input enabled should advertise image support")
	}
	if strings.Contains(readTool.SchemaWithImages(false).Description, "Supports image files") {
		t.Fatal("Read schema with image input disabled must not advertise image support")
	}

	policyCtx := WithImageMode(context.Background(), ImagesBlockedByPolicy)
	policyRes := readTool.Execute(policyCtx, map[string]any{"file_path": filePath}, tmpDir)
	if policyRes.Success || len(policyRes.Images) != 0 || !strings.Contains(policyRes.Error, "disabled by policy") {
		t.Fatalf("expected policy block without images, got %+v", policyRes)
	}

	modelCtx := WithImageMode(context.Background(), ImagesUnsupported)
	modelRes := readTool.Execute(modelCtx, map[string]any{"file_path": filePath}, tmpDir)
	if modelRes.Success || len(modelRes.Images) != 0 || !strings.Contains(modelRes.Error, "does not support image input") {
		t.Fatalf("expected unsupported-model error without images, got %+v", modelRes)
	}
}

func TestReadEmptyFileSaysSo(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "empty.txt")
	if err := os.WriteFile(filePath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	result := (&ReadTool{}).Execute(context.Background(), map[string]any{"file_path": filePath}, tmpDir)
	if !result.Success {
		t.Fatalf("reading an empty file should succeed, got: %s", result.Error)
	}
	if !strings.Contains(result.FormatForLLM(), "file exists but is empty") {
		t.Fatalf("empty read should say so instead of returning nothing, got %q", result.FormatForLLM())
	}
}

// readForEdit satisfies Edit/Write's read-before-modify gate in tests.
func readForEdit(t *testing.T, filePath, cwd string) {
	t.Helper()
	result := (&ReadTool{}).Execute(context.Background(), map[string]any{"file_path": filePath}, cwd)
	if !result.Success {
		t.Fatalf("Read before edit failed: %s", result.FormatForLLM())
	}
}

func TestEditPreservesBomAndCrlf(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "example.txt")
	original := "\ufefftitle: old\r\nfirst: old\r\nsecond: keep\r\n"
	if err := os.WriteFile(filePath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	readForEdit(t, filePath, tmpDir)

	// Batch disjoint edits in one call; old_string/new_string arrive
	// LF-normalized like model output.
	result := (&EditTool{}).ExecuteApproved(context.Background(), map[string]any{
		"file_path": filePath,
		"edits": []any{
			map[string]any{"old_string": "title: old\n", "new_string": "title: new\n"},
			map[string]any{"old_string": "second: keep", "new_string": "second: new"},
		},
	}, tmpDir)
	if !result.Success {
		t.Fatalf("edit failed: %s", result.FormatForLLM())
	}
	details, ok := result.Details.(toolresult.FileChangeDetails)
	if !ok || details.EditCount != 2 || details.AddedLines != 2 || details.RemovedLines != 2 {
		t.Fatalf("Edit details = %#v", result.Details)
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(content), "\ufefftitle: new\r\nfirst: old\r\nsecond: new\r\n"; got != want {
		t.Fatalf("file content = %q, want %q", got, want)
	}

	// Failed edits leave the file untouched and name the problem.
	if err := os.WriteFile(filePath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	readForEdit(t, filePath, tmpDir)
	for _, test := range []struct {
		oldString, want string
	}{
		{"missing", "old_string was not found"},
		{"old", "old_string matches 2 locations"},
	} {
		failed := editOnce(filePath, test.oldString, "replacement", tmpDir)
		if failed.Success || !strings.Contains(failed.Error, test.want) {
			t.Fatalf("invalid edit = %+v, want %q", failed, test.want)
		}
		content, err = os.ReadFile(filePath)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(content); got != original {
			t.Fatalf("invalid edit changed file to %q", got)
		}
	}
}
