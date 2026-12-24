package image

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"

	sanimage "github.com/genai-io/san/internal/image"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ClientResolver constructs an image client for one tool invocation.
type ClientResolver func(ctx context.Context, cwd, overrideModel string) (*ai.ImageClient, llm.ImageTarget, error)

// GenerateImageTool generates or edits images using a configured image model.
type GenerateImageTool struct {
	Resolver    ClientResolver
	FallbackDir string
}

func (t *GenerateImageTool) Name() string { return tool.ToolGenerateImage }
func (t *GenerateImageTool) Description() string {
	return "Generate or edit an image using an image generation model"
}

func (t *GenerateImageTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	prompt, err := tool.RequireString(params, "prompt")
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return toolresult.NewErrorResult("prompt must not be empty")
	}

	outputPath := strings.TrimSpace(tool.GetString(params, "output_path"))
	aspectRatio := strings.TrimSpace(tool.GetString(params, "aspect_ratio"))
	size := strings.TrimSpace(tool.GetString(params, "size"))
	quality := strings.TrimSpace(tool.GetString(params, "quality"))
	modelOverride := strings.TrimSpace(tool.GetString(params, "model"))

	var refPaths []string
	var refs []ai.Image
	if rawRefs, ok := params["reference_images"].([]any); ok {
		for _, item := range rawRefs {
			p, ok := item.(string)
			if !ok || strings.TrimSpace(p) == "" {
				continue
			}
			p = strings.TrimSpace(p)
			resolved := p
			if !filepath.IsAbs(resolved) && cwd != "" {
				resolved = filepath.Join(cwd, resolved)
			}
			att, err := sanimage.Load(resolved)
			if err != nil {
				return toolresult.NewErrorResult(fmt.Sprintf("failed to load reference image %q: %v", p, err))
			}
			refPaths = append(refPaths, p)
			refs = append(refs, att.Image)
		}
	}

	resolver := t.Resolver
	if resolver == nil {
		resolver = defaultClientResolver
	}
	client, target, err := resolver(ctx, cwd, modelOverride)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}

	resp, err := client.GenerateImage(ctx, &ai.ImageRequest{
		Prompt:      prompt,
		References:  refs,
		AspectRatio: aspectRatio,
		Size:        size,
		Quality:     quality,
		Count:       1,
	})
	if err != nil {
		return toolresult.NewErrorResult(fmt.Sprintf("image generation failed (%s): %v", target.ModelID, err))
	}
	if len(resp.Images) == 0 {
		return toolresult.NewErrorResult("image generation returned no images")
	}

	var saved []sanimage.SavedImage
	var previews []ai.Image
	for i, img := range resp.Images {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(img.Data))
		if err != nil {
			return toolresult.NewErrorResult(fmt.Sprintf("failed to decode generated image #%d: %v", i+1, err))
		}
		dest := outputPath
		if dest != "" && i > 0 {
			ext := filepath.Ext(dest)
			base := strings.TrimSuffix(dest, ext)
			dest = fmt.Sprintf("%s-%d%s", base, i+1, ext)
		}
		s, err := sanimage.SaveGenerated(raw, dest, cwd, t.FallbackDir)
		if err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		saved = append(saved, s)
		previews = append(previews, s.Preview)
	}

	primary := saved[0]
	modelLabel := target.ModelID
	if modelLabel == "" {
		modelLabel = resp.Model
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Generated image saved to %s (%dx%d, %s, %s, model: %s)",
		primary.DisplayPath,
		primary.Width, primary.Height,
		strings.ToUpper(strings.TrimPrefix(primary.MediaType, "image/")),
		toolresult.FormatSize(primary.Bytes),
		modelLabel,
	)
	if primary.Path != primary.DisplayPath {
		fmt.Fprintf(&sb, "\nFull path: %s", primary.Path)
	}
	for i := 1; i < len(saved); i++ {
		s := saved[i]
		fmt.Fprintf(&sb, "\nAdditional image #%d saved to %s (%dx%d, %s)", i+1, s.DisplayPath, s.Width, s.Height, toolresult.FormatSize(s.Bytes))
	}
	if resp.Text != "" {
		fmt.Fprintf(&sb, "\nModel note: %s", resp.Text)
	}

	return toolresult.ToolResult{
		Success: true,
		Output:  sb.String(),
		Images:  previews,
		Details: toolresult.ImageGenDetails{
			Path:           primary.Path,
			DisplayPath:    primary.DisplayPath,
			Width:          primary.Width,
			Height:         primary.Height,
			Bytes:          primary.Bytes,
			MediaType:      primary.MediaType,
			Model:          modelLabel,
			AspectRatio:    aspectRatio,
			Size:           size,
			Prompt:         prompt,
			RevisedPrompt:  resp.Text,
			ReferencePaths: refPaths,
			Count:          len(saved),
		},
	}
}

func defaultClientResolver(ctx context.Context, cwd, overrideModel string) (*ai.ImageClient, llm.ImageTarget, error) {
	store, _ := llm.NewStoreForCwd(cwd)
	cfg := setting.InitForApp(cwd)
	return llm.ResolveImageClient(ctx, store, cfg, overrideModel)
}

func init() {
	tool.Register(&GenerateImageTool{})
}
