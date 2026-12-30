package blink

import (
	"errors"
	"strings"
	"testing"
)

func TestOSRecorderBackendSelection(t *testing.T) {
	t.Run("prefers sox rec when present", func(t *testing.T) {
		r := &OSRecorder{
			GOOS: "darwin",
			LookPath: func(bin string) (string, error) {
				if bin == "rec" || bin == "ffmpeg" {
					return "/usr/local/bin/" + bin, nil
				}
				return "", errors.New("not found")
			},
		}
		if !r.Available() || r.BackendName() != "sox" {
			t.Fatalf("got avail=%v backend=%q, want sox", r.Available(), r.BackendName())
		}
	})

	t.Run("falls back to ffmpeg avfoundation on darwin", func(t *testing.T) {
		r := &OSRecorder{
			GOOS: "darwin",
			LookPath: func(bin string) (string, error) {
				if bin == "ffmpeg" {
					return "/opt/homebrew/bin/ffmpeg", nil
				}
				return "", errors.New("not found")
			},
		}
		name, bin, args, err := r.buildCommand("/tmp/out.wav")
		if err != nil || name != "ffmpeg" || bin != "/opt/homebrew/bin/ffmpeg" {
			t.Fatalf("got (%q, %q, %v, %v)", name, bin, args, err)
		}
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-f avfoundation -i :default") || !strings.Contains(joined, "-ar 16000") {
			t.Fatalf("unexpected ffmpeg args: %s", joined)
		}
	})

	t.Run("custom input device override", func(t *testing.T) {
		r := &OSRecorder{
			GOOS:     "darwin",
			InputDev: ":1",
			LookPath: func(bin string) (string, error) {
				if bin == "ffmpeg" {
					return "/opt/homebrew/bin/ffmpeg", nil
				}
				return "", errors.New("not found")
			},
		}
		_, _, args, err := r.buildCommand("/tmp/out.wav")
		if err != nil {
			t.Fatalf("buildCommand: %v", err)
		}
		if !strings.Contains(strings.Join(args, " "), "-i :1") {
			t.Fatalf("expected custom input device :1, got %v", args)
		}
	})

	t.Run("missing tools gives actionable install error", func(t *testing.T) {
		r := &OSRecorder{
			GOOS:     "darwin",
			LookPath: func(string) (string, error) { return "", errors.New("not found") },
		}
		if r.Available() {
			t.Fatal("expected Available() == false")
		}
		if _, _, _, err := r.buildCommand("/tmp/out.wav"); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
			t.Fatalf("expected actionable error mentioning ffmpeg, got %v", err)
		}
	})
}

func TestSanitizeForSpeech(t *testing.T) {
	in := "## Answer\nUse `sync.OnceFunc` from [Go 1.21](https://go.dev).\n```go\nfunc main() {}\n```\n- Fast\n- Clean"
	got := SanitizeForSpeech(in)
	want := "Answer Use sync.OnceFunc from Go 1.21. Fast Clean"
	if got != want {
		t.Fatalf("SanitizeForSpeech = %q, want %q", got, want)
	}

	long := strings.Repeat("你", maxSpokenRunes+50)
	trunc := SanitizeForSpeech(long)
	if !strings.HasSuffix(trunc, "…") {
		t.Fatalf("expected ellipsis truncation, got len=%d", len([]rune(trunc)))
	}
}
