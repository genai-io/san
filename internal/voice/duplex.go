package voice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// PCMInputSampleRate is the 16 kHz mono 16-bit LE PCM uplink rate expected by
	// Gemini Live and OpenAI/Qwen Realtime WebSocket sessions.
	PCMInputSampleRate = 16000
	// PCMOutputSampleRate is the 24 kHz mono 16-bit LE PCM downlink rate emitted by
	// Gemini Live and OpenAI Realtime audio streams.
	PCMOutputSampleRate = 24000
	// PCMFrameBytes is 40 ms of 16 kHz mono 16-bit PCM (640 samples * 2 bytes).
	PCMFrameBytes = 1280

	defaultEchoTailHoldoff = 250 * time.Millisecond
)

// EchoGuardMode controls how uplink microphone audio behaves while downlink
// audio is playing through the speaker.
type EchoGuardMode uint8

const (
	// EchoGuardDucking silences uplink mic frames while speaker playback is
	// active (plus a brief tail holdoff) so open laptop speakers never trigger
	// false self-barge-in without requiring CGO acoustic echo cancellation.
	EchoGuardDucking EchoGuardMode = iota
	// EchoGuardHeadphones passes every uplink frame through for true
	// simultaneous full-duplex speech when the user wears headphones.
	EchoGuardHeadphones
)

// InputStream emits continuous raw 16 kHz mono 16-bit LE PCM frames.
type InputStream interface {
	ReadFrame(ctx context.Context) ([]byte, error)
	ReadLevel() LevelSample
	Close() error
}

// OutputStream plays streaming raw mono 16-bit LE PCM chunks with instant
// barge-in flushing.
type OutputStream interface {
	WritePCM(pcm []byte) error
	Flush() error
	Active() bool
	Close() error
}

// DuplexAudio opens zero-CGO continuous PCM microphone and speaker streams.
type DuplexAudio interface {
	OpenInput(ctx context.Context) (InputStream, error)
	OpenOutput(ctx context.Context, sampleRate int) (OutputStream, error)
	Available() bool
	BackendName() string
}

// OSDuplexAudio implements DuplexAudio over lightweight OS CLI tools
// (`ffmpeg` / `ffplay`, `sox` `rec`/`play`, or Linux `arecord`/`aplay`).
type OSDuplexAudio struct {
	Recorder *OSRecorder
	GOOS     string
	LookPath func(string) (string, error)
}

func NewOSDuplexAudio(rec *OSRecorder) *OSDuplexAudio {
	if rec == nil {
		rec = NewOSRecorder()
	}
	return &OSDuplexAudio{
		Recorder: rec,
		GOOS:     rec.goos(),
		LookPath: rec.lookPath,
	}
}

func (d *OSDuplexAudio) recorder() *OSRecorder {
	if d != nil && d.Recorder != nil {
		return d.Recorder
	}
	return NewOSRecorder()
}

func (d *OSDuplexAudio) goos() string {
	if d != nil && d.GOOS != "" {
		return d.GOOS
	}
	return runtime.GOOS
}

func (d *OSDuplexAudio) lookPath(bin string) (string, error) {
	if d != nil && d.LookPath != nil {
		return d.LookPath(bin)
	}
	return exec.LookPath(bin)
}

func (d *OSDuplexAudio) Available() bool {
	if _, _, _, _, err := d.buildInputCommand(false); err != nil {
		return false
	}
	_, _, _, err := d.buildOutputCommand(PCMOutputSampleRate)
	return err == nil
}

func (d *OSDuplexAudio) BackendName() string {
	inName, _, _, _, err := d.buildInputCommand(false)
	if err != nil {
		return ""
	}
	outName, _, _, err := d.buildOutputCommand(PCMOutputSampleRate)
	if err != nil {
		return ""
	}
	if inName == outName {
		return inName
	}
	return inName + "/" + outName
}

func ffmpegRawPCMInputArgs(inputFormat, inputDev string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", inputFormat, "-i", inputDev,
		"-ac", "1", "-ar", strconv.Itoa(PCMInputSampleRate),
		"-f", "s16le", "-c:a", "pcm_s16le",
		"-flush_packets", "1", "pipe:1",
	}
}

