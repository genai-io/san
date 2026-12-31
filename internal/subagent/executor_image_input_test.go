package subagent

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/fs"
	_ "github.com/genai-io/san/internal/tool/register"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type textOnlyProvider struct{}

func (textOnlyProvider) Name() string                                         { return "text-only" }
func (textOnlyProvider) Client(string, map[string]string) (*ai.Client, error) { return nil, nil }
func (textOnlyProvider) ListModels(context.Context) ([]llm.ModelInfo, error)  { return nil, nil }
func (textOnlyProvider) SupportsImages(string) bool                           { return false }

func TestSubagentImageGating(t *testing.T) {
	exec := NewExecutor(textOnlyProvider{}, t.TempDir(), "text-model", nil)
	if got := exec.imageMode(textOnlyProvider{}, "text-model"); got != fs.ImagesUnsupported {
		t.Fatalf("imageMode(text-only) = %v, want ImagesUnsupported", got)
	}

	cfg := &AgentConfig{Name: "reviewer"}
	enabledSchemas := exec.buildWorkerSchemas(cfg, PermissionDefault, nil, false)
	disabledSchemas := exec.buildWorkerSchemas(cfg, PermissionDefault, nil, true)

	findRead := func(schemas []core.ToolSchema) string {
		for _, s := range schemas {
			if s.Name == tool.ToolRead {
				return s.Description
			}
		}
		return ""
	}
	if !strings.Contains(findRead(enabledSchemas), "Supports image files") {
		t.Fatal("expected Read schema with image input enabled to advertise image support")
	}
	if strings.Contains(findRead(disabledSchemas), "Supports image files") {
		t.Fatal("expected Read schema with image input disabled to omit image support")
	}

	exec.SetDisableImages(true)
	if got := exec.imageMode(nil, ""); got != fs.ImagesBlockedByPolicy {
		t.Fatalf("imageMode(policy disabled) = %v, want ImagesBlockedByPolicy", got)
	}
	if strings.Contains(findRead(exec.workerSchemas(cfg, PermissionDefault, nil)), "Supports image files") {
		t.Fatal("workerSchemas must omit Read image support when SetDisableImages(true)")
	}
}
