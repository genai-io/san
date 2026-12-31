package voice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const deviceProbeTimeout = 3 * time.Second

var (
	avfPrefixRe     = regexp.MustCompile(`^\[AVFoundation[^\]]*\]\s*`)
	avfDeviceLineRe = regexp.MustCompile(`^\[(\d+)\]\s+(.+)$`)
	dshowQuotedRe   = regexp.MustCompile(`"([^"]+)"`)
	arecordCardRe   = regexp.MustCompile(`^card\s+(\d+):\s+[^\[]+\[([^\]]+)\],\s+device\s+(\d+):\s+[^\[]+\[([^\]]+)\]`)
)

func (r *OSRecorder) runProbe(ctx context.Context, extraEnv []string, bin string, args ...string) ([]byte, error) {
	if r != nil && r.RunProbe != nil {
		return r.RunProbe(ctx, bin, args...)
	}
	probeCtx, cancel := context.WithTimeout(ctx, deviceProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, bin, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	if probeCtx.Err() != nil {
		return out, probeCtx.Err()
	}
	return out, err
}

func probeErrorDetail(out []byte, err error) string {
	for _, raw := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if line := strings.TrimSpace(raw); line != "" {
			return line
		}
	}
	return err.Error()
}

// ListInputDevices discovers selectable OS audio input devices on demand
// without cgo. It is never invoked during startup.
func (r *OSRecorder) ListInputDevices(ctx context.Context) ([]InputDevice, error) {
	switch r.goos() {
	case "windows":
		p, err := r.lookPath("ffmpeg")
		if err != nil {
			return nil, errors.New("listing microphones requires ffmpeg (`winget install Gyan.FFmpeg`)")
		}
		out, runErr := r.runProbe(ctx, nil, p, "-hide_banner", "-list_devices", "true", "-f", "dshow", "-i", "dummy")
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
			return nil, fmt.Errorf("timed out listing Windows audio devices: %w", runErr)
		}
		devices := ParseDShowAudioDevices(out)
		if len(devices) == 0 && runErr != nil {
			s := string(out)
			if !strings.Contains(s, "DirectShow") && !strings.Contains(s, "(audio)") {
				return nil, fmt.Errorf("failed to list Windows audio devices: %s", probeErrorDetail(out, runErr))
			}
		}
		return devices, nil

	case "linux":
		var lastErr error
		if r.hasPulseAudio() {
			if p, err := r.lookPath("pactl"); err == nil {
				out, runErr := r.runProbe(ctx, []string{"LC_ALL=C"}, p, "list", "short", "sources")
				if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
					return nil, fmt.Errorf("timed out listing PulseAudio sources: %w", runErr)
				}
				if runErr == nil {
					if devices := ParsePactlSources(out); len(devices) > 0 {
						return devices, nil
					}
				} else {
					lastErr = fmt.Errorf("pactl failed: %s", probeErrorDetail(out, runErr))
				}
			}
		}
		if p, err := r.lookPath("arecord"); err == nil {
			out, runErr := r.runProbe(ctx, []string{"LC_ALL=C"}, p, "-l")
			if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
				return nil, fmt.Errorf("timed out listing ALSA capture devices: %w", runErr)
			}
			devices := ParseArecordDevices(out)
			if len(devices) == 0 && runErr != nil {
				return nil, fmt.Errorf("failed to list ALSA capture devices: %s", probeErrorDetail(out, runErr))
			}
			return devices, nil
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errors.New("listing microphones requires pactl (PulseAudio/PipeWire) or arecord (alsa-utils)")

	default: // darwin and other Unix
		p, err := r.lookPath("ffmpeg")
		if err != nil {
			return nil, errors.New("listing microphones requires ffmpeg (`brew install ffmpeg`)")
		}
		out, runErr := r.runProbe(ctx, nil, p, "-hide_banner", "-list_devices", "true", "-f", "avfoundation", "-i", "")
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
			return nil, fmt.Errorf("timed out listing macOS audio devices: %w", runErr)
		}
		devices := ParseAVFoundationAudioDevices(out)
		if len(devices) == 0 && runErr != nil && !strings.Contains(string(out), "AVFoundation audio devices:") {
			return nil, fmt.Errorf("failed to list macOS audio devices: %s", probeErrorDetail(out, runErr))
		}
		return devices, nil
	}
}

