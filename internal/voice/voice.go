package voice

import (
	"context"
	"time"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
)

const (
	// MaxVoiceRecordDuration bounds one Push-to-Talk clip so an unattended mic
	// never fills disk or sends oversized audio payloads.
	MaxVoiceRecordDuration = 60 * time.Second
	minWAVSizeBytes        = 45
)

// RecordingSession represents an in-flight microphone capture.
type RecordingSession interface {
	Stop() (audio []byte, mimeType string, err error)
	Cancel() error
}

// LevelSample reports the latest normalized microphone input level in [0, 1].
type LevelSample struct {
	Level   float64
	Sampled bool
}

// LevelReader is optionally implemented by RecordingSession implementations
// that expose live input amplitude while recording.
type LevelReader interface {
	ReadLevel() LevelSample
}

// Recorder starts zero-cgo microphone capture sessions.
type Recorder interface {
	Start(ctx context.Context) (RecordingSession, error)
	Available() bool
	BackendName() string
}

// InputDevice describes a selectable OS microphone input.
type InputDevice struct {
	ID    string
	Label string
}

// DeviceLister is optionally implemented by Recorder backends that can list
// selectable OS microphone inputs on demand.
type DeviceLister interface {
	ListInputDevices(ctx context.Context) ([]InputDevice, error)
}

// Transcriber converts recorded audio bytes into text.
type Transcriber interface {
	Transcribe(ctx context.Context, audio []byte, mimeType string) (text string, modelID string, err error)
}

// Speaker speaks concise voice replies aloud and supports instant barge-in cancellation.
type Speaker interface {
	Speak(ctx context.Context, text string) error
	Stop()
	Available() bool
}

// GeminiTranscriber adapts llm.TranscribeAudio (Gemini API / Vertex AI native audio)
// to voice.Transcriber using the configured models.fast slot.
type GeminiTranscriber struct {
	Target   func() (llm.ResolvedModel, bool)
	Settings func() *setting.Data
}

func (g *GeminiTranscriber) Transcribe(ctx context.Context, audio []byte, mimeType string) (string, string, error) {
	if g.Target != nil {
		if resolved, ok := g.Target(); ok {
			target, err := llm.ResolveAudioTarget(resolved)
			if err != nil {
				return "", "", err
			}
			res, err := llm.TranscribeAudioWithTarget(ctx, target, audio, mimeType)
			if err != nil {
				return "", "", err
			}
			return res.Text, res.Target.ModelID, nil
		}
	}
	var cfg *setting.Data
	if g.Settings != nil {
		cfg = g.Settings()
	}
	res, err := llm.TranscribeAudio(ctx, cfg, audio, mimeType)
	if err != nil {
		return "", "", err
	}
	return res.Text, res.Target.ModelID, nil
}
