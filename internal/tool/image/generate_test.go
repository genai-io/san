package image

import (
	"bytes"
	"context"
	"encoding/base64"
	stdimage "image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type stubGen struct {
	gotReq *ai.ImageRequest
	imgB64 string
	text   string
}

func (s *stubGen) Name() string { return "stub" }
func (s *stubGen) GenerateImage(_ context.Context, req *ai.ImageRequest) (*ai.ImageResponse, error) {
	s.gotReq = req
	return &ai.ImageResponse{
		Images: []ai.Image{{MediaType: "image/png", Data: s.imgB64}},
		Text:   s.text,
		Model:  "gpt-image-1",
	}, nil
}

func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 40, G: 130, B: 240, A: 255})
		}
	}
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGenerateImageToolSavesFullResAndReturnsPreview(t *testing.T) {
	cwd := t.TempDir()
	refBytes := makePNG(t, 4, 4)
	refPath := filepath.Join(cwd, "ref.png")
	if err := os.WriteFile(refPath, refBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	outBytes := makePNG(t, 8, 6)
	stub := &stubGen{
		imgB64: base64.StdEncoding.EncodeToString(outBytes),
		text:   "Watercolor fox under winter pines",
	}

	genTool := &GenerateImageTool{
		Resolver: func(_ context.Context, _ string, _ string) (*ai.ImageClient, llm.ImageTarget, error) {
			return ai.NewImageClientWithGenerator(stub, ai.Model{ID: "gpt-image-1"}), llm.ImageTarget{
				Ref:      "openai:api_key/gpt-image-1",
				Provider: "openai:api_key",
				ModelID:  "gpt-image-1",
				API:      ai.APIOpenAIImages,
			}, nil
		},
	}

	res := genTool.Execute(context.Background(), map[string]any{
		"prompt":           "Paint a fox in snow",
		"output_path":      "assets/fox.png",
		"aspect_ratio":     "16:9",
		"size":             "2K",
		"reference_images": []any{"ref.png"},
	}, cwd)

	if !res.Success {
		t.Fatalf("expected success, got error: %s", res.Error)
	}
	if len(res.Images) != 1 || res.Images[0].MediaType != "image/png" || res.Images[0].Data == "" {
		t.Fatalf("expected 1 png preview image, got %+v", res.Images)
	}
	if stub.gotReq == nil || len(stub.gotReq.References) != 1 || stub.gotReq.AspectRatio != "16:9" || stub.gotReq.Size != "2K" {
		t.Fatalf("unexpected image request: %+v", stub.gotReq)
	}

	savedPath := filepath.Join(cwd, "assets", "fox.png")
	diskBytes, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatalf("saved image missing on disk: %v", err)
	}
	if !bytes.Equal(diskBytes, outBytes) {
		t.Fatalf("disk image bytes differ from provider full-res bytes")
	}

	details, ok := res.Details.(toolresult.ImageGenDetails)
	if !ok {
		t.Fatalf("Details type = %T, want toolresult.ImageGenDetails", res.Details)
	}
	if details.DisplayPath != "assets/fox.png" || details.Width != 8 || details.Height != 6 || details.Model != "gpt-image-1" {
		t.Fatalf("unexpected details: %+v", details)
	}
	if !strings.Contains(res.Output, "assets/fox.png") || !strings.Contains(res.Output, "8x6") {
		t.Fatalf("unexpected output summary: %q", res.Output)
	}
}
