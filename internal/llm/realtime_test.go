package llm

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/realtime"
	googlelive "github.com/genai-io/sdk-go/pkg/realtime/driver/google"
)

func TestResolveRealtimeTarget(t *testing.T) {
	t.Run("prefers Gemini API key and forwards base url", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GEMINI_API_KEY", "gem-key")
		t.Setenv("GOOGLE_BASE_URL", "")
		t.Setenv("GEMINI_BASE_URL", "https://proxy.example.com")
		t.Setenv("SAN_VOICE_LIVE_MODEL", "")
		t.Setenv("SAN_VOICE_LIVE_VOICE", "Puck")

		target, err := ResolveRealtimeTarget(nil)
		if err != nil {
			t.Fatalf("ResolveRealtimeTarget: %v", err)
		}
		if target.Protocol != realtime.ProtocolGoogleLive || target.APIKey != "gem-key" ||
			target.BaseURL != "https://proxy.example.com" ||
			target.Model != googlelive.DefaultModel || target.Voice != "Puck" {
			t.Fatalf("unexpected target: %+v", target)
		}
	})

	t.Run("vertex defaults to regional endpoint when location is unset or global", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "ignored-key")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "my-proj")
		t.Setenv("GOOGLE_CLOUD_LOCATION", "global")
		t.Setenv("VERTEX_LOCATION", "")
		t.Setenv("CLOUD_ML_REGION", "")
		t.Setenv("SAN_VOICE_LIVE_REGION", "")
		t.Setenv("SAN_VOICE_LIVE_MODEL", "")
		prevADC := hasVertexADCFunc
		hasVertexADCFunc = func() bool { return true }
		t.Cleanup(func() { hasVertexADCFunc = prevADC })

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google:vertex/gemini-2.5-flash"},
		}
		target, err := ResolveRealtimeTarget(cfg)
		if err != nil {
			t.Fatalf("ResolveRealtimeTarget vertex: %v", err)
		}
		if target.Protocol != realtime.ProtocolGoogleVertexLive || target.Vertex == nil ||
			target.Vertex.Project != "my-proj" ||
			target.Vertex.Region != googlelive.DefaultVertexRegion ||
			target.Model != googlelive.DefaultVertexModel {
			t.Fatalf("unexpected vertex target: %+v", target)
		}

		// Explicit SAN_VOICE_LIVE_REGION overrides default.
		t.Setenv("SAN_VOICE_LIVE_REGION", "europe-west4")
		target, err = ResolveRealtimeTarget(cfg)
		if err != nil || target.Vertex.Region != "europe-west4" {
			t.Fatalf("expected explicit live region, got %+v err=%v", target, err)
		}
	})

	t.Run("uses fast gemini native-audio model id but ignores non-google or preview on vertex", func(t *testing.T) {
		t.Setenv("GEMINI_API_KEY", "gem-key")
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("SAN_VOICE_LIVE_MODEL", "")

		cfg := setting.NewData()
		cfg.Models = map[setting.ModelSlot]setting.ModelConfig{
			setting.SlotFast: {Model: "google/gemini-2.5-flash-native-audio-preview-09-2025"},
		}
		target, err := ResolveRealtimeTarget(cfg)
		if err != nil || target.Model != "gemini-2.5-flash-native-audio-preview-09-2025" {
			t.Fatalf("model=%q err=%v", target.Model, err)
		}

		// Non-Google model with "-live-" in name must not be passed to Gemini Live.
		cfg.Models[setting.SlotFast] = setting.ModelConfig{Model: "custom/my-live-model"}
		target, err = ResolveRealtimeTarget(cfg)
		if err != nil || target.Model != googlelive.DefaultModel {
			t.Fatalf("expected default Gemini model for non-Google slot, got %q err=%v", target.Model, err)
		}

		// Vertex fallback must not inherit a Gemini API preview ID.
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "proj-v")
		t.Setenv("SAN_VOICE_LIVE_REGION", "")
		prevADC := hasVertexADCFunc
		hasVertexADCFunc = func() bool { return true }
		t.Cleanup(func() { hasVertexADCFunc = prevADC })

		cfg.Models[setting.SlotFast] = setting.ModelConfig{Model: "google/gemini-2.5-flash-native-audio-preview-09-2025"}
		target, err = ResolveRealtimeTarget(cfg)
		if err != nil || target.Protocol != realtime.ProtocolGoogleVertexLive || target.Model != googlelive.DefaultVertexModel {
			t.Fatalf("expected Vertex default model on fallback, got %+v err=%v", target, err)
		}

		t.Setenv("SAN_VOICE_LIVE_MODEL", "custom-live-model")
		target, err = ResolveRealtimeTarget(cfg)
		if err != nil || target.Model != "custom-live-model" {
			t.Fatalf("override target=%+v err=%v", target, err)
		}
	})

	t.Run("errors cleanly when neither API key nor Vertex ADC is configured", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		t.Setenv("GEMINI_API_KEY", "")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		prevADC := hasVertexADCFunc
		hasVertexADCFunc = func() bool { return false }
		t.Cleanup(func() { hasVertexADCFunc = prevADC })

		_, err := ResolveRealtimeTarget(nil)
		if err == nil || !strings.Contains(err.Error(), "GEMINI_API_KEY") {
			t.Fatalf("expected credentials error, got %v", err)
		}
	})
}

type stubRealtimeSession struct{}

func (stubRealtimeSession) SendAudio(context.Context, []byte) error      { return nil }
func (stubRealtimeSession) SendText(context.Context, string, bool) error { return nil }
func (stubRealtimeSession) SendToolResult(context.Context, string, string, map[string]any) error {
	return nil
}
func (stubRealtimeSession) Interrupt(context.Context) error { return nil }
func (stubRealtimeSession) Events() <-chan realtime.Event   { return nil }
func (stubRealtimeSession) Close() error                    { return nil }

func TestOpenRealtimeSessionBuildsConfigAndTools(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("GOOGLE_BASE_URL", "https://gw.example.com")
	t.Setenv("SAN_VOICE_LIVE_MODEL", "")
	t.Setenv("SAN_VOICE_LIVE_VOICE", "Aoede")

	var gotCfg realtime.Config
	prevConnect := realtimeConnectFunc
	realtimeConnectFunc = func(_ context.Context, cfg realtime.Config) (realtime.Session, error) {
		gotCfg = cfg
		return stubRealtimeSession{}, nil
	}
	t.Cleanup(func() { realtimeConnectFunc = prevConnect })

	tools := []ai.Schema{{
		Name:        "delegate_task",
		Description: "Hand off to System 2",
		Definition:  map[string]any{"type": "object"},
	}}
	sess, target, err := OpenRealtimeSession(context.Background(), nil, "sys prompt", tools)
	if err != nil {
		t.Fatalf("OpenRealtimeSession: %v", err)
	}
	if sess == nil || target.Protocol != realtime.ProtocolGoogleLive {
		t.Fatalf("sess=%v target=%+v", sess, target)
	}
	if gotCfg.APIKey != "test-key" || gotCfg.BaseURL != "https://gw.example.com" ||
		gotCfg.Voice != "Aoede" || !gotCfg.EnableSessionResumption {
		t.Fatalf("unexpected realtime.Config: %+v", gotCfg)
	}
	if len(gotCfg.Tools) != 1 || gotCfg.Tools[0].Name != "delegate_task" {
		t.Fatalf("unexpected tools: %+v", gotCfg.Tools)
	}
}
