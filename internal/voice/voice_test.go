package voice

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
		name, bin, args, _, err := r.buildCommand("/tmp/out.wav")
		if err != nil || name != "ffmpeg" || bin != "/opt/homebrew/bin/ffmpeg" {
			t.Fatalf("got (%q, %q, %v, %v)", name, bin, args, err)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{"-fflags nobuffer", "-flags low_delay", "-probesize 32", "-analyzeduration 0", "-f avfoundation -i :default", "-ar 16000", "-flush_packets 1"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected %q in ffmpeg args: %s", want, joined)
			}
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
		name, _, _, _, err := r.buildCommand("/tmp/out.wav")
		if err != nil || name != "arecord" {
			t.Fatalf("got (%q, %v), want arecord", name, err)
		}
	})

	t.Run("linux ffmpeg falls back to alsa when pulse is absent and uses alsa for hw devices", func(t *testing.T) {
		onlyFFmpeg := func(bin string) (string, error) {
			if bin == "ffmpeg" {
				return "/usr/bin/ffmpeg", nil
			}
			return "", errors.New("not found")
		}
		rAlsa := &OSRecorder{GOOS: "linux", LookPath: onlyFFmpeg, HasPulseAudio: func() bool { return false }}
		_, _, argsAlsa, _, err := rAlsa.buildCommand("/tmp/out.wav")
		if err != nil || !strings.Contains(strings.Join(argsAlsa, " "), "-f alsa -i default") || !strings.Contains(strings.Join(argsAlsa, " "), "-flush_packets 1") {
			t.Fatalf("pure ALSA host should use -f alsa -i default with -flush_packets 1, got args=%v err=%v", argsAlsa, err)
		}

		rPulse := &OSRecorder{GOOS: "linux", LookPath: onlyFFmpeg, HasPulseAudio: func() bool { return true }}
		_, _, argsPulse, _, err := rPulse.buildCommand("/tmp/out.wav")
		if err != nil || !strings.Contains(strings.Join(argsPulse, " "), "-f pulse -i default") {
			t.Fatalf("PulseAudio host should use -f pulse -i default, got args=%v err=%v", argsPulse, err)
		}

		rHw := &OSRecorder{GOOS: "linux", InputDev: "plughw:1,0", LookPath: onlyFFmpeg, HasPulseAudio: func() bool { return true }}
		_, _, argsHw, _, err := rHw.buildCommand("/tmp/out.wav")
		if err != nil || !strings.Contains(strings.Join(argsHw, " "), "-f alsa -i plughw:1,0") {
			t.Fatalf("explicit ALSA device should use -f alsa, got args=%v err=%v", argsHw, err)
		}

		rDefaultCard := &OSRecorder{GOOS: "linux", InputDev: "default:CARD=USB", LookPath: onlyFFmpeg, HasPulseAudio: func() bool { return true }}
		_, _, argsCard, _, err := rDefaultCard.buildCommand("/tmp/out.wav")
		if err != nil || !strings.Contains(strings.Join(argsCard, " "), "-f alsa -i default:CARD=USB") {
			t.Fatalf("default:CARD device should use -f alsa, got args=%v err=%v", argsCard, err)
		}

		rCustomNoPulse := &OSRecorder{GOOS: "linux", InputDev: "default", LookPath: onlyFFmpeg, HasPulseAudio: func() bool { return false }}
		_, _, argsCustom, _, err := rCustomNoPulse.buildCommand("/tmp/out.wav")
		if err != nil || !strings.Contains(strings.Join(argsCustom, " "), "-f alsa -i default") {
			t.Fatalf("pure ALSA host with explicit InputDev should still use -f alsa, got args=%v err=%v", argsCustom, err)
		}
	})

	t.Run("hasPulseAudio detects PULSE_SERVER and XDG_RUNTIME_DIR socket", func(t *testing.T) {
		r := &OSRecorder{GOOS: "linux"}
		t.Setenv("PULSE_SERVER", "unix:/tmp/pulse.sock")
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
		if !r.hasPulseAudio() {
			t.Fatal("expected PULSE_SERVER to report PulseAudio present")
		}

		t.Setenv("PULSE_SERVER", "")
		xdg := t.TempDir()
		t.Setenv("XDG_RUNTIME_DIR", xdg)
		sockDir := filepath.Join(xdg, "pulse")
		if err := os.MkdirAll(sockDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(sockDir, "native"), nil, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if !r.hasPulseAudio() {
			t.Fatal("expected XDG_RUNTIME_DIR/pulse/native to report PulseAudio present")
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
		name, _, args, _, err := r.buildCommand(`C:\tmp\out.wav`)
		if err != nil || name != "ffmpeg" {
			t.Fatalf("got (%q, %v)", name, err)
		}
		if !slices.Contains(args, "audio=Microphone (USB)") || !strings.Contains(strings.Join(args, " "), "-flush_packets 1") {
			t.Fatalf("expected probed dshow device and -flush_packets 1 in args: %v", args)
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
		_, _, args, _, err := r.buildCommand("/tmp/out.wav")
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
		if _, _, _, _, err := r.buildCommand("/tmp/out.wav"); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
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

	t.Run("windows powershell System.Speech reads UTF-8 stdin", func(t *testing.T) {
		sp := &OSSpeaker{
			GOOS: "windows",
			LookPath: func(bin string) (string, error) {
				if bin == "powershell" {
					return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, nil
				}
				return "", errors.New("not found")
			},
		}
		backend, _, args, ok := sp.resolveCommand()
		if !ok || backend != "powershell" {
			t.Fatalf("got (%q, %v, %v), want powershell", backend, args, ok)
		}
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "OpenStandardInput") || !strings.Contains(joined, "SpeechSynthesizer") {
			t.Fatalf("unexpected powershell args: %s", joined)
		}
		if slices.Contains(args, "-WindowStyle") || slices.Contains(args, "Hidden") {
			t.Fatalf("powershell must not pass -WindowStyle Hidden (would hide inherited conhost): %v", args)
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
