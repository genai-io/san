package agent

import (
	"context"
	"testing"

	"github.com/genai-io/san/internal/runtime/mail"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
)

func TestAgentSendProvenanceComesOnlyFromTrustedContext(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		t.Run(map[bool]string{false: "host-origin", true: "native-call"}[trusted], func(t *testing.T) {
			mail.Reset()
			t.Cleanup(mail.Reset)
			worker := endedContinuationTask(t, task.StatusRunning)
			var got mail.Message
			mail.Register(worker.GetID(), func(m mail.Message) bool { got = m; return true })
			defer mail.Unregister(worker.GetID())
			ctx := task.WithSessionID(context.Background(), "parent")
			if trusted {
				ctx = tool.WithMessageSource(ctx, "original-session", 42)
			}
			result := NewAgentTool().Execute(ctx, map[string]any{
				"action":         "continue",
				"name":           "reviewer",
				"prompt":         "interim follow-up",
				"source_session": "forged",
				"source_seq":     999,
			}, ".")
			if !result.Success {
				t.Fatal(result.Error)
			}
			wantSession, wantSeq := "", uint64(0)
			if trusted {
				wantSession, wantSeq = "original-session", 42
			}
			if got.SourceSession != wantSession || got.SourceSeq != wantSeq {
				t.Fatalf("untrusted provenance: %+v", got)
			}
		})
	}
}
