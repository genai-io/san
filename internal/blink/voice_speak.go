package blink

import (
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"
)

const maxSpokenRunes = 400

var (
	mdCodeFenceRe = regexp.MustCompile("(?s)```.*?```")
	mdLinkRe      = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdHeadingRe   = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	mdBulletRe    = regexp.MustCompile(`(?m)^\s*[-*+]\s+`)
	whitespaceRe  = regexp.MustCompile(`\s+`)
)

// SanitizeForSpeech strips markdown noise and code fences so Blink voice
// replies sound natural and concise when spoken aloud.
func SanitizeForSpeech(raw string) string {
	s := mdCodeFenceRe.ReplaceAllString(raw, " ")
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

// OSSpeaker speaks concise Blink replies via OS-native TTS (`say` on macOS,
// `espeak-ng` / `spd-say` on Linux) with instant barge-in cancellation.
type OSSpeaker struct {
	GOOS     string
	LookPath func(string) (string, error)

	mu     sync.Mutex
	cmd    *exec.Cmd
	cancel context.CancelFunc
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

func (s *OSSpeaker) resolveCommand(text string) (string, []string, bool) {
	switch s.goos() {
	case "darwin":
		if p, err := s.lookPath("say"); err == nil {
			return p, []string{text}, true
		}
	case "linux":
		if p, err := s.lookPath("espeak-ng"); err == nil {
			return p, []string{text}, true
		}
		if p, err := s.lookPath("spd-say"); err == nil {
			return p, []string{"-w", text}, true
		}
	}
	return "", nil, false
}

func (s *OSSpeaker) Available() bool {
	_, _, ok := s.resolveCommand("test")
	return ok
}

// Speak starts non-blocking TTS playback for text, cancelling any prior active utterance.
func (s *OSSpeaker) Speak(ctx context.Context, text string) error {
	clean := SanitizeForSpeech(text)
	if clean == "" {
		return nil
	}
	s.Stop()

	bin, args, ok := s.resolveCommand(clean)
	if !ok {
		return nil
	}

	speakCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(speakCtx, bin, args...)
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}

	s.mu.Lock()
	s.cmd = cmd
	s.cancel = cancel
	s.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		if s.cmd == cmd {
			s.cmd = nil
			s.cancel = nil
		}
		s.mu.Unlock()
		cancel()
	}()
	return nil
}

// Stop immediately interrupts any in-flight spoken reply (barge-in).
func (s *OSSpeaker) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	cmd := s.cmd
	s.cancel = nil
	s.cmd = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
