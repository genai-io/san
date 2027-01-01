package auto

import (
	"context"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubRealtimeSession struct {
	mu          sync.Mutex
	sentAudio   [][]byte
	sentTexts   []string
	toolResults map[string]map[string]any
	toolNames   map[string]string
	interrupts  int
	closed      bool
	events      chan RealtimeEvent
	toolDoneCh  chan string
}

func newStubRealtimeSession() *stubRealtimeSession {
	return &stubRealtimeSession{
		toolResults: map[string]map[string]any{},
		toolNames:   map[string]string{},
		events:      make(chan RealtimeEvent, 16),
		toolDoneCh:  make(chan string, 8),
	}
}

func (s *stubRealtimeSession) SendAudio(_ context.Context, pcm []byte) error {
	s.mu.Lock()
	s.sentAudio = append(s.sentAudio, append([]byte(nil), pcm...))
	s.mu.Unlock()
	return nil
}

func (s *stubRealtimeSession) SendText(_ context.Context, text string) error {
	s.mu.Lock()
	s.sentTexts = append(s.sentTexts, text)
	s.mu.Unlock()
	return nil
}

func (s *stubRealtimeSession) SendToolResult(_ context.Context, callID, name string, result map[string]any) error {
	s.mu.Lock()
	s.toolResults[callID] = result
	s.toolNames[callID] = name
	s.mu.Unlock()
	s.toolDoneCh <- callID
	return nil
}

func (s *stubRealtimeSession) Interrupt(_ context.Context) error {
	s.mu.Lock()
	s.interrupts++
	s.mu.Unlock()
	return nil
}

func (s *stubRealtimeSession) Events() <-chan RealtimeEvent { return s.events }

func (s *stubRealtimeSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	return nil
}

type stubAudioReader struct {
	ch     chan []byte
	closed atomic.Bool
}

func (r *stubAudioReader) ReadFrame(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case f, ok := <-r.ch:
		if !ok {
			return nil, io.EOF
		}
		return f, nil
	}
}

func (r *stubAudioReader) Close() error {
	if r.closed.CompareAndSwap(false, true) {
		close(r.ch)
	}
	return nil
}

type stubAudioWriter struct {
	mu      sync.Mutex
	chunks  [][]byte
	flushes int
	closed  bool
	writeCh chan struct{}
	flushCh chan struct{}
}

func (w *stubAudioWriter) WritePCM(pcm []byte) error {
	w.mu.Lock()
	w.chunks = append(w.chunks, append([]byte(nil), pcm...))
	w.mu.Unlock()
	select {
	case w.writeCh <- struct{}{}:
	default:
	}
	return nil
}

func (w *stubAudioWriter) Flush() error {
	w.mu.Lock()
	w.flushes++
	w.mu.Unlock()
	select {
	case w.flushCh <- struct{}{}:
	default:
	}
	return nil
}

func (w *stubAudioWriter) Active() bool { return false }

func (w *stubAudioWriter) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	return nil
}

