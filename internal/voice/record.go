package voice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	recordContextGrace = 5 * time.Second
	stopTailGrace      = 250 * time.Millisecond
)

func ffmpegAudioArgs(inputFormat, inputDev, outPath string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", inputFormat, "-i", inputDev,
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le",
		"-flush_packets", "1", outPath,
	}
}

var dshowAudioDeviceRe = regexp.MustCompile(`"([^"]+)"\s*\(audio\)`)

// OSRecorder captures 16kHz mono 16-bit PCM WAV using lightweight OS CLI tools
// (sox `rec`, `ffmpeg`, or Linux `arecord`) without introducing cgo.
type OSRecorder struct {
	GOOS            string
	LookPath        func(string) (string, error)
	InputDev        string
	ConfiguredInput func() string
	// ProbeWindowsDevice optionally overrides dshow audio device discovery in tests.
	ProbeWindowsDevice func(ffmpegBin string) (string, error)
	// HasPulseAudio optionally overrides Linux PulseAudio socket detection in tests.
	HasPulseAudio func() bool
	// RunProbe optionally overrides device-list command execution in tests.
	RunProbe func(ctx context.Context, bin string, args ...string) ([]byte, error)
}

func (r *OSRecorder) effectiveInputDev() string {
	if r != nil {
		if dev := strings.TrimSpace(r.InputDev); dev != "" {
			return dev
		}
		if r.ConfiguredInput != nil {
			if dev := strings.TrimSpace(r.ConfiguredInput()); dev != "" {
				return dev
			}
		}
	}
	return ""
}

func NewOSRecorder() *OSRecorder {
	return &OSRecorder{
		GOOS:     runtime.GOOS,
		LookPath: exec.LookPath,
		InputDev: strings.TrimSpace(os.Getenv("SAN_VOICE_INPUT")),
	}
}

func (r *OSRecorder) goos() string {
	if r != nil && r.GOOS != "" {
		return r.GOOS
	}
	return runtime.GOOS
}

func (r *OSRecorder) lookPath(bin string) (string, error) {
	if r != nil && r.LookPath != nil {
		return r.LookPath(bin)
	}
	return exec.LookPath(bin)
}

func (r *OSRecorder) Available() bool {
	_, _, _, _, err := r.buildCommand("")
	return err == nil
}

func (r *OSRecorder) BackendName() string {
	name, _, _, _, err := r.buildCommand("")
	if err != nil {
		return ""
	}
	return name
}

func (r *OSRecorder) hasPulseAudio() bool {
	if r != nil && r.HasPulseAudio != nil {
		return r.HasPulseAudio()
	}
	if strings.TrimSpace(os.Getenv("PULSE_SERVER")) != "" {
		return true
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		if _, err := os.Stat(filepath.Join(xdg, "pulse", "native")); err == nil {
			return true
		}
	} else if uid := os.Getuid(); uid >= 0 {
		if _, err := os.Stat(filepath.Join("/run/user", fmt.Sprintf("%d", uid), "pulse", "native")); err == nil {
			return true
		}
	}
	if _, err := os.Stat("/run/pulse/native"); err == nil {
		return true
	}
	return false
}

func isALSADeviceName(dev string) bool {
	d := strings.ToLower(strings.TrimSpace(dev))
	return strings.HasPrefix(d, "hw:") ||
		strings.HasPrefix(d, "plughw:") ||
		strings.HasPrefix(d, "plug:") ||
		strings.HasPrefix(d, "default:") ||
		strings.HasPrefix(d, "sysdefault") ||
		strings.HasPrefix(d, "dsnoop") ||
		strings.HasPrefix(d, "front:")
}

