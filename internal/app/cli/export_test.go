package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool/perm"
	_ "github.com/genai-io/san/internal/tool/register"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestExportHTMLRendersAndEscapesSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("hello from note"), 0o600); err != nil {
		t.Fatal(err)
	}

	driver := aitest.New(
		aitest.Replies(ai.Response{
			Content: ai.Content{
				ai.ThinkingBlock("inspecting files", ""),
				ai.TextBlock("Let me check both files."),
				ai.ToolCallBlock(ai.ToolCall{ID: "call-1", Name: "Read", Input: `{"file_path":"note.txt"}`}),
				ai.ToolCallBlock(ai.ToolCall{ID: "call-2", Name: "Read", Input: `{"file_path":"missing.txt"}`}),
			},
			StopReason: ai.StopToolUse,
		}),
		aitest.Replies(ai.Response{
			Content:    ai.TextContent("Finished reviewing."),
			StopReason: ai.StopEndTurn,
		}),
	)
	params := runtime.BuildParams{
		Provider: staticTestProvider{client: driver.Client()},
		ModelID:  "claude-4",
		CWD:      cwd,
		Tasks:    task.NewRunSet(),
		PermissionRules: func(string, map[string]any) runtime.PermDecisionResult {
			return runtime.PermDecisionResult{Decision: perm.Permit, By: session.ByPolicy}
		},
	}
	userMsg := ai.Message{
		Role: ai.RoleUser,
		Content: ai.Content{
			ai.TextBlock("<system-reminder source=\"environment\">\ncwd: /tmp\n</system-reminder>\n\nCheck <script>alert(1)</script>"),
		},
	}
	if _, err := runRecordedPrint(context.Background(), params, userMsg, nil); err != nil {
		t.Fatal(err)
	}

	store, err := session.OpenStore(context.Background(), cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	page, err := store.List(context.Background(), session.ListQuery{Limit: 1, WithMessages: true})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("list sessions: items=%v err=%v", page.Items, err)
	}
	sid := page.Items[0].SessionID

	owner, err := store.Open(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	imageMsg := ai.Message{
		ID:   core.NewMessageID(),
		Role: ai.RoleUser,
		Content: ai.Content{
			ai.TextBlock("See screenshot:"),
			ai.ImageBlock(ai.Image{MediaType: "image/png", Data: "aW1n"}),
		},
	}
	toolImgCall := ai.Message{
		ID:   core.NewMessageID(),
		Role: ai.RoleAssistant,
		Content: ai.Content{
			ai.ToolCallBlock(ai.ToolCall{ID: "call-img", Name: "GenerateImage", Input: `{"prompt":"fox"}`}),
		},
	}
	toolImgRes := ai.Message{
		ID:   core.NewMessageID(),
		Role: ai.RoleUser,
		Content: ai.Content{
			ai.ToolResultBlock(ai.ToolResult{
				ToolCallID: "call-img",
				ToolName:   "GenerateImage",
				Content: ai.Content{
					ai.TextBlock("Generated image saved to fox.png"),
					ai.ImageBlock(ai.Image{MediaType: "image/png", Data: "dG9vbGltZw=="}),
					ai.ImageBlock(ai.Image{MediaType: "image/svg+xml", Data: "PHN2Zz48L3N2Zz4="}),
				},
			}),
		},
	}
	var infSeq uint64
	snap := owner.Snapshot()
	for _, ev := range snap.Events() {
		if ev.Type == session.EventInferenceStart {
			infSeq = ev.Seq
		}
	}
	if err := owner.Append(context.Background(),
		session.Event{Payload: session.SessionUpdatePayload{State: &session.StatePatch{Title: session.SetField("Debug <login>")}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{imageMsg}}},
		session.Event{Source: &session.EventRef{Seq: infSeq}, Payload: session.MessageAppendPayload{Messages: []ai.Message{toolImgCall}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{toolImgRes}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := ExportHTML(context.Background(), store, sid, &buf); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{
		sid,
		"claude-4",
		"Debug &lt;login&gt;",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"[Image #1]",
		`src="data:image/png;base64,aW1n"`,
		`id="img-lightbox"`,
		"<summary>Thinking</summary>",
		"inspecting files",
		"Let me check both files.",
		`Tool: Read <span class="tool-detail">note.txt</span>`,
		`<div class="tool-part-hdr">Input</div>`,
		`<div class="tool-part-hdr">Result</div>`,
		"hello from note",
		`<summary class="err">Tool: Read <span class="tool-detail">missing.txt</span> (error)`,
		`<div class="tool-part-hdr err">Error</div>`,
		"Finished reviewing.",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("missing %q in HTML:\n%s", want, html)
		}
	}
	for _, forbid := range []string{
		"<script>alert(1)</script>",
		"system-reminder",
		`<section class="msg tool">`,
		"image/svg+xml",
	} {
		if strings.Contains(html, forbid) {
			t.Fatalf("unexpected %q in HTML:\n%s", forbid, html)
		}
	}
	if got := strings.Count(html, `src="data:image/png;base64,dG9vbGltZw=="`); got != 1 {
		t.Fatalf("expected tool-result image embedded once (no duplication), got %d", got)
	}

	// Custom output path with latest session default.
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

	// Default output path in cwd.
	defaultWritten, err := ExportSession(context.Background(), cwd, "", "")
	if err != nil {
		t.Fatal(err)
	}
	wantDefault := filepath.Join(cwd, fmt.Sprintf("san-session-%s.html", sid))
	if defaultWritten != wantDefault {
		t.Fatalf("default written = %q, want %q", defaultWritten, wantDefault)
	}
	if _, err := os.Stat(wantDefault); err != nil {
		t.Fatalf("default exported file missing: %v", err)
	}
}

func TestExportSessionErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()

	if _, err := ExportSession(context.Background(), cwd, "", ""); err == nil || !strings.Contains(err.Error(), "no sessions found") {
		t.Fatalf("empty store err = %v, want no sessions found", err)
	}
	if _, err := ExportSession(context.Background(), cwd, "nonexistent-session", ""); err == nil {
		t.Fatal("expected error for unknown session ID")
	}
}

func TestExportFullTreeHTML(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	ctx := context.Background()

	store, err := session.OpenStore(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := store.Create(ctx, session.CreateOptions{ID: "branched-cli", InitialCWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("shared root")}}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "ua", Role: ai.RoleUser, Content: ai.TextContent("branch alpha")}}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := owner.SwitchBranch(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := owner.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "ub", Role: ai.RoleUser, Content: ai.TextContent("branch beta")}}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	treePath := filepath.Join(t.TempDir(), "tree.html")
	if _, err := Export(ctx, cwd, "branched-cli", ExportOptions{
		Format:   session.ExportHTML,
		FullTree: true,
		OutPath:  treePath,
	}); err != nil {
		t.Fatal(err)
	}
	treeData, err := os.ReadFile(treePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(treeData), "branch alpha") || !strings.Contains(string(treeData), "branch beta") || !strings.Contains(string(treeData), "Session Tree") {
		t.Fatalf("unexpected full-tree HTML export:\n%s", string(treeData))
	}
}