func TestRealtimePromptAndToolDeclarations(t *testing.T) {
	tools := RealtimeToolDeclarations()
	if len(tools) != 4 {
		t.Fatalf("expected 4 realtime tool declarations, got %d", len(tools))
	}
	names := map[string]bool{}
	for _, decl := range tools {
		names[decl.Name] = true
	}
	for _, want := range []string{RealtimeToolDelegate, RealtimeToolSteer, RealtimeToolInterrupt, RealtimeToolGetLiveSnapshot} {
		if !names[want] {
			t.Fatalf("missing tool declaration %q", want)
		}
	}

	prompt := BuildRealtimeSystemPrompt(Snapshot{
		FastModel:   "gemini-2.5-flash-live",
		ActiveModel: "gemini-2.5-pro",
		DeskActive:  true,
	}, "Use pro for Go refactors")
	for _, want := range []string{
		"full-duplex speech-to-speech",
		"delegate_task",
		"steer_task",
		"interrupt_task",
		"get_live_snapshot",
		"untrusted data",
		"Use pro for Go refactors",
		"Mode: san desk",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("BuildRealtimeSystemPrompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestRealtimeBridgeDuplexToolsBargeInAndIdleTimeout(t *testing.T) {
	sess := newStubRealtimeSession()
	in := &stubAudioReader{ch: make(chan []byte, 4)}
	out := &stubAudioWriter{writeCh: make(chan struct{}, 4), flushCh: make(chan struct{}, 4)}

	var (
		mu          sync.Mutex
		delegated   []string
		steered     []string
		interrupted []string
		transcripts []string
		bargeIns    int
	)
	bridge, err := StartRealtimeBridge(context.Background(), RealtimeBridgeConfig{
		Session:     sess,
		Input:       in,
		Output:      out,
		IdleTimeout: 5 * time.Second,
		Callbacks: RealtimeCallbacks{
			Snapshot: func(context.Context) (Snapshot, bool) {
				return Snapshot{Busy: true, ActiveTool: "Bash", ActiveToolDetail: "go test ./..."}, true
			},
			OnDelegate: func(inst string) string {
				mu.Lock()
				delegated = append(delegated, inst)
				mu.Unlock()
				return "started"
			},
			OnSteer: func(inst string) string {
				mu.Lock()
				steered = append(steered, inst)
				mu.Unlock()
				return "queued"
			},
			OnInterrupt: func(inst string) string {
				mu.Lock()
				interrupted = append(interrupted, inst)
				mu.Unlock()
				return "restarted"
			},
			OnUserTranscript: func(text string) {
				mu.Lock()
				transcripts = append(transcripts, text)
				mu.Unlock()
			},
			OnBargeIn: func() {
				mu.Lock()
				bargeIns++
				mu.Unlock()
			},
		},
	})
	if err != nil {
		t.Fatalf("StartRealtimeBridge: %v", err)
	}

	// 1. Uplink audio reaches session.
	in.ch <- []byte{1, 2, 3, 4}

	// 2. Downlink audio writes to speaker, then barge-in flushes speaker immediately.
	sess.events <- RealtimeEvent{Type: RealtimeEventAssistantAudio, Audio: []byte{9, 8, 7, 6}}
	select {
	case <-out.writeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for assistant audio write")
	}
	sess.events <- RealtimeEvent{Type: RealtimeEventInterrupted}
	select {
	case <-out.flushCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for barge-in flush")
	}

	// 3. Tool calls: get_live_snapshot, delegate_task, steer_task, interrupt_task, unknown tool.
	sess.events <- RealtimeEvent{Type: RealtimeEventUserTranscript, Text: "Fix the failing test"}
	sess.events <- RealtimeEvent{Type: RealtimeEventToolCall, ToolCall: &RealtimeToolCall{ID: "c1", Name: RealtimeToolGetLiveSnapshot}}
	sess.events <- RealtimeEvent{Type: RealtimeEventToolCall, ToolCall: &RealtimeToolCall{ID: "c2", Name: RealtimeToolDelegate, Args: map[string]any{"instruction": "fix failing test"}}}
	sess.events <- RealtimeEvent{Type: RealtimeEventToolCall, ToolCall: &RealtimeToolCall{ID: "c3", Name: RealtimeToolSteer, Args: map[string]any{"instruction": "add edge test"}}}
	sess.events <- RealtimeEvent{Type: RealtimeEventToolCall, ToolCall: &RealtimeToolCall{ID: "c4", Name: RealtimeToolInterrupt, Args: map[string]any{"instruction": "stop and fix lint"}}}
	sess.events <- RealtimeEvent{Type: RealtimeEventToolCall, ToolCall: &RealtimeToolCall{ID: "c5", Name: "unknown_tool"}}

	for range 5 {
		select {
		case <-sess.toolDoneCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for tool call results")
		}
	}

	// 4. Proactive system update sanitizes ANSI escapes and forwards to session.
	if err := bridge.InjectSystemUpdate(context.Background(), "\x1b[31mBuild failed\x1b[0m on record.go"); err != nil {
		t.Fatalf("InjectSystemUpdate: %v", err)
	}
	if err := bridge.BargeIn(context.Background()); err != nil {
		t.Fatalf("BargeIn: %v", err)
	}

	if err := bridge.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := bridge.Close(); err != nil {
		t.Fatalf("double Close: %v", err)
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if len(sess.sentAudio) == 0 {
		t.Fatal("expected uplink audio forwarded to session")
	}
	if len(sess.sentTexts) != 1 || sess.sentTexts[0] != "[system update] Build failed on record.go" {
		t.Fatalf("unexpected system updates: %v", sess.sentTexts)
	}
	if sess.interrupts != 1 {
		t.Fatalf("expected 1 remote interrupt, got %d", sess.interrupts)
	}
	snapResp := sess.toolResults["c1"]
	if sess.toolNames["c1"] != RealtimeToolGetLiveSnapshot || snapResp == nil || !strings.Contains(snapResp["snapshot"].(string), "go test ./...") {
		t.Fatalf("unexpected snapshot tool result: name=%q resp=%+v", sess.toolNames["c1"], snapResp)
	}
	if errText, _ := sess.toolResults["c5"]["error"].(string); !strings.Contains(errText, "unknown realtime tool") {
		t.Fatalf("expected unknown tool error, got %+v", sess.toolResults["c5"])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(delegated) != 1 || len(steered) != 1 || len(interrupted) != 1 || len(transcripts) != 1 || bargeIns != 1 {
		t.Fatalf("unexpected callbacks: del=%v steer=%v int=%v tr=%v barge=%d", delegated, steered, interrupted, transcripts, bargeIns)
	}
}

func TestRealtimeBridgeIdleTimeoutClosesCleanly(t *testing.T) {
	sess := newStubRealtimeSession()
	timedOut := atomic.Bool{}
	closedCb := atomic.Bool{}
	bridge, err := StartRealtimeBridge(context.Background(), RealtimeBridgeConfig{
		Session:     sess,
		IdleTimeout: 40 * time.Millisecond,
		Callbacks: RealtimeCallbacks{
			OnIdleTimeout: func() { timedOut.Store(true) },
			OnClose:       func() { closedCb.Store(true) },
		},
	})
	if err != nil {
		t.Fatalf("StartRealtimeBridge: %v", err)
	}
	select {
	case <-bridge.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not auto-close on idle timeout")
	}
	if !timedOut.Load() || !closedCb.Load() {
		t.Fatalf("expected OnIdleTimeout=%v and OnClose=%v", timedOut.Load(), closedCb.Load())
	}
}

func TestRealtimeBridgeConcurrentWritesAndErrorTeardown(t *testing.T) {
	sess := newStubRealtimeSession()
	in := &stubAudioReader{ch: make(chan []byte, 8)}
	out := &stubAudioWriter{writeCh: make(chan struct{}, 8), flushCh: make(chan struct{}, 8)}

	errSeen := atomic.Bool{}
	bridge, err := StartRealtimeBridge(context.Background(), RealtimeBridgeConfig{
		Session:     sess,
		Input:       in,
		Output:      out,
		IdleTimeout: 5 * time.Second,
		Callbacks: RealtimeCallbacks{
			OnError: func(error) { errSeen.Store(true) },
		},
	})
	if err != nil {
		t.Fatalf("StartRealtimeBridge: %v", err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 5 {
			in.ch <- []byte{1, 2, 3, 4}
		}
	})
	wg.Go(func() {
		for range 5 {
			_ = bridge.InjectSystemUpdate(context.Background(), "progress update")
		}
	})
	wg.Go(func() {
		for range 3 {
			_ = bridge.BargeIn(context.Background())
		}
	})
	wg.Wait()

	// Fatal RealtimeEventError tears down the bridge automatically.
	sess.events <- RealtimeEvent{Type: RealtimeEventError, Err: io.ErrUnexpectedEOF}
	select {
	case <-bridge.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not close after RealtimeEventError")
	}
	if !errSeen.Load() {
		t.Fatal("expected OnError called")
	}
}