func ffplayRawPCMArgs(rate string) []string {
	return []string{
		"-nodisp", "-autoexit", "-loglevel", "error",
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", "s16le", "-ar", rate, "-ac", "1", "-i", "pipe:0",
	}
}

func soxRawArgs(rate string) []string {
	return []string{"-q", "-t", "raw", "-r", rate, "-c", "1", "-b", "16", "-L", "-e", "signed-integer", "-"}
}

func (d *OSDuplexAudio) buildInputCommand(probe bool) (backend, bin string, args, extraEnv []string, err error) {
	rec := d.recorder()
	goos := d.goos()
	inputDev := rec.effectiveInputDev()
	inRate := strconv.Itoa(PCMInputSampleRate)
	switch goos {
	case "windows":
		p, lerr := d.lookPath("ffmpeg")
		if lerr != nil {
			return "", "", nil, nil, errors.New("no realtime microphone backend found; install ffmpeg")
		}
		dev := inputDev
		if dev == "" && probe {
			dev, err = rec.probeWindowsAudioDevice(p)
			if err != nil {
				return "", "", nil, nil, err
			}
		}
		return "ffmpeg", p, ffmpegRawPCMInputArgs("dshow", dev), nil, nil

	case "linux":
		if inputDev == "" {
			if p, lerr := d.lookPath("rec"); lerr == nil {
				return "sox", p, append([]string{"--buffer", "1280"}, soxRawArgs(inRate)...), nil, nil
			}
			if p, lerr := d.lookPath("arecord"); lerr == nil {
				return "arecord", p, []string{"-q", "-f", "S16_LE", "-r", inRate, "-c", "1", "-t", "raw", "-"}, nil, nil
			}
			if p, lerr := d.lookPath("ffmpeg"); lerr == nil {
				format := "pulse"
				if !rec.hasPulseAudio() {
					format = "alsa"
				}
				return "ffmpeg", p, ffmpegRawPCMInputArgs(format, "default"), nil, nil
			}
			return "", "", nil, nil, errors.New("no realtime microphone backend found; install sox, arecord, or ffmpeg")
		}
		if isALSADeviceName(inputDev) {
			if p, lerr := d.lookPath("arecord"); lerr == nil {
				return "arecord", p, []string{"-D", inputDev, "-q", "-f", "S16_LE", "-r", inRate, "-c", "1", "-t", "raw", "-"}, nil, nil
			}
			if p, lerr := d.lookPath("ffmpeg"); lerr == nil {
				return "ffmpeg", p, ffmpegRawPCMInputArgs("alsa", inputDev), nil, nil
			}
			return "", "", nil, nil, errors.New("selected ALSA microphone requires arecord or ffmpeg")
		}
		if p, lerr := d.lookPath("ffmpeg"); lerr == nil {
			format := "pulse"
			if !rec.hasPulseAudio() {
				format = "alsa"
			}
			return "ffmpeg", p, ffmpegRawPCMInputArgs(format, inputDev), nil, nil
		}
		if p, lerr := d.lookPath("rec"); lerr == nil {
			return "sox", p, append([]string{"--buffer", "1280"}, soxRawArgs(inRate)...), []string{"PULSE_SOURCE=" + inputDev, "AUDIODEV=" + inputDev}, nil
		}
		return "", "", nil, nil, errors.New("no realtime microphone backend found for selected device")

	default: // darwin and others
		if inputDev != "" {
			if p, lerr := d.lookPath("ffmpeg"); lerr == nil {
				return "ffmpeg", p, ffmpegRawPCMInputArgs("avfoundation", inputDev), nil, nil
			}
			if strings.HasPrefix(inputDev, ":") {
				return "", "", nil, nil, errors.New("selected AVFoundation microphone requires ffmpeg")
			}
		}
		if p, lerr := d.lookPath("rec"); lerr == nil {
			var env []string
			if inputDev != "" {
				env = []string{"AUDIODEV=" + inputDev}
			}
			return "sox", p, append([]string{"--buffer", "1280"}, soxRawArgs(inRate)...), env, nil
		}
		if p, lerr := d.lookPath("ffmpeg"); lerr == nil {
			dev := inputDev
			if dev == "" {
				dev = ":default"
			}
			return "ffmpeg", p, ffmpegRawPCMInputArgs("avfoundation", dev), nil, nil
		}
		return "", "", nil, nil, errors.New("no realtime microphone backend found; install sox or ffmpeg")
	}
}

