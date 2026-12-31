package voice

import (
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxSpokenRunes = 400

var (
	mdCodeFenceRe     = regexp.MustCompile("(?s)```.*?```")
	mdOpenCodeFenceRe = regexp.MustCompile("(?s)```.*$")
	mdLinkRe          = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdHeadingRe       = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	mdBulletRe        = regexp.MustCompile(`(?m)^\s*[-*+]\s+`)
	whitespaceRe      = regexp.MustCompile(`\s+`)
)

// SanitizeForSpeech strips markdown noise and code fences (including unclosed
// trailing fences) so voice replies sound natural when spoken aloud.
func SanitizeForSpeech(raw string) string {
	s := mdCodeFenceRe.ReplaceAllString(raw, " ")
	s = mdOpenCodeFenceRe.ReplaceAllString(s, " ")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = mdHeadingRe.ReplaceAllString(s, "")
	s = mdBulletRe.ReplaceAllString(s, "")
	s = strings.NewReplacer("`", "", "**", "", "__", "", "*", "").Replace(s)
	s = whitespaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	if utf8.RuneCountInString(s) > maxSpokenRunes {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:maxSpokenRunes])) + "…"
	}
	return s
}

// OSSpeaker speaks concise replies via OS-native TTS (`say` on macOS,
// `espeak-ng` / `spd-say` on Linux, PowerShell System.Speech on Windows)
// passing text exclusively over stdin (never argv) with race-free barge-in.
type OSSpeaker struct {
	GOOS     string
	LookPath func(string) (string, error)

	mu          sync.Mutex
	gen         uint64
	cmd         *exec.Cmd
	cancel      context.CancelFunc
	backendName string
	spdSayBin   string
}

func NewOSSpeaker() *OSSpeaker {
	return &OSSpeaker{
		GOOS:     runtime.GOOS,
		LookPath: exec.LookPath,
	}
}

func (s *OSSpeaker) goos() string {
	if s != nil && s.GOOS != "" {
		return s.GOOS
	}
	return runtime.GOOS
}

func (s *OSSpeaker) lookPath(bin string) (string, error) {
	if s != nil && s.LookPath != nil {
		return s.LookPath(bin)
	}
	return exec.LookPath(bin)
}

// resolveCommand returns the TTS binary, static flags that read text from stdin,
// and backend name. Never places LLM output into argv to prevent CLI flag injection.
func (s *OSSpeaker) resolveCommand() (backend, bin string, args []string, ok bool) {
	switch s.goos() {
	case "darwin":
		if p, err := s.lookPath("say"); err == nil {
			return "say", p, []string{"-f", "-"}, true
		}
	case "linux":
		if p, err := s.lookPath("espeak-ng"); err == nil {
			return "espeak-ng", p, []string{"--stdin"}, true
		}
		if p, err := s.lookPath("spd-say"); err == nil {
			return "spd-say", p, []string{"-w", "-e"}, true
		}
	case "windows":
		if p, err := s.lookPath("powershell"); err == nil {
			// Avoid -WindowStyle Hidden: powershell inherits the host console
			// and ShowWindow(SW_HIDE) would hide the user's conhost window.
			return "powershell", p, []string{
				"-NoLogo", "-NoProfile", "-NonInteractive", "-Command",
				"Add-Type -AssemblyName System.Speech; $r = New-Object System.IO.StreamReader([Console]::OpenStandardInput(), [System.Text.Encoding]::UTF8); $t = $r.ReadToEnd(); if ($t) { $s = New-Object System.Speech.Synthesis.SpeechSynthesizer; $s.Speak($t); $s.Dispose() }",
			}, true
		}
	}
	return "", "", nil, false
}

func (s *OSSpeaker) Available() bool {
	_, _, _, ok := s.resolveCommand()
	return ok
}

func (s *OSSpeaker) BackendName() string {
	backend, _, _, ok := s.resolveCommand()
	if !ok {
		return ""
	}
	return backend
}

// Speak starts non-blocking TTS playback for text, atomically cancelling any
// prior utterance. Text is fed strictly via stdin.
func (s *OSSpeaker) Speak(ctx context.Context, text string) error {
	clean := SanitizeForSpeech(text)
	if clean == "" {
		return nil
	}
	backend, bin, args, ok := s.resolveCommand()
	if !ok {
		return nil
	}

	s.mu.Lock()
	s.gen++
	myGen := s.gen
	prevCancel, prevCmd, prevBackend, prevSpd := s.detachLocked()
	s.mu.Unlock()

	stopTTSProcess(prevCancel, prevCmd, prevBackend, prevSpd)

	speakCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(speakCtx, bin, args...)
	cmd.Stdin = strings.NewReader(clean)
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}

	s.mu.Lock()
	if s.gen != myGen {
		s.mu.Unlock()
		stopTTSProcess(cancel, cmd, backend, bin)
		go func() { _ = cmd.Wait() }()
		return nil
	}
	s.cmd = cmd
	s.cancel = cancel
	s.backendName = backend
	if backend == "spd-say" {
		s.spdSayBin = bin
	}
	s.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		if s.cmd == cmd {
			s.cmd = nil
			s.cancel = nil
			s.backendName = ""
			s.spdSayBin = ""
		}
		s.mu.Unlock()
		cancel()
	}()
	return nil
}

// Stop immediately interrupts any in-flight spoken reply (barge-in).
func (s *OSSpeaker) Stop() {
	s.mu.Lock()
	s.gen++
	cancel, cmd, backend, spdBin := s.detachLocked()
	s.mu.Unlock()

	stopTTSProcess(cancel, cmd, backend, spdBin)
}

func (s *OSSpeaker) detachLocked() (context.CancelFunc, *exec.Cmd, string, string) {
	cancel := s.cancel
	cmd := s.cmd
	backend := s.backendName
	spdBin := s.spdSayBin
	s.cancel = nil
	s.cmd = nil
	s.backendName = ""
	s.spdSayBin = ""
	return cancel, cmd, backend, spdBin
}

func stopTTSProcess(cancel context.CancelFunc, cmd *exec.Cmd, backend, spdBin string) {
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if backend == "spd-say" && spdBin != "" {
		go func() {
			ctx, c := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer c()
			_ = exec.CommandContext(ctx, spdBin, "-C").Run()
		}()
	}
}
