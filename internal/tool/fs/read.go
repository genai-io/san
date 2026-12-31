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
	"unicode/utf8"

	"github.com/genai-io/san/internal/image"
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

// ImageMode controls whether Read may load image files as visual attachments.
type ImageMode int

const (
	ImagesAllowed ImageMode = iota
	ImagesBlockedByPolicy
	ImagesUnsupported
)

type imageModeKey struct{}

// WithImageMode attaches the active image-input mode to ctx.
func WithImageMode(ctx context.Context, mode ImageMode) context.Context {
	return context.WithValue(ctx, imageModeKey{}, mode)
}

func imageModeFromContext(ctx context.Context) ImageMode {
	if mode, ok := ctx.Value(imageModeKey{}).(ImageMode); ok {
		return mode
	}
	return ImagesAllowed
}

// ReadTool reads file contents
type ReadTool struct{}

func (t *ReadTool) Name() string        { return "Read" }
func (t *ReadTool) Description() string { return "Read file contents" }

func (t *ReadTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	filePath, err := tool.RequireString(params, "file_path")
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}

	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(cwd, filePath)
	}

	offset := tool.GetInt(params, "offset", 0)
	limit := tool.GetInt(params, "limit", maxReadLines)

	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return toolresult.NewErrorResult("file not found: " + filePath)
		}
		return toolresult.NewErrorResult("failed to stat file: " + err.Error())
	}

	if info.IsDir() {
		return toolresult.NewErrorResult("path is a directory: " + filePath)
	}
	if !info.Mode().IsRegular() {
		return toolresult.NewErrorResult("not a regular file: " + filePath)
	}

	if isImagePath(filePath) {
		switch imageModeFromContext(ctx) {
		case ImagesBlockedByPolicy:
			return toolresult.NewErrorResult(fmt.Sprintf("image reading is disabled by policy: %s", filePath))
		case ImagesUnsupported:
			return toolresult.NewErrorResult(fmt.Sprintf("cannot read image %s: the current model does not support image input", filePath))
		default:
			return t.readImage(ctx, filePath, info)
		}
	}

	file, err := os.Open(filePath)
	if err != nil {
		return toolresult.NewErrorResult("failed to open file: " + err.Error())
	}
	defer file.Close()

	header := make([]byte, 512)
	n, _ := file.Read(header)
	if n > 0 {
		if bytes.IndexByte(header[:n], 0) >= 0 {
			recordFileRead(filePath, info, ctx)
			return toolresult.ToolResult{
				Success: true,
				Output:  "Binary file detected: " + filePath,
			}
		}
	}
	if _, err := file.Seek(0, 0); err != nil {
		return toolresult.NewErrorResult("failed to seek file: " + err.Error())
	}

	// Read lines without a length limit: a line longer than any buffer (a
	// minified bundle) is cut to maxLineLen, never an error for the whole file.
	var outBuf strings.Builder
	var hookBuf strings.Builder
	reader := bufio.NewReader(file)
	lineNo := 0
	readCount := 0
	lastReadLine := 0
	emittedBytes := 0
	truncated := false

	for {
		text, cut, err := readCappedLine(reader, maxLineLen*utf8.UTFMax)
		if err == io.EOF {
			break
		}
		if err != nil {
			return toolresult.NewErrorResult("error reading file: " + err.Error())
		}
		lineNo++

		if offset > 0 && lineNo < offset {
			continue
		}

		if readCount >= limit || emittedBytes >= maxReadBytes {
			truncated = true
			break
		}

		if cut || utf8.RuneCountInString(text) > maxLineLen {
			runes := []rune(text)
			text = string(runes[:min(len(runes), maxLineLen)]) + lineTruncationMarker
		}

		fmt.Fprintf(&outBuf, toolresult.LineNumberFormat, lineNo, text)
		hookBuf.WriteString(text)
		hookBuf.WriteByte('\n')
		readCount++
		lastReadLine = lineNo
		emittedBytes += len(text) + 8
	}

	recordFileRead(filePath, info, ctx)

	switch {
	case readCount == 0 && lineNo > 0:
		unit := "lines"
		if lineNo == 1 {
			unit = "line"
		}
		fmt.Fprintf(&outBuf, "no lines at offset %d: %s has %d %s", offset, filePath, lineNo, unit)
	case readCount == 0:
		outBuf.WriteString("file exists but is empty: " + filePath)
	case truncated:
		fmt.Fprintf(&outBuf, "(output truncated at line %d; continue with offset=%d)\n", lastReadLine, lastReadLine+1)
	}

	startLine := 1
	if offset > 0 {
		startLine = offset
	}

	return toolresult.ToolResult{
		Success: true,
		Output:  outBuf.String(),
		HookResponse: map[string]any{
			"type": "text",
			"file": map[string]any{
				"filePath":   filePath,
				"content":    hookBuf.String(),
				"numLines":   readCount,
				"startLine":  startLine,
				"totalLines": lineNo,
			},
		},
	}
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

func (t *ReadTool) readImage(ctx context.Context, filePath string, info os.FileInfo) toolresult.ToolResult {
	att, err := image.Load(filePath)
	if err != nil {
		return toolresult.NewErrorResult(fmt.Sprintf("failed to read image %s: %v", filePath, err))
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
