package image

import (
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
)

// Schema returns the model-facing tool definition for GenerateImage.
func (t *GenerateImageTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: tool.ToolGenerateImage,
		Description: `Generate or edit an image using the configured image generation model (OpenAI, Google Gemini/Vertex, OpenRouter, or a custom image endpoint).

- Supports both text-to-image generation and image-to-image editing via reference_images (local file paths).
- Saves the full-resolution image to output_path (or a temporary file if omitted) and attaches a preview directly to the tool result so you can visually inspect the output and iterate if needed.
- Image generation can take 10–60 seconds; call once with a clear, detailed prompt.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt": map[string]any{
					"type":        "string",
					"description": "Detailed description of the image to generate, or the editing instructions to apply to reference_images.",
				},
				"output_path": map[string]any{
					"type":        "string",
					"description": "Optional path (relative to cwd or absolute) where the full-resolution image will be saved (e.g. \"assets/hero.png\"). If omitted, saved to a temporary path returned in the output.",
				},
				"reference_images": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional local file paths of reference or source images to edit or guide style/composition.",
				},
				"aspect_ratio": map[string]any{
					"type":        "string",
					"enum":        []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"},
					"description": "Optional output aspect ratio (default depends on model, typically 1:1).",
				},
				"size": map[string]any{
					"type":        "string",
					"description": "Optional resolution tier (\"1K\", \"2K\", \"4K\") or explicit dimensions (e.g. \"1024x1024\", \"1536x1024\").",
				},
				"quality": map[string]any{
					"type":        "string",
					"enum":        []string{"low", "medium", "high", "auto"},
					"description": "Optional quality hint for providers that support it (such as OpenAI gpt-image models).",
				},
				"model": map[string]any{
					"type":        "string",
					"description": "Optional image model override (e.g. \"openai:api_key/gpt-image-1\", \"google:api_key/gemini-2.5-flash-image\", \"openrouter/black-forest-labs/flux.2-pro\", or a custom imageModels alias).",
				},
			},
			"required": []string{"prompt"},
		},
	}
}
