package voice

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOSRecorderBackendSelection(t *testing.T) {
	t.Run("prefers sox rec when present on darwin", func(t *testing.T) {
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

	t.Run("prefers arecord over ffmpeg pulse on linux when no custom device", func(t *testing.T) {
		r := &OSRecorder{
			GOOS: "linux",
			LookPath: func(bin string) (string, error) {
				if bin == "ffmpeg" || bin == "arecord" {
					return "/usr/bin/" + bin, nil
				}
				return "", errors.New("not found")
			},
		}
		name, _, _, err := r.buildCommand("/tmp/out.wav")
		if err != nil || name != "arecord" {
			t.Fatalf("got (%q, %v), want arecord", name, err)
		}
	})

	t.Run("probes dshow audio device on windows", func(t *testing.T) {
		r := &OSRecorder{
			GOOS: "windows",
			LookPath: func(bin string) (string, error) {
				if bin == "ffmpeg" {
					return `C:\ffmpeg\bin\ffmpeg.exe`, nil
				}
				return "", errors.New("not found")
			},
			ProbeWindowsDevice: func(string) (string, error) {
				return "audio=Microphone (USB)", nil
			},
		}
		name, _, args, err := r.buildCommand(`C:\tmp\out.wav`)
		if err != nil || name != "ffmpeg" {
			t.Fatalf("got (%q, %v)", name, err)
		}
		if !slices.Contains(args, "audio=Microphone (USB)") {
			t.Fatalf("expected probed dshow device in args: %v", args)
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

func TestOSSpeakerUsesStdinOnlyAndIsRaceSafe(t *testing.T) {
	t.Run("darwin say uses -f - stdin", func(t *testing.T) {
		sp := &OSSpeaker{
			GOOS: "darwin",
			LookPath: func(bin string) (string, error) {
				if bin == "say" {
					return "/usr/bin/say", nil
				}
				return "", errors.New("not found")
			},
		}
		backend, _, args, ok := sp.resolveCommand()
		if !ok || backend != "say" || !slices.Equal(args, []string{"-f", "-"}) {
			t.Fatalf("got (%q, %v, %v), want say [-f -]", backend, args, ok)
		}
	})

	t.Run("linux espeak-ng and spd-say use stdin flags", func(t *testing.T) {
		sp1 := &OSSpeaker{
			GOOS: "linux",
			LookPath: func(bin string) (string, error) {
				if bin == "espeak-ng" {
					return "/usr/bin/espeak-ng", nil
				}
				return "", errors.New("not found")
			},
		}
		b1, _, a1, ok1 := sp1.resolveCommand()
		if !ok1 || b1 != "espeak-ng" || !slices.Equal(a1, []string{"--stdin"}) {
			t.Fatalf("got (%q, %v, %v)", b1, a1, ok1)
		}

		sp2 := &OSSpeaker{
			GOOS: "linux",
			LookPath: func(bin string) (string, error) {
				if bin == "spd-say" {
					return "/usr/bin/spd-say", nil
				}
				return "", errors.New("not found")
			},
		}
		b2, _, a2, ok2 := sp2.resolveCommand()
		if !ok2 || b2 != "spd-say" || !slices.Equal(a2, []string{"-w", "-e"}) {
			t.Fatalf("got (%q, %v, %v)", b2, a2, ok2)
		}
	})

	t.Run("concurrent Speak and Stop under race detector", func(t *testing.T) {
		truePath, err := exec.LookPath("true")
		if err != nil {
			t.Skip("no true binary available")
		}
		sp := &OSSpeaker{
			GOOS:     "darwin",
			LookPath: func(string) (string, error) { return truePath, nil },
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				_ = sp.Speak(context.Background(), "-o /tmp/should-not-be-flag hello")
			}()
			go func() {
				defer wg.Done()
				sp.Stop()
			}()
		}
		wg.Wait()
		sp.Stop()
	})
}

func TestSanitizeForSpeech(t *testing.T) {
	in := "## Answer\nUse `sync.OnceFunc` from [Go 1.21](https://go.dev).\n```go\nfunc main() {}\n```\n- Fast\n- Clean"
	got := SanitizeForSpeech(in)
	want := "Answer Use sync.OnceFunc from Go 1.21. Fast Clean"
	if got != want {
		t.Fatalf("SanitizeForSpeech = %q, want %q", got, want)
	}

	unclosed := "Start here.\n```go\nfunc leaked() { secret()"
	if got := SanitizeForSpeech(unclosed); got != "Start here." {
		t.Fatalf("unclosed fence not stripped: %q", got)
	}

	long := strings.Repeat("你", maxSpokenRunes+50)
	trunc := SanitizeForSpeech(long)
	if !strings.HasSuffix(trunc, "…") {
		t.Fatalf("expected ellipsis truncation, got len=%d", len([]rune(trunc)))
	}
}

func TestOSRecorderExitedClosesOnImmediateCrash(t *testing.T) {
	falsePath, err := exec.LookPath("false")
	if err != nil {
		t.Skip("no false binary available")
	}
	r := &OSRecorder{
		GOOS: "darwin",
		LookPath: func(bin string) (string, error) {
			if bin == "rec" {
				return falsePath, nil
			}
			return "", errors.New("not found")
		},
	}
	sess, err := r.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	watcher, ok := sess.(interface{ Exited() <-chan struct{} })
	if !ok {
		t.Fatal("expected osRecordingSession to implement Exited()")
	}
	select {
	case <-watcher.Exited():
	case <-time.After(2 * time.Second):
		_ = sess.Cancel()
		t.Fatal("Exited() did not close promptly after immediate recorder crash")
	}
	if _, _, err := sess.Stop(); err == nil {
		t.Fatal("expected Stop() error after empty recording crash")
	}
}
