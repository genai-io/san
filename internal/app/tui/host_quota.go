package tui

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/sdk-go/pkg/ai/auth"
)

const (
	copilotQuotaTTL          = 2 * time.Minute
	copilotQuotaTickInterval = time.Minute
	quotaFetchTimeout        = 10 * time.Second
)

type copilotQuotaState struct {
	generation uint64
	cancel     context.CancelFunc
	quota      llm.CopilotQuota
	checked    bool
	failed     bool
	pending    bool
	next       time.Time
}

type chatgptUsageState struct {
	active     bool
	generation uint64
	cancel     context.CancelFunc
	timer      *time.Timer
	next       time.Time
	usage      auth.CodexUsage
	checked    bool
	failed     bool
}

func (h *Host) usesCopilot() bool {
	return h.currentModel != nil && h.currentModel.Provider == llm.Copilot
}

func (h *Host) usesChatGPTSubscription() bool {
	return llm.ChatGPTSubscription(h.currentModel)
}

func (h *Host) fetchCopilotQuota(ctx context.Context) (llm.CopilotQuota, error) {
	if h.fetchCopilotQuotaFn != nil {
		return h.fetchCopilotQuotaFn(ctx)
	}
	return llm.FetchCopilotQuota(ctx)
}

func (h *Host) fetchChatGPTUsage(ctx context.Context) (auth.CodexUsage, error) {
	if h.fetchChatGPTUsageFn != nil {
		return h.fetchChatGPTUsageFn(ctx)
	}
	return llm.ChatGPTUsage(ctx)
}

func (h *Host) startQuotaLoop() {
	if h.quotaStop != nil {
		return
	}
	stop := make(chan struct{})
	h.quotaStop = stop
	h.syncSubscriptionUsage(false)

	go func() {
		ticker := time.NewTicker(copilotQuotaTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				h.engine.Update(func() {
					if h.quotaStop != stop {
						return
					}
					if h.usesCopilot() {
						h.refreshCopilotQuota(time.Now(), false)
						h.refreshStatus()
						h.engine.RequestRender()
					}
				})
			}
		}
	}()
}

func (h *Host) stopQuotaLoop() {
	if h.quotaStop != nil {
		close(h.quotaStop)
		h.quotaStop = nil
	}
	if h.copilotQuota.cancel != nil {
		h.copilotQuota.cancel()
		h.copilotQuota.cancel = nil
		h.copilotQuota.pending = false
	}
	if h.chatgptUsage.cancel != nil {
		h.chatgptUsage.cancel()
		h.chatgptUsage.cancel = nil
	}
	if h.chatgptUsage.timer != nil {
		h.chatgptUsage.timer.Stop()
		h.chatgptUsage.timer = nil
	}
}

// syncSubscriptionUsage aligns background quota state with the active model
// route and starts a refresh when the quota loop is running.
func (h *Host) syncSubscriptionUsage(force bool) {
	copilotActive := h.usesCopilot()
	if !copilotActive && h.copilotQuota.cancel != nil {
		h.copilotQuota.cancel()
		h.copilotQuota.cancel = nil
		h.copilotQuota.pending = false
		h.copilotQuota.generation++
	}

	chatgptActive := h.usesChatGPTSubscription()
	if chatgptActive != h.chatgptUsage.active {
		generation := h.chatgptUsage.generation + 1
		if h.chatgptUsage.cancel != nil {
			h.chatgptUsage.cancel()
		}
		if h.chatgptUsage.timer != nil {
			h.chatgptUsage.timer.Stop()
		}
		h.chatgptUsage = chatgptUsageState{active: chatgptActive, generation: generation}
	}

	if h.quotaStop == nil {
		return
	}
	now := time.Now()
	if copilotActive {
		h.refreshCopilotQuota(now, force)
	}
	if chatgptActive {
		h.refreshChatGPTUsage(now, force)
	}
}

// refreshSubscriptionUsageAfterTurn fetches updated subscription limits right
// after a model turn finishes so the status bar stays current.
func (h *Host) refreshSubscriptionUsageAfterTurn() {
	if h.quotaStop == nil {
		return
	}
	if h.usesCopilot() {
		h.refreshCopilotQuota(time.Now(), true)
	} else if h.usesChatGPTSubscription() {
		h.refreshChatGPTUsage(time.Now(), true)
	}
}

