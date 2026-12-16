package tui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/auth"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestHostResumeRestoresQuotaTokensCostCompactionsAndContext(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	// Register a synthetic paid provider with composite Name() ("<provider>:<auth>")
	// matching production vendorProvider behavior.
	const paidProv = llm.ProviderID("testpaidresume")
	llm.Register(llm.Meta{
		Provider:    paidProv,
		AuthMethod:  llm.AuthAPIKey,
		DisplayName: "Paid Test API",
	}, func(context.Context) (llm.Provider, error) {
		return &stubProvider{name: string(paidProv) + ":" + string(llm.AuthAPIKey)}, nil
	})
	llm.RegisterCostEstimator(paidProv, llm.AuthAPIKey, func(modelID string, usage llm.Usage) (llm.Money, bool) {
		if modelID != "paid-model" {
			return llm.Money{}, false
		}
		// $1.00 per 1000 tokens for deterministic verification.
		return llm.Money{Amount: float64(usage.Total()) / 1000.0, Currency: llm.CurrencyUSD}, true
	})
	t.Cleanup(func() { llm.Unregister(paidProv, llm.AuthAPIKey) })

	store, err := llm.NewStoreForCwd(cwd)
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	if err := store.Connect(paidProv, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect paidProv: %v", err)
	}
	if err := store.CacheModels(paidProv, llm.AuthAPIKey, []llm.ModelInfo{
		{ID: "paid-model", DisplayName: "Paid Model", ContextWindow: 200_000, MaxOutput: 16_384},
	}); err != nil {
		t.Fatalf("CacheModels paidProv: %v", err)
	}
	if err := store.Connect(llm.Copilot, llm.AuthSubscription); err != nil {
		t.Fatalf("Connect copilot: %v", err)
	}
	if err := store.CacheModels(llm.Copilot, llm.AuthSubscription, []llm.ModelInfo{
		{ID: "gpt-4.1", DisplayName: "GPT-4.1", ContextWindow: 128_000, MaxOutput: 16_384},
	}); err != nil {
		t.Fatalf("CacheModels copilot: %v", err)
	}

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(160, 40),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.store = store
	h.showBar = true

	ctx := context.Background()

	recordTurn := func(s *session.Session, provName, modelID, turnID string, usage ai.Usage, userMsg *ai.Message, compact bool) {
		t.Helper()
		if userMsg != nil {
			if err := s.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{*userMsg}}}); err != nil {
				t.Fatalf("Append user message: %v", err)
			}
		}
		snap := s.Snapshot()
		inf, err := s.StartInference(ctx, session.InferenceOptions{
			Purpose:  session.PurposeTurn,
			TurnID:   turnID,
			Provider: provName,
			Model:    ai.Model{ID: modelID},
			Request:  &ai.Request{Messages: snap.Messages()},
		})
		if err != nil {
			t.Fatalf("StartInference(%s): %v", turnID, err)
		}
		if err := inf.Finish(ctx, &ai.Response{Usage: usage, StopReason: ai.StopEndTurn}, nil); err != nil {
			t.Fatalf("Finish(%s): %v", turnID, err)
		}
		if compact {
			compSnap := s.Snapshot()
			compInf, err := s.StartInference(ctx, session.InferenceOptions{
				Purpose:  session.PurposeCompaction,
				Provider: provName,
				Model:    ai.Model{ID: modelID},
				Request:  &ai.Request{Messages: compSnap.Messages()},
			})
			if err != nil {
				t.Fatalf("StartInference(compact): %v", err)
			}
			if err := compInf.Finish(ctx, &ai.Response{Usage: ai.Usage{Input: 500, Output: 100}, StopReason: ai.StopEndTurn}, nil,
				session.Event{Payload: session.ContextCompactPayload{
					Summary: ai.Message{ID: "sum-" + turnID, Role: ai.RoleUser, Content: ai.TextContent("[compacted summary]")},
				}},
			); err != nil {
				t.Fatalf("Finish(compact): %v", err)
			}
		}
	}

	// 1. Seed a Copilot session saved with composite provider "copilot:subscription".
	sCopilot, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-copilot", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create copilot session: %v", err)
	}
	copilotProvName := string(llm.Copilot) + ":" + string(llm.AuthSubscription)
	copilotModel := "gpt-4.1"
	u1Msg := ai.Message{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("check quota")}
	recordTurn(sCopilot, copilotProvName, copilotModel, "turn-copilot-1", ai.Usage{Input: 40_000, Output: 2_500}, &u1Msg, false)
	if err := sCopilot.Append(ctx, session.Event{Payload: session.SessionUpdatePayload{
		Config: &session.ConfigPatch{
			Provider: session.SetField(copilotProvName),
			Model:    session.SetField(copilotModel),
		},
	}}); err != nil {
		t.Fatalf("Append copilot config: %v", err)
	}
	if err := sCopilot.Close(); err != nil {
		t.Fatalf("Close copilot session: %v", err)
	}

	// Simulate an already-active Copilot host with cached quota, then resume the
	// Copilot session (previously restoreSessionMetadata overwrote Provider with
	// "copilot:subscription", hiding the Copilot quota and breaking provider-scoped limits).
	yes := true
	pct := 88.0
	h.provider = &stubProvider{name: copilotProvName}
	h.currentModel = &llm.CurrentModelInfo{
		Provider:   llm.Copilot,
		AuthMethod: llm.AuthSubscription,
		ModelID:    copilotModel,
	}
	h.applyCopilotQuotaResult(llm.CopilotQuota{
		Snapshots: map[string]llm.CopilotQuotaSnapshot{
			"premium_interactions": {HasQuota: &yes, PercentRemaining: &pct},
		},
	}, nil, time.Now())

	if err := h.resumeSessionByID(ctx, "sess-copilot"); err != nil {
		t.Fatalf("resumeSessionByID(sess-copilot): %v", err)
	}
	if h.currentModel == nil || h.currentModel.Provider != llm.Copilot || h.currentModel.AuthMethod != llm.AuthSubscription {
		t.Fatalf("copilot resume corrupted currentModel: %+v", h.currentModel)
	}
	if !h.usesCopilot() {
		t.Fatalf("expected usesCopilot()=true after resuming copilot session")
	}
	rctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 160, Height: 40}}
	bar := ansi.Strip(strings.Join(h.layout.StatusBar.Render(rctx, 160).Rows, "\n"))
	for _, want := range []string{"GPT-4.1", "42.5k/128.0k", "33%", "Copilot Premium 88% left"} {
		if !strings.Contains(bar, want) {
			t.Fatalf("status bar after copilot resume missing %q:\n%s", want, bar)
		}
	}
	// /context while runtime is inactive must still account for resumed messages.
	if usage := h.contextUsage(); usage.Messages == 0 || usage.ContextTokens != 42_500 || usage.ContextWindow != 128_000 {
		t.Fatalf("unexpected contextUsage after resume: %+v", usage)
	}

	// 2. Seed a paid session with two turns, one compaction, and a post-compaction turn.
	sPaid, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-paid", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create paid session: %v", err)
	}
	paidProvName := string(paidProv) + ":" + string(llm.AuthAPIKey)
	paidModel := "paid-model"
	pU1 := ai.Message{ID: "p-u1", Role: ai.RoleUser, Content: ai.TextContent("turn one")}
	recordTurn(sPaid, paidProvName, paidModel, "turn-paid-1", ai.Usage{Input: 10_000, Output: 2_000}, &pU1, true)
	pU2 := ai.Message{ID: "p-u2", Role: ai.RoleUser, Content: ai.TextContent("turn two")}
	recordTurn(sPaid, paidProvName, paidModel, "turn-paid-2", ai.Usage{Input: 3_000, Output: 500}, &pU2, false)
	if err := sPaid.Append(ctx, session.Event{Payload: session.SessionUpdatePayload{
		Config: &session.ConfigPatch{
			Provider: session.SetField(paidProvName),
			Model:    session.SetField(paidModel),
		},
	}}); err != nil {
		t.Fatalf("Append paid config: %v", err)
	}
	if err := sPaid.Close(); err != nil {
		t.Fatalf("Close paid session: %v", err)
	}

	// Cross-provider resume from Copilot -> paidProv must resolve composite key,
	// restore tokens (post-compaction), cost (sum of both turns = $15.50), and
	// compaction count (×1), and drop the old Copilot quota.
	if err := h.resumeSessionByID(ctx, "sess-paid"); err != nil {
		t.Fatalf("resumeSessionByID(sess-paid): %v", err)
	}
	if h.currentModel == nil || h.currentModel.Provider != paidProv || h.currentModel.AuthMethod != llm.AuthAPIKey || h.currentModel.ModelID != paidModel {
		t.Fatalf("cross-provider resume failed to restore normalized model: %+v", h.currentModel)
	}
	if h.contextTokens != 3_500 || h.compressions != 1 {
		t.Fatalf("got contextTokens=%d compressions=%d, want 3500, 1", h.contextTokens, h.compressions)
	}
	bar = ansi.Strip(strings.Join(h.layout.StatusBar.Render(rctx, 160).Rows, "\n"))
	for _, want := range []string{"Paid Model", "3.5k/200.0k", "compacted ×1", "$15.50"} {
		if !strings.Contains(bar, want) {
			t.Fatalf("status bar after paid resume missing %q:\n%s", want, bar)
		}
	}
	if strings.Contains(bar, "Copilot") {
		t.Fatalf("stale Copilot quota lingered after resuming paid session:\n%s", bar)
	}

	// Subsequent live inference after resume must keep accumulating cost cleanly.
	h.recordInferenceUsage(&ai.Response{Usage: ai.Usage{Input: 4_000, Output: 500}}) // +$4.50 -> $20.00
	h.refreshStatus()
	bar = ansi.Strip(strings.Join(h.layout.StatusBar.Render(rctx, 160).Rows, "\n"))
	if !strings.Contains(bar, "$20.00") || !strings.Contains(bar, "4.5k/200.0k") {
		t.Fatalf("live inference after resume failed to update cost/tokens:\n%s", bar)
	}

	// 3. Session ending right after compaction must reset contextTokens to 0 (not stale pre-compaction tokens).
	sCompacted, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-compacted", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create compacted session: %v", err)
	}
	cU1 := ai.Message{ID: "c-u1", Role: ai.RoleUser, Content: ai.TextContent("huge thread")}
	recordTurn(sCompacted, paidProvName, paidModel, "turn-compact-1", ai.Usage{Input: 180_000, Output: 4_000}, &cU1, true)
	if err := sCompacted.Close(); err != nil {
		t.Fatalf("Close compacted session: %v", err)
	}
	if err := h.resumeSessionByID(ctx, "sess-compacted"); err != nil {
		t.Fatalf("resumeSessionByID(sess-compacted): %v", err)
	}
	if h.contextTokens != 0 || h.compressions != 1 || h.cost.IsZero() {
		t.Fatalf("compacted-tip resume got tokens=%d compressions=%d cost=%+v, want 0, 1, non-zero", h.contextTokens, h.compressions, h.cost)
	}

	// 4. Utility-only session must not leak non-turn usage into contextTokens.
	sUtility, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-utility", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create utility session: %v", err)
	}
	uInf, err := sUtility.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeRecap,
		Provider: paidProvName,
		Model:    ai.Model{ID: paidModel},
		Request:  &ai.Request{Messages: []ai.Message{{ID: "recap-1", Role: ai.RoleUser, Content: ai.TextContent("recap")}}},
	})
	if err != nil {
		t.Fatalf("StartInference(recap): %v", err)
	}
	if err := uInf.Finish(ctx, &ai.Response{Usage: ai.Usage{Input: 1_200, Output: 300}, StopReason: ai.StopEndTurn}, nil); err != nil {
		t.Fatalf("Finish(recap): %v", err)
	}
	snapUtil := sUtility.Snapshot()
	if got := lastBranchContextTokens(&snapUtil); got != 0 {
		t.Fatalf("utility-only branch leaked contextTokens = %d, want 0", got)
	}
	_ = sUtility.Close()

	// 5. Failed/cancelled turn inference with partial usage must not overwrite
	// contextTokens or inflate cost, and empty InferenceStart Provider/Model
	// fields must fall back to session Config for cost estimation.
	sPartial, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-partial", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create partial session: %v", err)
	}
	partU1 := ai.Message{ID: "part-u1", Role: ai.RoleUser, Content: ai.TextContent("ok turn")}
	recordTurn(sPartial, "", "", "turn-part-1", ai.Usage{Input: 2_000, Output: 500}, &partU1, false)
	failSnap := sPartial.Snapshot()
	failInf, err := sPartial.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeTurn,
		TurnID:   "turn-part-2",
		Provider: paidProvName,
		Model:    ai.Model{ID: paidModel},
		Request:  &ai.Request{Messages: failSnap.Messages()},
	})
	if err != nil {
		t.Fatalf("StartInference(failed): %v", err)
	}
	if err := failInf.Finish(ctx, &ai.Response{Usage: ai.Usage{Input: 99_000, Output: 100}}, errors.New("stream reset")); err != nil {
		t.Fatalf("Finish(failed): %v", err)
	}
	if err := sPartial.Append(ctx, session.Event{Payload: session.SessionUpdatePayload{
		Config: &session.ConfigPatch{
			Provider: session.SetField(paidProvName),
			Model:    session.SetField(paidModel),
		},
	}}); err != nil {
		t.Fatalf("Append partial config: %v", err)
	}
	if err := sPartial.Close(); err != nil {
		t.Fatalf("Close partial session: %v", err)
	}
	if err := h.resumeSessionByID(ctx, "sess-partial"); err != nil {
		t.Fatalf("resumeSessionByID(sess-partial): %v", err)
	}
	if h.contextTokens != 2_500 {
		t.Fatalf("failed inference polluted contextTokens = %d, want 2500", h.contextTokens)
	}
	if amounts := h.cost.Amounts(); len(amounts) != 1 || amounts[0].Amount != 2.5 {
		t.Fatalf("partial/fallback cost = %+v, want [$2.50 USD]", amounts)
	}

	// 6. Resuming a provider-only session (no saved Model) onto a different vendor
	// must not pair the new provider with the previous session's ModelID or mutate
	// the previously published CurrentModelInfo pointer in place.
	prevModel := &llm.CurrentModelInfo{
		Provider:   llm.Copilot,
		AuthMethod: llm.AuthSubscription,
		ModelID:    copilotModel,
	}
	h.provider = &stubProvider{name: copilotProvName}
	h.currentModel = prevModel
	if h.llmConn != nil {
		h.llmConn.SetCurrentModel(prevModel)
	}
	sProvOnly, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-prov-only", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create prov-only session: %v", err)
	}
	if err := sProvOnly.Append(ctx, session.Event{Payload: session.SessionUpdatePayload{
		Config: &session.ConfigPatch{
			Provider: session.SetField(paidProvName),
		},
	}}); err != nil {
		t.Fatalf("Append prov-only config: %v", err)
	}
	if err := sProvOnly.Close(); err != nil {
		t.Fatalf("Close prov-only session: %v", err)
	}
	if err := h.resumeSessionByID(ctx, "sess-prov-only"); err != nil {
		t.Fatalf("resumeSessionByID(sess-prov-only): %v", err)
	}
	if h.currentModel == nil || h.currentModel.Provider != paidProv || h.currentModel.ModelID != paidModel {
		t.Fatalf("provider-only resume model = %+v, want %s/%s", h.currentModel, paidProv, paidModel)
	}
	if prevModel.Provider != llm.Copilot || prevModel.ModelID != copilotModel {
		t.Fatalf("previous CurrentModelInfo was mutated in place: %+v", prevModel)
	}

	// 7. /clear (resetConversation) must clear cost, tokens, and compactions.
	h.resetConversation()
	if h.contextTokens != 0 || !h.cost.IsZero() || h.compressions != 0 {
		t.Fatalf("resetConversation left stale stats: tokens=%d cost=%+v compressions=%d", h.contextTokens, h.cost, h.compressions)
	}
}

