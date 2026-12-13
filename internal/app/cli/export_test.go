package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestExportHTMLRendersAndEscapesSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	store, err := session.OpenStore(context.Background(), cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	owner, err := store.Create(context.Background(), session.CreateOptions{
		InitialCWD: cwd,
		Config:     &session.EventConfig{Provider: new("anthropic"), Model: new("claude-4")},
	})
	if err != nil {
		t.Fatal(err)
	}
	userMsg := core.UserMessage("Check <script>alert(1)</script>\n\n<system-reminder source=\"environment\">\ncwd: /tmp\n</system-reminder>", nil)
	userMsg.ID = core.NewMessageID()
	if err := owner.Append(context.Background(), session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{userMsg}}}); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := ExportHTML(context.Background(), store, owner.ID(), &buf); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, owner.ID()) || !strings.Contains(html, "claude-4") {
		t.Fatalf("missing session metadata in HTML: %s", html)
	}
	if strings.Contains(html, "<script>alert(1)</script>") {
		t.Fatal("raw script tag was not escaped")
	}
	if !strings.Contains(html, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("escaped user text missing from HTML")
	}
	if strings.Contains(html, "system-reminder") {
		t.Fatal("system reminders should be stripped from exported user text")
	}

	outPath := filepath.Join(t.TempDir(), "out.html")
	written, err := ExportSession(context.Background(), cwd, "", outPath)
	if err != nil {
		t.Fatal(err)
	}
	if written != outPath {
		t.Fatalf("written = %q, want %q", written, outPath)
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("exported file missing: %v", err)
	}
}
