package llm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/realtime"
	googlelive "github.com/genai-io/sdk-go/pkg/realtime/driver/google"
)

const (
	voiceLiveModelEnv  = "SAN_VOICE_LIVE_MODEL"
	voiceLiveVoiceEnv  = "SAN_VOICE_LIVE_VOICE"
	voiceLiveRegionEnv = "SAN_VOICE_LIVE_REGION"
)

// RealtimeTarget describes the resolved Gemini Live protocol and model target.
type RealtimeTarget struct {
	Protocol realtime.Protocol
	Model    string
	Voice    string
	BaseURL  string
	APIKey   string
	Vertex   *realtime.VertexConfig
}

var realtimeConnectFunc = realtime.Connect

// ResolveRealtimeTarget resolves credentials and target model for full-duplex
// Gemini Live voice sessions (Gemini API or Google Cloud Vertex AI).
func ResolveRealtimeTarget(cfg *setting.Data) (RealtimeTarget, error) {
	modelOverride := strings.TrimSpace(os.Getenv(voiceLiveModelEnv))
	voiceName := strings.TrimSpace(os.Getenv(voiceLiveVoiceEnv))

	var slotPID ProviderID
	var slotAuth AuthMethod
	var slotModel string
	if cfg != nil {
		slot := cfg.ResolveModelConfig(setting.SlotFast)
		if !slot.IsZero() && !slot.IsInherit() && !setting.IsAutoModel(slot.Model) {
			if p, m, ok := strings.Cut(strings.TrimSpace(slot.Model), "/"); ok {
				slotPID, slotAuth = ParseProviderKey(p)
				slotPID, slotAuth = NormalizeProviderAuth(slotPID, slotAuth)
				slotModel = strings.TrimSpace(m)
			}
		}
	}

	pickModel := func(proto realtime.Protocol, defaultModel string) string {
		if modelOverride != "" {
			return modelOverride
		}
		if slotPID != Google || !isGeminiLiveModel(slotModel) {
			return defaultModel
		}
		// Never inherit a Gemini API preview ID when falling back to Vertex,
		// or a Vertex GA ID when using Gemini API.
		if proto == realtime.ProtocolGoogleVertexLive && strings.Contains(strings.ToLower(slotModel), "-preview") {
			return defaultModel
		}
		return slotModel
	}

	tryGeminiAPI := func() (RealtimeTarget, error) {
		key := envOrSecret("GOOGLE_API_KEY", "GEMINI_API_KEY")
		if key == "" {
			return RealtimeTarget{}, errors.New("GOOGLE_API_KEY (or GEMINI_API_KEY) is not set for Gemini Live")
		}
		return RealtimeTarget{
			Protocol: realtime.ProtocolGoogleLive,
			Model:    pickModel(realtime.ProtocolGoogleLive, googlelive.DefaultModel),
			Voice:    voiceName,
			BaseURL:  envOrSecret("GOOGLE_BASE_URL", "GEMINI_BASE_URL"),
			APIKey:   key,
		}, nil
	}

	tryVertex := func() (RealtimeTarget, error) {
		project := resolveVertexImageProject()
		if project == "" {
			return RealtimeTarget{}, errors.New("GOOGLE_CLOUD_PROJECT is not set for Vertex Gemini Live")
		}
		if !hasVertexADCFunc() {
			return RealtimeTarget{}, errors.New("Google ADC credentials not found; run `gcloud auth application-default login` for Vertex Gemini Live")
		}
		region := resolveVertexRealtimeRegion()
		return RealtimeTarget{
			Protocol: realtime.ProtocolGoogleVertexLive,
			Model:    pickModel(realtime.ProtocolGoogleVertexLive, googlelive.DefaultVertexModel),
			Voice:    voiceName,
			Vertex: &realtime.VertexConfig{
				Project:   project,
				Region:    region,
				TokenFunc: vertexTokenFunc,
			},
		}, nil
	}

	if slotPID == Google {
		switch slotAuth {
		case AuthVertex:
			return tryVertex()
		case AuthAPIKey:
			return tryGeminiAPI()
		}
	}

	if target, err := tryGeminiAPI(); err == nil {
		return target, nil
	}
	if target, err := tryVertex(); err == nil {
		return target, nil
	}
	return RealtimeTarget{}, errors.New("Gemini Live requires GOOGLE_API_KEY / GEMINI_API_KEY or Google Cloud Vertex ADC credentials")
}

// resolveVertexRealtimeRegion returns a regional Vertex endpoint for Gemini
// Live. Vertex Live (LlmBidiService) requires a regional location rather than
// "global", so an unset or "global" general Vertex region falls back to
// googlelive.DefaultVertexRegion unless explicitly overridden via SAN_VOICE_LIVE_REGION.
func resolveVertexRealtimeRegion() string {
	if explicit := strings.TrimSpace(os.Getenv(voiceLiveRegionEnv)); explicit != "" {
		return explicit
	}
	region := envOrSecret(googleCloudLocationEnv, "VERTEX_LOCATION", cloudMLRegionEnv)
	if region == "" || strings.EqualFold(region, "global") {
		return googlelive.DefaultVertexRegion
	}
	return cmp.Or(region, googlelive.DefaultVertexRegion)
}

// OpenRealtimeSession connects a full-duplex realtime session via sdk-go
// pkg/realtime using the active Gemini API or Vertex AI credentials.
func OpenRealtimeSession(ctx context.Context, cfg *setting.Data, systemPrompt string, tools []ai.Schema) (realtime.Session, RealtimeTarget, error) {
	target, err := ResolveRealtimeTarget(cfg)
	if err != nil {
		return nil, RealtimeTarget{}, err
	}
	rtTools := make([]realtime.Tool, 0, len(tools))
	for _, t := range tools {
		rtTools = append(rtTools, realtime.Tool{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.DefinitionMap(),
		})
	}
	sess, err := realtimeConnectFunc(ctx, realtime.Config{
		Protocol:                target.Protocol,
		Model:                   target.Model,
		APIKey:                  target.APIKey,
		BaseURL:                 target.BaseURL,
		Vertex:                  target.Vertex,
		SystemPrompt:            systemPrompt,
		Voice:                   target.Voice,
		InputAudio:              realtime.DefaultInputAudioFormat,
		Tools:                   rtTools,
		EnableSessionResumption: true,
	})
	if err != nil {
		return nil, RealtimeTarget{}, fmt.Errorf("connect %s (%s): %w", target.Protocol, target.Model, err)
	}
	return sess, target, nil
}

func isGeminiLiveModel(id string) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	if !strings.HasPrefix(lower, "gemini") {
		return false
	}
	return strings.Contains(lower, "native-audio") || strings.Contains(lower, "-live-")
}
