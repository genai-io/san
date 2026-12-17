package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
)

func TestPromptParsingHelpers(t *testing.T) {
	if got := fileQueryStart("@foo.go"); got != 0 {
		t.Fatalf("fileQueryStart(@foo.go) = %d, want 0", got)
	}
	if got := fileQueryStart("check @cmd/san"); got != 6 {
		t.Fatalf("fileQueryStart(check @cmd/san) = %d, want 6", got)
	}
	if got := fileQueryStart("plugin@marketplace"); got != -1 {
		t.Fatalf("fileQueryStart(plugin@marketplace) = %d, want -1", got)
	}

	if !isExitRequest("EXIT") || !isExitRequest(" quit ") || isExitRequest("exiting") {
		t.Fatal("isExitRequest mismatch")
	}
	if !isSideCommand("/btw why") || !isSideCommand("/recap") || !isSideCommand("/group status") || isSideCommand("/help") {
		t.Fatal("isSideCommand mismatch")
	}
	if !isFlowStopCommand("/flow stop") || !isFlowStopCommand("/flow stop run-1") || isFlowStopCommand("/flow run demo") || isFlowStopCommand("/flow stop a b") {
		t.Fatal("isFlowStopCommand mismatch")
	}
}

func TestHandleInitCommand(t *testing.T) {
	dir := t.TempDir()
	msg, err := handleInitCommand(dir, "")
	if err != nil || !strings.Contains(msg, "Created") {
		t.Fatalf("handleInitCommand project: msg=%q err=%v", msg, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatalf("AGENTS.md missing: %v", err)
	}

	msg, err = handleInitCommand(dir, "local")
	if err != nil || !strings.Contains(msg, "AGENTS.local.md") {
		t.Fatalf("handleInitCommand local: msg=%q err=%v", msg, err)
	}
	gitignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || !strings.Contains(string(gitignore), "AGENTS.local.md") {
		t.Fatalf(".gitignore missing local instruction file: %q err=%v", string(gitignore), err)
	}

	msg, err = handleInitCommand(dir, "rules")
	if err != nil || !strings.Contains(msg, "example.md") {
		t.Fatalf("handleInitCommand rules: msg=%q err=%v", msg, err)
	}
	// Re-running /init on existing files is idempotent.
	if again, err := handleInitCommand(dir, ""); err != nil || !strings.Contains(again, "already exists") {
		t.Fatalf("handleInitCommand repeat: msg=%q err=%v", again, err)
	}
}

func TestImageRefHelpers(t *testing.T) {
	dir := t.TempDir()
	// 1x1 PNG
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	imgPath := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(imgPath, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := leadingImagePath(dir, imgPath+" describe this"); got != imgPath {
		t.Fatalf("leadingImagePath = %q, want %q", got, imgPath)
	}
	cleaned, imgs, err := processImageRefs(dir, "look at @pic.png please")
	if err != nil || len(imgs) != 1 || cleaned != "look at  please" {
		t.Fatalf("processImageRefs = (%q, %d, %v)", cleaned, len(imgs), err)
	}
	display, ordered := imageDisplay(dir, "look at @pic.png please", nil, imgs)
	if display != "look at [Image #1] please" || len(ordered) != 1 || ordered[0].Path != core.Attachment(imgs[0]).Path {
		t.Fatalf("imageDisplay = (%q, %d)", display, len(ordered))
	}

	// Interleaved inline clipboard token + @file + bare non-leading path preserve order.
	inline := []core.Attachment{imgs[0]}
	rawInterleaved := "first [Image #1] then @pic.png and " + imgPath
	_, bothFiles, err := processImageRefs(dir, rawInterleaved)
	if err != nil || len(bothFiles) != 2 {
		t.Fatalf("interleaved processImageRefs = (%d, %v)", len(bothFiles), err)
	}
	disp2, ord2 := imageDisplay(dir, rawInterleaved, inline, bothFiles)
	if !strings.Contains(disp2, "first [Image #1] then [Image #2] and "+imgPath+"[Image #3]") || len(ord2) != 3 {
		t.Fatalf("interleaved imageDisplay = (%q, %d)", disp2, len(ord2))
	}

	// Corrupt @image fails explicitly.
	badPath := filepath.Join(dir, "corrupt.png")
	if err := os.WriteFile(badPath, []byte("not-a-png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := processImageRefs(dir, "check @corrupt.png"); err == nil {
		t.Fatal("expected error for corrupt @corrupt.png")
	}
}