func (d *OSDuplexAudio) buildOutputCommand(sampleRate int) (backend, bin string, args []string, err error) {
	if sampleRate <= 0 {
		sampleRate = PCMOutputSampleRate
	}
	rate := strconv.Itoa(sampleRate)
	switch d.goos() {
	case "windows":
		if p, lerr := d.lookPath("ffplay"); lerr == nil {
			return "ffplay", p, ffplayRawPCMArgs(rate), nil
		}
		return "", "", nil, errors.New("no realtime audio player found; install ffmpeg/ffplay")
	case "linux":
		if p, lerr := d.lookPath("aplay"); lerr == nil {
			return "aplay", p, []string{"-q", "-f", "S16_LE", "-r", rate, "-c", "1", "-t", "raw", "-"}, nil
		}
		if p, lerr := d.lookPath("play"); lerr == nil {
			return "sox", p, soxRawArgs(rate), nil
		}
		if p, lerr := d.lookPath("ffplay"); lerr == nil {
			return "ffplay", p, ffplayRawPCMArgs(rate), nil
		}
		return "", "", nil, errors.New("no realtime audio player found; install alsa-utils (aplay), sox, or ffplay")
	default: // darwin and others
		if p, lerr := d.lookPath("play"); lerr == nil {
			return "sox", p, soxRawArgs(rate), nil
		}
		if p, lerr := d.lookPath("ffplay"); lerr == nil {
			return "ffplay", p, ffplayRawPCMArgs(rate), nil
		}
		return "", "", nil, errors.New("no realtime audio player found; install sox (`play`) or ffplay")
	}
}

func (d *OSDuplexAudio) OpenInput(ctx context.Context) (InputStream, error) {
	_, bin, args, extraEnv, err := d.buildInputCommand(true)
	if err != nil {
		return nil, err
	}
	return startOSPCMInputStream(ctx, bin, args, extraEnv)
}

func startOSPCMInputStream(ctx context.Context, bin string, args, extraEnv []string) (*osPCMInputStream, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("voice duplex pipe: %w", err)
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, bin, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Environ(), extraEnv...)
	}
	var stderrBuf bytes.Buffer
	cmd.Stdout = pw
	cmd.Stderr = &limitedWriter{w: &stderrBuf, limit: 2048}
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		cancel()
		return nil, fmt.Errorf("voice duplex start input: %w", err)
	}
	_ = pw.Close()
	s := &osPCMInputStream{
		cmd:    cmd,
		cancel: cancel,
		stdout: pr,
		stderr: &stderrBuf,
		done:   make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		s.waitErr = cmd.Wait()
	}()
	return s, nil
}

func (d *OSDuplexAudio) OpenOutput(ctx context.Context, sampleRate int) (OutputStream, error) {
	if sampleRate <= 0 {
		sampleRate = PCMOutputSampleRate
	}
	_, bin, args, err := d.buildOutputCommand(sampleRate)
	if err != nil {
		return nil, err
	}
	return newOSPCMOutputStream(ctx, bin, args, sampleRate), nil
}

func newOSPCMOutputStream(ctx context.Context, bin string, args []string, sampleRate int) *osPCMOutputStream {
	if sampleRate <= 0 {
		sampleRate = PCMOutputSampleRate
	}
	return &osPCMOutputStream{
		parentCtx:  ctx,
		bin:        bin,
		args:       args,
		sampleRate: sampleRate,
	}
}

type limitedWriter struct {
	mu    sync.Mutex
	w     *bytes.Buffer
	limit int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rem := l.limit - l.w.Len(); rem > 0 {
		if len(p) > rem {
			_, _ = l.w.Write(p[:rem])
		} else {
			_, _ = l.w.Write(p)
		}
	}
	return len(p), nil
}

