package tui

import (
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
)

// ── /loop Cron Scheduler Runtime ────────────────────────────────────────────

const (
	maxCronQueueSize = 100
	cronTickInterval = 30 * time.Second
)

func (h *Host) startCronLoop() {
	if h.cron == nil || h.cronStop != nil {
		return
	}
	stop := make(chan struct{})
	h.cronStop = stop
	go func() {
		if h.engine != nil {
			h.engine.Update(func() { h.handleCronTick() })
		}
		ticker := time.NewTicker(cronTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if h.engine != nil {
					h.engine.Update(func() { h.handleCronTick() })
				}
			}
		}
	}()
}

func (h *Host) stopCronLoop() {
	if h.cronStop != nil {
		close(h.cronStop)
		h.cronStop = nil
	}
}

func (h *Host) handleCronTick() {
	if h.cron == nil || h.provider == nil || h.currentModel == nil {
		return
	}
	fired := h.cron.Tick()
	if len(fired) == 0 {
		if !h.streaming && !h.compacting && !h.branchSummarizing && len(h.cronQueue) > 0 {
			h.drainCronQueue()
		}
		return
	}
	for _, job := range fired {
		if len(h.cronQueue) < maxCronQueueSize {
			h.cronQueue = append(h.cronQueue, job.Prompt)
		}
	}
	if !h.streaming && !h.compacting && !h.branchSummarizing {
		h.drainCronQueue()
	}
}

func (h *Host) drainCronQueue() bool {
	if len(h.cronQueue) == 0 || h.streaming || h.compacting || h.branchSummarizing || h.provider == nil || h.currentModel == nil {
		return false
	}
	prompt := h.cronQueue[0]
	h.cronQueue = h.cronQueue[1:]
	h.injectCronPrompt(prompt)
	return true
}

func (h *Host) injectCronPrompt(prompt string) {
	h.addAnnotation(chat.AnnotationInfo, "Scheduled task fired")
	h.dispatchSyntheticTurn(prompt, prompt, nil)
}