func TestHostResumeSyncsChatGPTSubscriptionQuotaAcrossProviders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	credJSON, err := json.Marshal(struct {
		AccessToken  string    `json:"access_token"`
		RefreshToken string    `json:"refresh_token"`
		ExpiresAt    time.Time `json:"expires_at"`
	}{
		AccessToken:  "test-access-token",
		RefreshToken: "test-refresh-token",
		ExpiresAt:    time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("marshal cred: %v", err)
	}
	if err := secret.Default().Set("OPENAI_CHATGPT_AUTH", string(credJSON)); err != nil {
		t.Fatalf("set OPENAI_CHATGPT_AUTH: %v", err)
	}
	cwd := t.TempDir()

	const otherProv = llm.ProviderID("testotherresume")
	llm.Register(llm.Meta{
		Provider:    otherProv,
		AuthMethod:  llm.AuthAPIKey,
		DisplayName: "Other API",
	}, func(context.Context) (llm.Provider, error) {
		return &stubProvider{name: string(otherProv) + ":" + string(llm.AuthAPIKey)}, nil
	})
	t.Cleanup(func() { llm.Unregister(otherProv, llm.AuthAPIKey) })

	store, err := llm.NewStoreForCwd(cwd)
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	if err := store.Connect(otherProv, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect otherProv: %v", err)
	}
	if err := store.Connect(llm.OpenAI, llm.AuthSubscription); err != nil {
		t.Fatalf("Connect openai subscription: %v", err)
	}
	if err := store.CacheModels(llm.OpenAI, llm.AuthSubscription, []llm.ModelInfo{
		{ID: "gpt-5.4", DisplayName: "GPT-5.4", ContextWindow: 272_000, MaxOutput: 16_384},
	}); err != nil {
		t.Fatalf("CacheModels openai: %v", err)
	}

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(160, 40),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.store = store
	h.provider = &stubProvider{name: string(otherProv) + ":" + string(llm.AuthAPIKey)}
	h.currentModel = &llm.CurrentModelInfo{
		Provider:   otherProv,
		AuthMethod: llm.AuthAPIKey,
		ModelID:    "other-model",
	}

	fetched := make(chan struct{}, 2)
	h.fetchChatGPTUsageFn = func(ctx context.Context) (auth.CodexUsage, error) {
		defer func() { fetched <- struct{}{} }()
		return auth.CodexUsage{
			Windows: []auth.CodexUsageWindow{
				{Duration: 5 * time.Hour, UsedPercent: 10, ResetsAt: time.Now().Add(3 * time.Hour)},
			},
		}, nil
	}

	ctx := context.Background()
	sChatGPT, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-chatgpt", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create chatgpt session: %v", err)
	}
	chatgptProv := string(llm.OpenAI) + ":" + string(llm.AuthSubscription)
	if err := sChatGPT.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "cg-u1", Role: ai.RoleUser, Content: ai.TextContent("hi")}}}},
		session.Event{Payload: session.SessionUpdatePayload{
			Config: &session.ConfigPatch{
				Provider: session.SetField(chatgptProv),
				Model:    session.SetField("gpt-5.4"),
			},
		}},
	); err != nil {
		t.Fatalf("Append chatgpt session: %v", err)
	}
	if err := sChatGPT.Close(); err != nil {
		t.Fatalf("Close chatgpt session: %v", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	errCh := make(chan error, 1)
	go func() { errCh <- h.Run(runCtx) }()

	// Resume on the UI goroutine while the quota loop is running (initially on otherProv).
	resumeErr := make(chan error, 1)
	h.engine.Update(func() {
		resumeErr <- h.resumeSessionByID(ctx, "sess-chatgpt")
	})
	if err := <-resumeErr; err != nil {
		t.Fatalf("resumeSessionByID(sess-chatgpt): %v", err)
	}

	select {
	case <-fetched:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ChatGPT subscription usage fetch after resume")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		var rendered string
		done := make(chan struct{})
		h.engine.Update(func() {
			rendered = ansi.Strip(strings.Join(h.layout.StatusBar.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 160).Rows, "\n"))
			close(done)
		})
		<-done
		if strings.Contains(rendered, "ChatGPT 5h 90% left") && strings.Contains(rendered, "0/272.0k") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status bar missing ChatGPT quota or window after resume: %q", rendered)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Host.Run returned unexpected error: %v", err)
	}
}
