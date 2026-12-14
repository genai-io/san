package input

import (
	"strings"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/tool/perm"
)

type approvalBashPreview struct {
	bashMeta *perm.BashMetadata
}

func newApprovalBashPreview(meta *perm.BashMetadata) *approvalBashPreview {
	return &approvalBashPreview{bashMeta: meta}
}
func (b *approvalBashPreview) render(width int) string {
	if b.bashMeta == nil {
		return ""
	}
	var rows []string
	if b.bashMeta.RunBackground {
		rows = append(rows, widgets.DimStyle().PaddingLeft(2).Render("[background]"))
	}
	rows = append(rows, strings.TrimSuffix(widgets.RenderCommandBlock(b.bashMeta.Command, width), "\n"))
	return strings.Join(rows, "\n")
}
