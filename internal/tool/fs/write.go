package fs

import (
	"context"
	"os"
	"path/filepath"
	"strconv"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
)

type WriteTool struct{}

func (t *WriteTool) Name() string        { return "Write" }
func (t *WriteTool) Description() string { return "Write content to a file" }

// RequiresPermission returns true - Write always requires permission
func (t *WriteTool) RequiresPermission() bool {
	return true
}

// PreparePermission prepares a permission request with diff information
func (t *WriteTool) PreparePermission(ctx context.Context, params map[string]any, cwd string) (*perm.PermissionRequest, error) {
	// Get parameters
	filePath, err := tool.RequireString(params, "file_path")
	if err != nil {
		return nil, err
	}

	content, ok := params["content"].(string)
	if !ok {
		return nil, &tool.ToolError{Message: "content is required"}
	}

	// Resolve relative path
	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(cwd, filePath)
	}

	// Check if file exists
	var statErr error
	_, statErr = os.Stat(filePath)
	isNewFile := os.IsNotExist(statErr)
	if statErr != nil && !isNewFile {
		return nil, &tool.ToolError{Message: "failed to check file: " + statErr.Error()}
	}

	// Generate appropriate preview based on whether file exists
	var diffMeta *perm.DiffMetadata
	if isNewFile {
		// New file: use preview mode to show content directly
		diffMeta = perm.GeneratePreview(filePath, content, true)
	} else {
		// Overwriting: the model must hold a current view of what it destroys.
		if err := requireCurrentView(filePath, ctx); err != nil {
			return nil, &tool.ToolError{Message: err.Error()}
		}
		// Existing file: generate actual diff to show what will change
		oldContent, readErr := os.ReadFile(filePath)
		if readErr != nil {
			return nil, &tool.ToolError{Message: "failed to read existing file: " + readErr.Error()}
		}
		diffMeta = perm.GenerateDiff(filePath, string(oldContent), content)
	}

	description := "Create new file"
	if !isNewFile {
		description = "Overwrite existing file"
	}

	return &perm.PermissionRequest{
		ID:          tool.GenerateRequestID(),
		ToolName:    t.Name(),
		FilePath:    filePath,
		Description: description,
		DiffMeta:    diffMeta,
	}, nil
}

// ExecuteApproved performs the file write after user approval
func (t *WriteTool) ExecuteApproved(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	filePath, err := tool.RequireString(params, "file_path")
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	content, _ := params["content"].(string)

	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(cwd, filePath)
	}

	_, statErr := os.Stat(filePath)
	isNewFile := os.IsNotExist(statErr)

	oldContent := ""
	if !isNewFile {
		if err := requireCurrentView(filePath, ctx); err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		old, readErr := os.ReadFile(filePath)
		if readErr != nil {
			return toolresult.NewErrorResult("failed to read existing file: " + readErr.Error())
		}
		oldContent = string(old)
	}

	if err := atomicfile.WriteFile(filePath, []byte(content), 0o644); err != nil {
		return toolresult.NewErrorResult("failed to write file: " + err.Error())
	}
	RecordFileWritten(filePath, ctx)

	lineCount := countLines(content)

	// The notes ride the result because models weigh fresh tool results over
	// schema text: suppress the verify-read reflex, and steer the next
	// existing-file change toward Edit. writeType/originalFile follow the
	// hook payload contract (see internal/hook).
	action := "Created"
	resultNote := "; file state is current — no need to re-read"
	writeType := "create"
	var originalFile any // null for a new file
	if !isNewFile {
		action = "Updated"
		resultNote = ". Note: this replaced an existing file; use Edit for modifications" + resultNote
		writeType = "update"
		originalFile = oldContent
	}

	changes := perm.GenerateDiff(filePath, oldContent, content)
	storedDiff, truncatedDiffLines := perm.CapUnifiedDiff(changes.UnifiedDiff, maxStoredDiffLines)

	return toolresult.ToolResult{
		Success: true,
		Output:  action + " " + filePath + " (" + strconv.Itoa(lineCount) + " lines)" + resultNote,
		Details: toolresult.FileChangeDetails{
			Path:               filePath,
			IsNewFile:          isNewFile,
			AddedLines:         changes.AddedCount,
			RemovedLines:       changes.RemovedCount,
			UnifiedDiff:        storedDiff,
			TruncatedDiffLines: truncatedDiffLines,
		},
		HookResponse: map[string]any{
			"type":            writeType,
			"filePath":        filePath,
			"content":         content,
			"structuredPatch": []any{},
			"originalFile":    originalFile,
		},
	}
}

// Execute implements the Tool interface (for permission-unaware execution)
func (t *WriteTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	// This will be called if permission flow is bypassed
	return t.ExecuteApproved(ctx, params, cwd)
}

func init() {
	tool.Register(&WriteTool{})
}
