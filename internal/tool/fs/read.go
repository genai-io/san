package fs

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	sanimage "github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	maxReadLines = 2000
	maxLineLen   = 2000

	// maxReadBytes caps the total content one Read emits into the context
	// (2000 lines or 50KB, whichever is hit first). Staying well below the
	// 100KB post-tool overflow threshold ensures Read paginates cleanly via
	// offset/limit instead of spilling a duplicate copy of an on-disk file.
	maxReadBytes = 50 * 1024

	// lineTruncationMarker ends every line that was cut at maxLineLen. It
	// is documented in the Read schema so the model knows the marker is not
	// part of the file — a truncated line cannot be edited by copying the
	// shortened text.
	lineTruncationMarker = "… [line truncated]"
)

// ReadTool reads file contents
type ReadTool struct{}

func (t *ReadTool) Name() string        { return "Read" }
func (t *ReadTool) Description() string { return "Read file contents" }
func (t *ReadTool) Icon() string        { return toolresult.IconRead }

func (t *ReadTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	start := time.Now()

	filePath, err := tool.RequireString(params, "file_path")
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), err.Error())
	}

	// Resolve relative path
	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(cwd, filePath)
	}

	offset := tool.GetInt(params, "offset", 0)
	limit := tool.GetInt(params, "limit", maxReadLines)

	// Get file info
	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return toolresult.NewErrorResult(t.Name(), "file not found: "+filePath)
		}
		return toolresult.NewErrorResult(t.Name(), "failed to stat file: "+err.Error())
	}

	if info.IsDir() {
		return toolresult.NewErrorResult(t.Name(), "path is a directory: "+filePath)
	}
	// Opening a FIFO or device can block forever.
	if !info.Mode().IsRegular() {
		return toolresult.NewErrorResult(t.Name(), "not a regular file: "+filePath)
	}

	if isImagePath(filePath) {
		return t.readImage(ctx, filePath, info, start)
	}

	// Open file
	file, err := os.Open(filePath)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), "failed to open file: "+err.Error())
	}
	defer file.Close()

	// Check for binary file by reading first 512 bytes
	header := make([]byte, 512)
	n, _ := file.Read(header)
	if n > 0 {
		if bytes.IndexByte(header[:n], 0) >= 0 {
			recordFileRead(filePath, info, ctx)
			return toolresult.ToolResult{
				Success: true,
				Output:  "Binary file detected: " + filePath,
				Metadata: toolresult.ResultMetadata{
					Title:    t.Name(),
					Icon:     t.Icon(),
					Subtitle: filePath + " (binary)",
					Size:     info.Size(),
				},
			}
		}
	}
	// Reset file position to beginning
	if _, err := file.Seek(0, 0); err != nil {
		return toolresult.NewErrorResult(t.Name(), "failed to seek file: "+err.Error())
	}

	// Read lines without a length limit: a line longer than any buffer (a
	// minified bundle) is cut to maxLineLen, never an error for the whole file.
	var lines []toolresult.ContentLine
	reader := bufio.NewReader(file)
	lineNo := 0
	readCount := 0
	emittedBytes := 0
	truncated := false

	for {
		text, cut, err := readCappedLine(reader, maxLineLen*utf8.UTFMax)
		if err == io.EOF {
			break
		}
		if err != nil {
			return toolresult.NewErrorResult(t.Name(), "error reading file: "+err.Error())
		}
		lineNo++

		// Skip lines before offset
		if offset > 0 && lineNo < offset {
			continue
		}

		// Check limit
		if readCount >= limit || emittedBytes >= maxReadBytes {
			truncated = true
			break
		}

		// Truncate long lines (rune-aware to avoid splitting multi-byte characters)
		if cut || utf8.RuneCountInString(text) > maxLineLen {
			runes := []rune(text)
			text = string(runes[:min(len(runes), maxLineLen)]) + lineTruncationMarker
		}

		lines = append(lines, toolresult.ContentLine{
			LineNo: lineNo,
			Text:   text,
			Type:   toolresult.LineNormal,
		})
		readCount++
		emittedBytes += len(text) + 8 // content plus the line-number prefix
	}

	recordFileRead(filePath, info, ctx)

	duration := time.Since(start)

	// resultNote makes states the line dump alone can't convey visible to
	// the model: an empty result would render as nothing, and a truncated
	// read must say where to continue.
	resultNote := ""
	switch {
	case len(lines) == 0 && lineNo > 0:
		unit := "lines"
		if lineNo == 1 {
			unit = "line"
		}
		resultNote = fmt.Sprintf("no lines at offset %d: %s has %d %s", offset, filePath, lineNo, unit)
	case len(lines) == 0:
		resultNote = "file exists but is empty: " + filePath
	case truncated:
		lastLine := lines[len(lines)-1].LineNo
		resultNote = fmt.Sprintf("(output truncated at line %d; continue with offset=%d)", lastLine, lastLine+1)
	}

	// Build content string for hook response
	var hookBuf strings.Builder
	for _, l := range lines {
		hookBuf.WriteString(l.Text)
		hookBuf.WriteByte('\n')
	}
	contentForHook := hookBuf.String()

	startLine := 1
	if offset > 0 {
		startLine = offset
	}

	// Build result
	result := toolresult.ToolResult{
		Success: true,
		Output:  resultNote,
		Lines:   lines,
		HookResponse: map[string]any{
			"type": "text",
			"file": map[string]any{
				"filePath":   filePath,
				"content":    contentForHook,
				"numLines":   len(lines),
				"startLine":  startLine,
				"totalLines": lineNo,
			},
		},
		Metadata: toolresult.ResultMetadata{
			Title:     t.Name(),
			Icon:      t.Icon(),
			Subtitle:  filePath,
			Size:      info.Size(),
			LineCount: len(lines),
			Duration:  duration,
			Truncated: truncated,
		},
	}

	return result
}