func (h *Host) refreshCopilotQuota(now time.Time, force bool) bool {
	if !h.usesCopilot() || h.copilotQuota.pending {
		return false
	}
	if !force && now.Before(h.copilotQuota.next) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), quotaFetchTimeout)
	h.copilotQuota.pending = true
	h.copilotQuota.cancel = cancel
	generation := h.copilotQuota.generation
	stop := h.quotaStop

	go func() {
		defer cancel()
		quota, err := h.fetchCopilotQuota(ctx)
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if stop != nil && h.quotaStop != stop {
				return
			}
			if generation != h.copilotQuota.generation {
				return
			}
			h.copilotQuota.pending = false
			h.copilotQuota.cancel = nil
			h.applyCopilotQuotaResult(quota, err, time.Now())
		})
	}()
	return true
}

func (h *Host) applyCopilotQuotaResult(quota llm.CopilotQuota, err error, now time.Time) {
	h.copilotQuota.checked = true
	h.copilotQuota.failed = err != nil
	if err == nil {
		h.copilotQuota.quota = quota
	}
	h.copilotQuota.next = now.Add(copilotQuotaTTL)
	if h.usesCopilot() {
		h.refreshStatus()
		if h.engine != nil {
			h.engine.RequestRender()
		}
	}
}

func (h *Host) refreshChatGPTUsage(now time.Time, force bool) bool {
	if !h.chatgptUsage.active || !h.usesChatGPTSubscription() || h.chatgptUsage.cancel != nil {
		return false
	}
	if !force && now.Before(h.chatgptUsage.next) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), quotaFetchTimeout)
	h.chatgptUsage.cancel = cancel
	generation := h.chatgptUsage.generation
	stop := h.quotaStop

	go func() {
		defer cancel()
		usage, err := h.fetchChatGPTUsage(ctx)
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if stop != nil && h.quotaStop != stop {
				return
			}
			if !h.usesChatGPTSubscription() || !h.chatgptUsage.active || generation != h.chatgptUsage.generation {
				return
			}
			h.chatgptUsage.cancel = nil
			h.applyChatGPTUsageResult(usage, err, time.Now(), true)
		})
	}()
	return true
}

func (h *Host) applyChatGPTUsageResult(usage auth.CodexUsage, err error, now time.Time, scheduleNext bool) {
	h.chatgptUsage.checked = true
	h.chatgptUsage.failed = err != nil
	if err == nil {
		h.chatgptUsage.usage = usage
	}
	interval := usageRefreshInterval(h.chatgptUsage.usage)
	h.chatgptUsage.next = now.Add(interval)

	if scheduleNext && h.quotaStop != nil {
		if h.chatgptUsage.timer != nil {
			h.chatgptUsage.timer.Stop()
		}
		generation := h.chatgptUsage.generation
		stop := h.quotaStop
		h.chatgptUsage.timer = time.AfterFunc(interval, func() {
			if h.engine == nil {
				return
			}
			h.engine.Update(func() {
				if h.quotaStop != stop || !h.chatgptUsage.active || generation != h.chatgptUsage.generation {
					return
				}
				h.refreshChatGPTUsage(time.Now(), false)
			})
		})
	}
	if h.usesChatGPTSubscription() {
		h.refreshStatus()
		if h.engine != nil {
			h.engine.RequestRender()
		}
	}
}

func (h *Host) subscriptionUsageLabel() string {
	return h.subscriptionUsageLabelAt(time.Now())
}

func (h *Host) subscriptionUsageLabelAt(now time.Time) string {
	if h.usesCopilot() {
		if !h.copilotQuota.checked {
			if h.copilotQuota.pending {
				return "Copilot quota …"
			}
			return ""
		}
		if h.copilotQuota.failed && len(h.copilotQuota.quota.Snapshots) == 0 {
			return "Copilot quota unavailable"
		}
		return formatCopilotQuota(h.copilotQuota.quota, now)
	}
	if !h.usesChatGPTSubscription() || !h.chatgptUsage.active {
		return ""
	}
	if !h.chatgptUsage.checked {
		return "ChatGPT limits …"
	}
	if h.chatgptUsage.failed && len(h.chatgptUsage.usage.Windows) == 0 {
		return "ChatGPT limits unavailable"
	}
	return formatCodexUsageSummary(h.chatgptUsage.usage, now)
}

