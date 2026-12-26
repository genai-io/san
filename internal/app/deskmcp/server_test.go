package deskmcp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/genai-io/san/internal/desk"
)

func isolateDeskHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	desk.Forget()
	t.Cleanup(func() {
		desk.ReleaseDesk()
		desk.Forget()
	})
	return home
}

func connectInMemory(t *testing.T, opts ServerOptions, clientName string) (*Bridge, *mcp.ClientSession) {
	t.Helper()
	ctx := context.Background()
	b := NewBridge(opts)
	b.pollInterval = 20 * time.Millisecond
	t.Cleanup(b.Close)

	srv := NewMCPServer(b)
	st, ct := mcp.NewInMemoryTransports()

	srvSess, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = srvSess.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: "1.0.0"}, nil)
	cliSess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cliSess.Close() })

	return b, cliSess
}

func callText(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool(%s) returned tool error: %+v", name, res.Content)
	}
	var out []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out = append(out, tc.Text)
		}
	}
	return strings.Join(out, "\n")
}

func TestBridgeAntigravityLifecycleAndPiggyback(t *testing.T) {
	isolateDeskHome(t)
	_, sess := connectInMemory(t, ServerOptions{Version: "test"}, "Antigravity IDE")

	// 1. Register with explicit workspace cwd & role.
	regText := callText(t, sess, "desk_register", map[string]any{
		"name":  "ag-ui",
		"role":  "refactor checkout page",
		"cwd":   "/tmp/my-web-app",
		"model": "gemini-3-pro",
	})
	if !strings.Contains(regText, `Registered on San Desk as "ag-ui"`) || !strings.Contains(regText, "agent=antigravity") {
		t.Fatalf("unexpected register output: %q", regText)
	}

	// Verify state.json on disk.
	members := desk.Members()
	if len(members) != 1 {
		t.Fatalf("expected 1 member, got %d", len(members))
	}
	m := members[0]
	if m.Name != "ag-ui" || m.ResolvedAgent() != "antigravity" || m.Transport != desk.TransportMCP || !m.Online() {
		t.Fatalf("unexpected member state: %+v", m)
	}

	// 2. Update working state, live.json, recentFiles.
	callText(t, sess, "desk_update", map[string]any{
		"state":        "working",
		"detail":       "editing Cart.tsx",
		"recent_files": []string{"src/Cart.tsx"},
	})
	if live, ok := desk.ReadLive("ag-ui"); !ok || live.Detail != "editing Cart.tsx" {
		t.Fatalf("ReadLive = %+v, ok=%v", live, ok)
	}

	// 3. Desk sends a directive AND a rename control while agent is working.
	if _, err := desk.SendToWithOrigin("ag-ui", desk.OriginUser, "freeze", "Keep old props for backward compatibility."); err != nil {
		t.Fatalf("SendToWithOrigin: %v", err)
	}
	if _, err := desk.SendConfigure("ag-ui", desk.ConfigurePatch{NewName: "ag-checkout"}); err != nil {
		t.Fatalf("SendConfigure rename: %v", err)
	}

	// 4. Agent reports progress -> piggybacks both rename & unread directive!
	repText := callText(t, sess, "desk_report", map[string]any{
		"subject": "Cart updated",
		"content": "Refactored Cart.tsx and kept legacy prop adapter.",
	})
	if !strings.Contains(repText, `renamed this session from "ag-ui" to "ag-checkout"`) {
		t.Fatalf("expected rename note in piggyback: %q", repText)
	}
	if !strings.Contains(repText, "Keep old props for backward compatibility.") {
		t.Fatalf("expected queued Desk message piggybacked: %q", repText)
	}
	if inbox := desk.DeskInbox(); len(inbox) != 1 || inbox[0].Subject != "Cart updated" {
		t.Fatalf("DeskInbox = %+v", inbox)
	}

	// 5. Standby wait receives a directive sent concurrently.
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = desk.SendTo("ag-checkout", "next", "Run npm test")
	}()
	waitText := callText(t, sess, "desk_wait", map[string]any{
		"timeout_seconds": 3,
	})
	if !strings.Contains(waitText, "Run npm test") {
		t.Fatalf("desk_wait output = %q", waitText)
	}

	// 6. Leave removes member directory cleanly.
	callText(t, sess, "desk_leave", map[string]any{})
	if members := desk.Members(); len(members) != 0 {
		t.Fatalf("expected 0 members after leave, got %+v", members)
	}
}

