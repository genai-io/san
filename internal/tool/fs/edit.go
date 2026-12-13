package fs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
)

const IconEdit = "✏️"

// maxStoredDiffLines caps the unified diff persisted with a result so a huge
// rewrite doesn't bloat the session transcript; the UI shows the cap notice.
const maxStoredDiffLines = 400

// EditTool performs one or more atomic exact string replacements on a file.
// Every edit is matched against the original file content, verified not to
// overlap any other edit, and written in a single atomic replacement.
type EditTool struct{}

type editReplacement struct {
	oldString  string
	newString  string
	replaceAll bool
}

type editSpan struct {
	editIndex int
	start     int
	end       int
	newString string
}

func (t *EditTool) Name() string        { return "Edit" }
func (t *EditTool) Description() string { return "Edit file contents using exact string replacement" }
func (t *EditTool) Icon() string        { return IconEdit }

func (t *EditTool) RequiresPermission() bool { return true }

func (t *EditTool) PreparePermission(ctx context.Context, params map[string]any, cwd string) (*perm.PermissionRequest, error) {
	filePath, edits, err := parseEditRequest(params)
	if err != nil {
		return nil, err
	}
	filePath = resolveEditPath(filePath, cwd)

	content, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &tool.ToolError{Message: "file not found: " + filePath}
		}
		return nil, &tool.ToolError{Message: "failed to read file: " + err.Error()}
	}
	if _, err := requireObservedView(filePath, ctx); err != nil {
		return nil, &tool.ToolError{Message: err.Error()}
	}
	newContent, _, err := applyEdits(string(content), edits)
	if err != nil {
		return nil, &tool.ToolError{Message: err.Error()}
	}

	return &perm.PermissionRequest{
		ID:          tool.GenerateRequestID(),
		ToolName:    t.Name(),
		FilePath:    filePath,
		Description: "Replace text in file",
		DiffMeta:    perm.GenerateDiff(filePath, string(content), newContent),
	}, nil
}

func (t *EditTool) ExecuteApproved(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	start := time.Now()
	filePath, edits, err := parseEditRequest(params)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), err.Error())
	}
	filePath = resolveEditPath(filePath, cwd)

	content, err := os.ReadFile(filePath)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), "failed to read file: "+err.Error())
	}
	view, err := requireObservedView(filePath, ctx)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), err.Error())
	}

	oldContent := string(content)
	newContent, replaceCount, err := applyEdits(oldContent, edits)
	if err != nil {
		// A stale view turns a match failure ambiguous: old_string may be
		// wrong, or the target may have been changed under the model. Name
		// the staleness so the recovery (re-read) is obvious.
		if view == viewStale {
			return toolresult.NewErrorResult(t.Name(),
				fmt.Sprintf("%s changed on disk after it was last read, and against its current content: %s. Read the file again", filePath, err.Error()))
		}
		return toolresult.NewErrorResult(t.Name(), err.Error())
	}

	if err := atomicfile.WriteFile(filePath, []byte(newContent), 0o644); err != nil {
		return toolresult.NewErrorResult(t.Name(), "failed to write file: "+err.Error())
	}
	RecordFileWritten(filePath, ctx)

	changes := perm.GenerateDiff(filePath, oldContent, newContent)
	storedDiff, truncatedDiffLines := perm.CapUnifiedDiff(changes.UnifiedDiff, maxStoredDiffLines)
	output := fmt.Sprintf("Edited %s (%d replacement(s), +%d -%d)", filePath, replaceCount, changes.AddedCount, changes.RemovedCount)
	// On the fresh path the hint suppresses the verify-read reflex; on the
	// stale path the edit landed cleanly but the file holds other changes
	// the model has not seen.
	if view == viewStale {
		output += ". Note: the file had changed on disk since your last read — this edit applied cleanly, but the file contains other changes not in your context; Read it before edits that depend on surrounding content"
	} else {
		output += "; file state is current — no need to re-read"
	}
	hookEdits := make([]map[string]any, len(edits))
	for i, e := range edits {
		hookEdits[i] = map[string]any{
			"oldString":  e.oldString,
			"newString":  e.newString,
			"replaceAll": e.replaceAll,
		}
	}
	hookResponse := map[string]any{
		"filePath":        filePath,
		"edits":           hookEdits,
		"originalFile":    oldContent,
		"structuredPatch": []any{},
		"userModified":    false,
	}
	if len(edits) == 1 {
		hookResponse["oldString"] = edits[0].oldString
		hookResponse["newString"] = edits[0].newString
		hookResponse["replaceAll"] = edits[0].replaceAll
	}
	return toolresult.ToolResult{
		Success: true,
		Output:  output,
		Details: toolresult.FileChangeDetails{
			Path:               filePath,
			EditCount:          replaceCount,
			AddedLines:         changes.AddedCount,
			RemovedLines:       changes.RemovedCount,
			UnifiedDiff:        storedDiff,
			TruncatedDiffLines: truncatedDiffLines,
		},
		HookResponse: hookResponse,
		Metadata:     toolresult.ResultMetadata{Title: t.Name(), Icon: t.Icon(), Subtitle: filePath, Duration: time.Since(start)},
	}
}

