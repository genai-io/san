package overlay

import (
	"errors"
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestDeskSessionMenuInlineRenameAndReply(t *testing.T) {
	var renamedName, renamedRole string
	var replied string
	var lastAct string

	menu := NewDeskSessionMenu(DeskSessionMenuOptions{
		Name:    "api",
		Role:    "Go API",
		Tagline: "idle · main",
		Actions: []DeskMenuAction{
			{ID: "open", Label: "Open", Key: 'o', KeyHint: "Enter"},
			{ID: "rename", Label: "Rename", Key: 'r', KeyHint: "r"},
			{ID: "reply", Label: "Reply", Key: 'm', KeyHint: "m"},
			{ID: "drop", Label: "Drop", Key: 'd', KeyHint: "d", Warning: true},
		},
		OnAction: func(id string) { lastAct = id },
		OnRename: func(newName, newRole string) error {
			if newName == "taken" {
				return errors.New("already taken")
			}
			renamedName, renamedRole = newName, newRole
			return nil
		},
		OnReply: func(msg string) error {
			replied = msg
			return nil
		},
	})
	menu.SetFocused(true)

	ctx := tui.RenderContext{}
	out := ansi.Strip(strings.Join(menu.Render(ctx, 44), "\n"))
	if !strings.Contains(out, "▎ Open") || !strings.Contains(out, "Rename") || !strings.Contains(out, "Reply") {
		t.Fatalf("missing focus bar or actions in menu:\n%s", out)
	}

	// Press 'r' enters inline Rename without leaving the popover.
	menu.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r'})
	if menu.Mode() != DeskMenuRename {
		t.Fatalf("mode = %v, want DeskMenuRename", menu.Mode())
	}
	renameOut := ansi.Strip(strings.Join(menu.Render(ctx, 44), "\n"))
	if !strings.Contains(renameOut, "Rename") || !strings.Contains(renameOut, "Go API") {
		t.Fatalf("expected inline rename form with current values:\n%s", renameOut)
	}

	// Ctrl+U clears name, type "taken", Enter shows inline error without closing.
	menu.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	menu.HandlePaste(term.PasteEvent{Text: "taken"})
	menu.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !strings.Contains(ansi.Strip(strings.Join(menu.Render(ctx, 44), "\n")), "already taken") {
		t.Fatal("expected inline error shown when OnRename returns error")
	}

	// Replace with "backend", Tab to role, update role, Enter submits.
	menu.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	menu.HandlePaste(term.PasteEvent{Text: "backend"})
	menu.HandleKey(term.KeyEvent{Code: term.KeyTab})
	menu.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	menu.HandlePaste(term.PasteEvent{Text: "Payments API"})
	menu.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if renamedName != "backend" || renamedRole != "Payments API" {
		t.Fatalf("renamed = (%q, %q), want (backend, Payments API)", renamedName, renamedRole)
	}

	// Esc returns to actions; 'm' enters inline Reply; Enter sends reply.
	menu.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if menu.Mode() != DeskMenuActions {
		t.Fatalf("expected Esc to return to actions, got %v", menu.Mode())
	}
	menu.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'm'})
	if menu.Mode() != DeskMenuReply {
		t.Fatalf("mode = %v, want DeskMenuReply", menu.Mode())
	}
	menu.HandlePaste(term.PasteEvent{Text: "run tests"})
	menu.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if replied != "run tests" {
		t.Fatalf("replied = %q, want %q", replied, "run tests")
	}

	// Esc back to actions, 'd' invokes OnAction("drop").
	menu.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	menu.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd'})
	if lastAct != "drop" {
		t.Fatalf("lastAct = %q, want drop", lastAct)
	}
}