// ParseAVFoundationAudioDevices parses audio inputs from `ffmpeg -f avfoundation -list_devices true`.
func ParseAVFoundationAudioDevices(out []byte) []InputDevice {
	var devices []InputDevice
	inAudio := false
	seen := make(map[string]bool)
	for _, raw := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if strings.Contains(line, "AVFoundation audio devices:") {
			inAudio = true
			continue
		}
		if !inAudio {
			continue
		}
		if strings.Contains(line, "AVFoundation video devices:") || strings.HasPrefix(line, "Error ") || strings.Contains(line, "Error opening input") {
			break
		}
		line = strings.TrimSpace(avfPrefixRe.ReplaceAllString(line, ""))
		m := avfDeviceLineRe.FindStringSubmatch(line)
		if len(m) < 3 {
			continue
		}
		id := ":" + m[1]
		label := strings.TrimSpace(m[2])
		if label == "" || seen[id] {
			continue
		}
		seen[id] = true
		devices = append(devices, InputDevice{ID: id, Label: label})
	}
	return devices
}

// ParseDShowAudioDevices parses audio inputs from `ffmpeg -f dshow -list_devices true`
// supporting both FFmpeg 5.0+ `(audio)` tags and FFmpeg 4.x `DirectShow audio devices` sections.
func ParseDShowAudioDevices(out []byte) []InputDevice {
	var devices []InputDevice
	seen := make(map[string]bool)
	inAudioSection := false
	for _, raw := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if strings.Contains(raw, "DirectShow video devices") {
			inAudioSection = false
			continue
		}
		if strings.Contains(raw, "DirectShow audio devices") {
			inAudioSection = true
			continue
		}
		if strings.Contains(raw, "Alternative name") {
			continue
		}
		var label string
		if m := dshowAudioDeviceRe.FindStringSubmatch(raw); len(m) >= 2 {
			label = strings.TrimSpace(m[1])
		} else if inAudioSection && !strings.Contains(raw, "(video)") {
			if m := dshowQuotedRe.FindStringSubmatch(raw); len(m) >= 2 {
				label = strings.TrimSpace(m[1])
			}
		}
		if label == "" {
			continue
		}
		id := "audio=" + label
		if seen[id] {
			continue
		}
		seen[id] = true
		devices = append(devices, InputDevice{ID: id, Label: label})
	}
	return devices
}

// ParsePactlSources parses microphone inputs from `pactl list short sources`,
// skipping speaker output `.monitor` loopback sources.
func ParsePactlSources(out []byte) []InputDevice {
	var devices []InputDevice
	seen := make(map[string]bool)
	for _, raw := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		fields := strings.Fields(raw)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimSpace(fields[1])
		if name == "" || strings.HasSuffix(name, ".monitor") || seen[name] {
			continue
		}
		seen[name] = true
		devices = append(devices, InputDevice{ID: name, Label: name})
	}
	return devices
}

// ParseArecordDevices parses ALSA capture devices from `arecord -l`.
func ParseArecordDevices(out []byte) []InputDevice {
	var devices []InputDevice
	seen := make(map[string]bool)
	for _, raw := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		m := arecordCardRe.FindStringSubmatch(strings.TrimSpace(raw))
		if len(m) < 5 {
			continue
		}
		id := fmt.Sprintf("plughw:%s,%s", m[1], m[3])
		if seen[id] {
			continue
		}
		seen[id] = true
		cardName := strings.TrimSpace(m[2])
		devName := strings.TrimSpace(m[4])
		label := cardName
		if devName != "" && devName != cardName {
			label = cardName + " — " + devName
		}
		devices = append(devices, InputDevice{ID: id, Label: label})
	}
	return devices
}
