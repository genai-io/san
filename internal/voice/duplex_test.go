package voice

import (
	"context"
	"errors"
	"io"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type stubPCMInput struct {
	frames [][]byte
	idx    int
	level  LevelSample
	closed atomic.Bool
}

func (s *stubPCMInput) ReadFrame(ctx context.Context) ([]byte, error) {
	if s.closed.Load() {
		return nil, io.EOF
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.idx >= len(s.frames) {
		return nil, io.EOF
	}
	f := append([]byte(nil), s.frames[s.idx]...)
	s.idx++
	return f, nil
}

func (s *stubPCMInput) ReadLevel() LevelSample { return s.level }
func (s *stubPCMInput) Close() error {
	s.closed.Store(true)
	return nil
}

type stubPCMOutput struct {
	active  atomic.Bool
	flushed atomic.Int32
	written [][]byte
}

func (o *stubPCMOutput) WritePCM(pcm []byte) error {
	o.written = append(o.written, append([]byte(nil), pcm...))
	return nil
}
func (o *stubPCMOutput) Flush() error {
	o.flushed.Add(1)
	o.active.Store(false)
	return nil
}
func (o *stubPCMOutput) Active() bool { return o.active.Load() }
func (o *stubPCMOutput) Close() error { return nil }

func TestOSDuplexAudioCommandSelection(t *testing.T) {
	fakeLook := func(avail map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := avail[name]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		}
	}

	t.Run("darwin prefers sox rec and play when default device", func(t *testing.T) {
		d := &OSDuplexAudio{
			Recorder: &OSRecorder{GOOS: "darwin", LookPath: fakeLook(map[string]string{"rec": "/usr/bin/rec", "play": "/usr/bin/play"})},
			GOOS:     "darwin",
			LookPath: fakeLook(map[string]string{"rec": "/usr/bin/rec", "play": "/usr/bin/play"}),
		}
		if !d.Available() || d.BackendName() != "sox" {
			t.Fatalf("Available=%v BackendName=%q", d.Available(), d.BackendName())
		}
	})

	t.Run("darwin with explicit device prefers ffmpeg and ffplay", func(t *testing.T) {
		bins := map[string]string{"ffmpeg": "/opt/bin/ffmpeg", "ffplay": "/opt/bin/ffplay"}
		d := &OSDuplexAudio{
			Recorder: &OSRecorder{GOOS: "darwin", InputDev: ":1", LookPath: fakeLook(bins)},
			GOOS:     "darwin",
			LookPath: fakeLook(bins),
		}
		if !d.Available() || d.BackendName() != "ffmpeg/ffplay" {
			t.Fatalf("Available=%v BackendName=%q", d.Available(), d.BackendName())
		}
		inBackend, _, args, _, err := d.buildInputCommand(false)
		if err != nil || inBackend != "ffmpeg" {
			t.Fatalf("buildInputCommand = %q, %v", inBackend, err)
		}
		joined := ""
		for _, a := range args {
			joined += a + " "
		}
		if joined == "" || !containsAll(joined, "avfoundation", ":1", "s16le", "pipe:1") {
			t.Fatalf("unexpected darwin ffmpeg args: %v", args)
		}
	})

	t.Run("linux ALSA explicit device picks arecord and aplay", func(t *testing.T) {
		bins := map[string]string{"arecord": "/usr/bin/arecord", "aplay": "/usr/bin/aplay"}
		d := &OSDuplexAudio{
			Recorder: &OSRecorder{GOOS: "linux", InputDev: "plughw:1,0", LookPath: fakeLook(bins)},
			GOOS:     "linux",
			LookPath: fakeLook(bins),
		}
		if !d.Available() || d.BackendName() != "arecord/aplay" {
			t.Fatalf("Available=%v BackendName=%q", d.Available(), d.BackendName())
		}
	})

	t.Run("windows requires ffmpeg and ffplay", func(t *testing.T) {
		onlyFFmpeg := fakeLook(map[string]string{"ffmpeg": `C:\ffmpeg.exe`})
		d := &OSDuplexAudio{
			Recorder: &OSRecorder{GOOS: "windows", LookPath: onlyFFmpeg},
			GOOS:     "windows",
			LookPath: onlyFFmpeg,
		}
		if d.Available() {
			t.Fatal("expected Available=false without ffplay on windows")
		}
		both := fakeLook(map[string]string{"ffmpeg": `C:\ffmpeg.exe`, "ffplay": `C:\ffplay.exe`})
		d.LookPath = both
		d.Recorder.LookPath = both
		_, _, outArgs, err := d.buildOutputCommand(PCMOutputSampleRate)
		if err != nil {
			t.Fatalf("buildOutputCommand: %v", err)
		}
		joined := ""
		for _, a := range outArgs {
			joined += a + " "
		}
		if !containsAll(joined, "-ac 1", "-fflags nobuffer", "-flags low_delay", "-f s16le", "pipe:0") {
			t.Fatalf("unexpected ffplay args: %v", outArgs)
		}
	})

	t.Run("darwin default ffmpeg uses :default and rejects sox fallback for avfoundation :1", func(t *testing.T) {
		onlyFFmpeg := fakeLook(map[string]string{"ffmpeg": "/opt/bin/ffmpeg", "ffplay": "/opt/bin/ffplay"})
		d := &OSDuplexAudio{
			Recorder: &OSRecorder{GOOS: "darwin", LookPath: onlyFFmpeg},
			GOOS:     "darwin",
			LookPath: onlyFFmpeg,
		}
		_, _, args, _, err := d.buildInputCommand(false)
		if err != nil {
			t.Fatalf("buildInputCommand: %v", err)
		}
		joined := ""
		for _, a := range args {
			joined += a + " "
		}
		if !containsAll(joined, ":default", "-flush_packets 1") {
			t.Fatalf("expected :default and -flush_packets 1 in darwin ffmpeg args: %v", args)
		}

		onlySox := fakeLook(map[string]string{"rec": "/usr/bin/rec", "play": "/usr/bin/play"})
		dSox := &OSDuplexAudio{
			Recorder: &OSRecorder{GOOS: "darwin", InputDev: ":1", LookPath: onlySox},
			GOOS:     "darwin",
			LookPath: onlySox,
		}
		if _, _, _, _, err := dSox.buildInputCommand(false); err == nil {
			t.Fatal("expected error for avfoundation :1 device when ffmpeg is absent")
		}
	})
}

func TestOSPCMInputAndOutputStreams(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX /bin/sh and /bin/cat")
	}
	// Input stream reads raw PCM frames from a real subprocess pipe, computes level,
	// ignores trailing odd byte, and closes cleanly on double Close().
	// Use POSIX octal escapes so Linux dash /bin/sh matches macOS /bin/sh.
	in, err := startOSPCMInputStream(context.Background(), "/bin/sh", []string{"-c", `printf '\000\100\000\100\000\100\001'`}, nil)
	if err != nil {
		t.Fatalf("startOSPCMInputStream: %v", err)
	}
	frame, err := in.ReadFrame(context.Background())
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if len(frame) != 6 {
		t.Fatalf("expected 6 even PCM bytes, got %d", len(frame))
	}
	if lvl := in.ReadLevel(); !lvl.Sampled || lvl.Level <= 0 {
		t.Fatalf("expected sampled non-zero level, got %+v", lvl)
	}
	if err := in.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	if err := in.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}

	// Output stream writes PCM, marks Active, flushes cleanly, and recovers on next write.
	out := newOSPCMOutputStream(context.Background(), "/bin/cat", nil, PCMOutputSampleRate)
	pcm := make([]byte, 4800) // 100ms @ 24kHz mono s16le
	if err := out.WritePCM(pcm); err != nil {
		t.Fatalf("WritePCM 1: %v", err)
	}
	if !out.Active() {
		t.Fatal("expected output Active after writing 100ms PCM")
	}
	if err := out.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if out.Active() {
		t.Fatal("expected output inactive immediately after Flush")
	}
	if err := out.WritePCM(pcm); err != nil {
		t.Fatalf("WritePCM after Flush: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := out.WritePCM(pcm); err == nil {
		t.Fatal("expected error writing to closed output stream")
	}
}