func TestBridgeMultiConversationAndAutoCleanupOnClose(t *testing.T) {
	isolateDeskHome(t)
	b, sess := connectInMemory(t, ServerOptions{Agent: "antigravity"}, "Antigravity")

	callText(t, sess, "desk_register", map[string]any{"name": "task-a", "role": "API"})
	callText(t, sess, "desk_register", map[string]any{"name": "task-b", "role": "Web"})

	if len(desk.Members()) != 2 {
		t.Fatalf("expected 2 concurrent handles, got %d", len(desk.Members()))
	}

	// Omitting name when 2 handles exist should return an error listing both names.
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "desk_poll",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool transport error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected tool error when name is omitted with multiple active sessions")
	}

	// Explicit name works.
	pollA := callText(t, sess, "desk_poll", map[string]any{"name": "task-a"})
	if !strings.Contains(pollA, `No pending messages for "task-a"`) {
		t.Fatalf("unexpected pollA: %q", pollA)
	}

	// Closing bridge removes all registered handles (no stale ghosts).
	b.Close()
	if len(desk.Members()) != 0 {
		t.Fatalf("expected all handles cleaned on Close, got %+v", desk.Members())
	}
}

func TestBridgeAutoJoinOnInitialize(t *testing.T) {
	isolateDeskHome(t)
	b, sess := connectInMemory(t, ServerOptions{Agent: "codex", AutoJoin: true, CWD: "/tmp/repo"}, "codex")
	b.ensureAutoJoined(context.Background())

	members := desk.Members()
	if len(members) != 1 || members[0].ResolvedAgent() != "codex" {
		t.Fatalf("expected auto-joined codex member, got %+v", members)
	}
	// Calling ensureAutoJoined again is idempotent (no duplicate card).
	b.ensureAutoJoined(context.Background())
	if len(desk.Members()) != 1 {
		t.Fatalf("expected idempotent auto-join, got %d members", len(desk.Members()))
	}

	// First desk_register without name adopts the auto-joined card instead of
	// creating a duplicate card.
	regText := callText(t, sess, "desk_register", map[string]any{
		"role": "refactor parser",
		"cwd":  "/tmp/repo-new",
	})
	if !strings.Contains(regText, "Updated on San Desk") {
		t.Fatalf("expected desk_register to adopt auto-joined card, got: %q", regText)
	}
	members = desk.Members()
	if len(members) != 1 || members[0].Role != "refactor parser" || members[0].Cwd != "/tmp/repo-new" {
		t.Fatalf("expected adopted single member with updated role & cwd, got %+v", members)
	}
}

func TestBridgeDroppedHandleEvictionAndRejoin(t *testing.T) {
	isolateDeskHome(t)
	_, sess := connectInMemory(t, ServerOptions{Agent: "antigravity"}, "Antigravity")

	callText(t, sess, "desk_register", map[string]any{
		"name": "ag-drop",
		"role": "initial task",
		"cwd":  "/tmp/app-v1",
	})
	// Re-registering with updated cwd refreshes Member.Cwd on disk.
	callText(t, sess, "desk_register", map[string]any{
		"name": "ag-drop",
		"cwd":  "/tmp/app-v2",
	})
	if members := desk.Members(); len(members) != 1 || members[0].Cwd != "/tmp/app-v2" {
		t.Fatalf("expected updated Cwd=/tmp/app-v2, got %+v", members)
	}

	// Re-registering without cwd preserves the existing handle CWD for relative recent_files.
	callText(t, sess, "desk_register", map[string]any{
		"name": "ag-drop",
		"role": "updated role",
	})
	callText(t, sess, "desk_update", map[string]any{
		"name":         "ag-drop",
		"state":        "working",
		"recent_files": []string{"src/main.go"},
	})
	if members := desk.Members(); len(members) != 1 || len(members[0].RecentFiles) != 1 || !strings.HasSuffix(members[0].RecentFiles[0], "/app-v2/src/main.go") {
		t.Fatalf("expected relative recent_files resolved against /tmp/app-v2, got %+v", members)
	}

	// Desk drops the member externally.
	if err := desk.RemoveMember("ag-drop"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}

	// Repeated polls (with explicit or omitted name) must NOT resurrect the dropped session
	// or create phantom cards for unknown names.
	for _, args := range []map[string]any{
		{"name": "ag-drop"},
		{"name": "ag-drop"},
		{},
		{"name": "typo-name"},
	} {
		pollRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "desk_poll",
			Arguments: args,
		})
		if err != nil {
			t.Fatalf("CallTool(desk_poll %v): %v", args, err)
		}
		if !pollRes.IsError {
			t.Fatalf("expected tool error on poll(%v) after removal, got %+v", args, pollRes.Content)
		}
	}
	if members := desk.Members(); len(members) != 0 {
		t.Fatalf("poll after drop must not resurrect sessions, got %+v", members)
	}

	// Calling desk_register again cleanly re-joins with the same name.
	rejoinText := callText(t, sess, "desk_register", map[string]any{
		"name": "ag-drop",
		"role": "resumed task",
		"cwd":  "/tmp/app-v2",
	})
	if !strings.Contains(rejoinText, `Registered on San Desk as "ag-drop"`) {
		t.Fatalf("expected clean re-registration as ag-drop, got %q", rejoinText)
	}
	if members := desk.Members(); len(members) != 1 || members[0].Name != "ag-drop" || members[0].Role != "resumed task" {
		t.Fatalf("unexpected member after rejoin: %+v", members)
	}
}

