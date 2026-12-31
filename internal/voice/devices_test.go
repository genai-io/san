package voice

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseAudioDeviceLists(t *testing.T) {
	t.Run("macOS avfoundation skips video and parses audio devices", func(t *testing.T) {
		raw := `[AVFoundation indev @ 0x1] AVFoundation video devices:
[AVFoundation indev @ 0x1] [0] MacBook Pro相机
[AVFoundation indev @ 0x1] [1] Capture screen 0
[AVFoundation indev @ 0x1] AVFoundation audio devices:
[AVFoundation indev @ 0x1] [0] MacBook Pro麦克风
[AVFoundation indev @ 0x1] [1] AirPods Pro
[in#0 @ 0x2] Error opening input: Input/output error`
		got := ParseAVFoundationAudioDevices([]byte(raw))
		want := []InputDevice{
			{ID: ":0", Label: "MacBook Pro麦克风"},
			{ID: ":1", Label: "AirPods Pro"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("Windows dshow parses both FFmpeg 5+ tags and FFmpeg 4.x sections", func(t *testing.T) {
		rawV5 := `[dshow @ 0x1] "Integrated Webcam" (video)
[dshow @ 0x1] "Microphone Array (Realtek)" (audio)
[dshow @ 0x1]   Alternative name "@device_cm_{123}"
[dshow @ 0x1] "USB Podcast Mic" (audio)`
		gotV5 := ParseDShowAudioDevices([]byte(rawV5))
		wantV5 := []InputDevice{
			{ID: "audio=Microphone Array (Realtek)", Label: "Microphone Array (Realtek)"},
			{ID: "audio=USB Podcast Mic", Label: "USB Podcast Mic"},
		}
		if !slices.Equal(gotV5, wantV5) {
			t.Fatalf("v5 got %+v, want %+v", gotV5, wantV5)
		}

		rawV4 := `[dshow @ 0x1] DirectShow video devices (some may be both video and audio devices)
[dshow @ 0x1]  "Integrated Webcam"
[dshow @ 0x1]     Alternative name "@device_pnp_vid"
[dshow @ 0x1] DirectShow audio devices
[dshow @ 0x1]  "Headset Microphone"
[dshow @ 0x1]     Alternative name "@device_cm_aud"`
		gotV4 := ParseDShowAudioDevices([]byte(rawV4))
		wantV4 := []InputDevice{{ID: "audio=Headset Microphone", Label: "Headset Microphone"}}
		if !slices.Equal(gotV4, wantV4) {
			t.Fatalf("v4 got %+v, want %+v", gotV4, wantV4)
		}
	})

	t.Run("Linux pactl skips .monitor loopback sources", func(t *testing.T) {
		raw := "1\talsa_output.pci.analog-stereo.monitor\tPipeWire\ts16le 2ch 48000Hz\tIDLE\n" +
			"2\talsa_input.pci.analog-stereo\tPipeWire\ts16le 2ch 48000Hz\tRUNNING\n" +
			"3\talsa_input.usb-mic\tPipeWire\ts16le 1ch 16000Hz\tIDLE\n"
		got := ParsePactlSources([]byte(raw))
		want := []InputDevice{
			{ID: "alsa_input.pci.analog-stereo", Label: "alsa_input.pci.analog-stereo"},
			{ID: "alsa_input.usb-mic", Label: "alsa_input.usb-mic"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("Linux arecord -l parses card and device into plughw IDs", func(t *testing.T) {
		raw := `**** List of CAPTURE Hardware Devices ****
card 0: PCH [HDA Intel PCH], device 0: ALC257 Analog [ALC257 Analog]
  Subdevices: 1/1
card 1: USB [Blue Yeti], device 0: USB Audio [USB Audio]`
		got := ParseArecordDevices([]byte(raw))
		want := []InputDevice{
			{ID: "plughw:0,0", Label: "HDA Intel PCH — ALC257 Analog"},
			{ID: "plughw:1,0", Label: "Blue Yeti — USB Audio"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
}

func TestOSRecorderListDevicesAndConfiguredPrecedence(t *testing.T) {
	t.Run("SAN_VOICE_INPUT overrides ConfiguredInput", func(t *testing.T) {
		onlyFFmpeg := func(bin string) (string, error) {
			if bin == "ffmpeg" || bin == "rec" {
				return "/opt/homebrew/bin/" + bin, nil
			}
			return "", errors.New("not found")
		}
		r := &OSRecorder{
			GOOS:            "darwin",
			LookPath:        onlyFFmpeg,
			ConfiguredInput: func() string { return ":1" },
		}
		backend, _, args, _, err := r.buildCommand("/tmp/out.wav")
		if err != nil || backend != "ffmpeg" || !strings.Contains(strings.Join(args, " "), "-i :1") {
			t.Fatalf("ConfiguredInput should select ffmpeg -i :1, got (%q, %v, %v)", backend, args, err)
		}

		r.InputDev = ":2"
		_, _, argsEnv, _, err := r.buildCommand("/tmp/out.wav")
		if err != nil || !strings.Contains(strings.Join(argsEnv, " "), "-i :2") {
			t.Fatalf("explicit InputDev (SAN_VOICE_INPUT) must override ConfiguredInput, got (%v, %v)", argsEnv, err)
		}
	})

	t.Run("explicit device never silently falls back to default mic", func(t *testing.T) {
		// Linux plughw with rec + arecord (no ffmpeg): must pick arecord -D plughw:1,0, NOT rec!
		rAlsa := &OSRecorder{
			GOOS:     "linux",
			InputDev: "plughw:1,0",
			LookPath: func(bin string) (string, error) {
				if bin == "rec" || bin == "arecord" {
					return "/usr/bin/" + bin, nil
				}
				return "", errors.New("not found")
			},
		}
		backend, _, args, _, err := rAlsa.buildCommand("/tmp/out.wav")
		if err != nil || backend != "arecord" || !strings.Contains(strings.Join(args, " "), "-D plughw:1,0") {
			t.Fatalf("Linux plughw without ffmpeg should use arecord -D, got (%q, %v, %v)", backend, args, err)
		}

		// Linux PulseAudio source with rec only (no ffmpeg): must set PULSE_SOURCE env.
		rPulseRec := &OSRecorder{
			GOOS:          "linux",
			InputDev:      "alsa_input.usb-mic",
			HasPulseAudio: func() bool { return true },
			LookPath: func(bin string) (string, error) {
				if bin == "rec" {
					return "/usr/bin/rec", nil
				}
				return "", errors.New("not found")
			},
		}
		bPulse, _, _, envPulse, err := rPulseRec.buildCommand("/tmp/out.wav")
		if err != nil || bPulse != "sox" || !slices.Contains(envPulse, "PULSE_SOURCE=alsa_input.usb-mic") {
			t.Fatalf("Linux PulseAudio source via rec should set PULSE_SOURCE, got (%q, %v, %v)", bPulse, envPulse, err)
		}

		// macOS with sox only + explicit device: must return actionable error requiring ffmpeg.
		rMacSox := &OSRecorder{
			GOOS:     "darwin",
			InputDev: ":1",
			LookPath: func(bin string) (string, error) {
				if bin == "rec" {
					return "/opt/homebrew/bin/rec", nil
				}
				return "", errors.New("not found")
			},
		}
		if _, _, _, _, err := rMacSox.buildCommand("/tmp/out.wav"); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
			t.Fatalf("macOS sox-only with explicit device must return actionable error, got %v", err)
		}
	})

	t.Run("ListInputDevices surfaces timeouts and probe failures instead of swallowing stderr", func(t *testing.T) {
		rTimeout := &OSRecorder{
			GOOS: "darwin",
			LookPath: func(bin string) (string, error) {
				if bin == "ffmpeg" {
					return "/opt/homebrew/bin/ffmpeg", nil
				}
				return "", errors.New("not found")
			},
			RunProbe: func(context.Context, string, ...string) ([]byte, error) {
				return []byte("[AVFoundation indev @ 0x1] AVFoundation video devices:\n"), context.DeadlineExceeded
			},
		}
		if _, err := rTimeout.ListInputDevices(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected timeout error surfaced, got %v", err)
		}

		rBroken := &OSRecorder{
			GOOS: "darwin",
			LookPath: func(bin string) (string, error) {
				if bin == "ffmpeg" {
					return "/opt/homebrew/bin/ffmpeg", nil
				}
				return "", errors.New("not found")
			},
			RunProbe: func(context.Context, string, ...string) ([]byte, error) {
				return []byte("dyld: Library not loaded"), errors.New("exit status 134")
			},
		}
		if _, err := rBroken.ListInputDevices(context.Background()); err == nil || !strings.Contains(err.Error(), "dyld") {
			t.Fatalf("expected stderr error surfaced, got %v", err)
		}
	})

	t.Run("ListInputDevices dispatches per OS and returns actionable missing-tool error", func(t *testing.T) {
		rMissing := &OSRecorder{
			GOOS:     "darwin",
			LookPath: func(string) (string, error) { return "", errors.New("not found") },
		}
		if _, err := rMissing.ListInputDevices(context.Background()); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
			t.Fatalf("expected actionable ffmpeg error, got %v", err)
		}

		rLinux := &OSRecorder{
			GOOS:          "linux",
			HasPulseAudio: func() bool { return false },
			LookPath: func(bin string) (string, error) {
				if bin == "arecord" {
					return "/usr/bin/arecord", nil
				}
				return "", errors.New("not found")
			},
			RunProbe: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("card 2: Mic [USB Mic], device 0: USB Audio [USB Audio]\n"), nil
			},
		}
		devs, err := rLinux.ListInputDevices(context.Background())
		if err != nil || len(devs) != 1 || devs[0].ID != "plughw:2,0" {
			t.Fatalf("linux arecord list = (%+v, %v)", devs, err)
		}
	})
}
