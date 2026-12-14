package input

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/tool/perm"
)

func TestBashApprovalUsesOneLineTitleAndKeepsFullPreview(t *testing.T) {
	const width = 12
	meta := &perm.BashMetadata{
		Command:     "printf '\t中文abcdef next'",
		Description: "中文abcdef next\n\nDone",
	}
	p := NewApproval()
	p.Show(&perm.PermissionRequest{ToolName: "Bash", BashMeta: meta}, width, 24)
	if title := p.getTitle(); title != "中文abcdef next Done" {
		t.Fatalf("title = %q", title)
	}
	view := ansi.Strip(p.Render())
	header, preview, _ := strings.Cut(view, "\n")
	if !strings.HasPrefix(header, "● 中文") || !strings.HasSuffix(header, "…") || ansi.StringWidth(header) > width || !strings.Contains(preview, "Done") {
		t.Fatalf("long description is not available beneath its compact title: %q", view)
	}
	wantCommand := ansi.Strip(strings.TrimSuffix(widgets.RenderCommandBlock(meta.Command, width), "\n"))
	if !strings.Contains(preview, wantCommand) {
		t.Fatalf("command rendering changed: %q", view)
	}
}