func TestBridgeWaitCancelClearsStandbyAndExitsOnRemoval(t *testing.T) {
	isolateDeskHome(t)
	_, sess := connectInMemory(t, ServerOptions{Agent: "antigravity"}, "Antigravity")
	callText(t, sess, "desk_register", map[string]any{"name": "ag-wait", "role": "standby"})

	// Canceling desk_wait clears the standby StatusText.
	waitCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	_, _ = sess.CallTool(waitCtx, &mcp.CallToolParams{
		Name:      "desk_wait",
		Arguments: map[string]any{"name": "ag-wait", "timeout_seconds": 30},
	})
	// Wait briefly for server handler to finish cleanup after cancellation.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		members := desk.Members()
		if len(members) == 1 && members[0].StatusText == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if members := desk.Members(); len(members) != 1 || members[0].StatusText != "" {
		t.Fatalf("expected standby StatusText cleared after cancel, got %+v", members)
	}

	// Dropping member while desk_wait is blocking exits promptly with an error.
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = desk.RemoveMember("ag-wait")
	}()
	start := time.Now()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "desk_wait",
		Arguments: map[string]any{"name": "ag-wait", "timeout_seconds": 30},
	})
	if err != nil {
		t.Fatalf("CallTool transport error: %v", err)
	}
	if !res.IsError || time.Since(start) > 2*time.Second {
		t.Fatalf("expected prompt tool error after mid-wait removal, isError=%v elapsed=%v", res.IsError, time.Since(start))
	}
}

func TestBridgeUpdateWorkingClearsStaleStandbyStatus(t *testing.T) {
	isolateDeskHome(t)
	_, sess := connectInMemory(t, ServerOptions{Agent: "antigravity"}, "Antigravity")
	callText(t, sess, "desk_register", map[string]any{"name": "ag-standby", "role": "worker"})

	// Wait times out after 1s, leaving standby StatusText set.
	waitText := callText(t, sess, "desk_wait", map[string]any{"name": "ag-standby", "timeout_seconds": 1})
	if !strings.Contains(waitText, "still on standby") {
		t.Fatalf("unexpected wait timeout output: %q", waitText)
	}
	if members := desk.Members(); len(members) != 1 || members[0].StatusText != standbyStatusText {
		t.Fatalf("expected standby StatusText after wait timeout, got %+v", members)
	}

	// Transitioning back to working without status_text clears stale standby label.
	callText(t, sess, "desk_update", map[string]any{
		"name":   "ag-standby",
		"state":  "working",
		"detail": "fixing tests",
	})
	if members := desk.Members(); len(members) != 1 || members[0].State != desk.Working || members[0].StatusText != "" {
		t.Fatalf("expected stale standby StatusText cleared on working, got %+v", members)
	}
}

func TestBridgeConcurrentMultiInstanceSameProject(t *testing.T) {
	isolateDeskHome(t)

	const instances = 10
	sessions := make([]*mcp.ClientSession, instances)
	for i := range instances {
		_, sessions[i] = connectInMemory(t, ServerOptions{Agent: "antigravity"}, "Antigravity")
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, instances)
	names := make(chan string, instances)

	for i := range instances {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			res, err := sessions[idx].CallTool(context.Background(), &mcp.CallToolParams{
				Name: "desk_register",
				Arguments: map[string]any{
					"cwd":  "/tmp/shared-repo",
					"role": fmt.Sprintf("worker-%d", idx),
				},
			})
			if err != nil {
				errs <- fmt.Errorf("instance %d transport err: %w", idx, err)
				return
			}
			if res.IsError {
				errs <- fmt.Errorf("instance %d tool error: %+v", idx, res.Content)
				return
			}
			for _, c := range res.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					names <- tc.Text
					return
				}
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(errs)
	close(names)

	for err := range errs {
		t.Fatal(err)
	}

	members := desk.Members()
	if len(members) != instances {
		t.Fatalf("expected %d distinct Desk members from concurrent instances, got %d (%+v)", instances, len(members), members)
	}
	seen := make(map[string]bool, instances)
	for _, m := range members {
		if seen[m.Name] {
			t.Fatalf("duplicate Desk member name %q", m.Name)
		}
		seen[m.Name] = true
	}
}