type osPCMInputStream struct {
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	stdout    *os.File
	stderr    *bytes.Buffer
	done      chan struct{}
	waitErr   error
	closeOnce sync.Once
	closed    atomic.Bool
	levelMu   sync.RWMutex
	level     LevelSample
}

func (s *osPCMInputStream) ReadFrame(ctx context.Context) ([]byte, error) {
	if s.closed.Load() {
		return nil, io.EOF
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = s.Close()
	})
	defer stopCancel()

	buf := make([]byte, PCMFrameBytes)
	n, err := io.ReadFull(s.stdout, buf)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	even := n &^ 1
	if even > 0 {
		frame := buf[:even]
		lvl := PCM16Level(frame)
		s.levelMu.Lock()
		s.level = LevelSample{Level: lvl, Sampled: true}
		s.levelMu.Unlock()
		if err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
			return frame, nil
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			<-s.done
			if msg := strings.TrimSpace(s.stderr.String()); msg != "" && s.waitErr != nil && !s.closed.Load() {
				return nil, fmt.Errorf("microphone stream ended: %s", msg)
			}
			return nil, io.EOF
		}
		return nil, err
	}
	return nil, io.EOF
}

func (s *osPCMInputStream) ReadLevel() LevelSample {
	s.levelMu.RLock()
	defer s.levelMu.RUnlock()
	return s.level
}

func (s *osPCMInputStream) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.cancel()
		_ = s.stdout.Close()
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
	})
	<-s.done
	return nil
}

type osPCMOutputStream struct {
	mu          sync.Mutex
	parentCtx   context.Context
	bin         string
	args        []string
	sampleRate  int
	gen         uint64
	cmd         *exec.Cmd
	cancel      context.CancelFunc
	stdin       *os.File
	done        chan struct{}
	activeUntil time.Time
	closed      bool
}

func (o *osPCMOutputStream) ensureRunningLocked() (uint64, *os.File, error) {
	if o.closed {
		return 0, nil, errors.New("voice output stream closed")
	}
	if o.cmd != nil && o.stdin != nil {
		return o.gen, o.stdin, nil
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return 0, nil, err
	}
	base := o.parentCtx
	if base == nil {
		base = context.Background()
	}
	cmdCtx, cancel := context.WithCancel(base)
	cmd := exec.CommandContext(cmdCtx, o.bin, o.args...)
	cmd.Stdin = pr
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		cancel()
		return 0, nil, err
	}
	_ = pr.Close()
	o.gen++
	myGen := o.gen
	done := make(chan struct{})
	o.cmd = cmd
	o.cancel = cancel
	o.stdin = pw
	o.done = done
	go func() {
		defer close(done)
		_ = cmd.Wait()
		o.mu.Lock()
		if o.gen == myGen {
			if o.stdin != nil {
				_ = o.stdin.Close()
				o.stdin = nil
			}
			if o.cancel != nil {
				o.cancel()
				o.cancel = nil
			}
			o.cmd = nil
			o.done = nil
			o.activeUntil = time.Time{}
		}
		o.mu.Unlock()
	}()
	return myGen, pw, nil
}

func (o *osPCMOutputStream) detachLocked() (*os.File, context.CancelFunc, *exec.Cmd, chan struct{}) {
	o.gen++
	stdin, cancel, cmd, done := o.stdin, o.cancel, o.cmd, o.done
	o.stdin = nil
	o.cancel = nil
	o.cmd = nil
	o.done = nil
	o.activeUntil = time.Time{}
	return stdin, cancel, cmd, done
}

func stopPCMPlayer(stdin *os.File, cancel context.CancelFunc, cmd *exec.Cmd, done chan struct{}) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		<-done
	}
}

