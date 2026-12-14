package tui

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/sdk-go/pkg/ai/auth"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestFormatCopilotQuota(t *testing.T) {
	yes, no := true, false
	full, zero := 100.0, 0.0
	now := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		quota llm.CopilotQuota
		want  string
	}{
		{
			name: "free chat",
			quota: llm.CopilotQuota{
				Snapshots: map[string]llm.CopilotQuotaSnapshot{
					"chat":                 {HasQuota: &yes, PercentRemaining: &full},
					"premium_interactions": {HasQuota: &no, Remaining: &zero},
				},
			},
			want: "Copilot Chat 100% left",
		},
		{
			name: "premium with reset timestamp",
			quota: llm.CopilotQuota{
				Snapshots: map[string]llm.CopilotQuotaSnapshot{
					"premium_interactions": {HasQuota: &yes, PercentRemaining: &full},
				},
				ResetDateUTC: "2026-12-01T00:35:59Z",
			},
			want: "Copilot Premium 100% left (2h 35m)",
		},
		{
			name: "unlimited with date fallback",
			quota: llm.CopilotQuota{
				Snapshots: map[string]llm.CopilotQuotaSnapshot{
					"chat": {Unlimited: true},
				},
				ResetDate: "2026-12-01",
			},
			want: "Copilot Chat unlimited (Dec 1)",
		},
		{
			name: "elapsed reset returns unknown",
			quota: llm.CopilotQuota{
				Snapshots: map[string]llm.CopilotQuotaSnapshot{
					"chat": {HasQuota: &yes, PercentRemaining: &full},
				},
				ResetDateUTC: "2026-11-30T21:59:00Z",
			},
			want: "Copilot quota unknown",
		},
		{
			name:  "unavailable",
			quota: llm.CopilotQuota{},
			want:  "Copilot quota unavailable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatCopilotQuota(tc.quota, now); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHostQuotaLifecycleAndPostTurnRefresh(t *testing.T) {
	h, _ := newTestHost(t, 140, 24)

	yes := true
	firstPct, secondPct := 88.0, 87.5
	var calls atomic.Int32
	done := make(chan struct{}, 4)

	h.currentModel = &llm.CurrentModelInfo{
		Provider:   llm.Copilot,
		AuthMethod: llm.AuthSubscription,
		ModelID:    "gpt-4.1",
	}
	h.fetchCopilotQuotaFn = func(ctx context.Context) (llm.CopilotQuota, error) {
		n := calls.Add(1)
		pct := firstPct
		if n >= 2 {
			pct = secondPct
		}
		defer func() { done <- struct{}{} }()
		return llm.CopilotQuota{
			Snapshots: map[string]llm.CopilotQuotaSnapshot{
				"premium_interactions": {HasQuota: &yes, PercentRemaining: &pct},
			},
		}, nil
	}

	runCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- h.Run(runCtx) }()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial copilot quota fetch")
	}

	// Wait for the UI update callback to apply the result.
	deadline := time.Now().Add(2 * time.Second)
	for {
		var label string
		syncDone := make(chan struct{})
		h.engine.Update(func() {
			label = h.subscriptionUsageLabel()
			close(syncDone)
		})
		<-syncDone
		if label == "Copilot Premium 88% left" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("initial status label = %q, want %q", label, "Copilot Premium 88% left")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Idle TTL gate prevents duplicate fetches before copilotQuotaTTL expires.
	gateDone := make(chan bool, 1)
	h.engine.Update(func() {
		gateDone <- h.refreshCopilotQuota(time.Now(), false)
	})
	if <-gateDone {
		t.Fatal("expected idle TTL to gate immediate non-forced refresh")
	}

	// Post-turn refresh bypasses the idle TTL to pick up new quota immediately.
	h.engine.Update(func() {
		h.refreshSubscriptionUsageAfterTurn()
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-turn copilot quota refresh")
	}

	deadline = time.Now().Add(2 * time.Second)
	for {
		var rendered string
		syncDone := make(chan struct{})
		h.engine.Update(func() {
			rendered = ansi.Strip(strings.Join(h.layout.StatusBar.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 140).Rows, "\n"))
			close(syncDone)
		})
		<-syncDone
		if strings.Contains(rendered, "Copilot Premium 87.5% left") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status bar did not update after turn: %q", rendered)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Switching away from Copilot to API key clears the subscription slot.
	switchDone := make(chan string, 1)
	h.engine.Update(func() {
		h.currentModel = &llm.CurrentModelInfo{
			Provider:   llm.OpenAI,
			AuthMethod: llm.AuthAPIKey,
			ModelID:    "gpt-4.1",
		}
		h.syncSubscriptionUsage(false)
		h.refreshStatus()
		switchDone <- h.subscriptionUsageLabel()
	})
	if got := <-switchDone; got != "" {
		t.Fatalf("API-key model showed subscription usage: %q", got)
	}

	// Switching to ChatGPT subscription reports loading placeholder.
	chatgptDone := make(chan string, 1)
	h.fetchChatGPTUsageFn = func(ctx context.Context) (auth.CodexUsage, error) {
		<-ctx.Done()
		return auth.CodexUsage{}, ctx.Err()
	}
	h.engine.Update(func() {
		h.currentModel = &llm.CurrentModelInfo{
			Provider:   llm.OpenAI,
			AuthMethod: llm.AuthSubscription,
			ModelID:    "gpt-5.4",
		}
		h.syncSubscriptionUsage(false)
		chatgptDone <- h.subscriptionUsageLabel()
	})
	if got := <-chatgptDone; got != "ChatGPT limits …" {
		t.Fatalf("ChatGPT initial label = %q, want %q", got, "ChatGPT limits …")
	}

	cancel()
	if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Host.Run returned unexpected error: %v", err)
	}
}