// readCappedLine reads one line without its line ending, keeping at most
// capBytes of it and discarding the rest. cut reports a discarded tail. It
// returns io.EOF only when no line is left.
func readCappedLine(r *bufio.Reader, capBytes int) (line string, cut bool, err error) {
	var buf []byte
	total := 0
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err == io.EOF && total > 0 {
			return string(buf), total > capBytes, nil
		}
		if err != nil {
			return "", false, err
		}
		total += len(chunk)
		if room := capBytes - len(buf); room > 0 {
			buf = append(buf, chunk[:min(len(chunk), room)]...)
		}
		if !isPrefix {
			return string(buf), total > capBytes, nil
		}
	}
}

func (t *ReadTool) readImage(ctx context.Context, filePath string, info os.FileInfo, start time.Time) toolresult.ToolResult {
	att, err := sanimage.Load(filePath)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("failed to read image %s: %v", filePath, err))
	}
	recordFileRead(filePath, info, ctx)
	return toolresult.ToolResult{
		Success: true,
		Output:  fmt.Sprintf("image file: %s (%s, %s)", filePath, toolresult.FormatSize(info.Size()), att.Image.MediaType),
		Images:  []ai.Image{att.Image},
		HookResponse: map[string]any{
			"type": "image",
			"file": map[string]any{
				"filePath":  filePath,
				"mediaType": att.Image.MediaType,
				"size":      info.Size(),
			},
		},
		Metadata: toolresult.ResultMetadata{
			Title:    t.Name(),
			Icon:     t.Icon(),
			Subtitle: filePath + " (image)",
			Size:     info.Size(),
			Duration: time.Since(start),
		},
	}
}

// isImagePath reports whether the file is an image by extension, matching
// the formats the composer accepts as attachments (internal/image).
func isImagePath(filePath string) bool {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

func init() {
	tool.Register(&ReadTool{})
}