func (r *OSRecorder) probeWindowsAudioDevice(ffmpegBin string) (string, error) {
	if r != nil && r.ProbeWindowsDevice != nil {
		return r.ProbeWindowsDevice(ffmpegBin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-list_devices", "true", "-f", "dshow", "-i", "dummy").CombinedOutput()
	if devs := ParseDShowAudioDevices(out); len(devs) > 0 {
		return devs[0].ID, nil
	}
	return "", errors.New("no Windows DirectShow microphone found; set SAN_VOICE_INPUT=\"audio=<device name>\"")
}

func (r *OSRecorder) buildCommand(outPath string) (backend string, bin string, args []string, extraEnv []string, err error) {
	goos := r.goos()
	inputDev := r.effectiveInputDev()
	switch goos {
	case "windows":
		// On Windows, prefer ffmpeg because stdin "q\n" flushes WAV headers
		// cleanly whereas os.Interrupt is unsupported for child processes.
		if p, lerr := r.lookPath("ffmpeg"); lerr == nil {
			dev := inputDev
			if dev == "" && outPath != "" {
				dev, err = r.probeWindowsAudioDevice(p)
				if err != nil {
					return "", "", nil, nil, err
				}
			}
			return "ffmpeg", p, ffmpegAudioArgs("dshow", dev, outPath), nil, nil
		}
		return "", "", nil, nil, errors.New("no microphone recorder found; install ffmpeg (e.g. `winget install Gyan.FFmpeg`)")

	case "linux":
		if inputDev == "" {
			if p, lerr := r.lookPath("rec"); lerr == nil {
				return "sox", p, []string{"--buffer", "2048", "-q", "-t", "wav", "-r", "16000", "-c", "1", "-b", "16", outPath}, nil, nil
			}
			// Prefer arecord when no custom device is requested because
			// ALSA works on both PipeWire/PulseAudio and ALSA-only hosts.
			if p, lerr := r.lookPath("arecord"); lerr == nil {
				return "arecord", p, []string{"-q", "-f", "S16_LE", "-r", "16000", "-c", "1", "-t", "wav", outPath}, nil, nil
			}
			if p, lerr := r.lookPath("ffmpeg"); lerr == nil {
				format := "pulse"
				if !r.hasPulseAudio() {
					format = "alsa"
				}
				return "ffmpeg", p, ffmpegAudioArgs(format, "default", outPath), nil, nil
			}
			return "", "", nil, nil, errors.New("no microphone recorder found; install sox, alsa-utils (arecord), or ffmpeg")
		}

		// Explicit ALSA device (e.g. plughw:1,0): prefer arecord -D or ffmpeg -f alsa.
		if isALSADeviceName(inputDev) {
			if p, lerr := r.lookPath("arecord"); lerr == nil {
				return "arecord", p, []string{"-D", inputDev, "-q", "-f", "S16_LE", "-r", "16000", "-c", "1", "-t", "wav", outPath}, nil, nil
			}
			if p, lerr := r.lookPath("ffmpeg"); lerr == nil {
				return "ffmpeg", p, ffmpegAudioArgs("alsa", inputDev, outPath), nil, nil
			}
			return "", "", nil, nil, errors.New("selecting an ALSA microphone requires arecord (alsa-utils) or ffmpeg")
		}

		// Explicit PulseAudio/PipeWire source name (or custom ffmpeg device).
		if p, lerr := r.lookPath("ffmpeg"); lerr == nil {
			format := "pulse"
			if !r.hasPulseAudio() && strings.EqualFold(inputDev, "default") {
				format = "alsa"
			}
			return "ffmpeg", p, ffmpegAudioArgs(format, inputDev, outPath), nil, nil
		}
		if r.hasPulseAudio() {
			pulseEnv := []string{"PULSE_SOURCE=" + inputDev}
			if p, lerr := r.lookPath("rec"); lerr == nil {
				return "sox", p, []string{"--buffer", "2048", "-q", "-t", "wav", "-r", "16000", "-c", "1", "-b", "16", outPath}, pulseEnv, nil
			}
			if p, lerr := r.lookPath("arecord"); lerr == nil {
				return "arecord", p, []string{"-q", "-f", "S16_LE", "-r", "16000", "-c", "1", "-t", "wav", outPath}, pulseEnv, nil
			}
		}
		return "", "", nil, nil, errors.New("selecting a PulseAudio microphone requires ffmpeg or a running PulseAudio/PipeWire server")

	default: // darwin and other Unix
		if inputDev == "" {
			if p, lerr := r.lookPath("rec"); lerr == nil {
				return "sox", p, []string{"--buffer", "2048", "-q", "-t", "wav", "-r", "16000", "-c", "1", "-b", "16", outPath}, nil, nil
			}
		}
		if p, lerr := r.lookPath("ffmpeg"); lerr == nil {
			dev := inputDev
			if dev == "" {
				dev = ":default"
			}
			return "ffmpeg", p, ffmpegAudioArgs("avfoundation", dev, outPath), nil, nil
		}
		if inputDev != "" {
			return "", "", nil, nil, errors.New("selecting a specific microphone on macOS requires ffmpeg (`brew install ffmpeg`); reset via `/voice device reset` to use sox with the system default")
		}
		if p, lerr := r.lookPath("rec"); lerr == nil {
			return "sox", p, []string{"--buffer", "2048", "-q", "-t", "wav", "-r", "16000", "-c", "1", "-b", "16", outPath}, nil, nil
		}
		return "", "", nil, nil, errors.New("no microphone recorder found; install ffmpeg (e.g. `brew install ffmpeg`) or sox (`brew install sox`)")
	}
}

func (r *OSRecorder) Start(ctx context.Context) (RecordingSession, error) {
	tmp, err := os.CreateTemp("", "san-voice-*.wav")
	if err != nil {
		return nil, fmt.Errorf("create temp wav: %w", err)
	}
	outPath := tmp.Name()
	_ = tmp.Close()

	backend, bin, args, extraEnv, err := r.buildCommand(outPath)
	if err != nil {
		_ = os.Remove(outPath)
		return nil, err
	}

	// Give recCtx a grace margin beyond MaxVoiceRecordDuration so the UI ticker
	// can gracefully flush the WAV header ("q\n"/SIGINT) before recCtx SIGKILLs.
	recCtx, cancel := context.WithTimeout(ctx, MaxVoiceRecordDuration+recordContextGrace)
	cmd := exec.CommandContext(recCtx, bin, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	// Use an explicit os.Pipe for ffmpeg stdin instead of cmd.StdinPipe so
	// concurrent cmd.Wait() never races with Stop()/Cancel() writing/closing pw.
	var pr, pw *os.File
	if backend == "ffmpeg" {
		pr, pw, err = os.Pipe()
		if err != nil {
			cancel()
			_ = os.Remove(outPath)
			return nil, fmt.Errorf("open ffmpeg stdin pipe: %w", err)
		}
		cmd.Stdin = pr
	}

	if err := cmd.Start(); err != nil {
		if pr != nil {
			_ = pr.Close()
		}
		if pw != nil {
			_ = pw.Close()
		}
		cancel()
		_ = os.Remove(outPath)
		return nil, fmt.Errorf("start %s recorder: %w", backend, err)
	}
	if pr != nil {
		_ = pr.Close()
	}

	sess := &osRecordingSession{
		backend:   backend,
		outPath:   outPath,
		cmd:       cmd,
		stdin:     pw,
		stderr:    &stderr,
		cancel:    cancel,
		exited:    make(chan struct{}),
		tailGrace: stopTailGrace,
	}
	go func() {
		sess.waitErr = cmd.Wait()
		close(sess.exited)
	}()

	return sess, nil
}

type osRecordingSession struct {
	mu          sync.Mutex
	closed      bool
	backend     string
	outPath     string
	cmd         *exec.Cmd
	stdin       *os.File
	stderr      *bytes.Buffer
	cancel      context.CancelFunc
	exited      chan struct{}
	waitErr     error
	tailGrace   time.Duration
	levelMu     sync.Mutex
	dataStart   int64
	levelOffset int64
}

// Exited returns a channel closed as soon as the recorder child process exits,
// letting callers detect immediate startup crashes (e.g. denied mic permission).
func (s *osRecordingSession) Exited() <-chan struct{} { return s.exited }

// ReadLevel computes the normalized input level from newly captured PCM samples.
func (s *osRecordingSession) ReadLevel() LevelSample {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return LevelSample{}
	}
	s.levelMu.Lock()
	defer s.levelMu.Unlock()
	return readWAVTailLevel(s.outPath, &s.dataStart, &s.levelOffset)
}

func (s *osRecordingSession) stopProcess() error {
	// Allow trailing PCM still inside OS/Bluetooth audio buffers to flush to disk
	// before stopping the capture process (never waited on Cancel).
	if s.tailGrace > 0 {
		grace := time.NewTimer(s.tailGrace)
		select {
		case <-s.exited:
			grace.Stop()
			s.cancel()
			return s.waitErr
		case <-grace.C:
		}
	}
	if s.backend == "ffmpeg" && s.stdin != nil {
		_, _ = io.WriteString(s.stdin, "q\n")
		_ = s.stdin.Close()
		s.stdin = nil
	} else if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Signal(os.Interrupt)
	}

	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-s.exited:
		s.cancel()
		return s.waitErr
	case <-timer.C:
		s.cancel()
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		<-s.exited
		return s.waitErr
	}
}

