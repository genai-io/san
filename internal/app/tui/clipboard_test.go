package tui

import (
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go/term"
)

func TestCtrlCCopiesSelectionWithoutClearingDraftOrInterrupting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 100, 24)
	t.Cleanup(func() {
		mail.Unregister(mail.Main)
		task.SetLifecycleHandler(nil)
	})

	// Populate transcript with selectable text and render once so ScrollView layout exists.
	h.view.Document.Clear()
	h.view.Document.Append(chat.NewUserMessage("copy this exact phrase from transcript"))
	h.Engine().RequestRender()
	h.Engine().RenderNow()

	selectRow0 := func() string {
		h.Engine().DispatchEvent(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, ScreenX: 2, ScreenY: 0})
		h.Engine().DispatchEvent(term.MouseEvent{Type: term.MouseDrag, Button: term.MouseLeft, ScreenX: 16, ScreenY: 0})
		h.Engine().DispatchEvent(term.MouseEvent{Type: term.MouseRelease, Button: term.MouseLeft, ScreenX: 16, ScreenY: 0})
		return h.Engine().Selection()
	}

	// 1. With non-empty draft in Composer, Ctrl+C copies active selection and preserves the draft.
	h.view.Composer.SetText("keep my important draft")
	sel := selectRow0()
	if sel == "" {
		t.Fatalf("expected non-empty mouse drag selection on transcript row 0")
	}
	beforeLen := len(ht.RawOutput())
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl})

	if got := h.view.Composer.Text(); got != "keep my important draft" {
		t.Fatalf("Ctrl+C with active selection cleared composer draft: got %q, want %q", got, "keep my important draft")
	}
	if h.Engine().Selection() != "" {
		t.Fatalf("expected Ctrl+C copy to clear selection highlight, still got %q", h.Engine().Selection())
	}
	if delta := ht.RawOutput()[beforeLen:]; !strings.Contains(delta, "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 clipboard sequence on Ctrl+C copy, delta len=%d", len(delta))
	}
	if !strings.Contains(h.statusMsg, "Copied ") {
		t.Fatalf("expected 'Copied N chars' toast, got %q", h.statusMsg)
	}

	// 2. Pressing Ctrl+C again with NO selection clears the composer draft normally.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl})
	if got := h.view.Composer.Text(); got != "" {
		t.Fatalf("Ctrl+C without selection should clear composer draft, got %q", got)
	}

	// 3. While streaming, Ctrl+C with active selection copies without interrupting the turn.
	h.streaming = true
	if sel := selectRow0(); sel == "" {
		t.Fatalf("expected selection while streaming")
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl})
	if !h.streaming {
		t.Fatalf("Ctrl+C with active selection must not interrupt an active streaming turn")
	}
	h.streaming = false

	// 4. While a docked AskUserQuestion prompt is open, Ctrl+C with transcript selection copies
	// without cancelling the docked prompt.
	cancelled := false
	q := overlay.NewQuestion(&tool.QuestionRequest{
		ID:        "q-copy",
		Questions: []tool.Question{{Header: "CHOOSE", Question: "Pick one", Options: []tool.QuestionOption{{Label: "A"}}}},
	}, func(resp *tool.QuestionResponse) {
		if resp == nil {
			cancelled = true
		}
	})
	h.showDockedPrompt(q)
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	if sel := selectRow0(); sel == "" {
		t.Fatalf("expected transcript selection while docked prompt is active")
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl})
	if cancelled || !h.view.Prompt.Active() {
		t.Fatalf("Ctrl+C with active selection must not cancel docked prompt")
	}
	h.clearDockedPrompt()

	// 5. Ctrl+Shift+C also copies active selection without clearing draft.
	h.view.Composer.SetText("preserve on ctrl+shift+c")
	if sel := selectRow0(); sel == "" {
		t.Fatalf("expected selection before Ctrl+Shift+C")
	}
	beforeShift := len(ht.RawOutput())
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl | term.ModShift})
	if got := h.view.Composer.Text(); got != "preserve on ctrl+shift+c" {
		t.Fatalf("Ctrl+Shift+C cleared composer draft: got %q", got)
	}
	if h.Engine().Selection() != "" {
		t.Fatalf("expected Ctrl+Shift+C to clear selection highlight, got %q", h.Engine().Selection())
	}
	if delta := ht.RawOutput()[beforeShift:]; !strings.Contains(delta, "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 on Ctrl+Shift+C, delta len=%d", len(delta))
	}

	// 6. Mouse drag selection inside Composer input box copies text without clearing the draft.
	h.view.Composer.SetText("copy from composer input")
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	composerRow := -1
	for i, line := range ht.ScreenLines() {
		if strings.Contains(line, "copy from composer input") {
			composerRow = i
			break
		}
	}
	if composerRow < 0 {
		t.Fatalf("composer text not rendered on screen:\n%s", strings.Join(ht.ScreenLines(), "\n"))
	}
	beforeComp := len(ht.RawOutput())
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, ScreenX: 2, ScreenY: composerRow})
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MouseDrag, Button: term.MouseLeft, ScreenX: 16, ScreenY: composerRow})
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MouseRelease, Button: term.MouseLeft, ScreenX: 16, ScreenY: composerRow})
	if got := h.view.Composer.Selection(); !strings.Contains(got, "copy from") {
		t.Fatalf("expected Composer drag selection to capture text, got %q", got)
	}
	if delta := ht.RawOutput()[beforeComp:]; !strings.Contains(delta, "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 on Composer copy-on-select, delta len=%d", len(delta))
	}
	if got := h.view.Composer.Text(); got != "copy from composer input" {
		t.Fatalf("Composer drag selection altered draft: %q", got)
	}
}

func TestEncodeUTF16LEWithBOM(t *testing.T) {
	want := "你好 San 🚀 line1\nline2"
	encoded := encodeUTF16LEWithBOM(want)
	if len(encoded) < 2 || encoded[0] != 0xFF || encoded[1] != 0xFE {
		t.Fatalf("expected UTF-16LE BOM (0xFF 0xFE), got %x", encoded[:min(2, len(encoded))])
	}
	if (len(encoded)-2)%2 != 0 {
		t.Fatalf("expected even UTF-16 byte length after BOM, got %d", len(encoded)-2)
	}
	units := make([]uint16, (len(encoded)-2)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(encoded[2+i*2:])
	}
	if got := string(utf16.Decode(units)); got != want {
		t.Fatalf("decoded UTF-16LE = %q, want %q", got, want)
	}
}
