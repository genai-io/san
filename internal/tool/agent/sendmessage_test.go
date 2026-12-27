package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/tool"
)

func TestSendMessage_RequiresRecipientAndBody(t *testing.T) {
	toolInst := NewSendMessageTool()

	if r := toolInst.Execute(context.Background(), map[string]any{"to": "x"}, "."); r.Success {
		t.Fatal("missing message should fail")
	}
	if r := toolInst.Execute(context.Background(), map[string]any{"message": "hi"}, "."); r.Success {
		t.Fatal("missing recipient should fail")
	}
}

func TestSendMessage_RejectsSubagentTargetsAndDirectsToAgent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	res := NewSendMessageTool().Execute(context.Background(), map[string]any{
		"to":      "reviewer",
		"subject": "follow up",
		"message": "check edge cases",
	}, ".")
	if res.Success {
		t.Fatalf("SendMessage should not deliver to non-group subagent target: %+v", res)
	}
	if !strings.Contains(res.Error, `Agent(action="continue"`) {
		t.Fatalf("expected guidance toward Agent(action=\"continue\"), got: %s", res.Error)
	}
}

func TestSendMessage_GroupMembers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	group.BindSession(func() string { return "s-self" })
	if _, err := group.Join("shop", group.Member{Name: "api"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.Leave() })
	home, _ := os.UserHomeDir()
	web := group.Member{Name: "web", Hold: true, SessionID: "s-web"}
	dir := filepath.Join(home, ".san", "groups", "shop")
	if err := os.MkdirAll(filepath.Join(dir, "web.inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.WriteJSON(filepath.Join(dir, "web.json"), web, 0o600); err != nil {
		t.Fatal(err)
	}

	sm := NewSendMessageTool()
	params := map[string]any{"to": "web", "subject": "schema changed", "message": "orders gained coupon_code"}
	res := sm.Execute(context.Background(), params, "")
	if !res.Success || !strings.HasPrefix(res.Output, "Queued · offline") {
		t.Errorf("to an offline member: %+v", res)
	}

	sub := tool.WithAgentID(context.Background(), "task-1")
	if res := sm.Execute(sub, params, ""); res.Success || !strings.Contains(res.Output+res.Error, "only the main conversation") {
		t.Errorf("a subagent reached a member: %+v", res)
	}
}