func (s *osRecordingSession) Stop() ([]byte, string, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, "", errors.New("recording already stopped")
	}
	s.closed = true
	s.mu.Unlock()

	defer func() {
		// Serialize with any in-flight ReadLevel so Windows can unlink outPath.
		s.levelMu.Lock()
		_ = os.Remove(s.outPath)
		s.levelMu.Unlock()
	}()

	waitErr := s.stopProcess()
	data, readErr := os.ReadFile(s.outPath)
	if readErr != nil {
		if waitErr != nil {
			return nil, "", fmt.Errorf("%s failed: %w (%s)", s.backend, waitErr, strings.TrimSpace(s.stderr.String()))
		}
		return nil, "", fmt.Errorf("read recorded audio: %w", readErr)
	}
	if len(data) < minWAVSizeBytes {
		if msg := strings.TrimSpace(s.stderr.String()); msg != "" {
			return nil, "", fmt.Errorf("%s captured no audio: %s", s.backend, msg)
		}
		return nil, "", errors.New("recording too short or silent")
	}
	return data, "audio/wav", nil
}

// Cancel terminates the capture immediately without blocking the UI thread and
// removes the temp WAV file after the child process exits (required on Windows).
func (s *osRecordingSession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	stdin := s.stdin
	s.stdin = nil
	s.mu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	s.cancel()
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	go func() {
		<-s.exited
		s.levelMu.Lock()
		_ = os.Remove(s.outPath)
		s.levelMu.Unlock()
	}()
	return nil
}