func (o *osPCMOutputStream) WritePCM(pcm []byte) error {
	if len(pcm) == 0 {
		return nil
	}
	for attempt := range 2 {
		o.mu.Lock()
		myGen, stdin, err := o.ensureRunningLocked()
		o.mu.Unlock()
		if err != nil {
			return err
		}
		_, err = stdin.Write(pcm)
		if err == nil {
			bytesPerSec := o.sampleRate * 2
			if bytesPerSec <= 0 {
				bytesPerSec = PCMOutputSampleRate * 2
			}
			chunkDur := time.Duration(len(pcm)) * time.Second / time.Duration(bytesPerSec)
			o.mu.Lock()
			if o.gen == myGen {
				now := time.Now()
				base := o.activeUntil
				if base.Before(now) {
					base = now
				}
				o.activeUntil = base.Add(chunkDur)
			}
			o.mu.Unlock()
			return nil
		}
		o.mu.Lock()
		closed := o.closed
		if o.gen == myGen {
			s, c, p, d := o.detachLocked()
			o.mu.Unlock()
			stopPCMPlayer(s, c, p, d)
		} else {
			o.mu.Unlock()
		}
		if closed || attempt == 1 {
			return err
		}
	}
	return nil
}

func (o *osPCMOutputStream) Active() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.closed && o.cmd != nil && time.Now().Before(o.activeUntil)
}

func (o *osPCMOutputStream) Flush() error {
	o.mu.Lock()
	s, c, p, d := o.detachLocked()
	o.mu.Unlock()
	stopPCMPlayer(s, c, p, d)
	return nil
}

func (o *osPCMOutputStream) Close() error {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil
	}
	o.closed = true
	s, c, p, d := o.detachLocked()
	o.mu.Unlock()
	stopPCMPlayer(s, c, p, d)
	return nil
}

// EchoGuardedInput wraps an InputStream and silences uplink frames while
// downlink speaker playback is active (plus a tail holdoff) in EchoGuardDucking
// mode so open speakers do not feed back into the model's server VAD.
type EchoGuardedInput struct {
	Input       InputStream
	Output      OutputStream
	Mode        EchoGuardMode
	TailHoldoff time.Duration
	Now         func() time.Time

	modeInit     atomic.Bool
	liveMode     atomic.Uint32
	mu           sync.Mutex
	lastActiveAt time.Time
}

func (g *EchoGuardedInput) SetMode(mode EchoGuardMode) {
	if g == nil {
		return
	}
	g.liveMode.Store(uint32(mode))
	g.modeInit.Store(true)
}

func (g *EchoGuardedInput) currentMode() EchoGuardMode {
	if g.modeInit.Load() {
		return EchoGuardMode(g.liveMode.Load())
	}
	return g.Mode
}

func (g *EchoGuardedInput) now() time.Time {
	if g != nil && g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *EchoGuardedInput) holdoff() time.Duration {
	if g != nil && g.TailHoldoff > 0 {
		return g.TailHoldoff
	}
	return defaultEchoTailHoldoff
}

func (g *EchoGuardedInput) ReadFrame(ctx context.Context) ([]byte, error) {
	if g == nil || g.Input == nil {
		return nil, io.EOF
	}
	frame, err := g.Input.ReadFrame(ctx)
	if err != nil {
		return nil, err
	}
	if g.currentMode() == EchoGuardHeadphones || g.Output == nil {
		return frame, nil
	}
	now := g.now()
	g.mu.Lock()
	duck := false
	if g.Output.Active() {
		g.lastActiveAt = now
		duck = true
	} else if !g.lastActiveAt.IsZero() && now.Sub(g.lastActiveAt) < g.holdoff() {
		duck = true
	}
	g.mu.Unlock()
	if !duck {
		return frame, nil
	}
	clear(frame)
	return frame, nil
}

func (g *EchoGuardedInput) ReadLevel() LevelSample {
	if g == nil || g.Input == nil {
		return LevelSample{}
	}
	return g.Input.ReadLevel()
}

func (g *EchoGuardedInput) Close() error {
	if g == nil || g.Input == nil {
		return nil
	}
	return g.Input.Close()
}

// ParseEchoGuardMode parses user configuration values ("ducking" / "headphones").
func ParseEchoGuardMode(raw string) EchoGuardMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "headphones", "full", "duplex":
		return EchoGuardHeadphones
	default:
		return EchoGuardDucking
	}
}