func usageRefreshInterval(usage auth.CodexUsage) time.Duration {
	var used float64
	for _, window := range usage.Windows {
		if window.Duration <= 0 || math.IsNaN(window.UsedPercent) || window.UsedPercent < 0 || window.UsedPercent > 100 {
			continue
		}
		used = max(used, window.UsedPercent)
	}
	switch {
	case used >= 99:
		return 5 * time.Second
	case used >= 90:
		return 15 * time.Second
	case used >= 75:
		return 30 * time.Second
	default:
		return time.Minute
	}
}

func formatCodexUsageSummary(usage auth.CodexUsage, now time.Time) string {
	var parts []string
	for _, w := range usage.Windows {
		if !w.ResetsAt.IsZero() && !w.ResetsAt.After(now) {
			continue
		}
		label := fmt.Sprintf("%gm", w.Duration.Minutes())
		if w.Duration%time.Hour == 0 {
			label = fmt.Sprintf("%gh", w.Duration.Hours())
		}
		if w.Duration%(24*time.Hour) == 0 {
			label = fmt.Sprintf("%gd", w.Duration.Hours()/24)
		}
		if w.Duration == 7*24*time.Hour {
			label = "week"
		}
		text := fmt.Sprintf("%s %.0f%% left", label, 100-w.UsedPercent)
		if !w.ResetsAt.IsZero() {
			text += " (" + compactUsageDuration(w.ResetsAt.Sub(now)) + ")"
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		return "ChatGPT limits unknown"
	}
	return "ChatGPT " + strings.Join(parts, " / ")
}

func formatCopilotQuota(quota llm.CopilotQuota, now time.Time) string {
	name := "Chat"
	q, ok := quota.Snapshots["chat"]
	if premium, exists := quota.Snapshots["premium_interactions"]; exists && premium.HasQuota != nil && *premium.HasQuota && !premium.Unlimited {
		name, q, ok = "Premium", premium, true
	}
	prefix := "Copilot " + name + " "
	if !ok {
		return "Copilot quota unavailable"
	}
	reset, expired := formatCopilotQuotaReset(quota, now)
	if expired {
		return "Copilot quota unknown"
	}
	if q.Unlimited {
		return prefix + "unlimited" + reset
	}
	if q.HasQuota != nil && !*q.HasQuota {
		return prefix + "no quota" + reset
	}
	if q.PercentRemaining != nil && *q.PercentRemaining >= 0 && *q.PercentRemaining <= 100 {
		return prefix + fmt.Sprintf("%g%% left", *q.PercentRemaining) + reset
	}
	if q.Remaining != nil && *q.Remaining >= 0 {
		return prefix + fmt.Sprintf("%g left", *q.Remaining) + reset
	}
	return "Copilot quota unavailable"
}

func formatCopilotQuotaReset(quota llm.CopilotQuota, now time.Time) (suffix string, expired bool) {
	if reset, err := time.Parse(time.RFC3339, quota.ResetDateUTC); err == nil {
		if !reset.After(now) {
			return "", true
		}
		return " (" + compactUsageDuration(reset.Sub(now)) + ")", false
	}
	if reset, err := time.Parse(time.DateOnly, quota.ResetDate); err == nil {
		return " (" + reset.Format("Jan 2") + ")", false
	}
	return "", false
}

func compactUsageDuration(d time.Duration) string {
	if d >= 24*time.Hour {
		days := d / (24 * time.Hour)
		hours := d % (24 * time.Hour) / time.Hour
		if hours == 0 {
			return fmt.Sprintf("%dd", days)
		}
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	if d >= time.Hour {
		hours := d / time.Hour
		minutes := d % time.Hour / time.Minute
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return "<1m"
}
