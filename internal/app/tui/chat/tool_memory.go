package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type memoryOp struct {
	verb    string // Saved, Updated, Read, Deleted
	index   bool
	path    string
	removed []string
}

var memoryIndexLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+\.md)\)`)

func parseMemoryOp(store system.MemoryStore, toolName, input string) (memoryOp, bool) {
	if toolName == tool.ToolBash {
		return parseMemoryRemove(store, input)
	}
	if toolName != tool.ToolWrite && toolName != tool.ToolEdit && toolName != tool.ToolRead {
		return memoryOp{}, false
	}
	var args struct {
		FilePath string `json:"file_path"`
	}
	if json.Unmarshal([]byte(input), &args) != nil || !store.Contains(args.FilePath) {
		return memoryOp{}, false
	}
	op := memoryOp{path: args.FilePath, index: filepath.Base(args.FilePath) == system.AutoMemoryIndexName}
	switch toolName {
	case tool.ToolRead:
		op.verb = "Read"
	case tool.ToolEdit:
		op.verb = "Updated"
	default:
		op.verb = "Saved"
	}
	return op, true
}

func parseMemoryRemove(store system.MemoryStore, input string) (memoryOp, bool) {
	var args struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal([]byte(input), &args)
	files, ok := setting.RemovedFiles(args.Command)
	if !ok || slices.ContainsFunc(files, func(f string) bool { return !store.Contains(f) }) {
		return memoryOp{}, false
	}
	return memoryOp{verb: "Deleted", path: files[0], removed: files}, true
}

func renderMemoryReadLines(th *theme.Theme, op memoryOp, done, animate bool, frame int, width int) []string {
	marker := th.Fg(th.Text, MemoryMark)
	verb := "read"
	if !done {
		verb = "reading"
	}
	if animate {
		marker = LiveMemory(th, frame)
	}
	title := strings.Join(strings.Fields(ansi.Strip(memoryTitle(op.path))), " ")
	return renderGutteredLines(marker+" ", "  ", th.Style().Fg(th.Dim), "Memory · "+verb+": "+title, width)
}

func withoutRecall(content string) string {
	for _, b := range reminder.Blocks(content) {
		if b.Source == reminder.ProviderMemoryRecall {
			content = strings.Replace(content, b.Text, "", 1)
		}
	}
	return strings.TrimRight(content, "\n")
}

func memoryTitle(path string) string {
	index, _ := os.ReadFile(filepath.Join(filepath.Dir(path), system.AutoMemoryIndexName))
	for _, l := range memoryIndexLink.FindAllStringSubmatch(string(index), -1) {
		if l[2] == filepath.Base(path) {
			return l[1]
		}
	}
	body, _ := os.ReadFile(path)
	if d := system.FrontmatterField(string(body), "description"); d != "" {
		return d
	}
	return strings.TrimSuffix(filepath.Base(path), ".md")
}
