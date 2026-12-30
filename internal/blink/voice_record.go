package blink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// OSRecorder captures 16kHz mono 16-bit PCM WAV using lightweight OS CLI tools
// (sox `rec`, `ffmpeg`, or Linux `arecord`) without introducing cgo.
type OSRecorder struct {
	GOOS     string
	LookPath func(string) (string, error)
	InputDev string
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
	_, _, _, err := r.buildCommand("")
	return err == nil
}

func (r *OSRecorder) BackendName() string {
	name, _, _, err := r.buildCommand("")
	if err != nil {
		return ""
	}
	return name
}

func (r *OSRecorder) buildCommand(outPath string) (backend string, bin string, args []string, err error) {
	goos := r.goos()
	if p, lerr := r.lookPath("rec"); lerr == nil {
		return "sox", p, []string{"-q", "-t", "wav", "-r", "16000", "-c", "1", "-b", "16", outPath}, nil
	}
	if p, lerr := r.lookPath("ffmpeg"); lerr == nil {
		dev := r.InputDev
		switch goos {
		case "darwin":
			if dev == "" {
				dev = ":default"
			}
			return "ffmpeg", p, []string{
				"-hide_banner", "-loglevel", "error", "-y",
				"-f", "avfoundation", "-i", dev,
				"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", outPath,
			}, nil
		case "linux":
			if dev == "" {
				dev = "default"
			}
			return "ffmpeg", p, []string{
				"-hide_banner", "-loglevel", "error", "-y",
				"-f", "pulse", "-i", dev,
				"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", outPath,
			}, nil
		case "windows":
			if dev == "" {
				dev = "audio=default"
			}
			return "ffmpeg", p, []string{
				"-hide_banner", "-loglevel", "error", "-y",
				"-f", "dshow", "-i", dev,
				"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", outPath,
			}, nil
		}
	}
	if goos == "linux" {
		if p, lerr := r.lookPath("arecord"); lerr == nil {
			return "arecord", p, []string{"-q", "-f", "S16_LE", "-r", "16000", "-c", "1", "-t", "wav", outPath}, nil
		}
	}
	return "", "", nil, errors.New("no microphone recorder found; install ffmpeg (e.g. `brew install ffmpeg`) or sox (`brew install sox`)")
}

func (r *OSRecorder) Start(ctx context.Context) (RecordingSession, error) {
	tmp, err := os.CreateTemp("", "san-blink-voice-*.wav")
	if err != nil {
		return nil, fmt.Errorf("create temp wav: %w", err)
	}
	outPath := tmp.Name()
	_ = tmp.Close()

	backend, bin, args, err := r.buildCommand(outPath)
	if err != nil {
		_ = os.Remove(outPath)
		return nil, err
	}

	recCtx, cancel := context.WithTimeout(ctx, MaxVoiceRecordDuration)
	cmd := exec.CommandContext(recCtx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	var stdin io.WriteCloser
	if backend == "ffmpeg" {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			cancel()
			_ = os.Remove(outPath)
			return nil, fmt.Errorf("open ffmpeg stdin: %w", err)
		}
	}
	if err := cmd.Start(); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		cancel()
		_ = os.Remove(outPath)
		return nil, fmt.Errorf("start %s recorder: %w", backend, err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	return &osRecordingSession{
		backend: backend,
		outPath: outPath,
		cmd:     cmd,
		stdin:   stdin,
		stderr:  &stderr,
		cancel:  cancel,
		done:    done,
	}, nil
}

type osRecordingSession struct {
	mu      sync.Mutex
	closed  bool
	backend string
	outPath string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stderr  *bytes.Buffer
	cancel  context.CancelFunc
	done    chan error
}

func (s *osRecordingSession) stopProcess() error {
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
	case err := <-s.done:
		s.cancel()
		return err
	case <-timer.C:
		s.cancel()
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		return <-s.done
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

	defer os.Remove(s.outPath)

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

func (s *osRecordingSession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	defer os.Remove(s.outPath)
	s.cancel()
	if s.stdin != nil {
		_ = s.stdin.Close()
		s.stdin = nil
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	select {
	case <-s.done:
	case <-time.After(500 * time.Millisecond):
	}
	return nil
}