func TestEchoGuardedInputDuckingAndHeadphones(t *testing.T) {
	loud := []byte{0x10, 0x20, 0x30, 0x40}
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	out := &stubPCMOutput{}
	in := &stubPCMInput{frames: [][]byte{loud, loud, loud, loud}}
	guarded := &EchoGuardedInput{
		Input:       in,
		Output:      out,
		Mode:        EchoGuardDucking,
		TailHoldoff: 250 * time.Millisecond,
		Now:         func() time.Time { return now },
	}

	// Frame 1: speaker active -> ducked to silence.
	out.active.Store(true)
	f1, err := guarded.ReadFrame(context.Background())
	if err != nil || !allZero(f1) || len(f1) != len(loud) {
		t.Fatalf("expected ducked silence while active, got %x err=%v", f1, err)
	}

	// Frame 2: speaker just stopped within 250ms holdoff -> still ducked.
	out.active.Store(false)
	now = now.Add(100 * time.Millisecond)
	f2, err := guarded.ReadFrame(context.Background())
	if err != nil || !allZero(f2) {
		t.Fatalf("expected ducked silence during tail holdoff, got %x err=%v", f2, err)
	}

	// Frame 3: past holdoff -> passes loud audio through untouched.
	now = now.Add(200 * time.Millisecond)
	f3, err := guarded.ReadFrame(context.Background())
	if err != nil || allZero(f3) {
		t.Fatalf("expected passthrough after holdoff, got %x err=%v", f3, err)
	}

	// Headphones mode passes through even while speaker is active.
	guarded.Mode = EchoGuardHeadphones
	out.active.Store(true)
	f4, err := guarded.ReadFrame(context.Background())
	if err != nil || allZero(f4) {
		t.Fatalf("expected headphones passthrough while active, got %x err=%v", f4, err)
	}

	if ParseEchoGuardMode("headphones") != EchoGuardHeadphones || ParseEchoGuardMode("ducking") != EchoGuardDucking {
		t.Fatal("unexpected ParseEchoGuardMode results")
	}
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