func TestHandleQuotaCommandUpdatesNoticeInPlaceWithResetTime(t *testing.T) {
	h, _ := newTestHost(t, 120, 24)

	yes := true
	pct := 10.4
	release := make(chan struct{})
	h.currentModel = &llm.CurrentModelInfo{
		Provider:   llm.Copilot,
		AuthMethod: llm.AuthSubscription,
		ModelID:    "gpt-6.1",
	}
	h.fetchCopilotQuotaFn = func(ctx context.Context) (llm.CopilotQuota, error) {
		<-release
		return llm.CopilotQuota{
			Snapshots: map[string]llm.CopilotQuotaSnapshot{
				"premium_interactions": {HasQuota: &yes, PercentRemaining: &pct},
			},
			ResetDate: "2027-01-01",
		}, nil
	}

	runCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- h.Run(runCtx) }()

	// Wait until Run initializes its quota loop, then invoke /quota cleanly.
	startDone := make(chan struct{})
	h.engine.Update(func() {
		h.handleQuotaCommand("")
		close(startDone)
	})
	<-startDone

	// Verify the loading row is shown once with icon at column 0.
	var loadingDoc string
	checkLoading := make(chan struct{})
	h.engine.Update(func() {
		loadingDoc = ansi.Strip(strings.Join(h.layout.Document.Render(tui.RenderContext{Theme: chat.LightTheme()}, 120).Rows, "\n"))
		close(checkLoading)
	})
	<-checkLoading
	if !strings.Contains(loadingDoc, "○ Fetching Copilot quota…") {
		t.Fatalf("expected loading notice in transcript, got:\n%s", loadingDoc)
	}

	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for {
		var doc string
		syncDone := make(chan struct{})
		h.engine.Update(func() {
			doc = ansi.Strip(strings.Join(h.layout.Document.Render(tui.RenderContext{Theme: chat.LightTheme()}, 120).Rows, "\n"))
			close(syncDone)
		})
		<-syncDone
		if strings.Contains(doc, "✓ Copilot Premium 10.4% left (Jan 1)") {
			if strings.Contains(doc, "Fetching Copilot quota") {
				t.Fatalf("loading notice should be replaced in place, got:\n%s", doc)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for in-place quota notice update, got:\n%s", doc)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Host.Run returned unexpected error: %v", err)
	}
}