func parseEditRequest(params map[string]any) (string, []editReplacement, error) {
	filePath, err := tool.RequireString(params, "file_path")
	if err != nil {
		return "", nil, err
	}
	rawEdits, ok := params["edits"].([]any)
	if !ok || len(rawEdits) == 0 {
		return "", nil, &tool.ToolError{Message: "edits must be a non-empty array of {old_string, new_string} objects"}
	}
	edits := make([]editReplacement, 0, len(rawEdits))
	for i, item := range rawEdits {
		entry, ok := item.(map[string]any)
		if !ok {
			return "", nil, &tool.ToolError{Message: fmt.Sprintf("edits[%d]: must be an object", i)}
		}
		oldString, ok := entry["old_string"].(string)
		if !ok || oldString == "" {
			return "", nil, &tool.ToolError{Message: fmt.Sprintf("edits[%d]: old_string must be a non-empty string", i)}
		}
		newString, ok := entry["new_string"].(string)
		if !ok {
			return "", nil, &tool.ToolError{Message: fmt.Sprintf("edits[%d]: new_string is required (use an empty string to delete old_string)", i)}
		}
		oldString = normalizeLineEndings(oldString)
		newString = normalizeLineEndings(newString)
		if newString == oldString {
			return "", nil, &tool.ToolError{Message: fmt.Sprintf("edits[%d]: new_string must be different from old_string", i)}
		}
		edits = append(edits, editReplacement{
			oldString:  oldString,
			newString:  newString,
			replaceAll: tool.GetBool(entry, "replace_all"),
		})
	}
	return filePath, edits, nil
}

// applyEdits resolves every edit against the original content, verifies no two
// matched regions overlap, and applies all replacements atomically while
// preserving a BOM and Windows line endings.
func applyEdits(content string, edits []editReplacement) (string, int, error) {
	bom := ""
	if after, ok := strings.CutPrefix(content, "\ufeff"); ok {
		bom, content = "\ufeff", after
	}
	windowsLineEndings := strings.Contains(content, "\r\n")
	if windowsLineEndings && strings.Contains(strings.ReplaceAll(content, "\r\n", ""), "\n") {
		return "", 0, fmt.Errorf("file has mixed line endings; normalize it before editing")
	}
	content = normalizeLineEndings(content)

	var spans []editSpan
	for i, edit := range edits {
		matched, err := findEditSpans(content, i, edit)
		if err != nil {
			return "", 0, fmt.Errorf("edits[%d]: %w", i, err)
		}
		spans = append(spans, matched...)
	}

	slices.SortFunc(spans, func(a, b editSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		if a.end != b.end {
			return a.end - b.end
		}
		return a.editIndex - b.editIndex
	})
	for i := 1; i < len(spans); i++ {
		prev, curr := spans[i-1], spans[i]
		if curr.start < prev.end {
			return "", 0, fmt.Errorf("edits[%d] and edits[%d] overlap in the original file; merge nearby edits into one", prev.editIndex, curr.editIndex)
		}
	}

	var b strings.Builder
	cursor := 0
	for _, span := range spans {
		b.WriteString(content[cursor:span.start])
		b.WriteString(span.newString)
		cursor = span.end
	}
	b.WriteString(content[cursor:])
	result := b.String()

	if windowsLineEndings {
		result = strings.ReplaceAll(result, "\n", "\r\n")
	}
	return bom + result, len(spans), nil
}

func findEditSpans(content string, editIndex int, edit editReplacement) ([]editSpan, error) {
	occurrences := strings.Count(content, edit.oldString)
	if edit.replaceAll && occurrences > 0 {
		spans := make([]editSpan, 0, occurrences)
		offset := 0
		for {
			idx := strings.Index(content[offset:], edit.oldString)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(edit.oldString)
			spans = append(spans, editSpan{
				editIndex: editIndex,
				start:     start,
				end:       end,
				newString: edit.newString,
			})
			offset = end
		}
		return spans, nil
	}

	switch occurrences {
	case 1:
		start := strings.Index(content, edit.oldString)
		return []editSpan{{
			editIndex: editIndex,
			start:     start,
			end:       start + len(edit.oldString),
			newString: edit.newString,
		}}, nil
	case 0:
		// Zero exact matches usually means a whitespace transcription slip;
		// the tolerant ladder recovers or diagnoses it. This also serves
		// replace_all — a unique tolerant match is the only occurrence.
		match, err := resolveTolerantMatch(content, edit.oldString)
		if err != nil {
			return nil, err
		}
		return []editSpan{{
			editIndex: editIndex,
			start:     match.start,
			end:       match.end,
			newString: edit.newString,
		}}, nil
	default:
		return nil, fmt.Errorf("old_string matches %d locations; add surrounding context to make it unique, or set replace_all to change every occurrence", occurrences)
	}
}

func normalizeLineEndings(content string) string {
	return strings.ReplaceAll(content, "\r\n", "\n")
}

func resolveEditPath(filePath, cwd string) string {
	if filepath.IsAbs(filePath) {
		return filePath
	}
	return filepath.Join(cwd, filePath)
}

func (t *EditTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.ExecuteApproved(ctx, params, cwd)
}

func init() {
	tool.Register(&EditTool{})
}
