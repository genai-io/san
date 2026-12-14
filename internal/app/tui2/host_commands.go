package tui2

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/app/tui2/chat"
	"github.com/genai-io/san/internal/app/tui2/overlay"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/widget"
)

var builtinSlashCommands = []chat.CommandSuggestion{
	{Name: "/model", Description: "Switch provider or model"},
	{Name: "/resume", Description: "Resume a previous session"},
	{Name: "/clear", Description: "Start a fresh conversation"},
	{Name: "/tasks", Description: "Inspect background tasks"},
	{Name: "/settings", Description: "Open quick command & settings menu"},
	{Name: "/mode", Description: "Toggle Fullscreen / Inline TUI mode"},
	{Name: "/theme", Description: "Switch Dark / Light theme"},
	{Name: "/help", Description: "Show commands and shortcuts"},
	{Name: "/quit", Description: "Exit San"},
}

func (h *Host) updateSlashSuggestions(text string) {
	if !strings.HasPrefix(text, "/") || strings.Contains(text, "\n") || strings.Contains(text, " ") {
		h.layout.Suggestions.Clear()
		return
	}
	prefix := strings.ToLower(text)
	var matches []chat.CommandSuggestion
	for _, cmd := range builtinSlashCommands {
		if strings.HasPrefix(cmd.Name, prefix) {
			matches = append(matches, cmd)
		}
	}
	h.layout.Suggestions.SetItems(matches)
}

func (h *Host) completeCommand(text string, row, col int) (widget.Completion, bool) {
	if row != 0 || !strings.HasPrefix(text, "/") || strings.Contains(text, " ") {
		return widget.Completion{}, false
	}
	prefix := strings.ToLower(text[:min(col, len(text))])
	for _, cmd := range builtinSlashCommands {
		if strings.HasPrefix(cmd.Name, prefix) && cmd.Name != prefix {
			return widget.Completion{Text: cmd.Name, Offset: len([]rune(prefix))}, true
		}
	}
	return widget.Completion{}, false
}

func (h *Host) handleSlashCommand(text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "/help":
		h.addNotice(chat.NoticeInfo,
			"Commands: /model · /resume · /clear · /tasks · /settings · /mode · /theme · /quit\n"+
				"Keys: Ctrl+P palette · Ctrl+F search · Ctrl+O expand tools · Ctrl+E thinking · Ctrl+T fullscreen/inline · Ctrl+D dark/light · Shift+Tab permission mode · Alt+↑/↓ jump prompts")
		return true
	case "/quit", "/exit":
		h.engine.Stop()
		return true
	case "/clear", "/new":
		h.resetConversation()
		return true
	case "/mode":
		h.ToggleTUIMode()
		return true
	case "/theme":
		h.toggleTheme()
		return true
	case "/model", "/models":
		h.openModelPicker()
		return true
	case "/resume":
		h.openSessionPicker()
		return true
	case "/tasks":
		h.openTaskViewer()
		return true
	case "/settings":
		h.openCommandPalette()
		return true
	}
	return false
}

func (h *Host) openModelPicker() {
	if h.store == nil {
		h.addNotice(chat.NoticeWarning, "Model store unavailable.")
		return
	}
	byProvider := h.store.CachedModelsByProvider()
	var choices []overlay.ModelChoice
	for providerKey, models := range byProvider {
		pid := llm.ProviderID(providerKey)
		pName := llm.ProviderDisplayName(pid)
		authMethod := h.store.ConnectionAuthMethod(pid)
		for _, m := range models {
			isCur := h.currentModel != nil && h.currentModel.Provider == pid && h.currentModel.ModelID == m.ID
			ctxWin, _ := h.store.CachedModelLimitsForProvider(pid, authMethod, m.ID)
			if ctxWin == 0 {
				ctxWin = m.ContextWindow
			}
			choices = append(choices, overlay.ModelChoice{
				ProviderID:    providerKey,
				ProviderName:  pName,
				AuthMethod:    string(authMethod),
				ModelID:       m.ID,
				Display:       m.DisplayName,
				Description:   m.Description,
				ContextWindow: ctxWin,
				Effort:        h.store.ThinkingEffort(m.ID),
				Current:       isCur,
			})
		}
	}
	sort.Slice(choices, func(i, j int) bool {
		if choices[i].ProviderID != choices[j].ProviderID {
			return choices[i].ProviderID < choices[j].ProviderID
		}
		if choices[i].Current != choices[j].Current {
			return choices[i].Current
		}
		return choices[i].ModelID < choices[j].ModelID
	})

	// Build Providers tab status from llm.GetProvidersWithStatus.
	var providers []overlay.ProviderStatus
	for pid, methods := range llm.GetProvidersWithStatus(h.store) {
		connected := false
		detail := ""
		for _, m := range methods {
			if m.Status == llm.StatusConnected {
				connected = true
				detail = string(m.Meta.AuthMethod)
				break
			}
		}
		providers = append(providers, overlay.ProviderStatus{
			ID:        string(pid),
			Name:      llm.ProviderDisplayName(pid),
			Connected: connected,
			Detail:    detail,
		})
	}
	sort.Slice(providers, func(i, j int) bool {
		if providers[i].Connected != providers[j].Connected {
			return providers[i].Connected
		}
		return providers[i].Name < providers[j].Name
	})

	if len(choices) == 0 && len(providers) == 0 {
		h.addNotice(chat.NoticeWarning, "No providers available.")
		return
	}
	picker := overlay.NewModelPicker(choices, providers, func(picked overlay.ModelChoice) {
		h.dismissOverlay()
		h.switchModel(picked)
	}, h.dismissOverlay)

	h.showOverlay(picker, tui.OverlayOptions{
		Anchor:    tui.AnchorCenter,
		Width:     tui.Percent(92),
		MinWidth:  40,
		MaxHeight: tui.Percent(85),
		Margin:    tui.UniformMargin(1),
	})
}

func (h *Host) switchModel(picked overlay.ModelChoice) {
	pid := llm.ProviderID(picked.ProviderID)
	auth := llm.AuthMethod(picked.AuthMethod)
	if err := h.store.SetCurrentModel(picked.ModelID, pid, auth); err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to save model: %v", err))
		return
	}
	if resolved, ok := llm.ResolveProvider(context.Background(), h.store); ok {
		h.provider = resolved.Provider
		h.currentModel = &llm.CurrentModelInfo{
			Provider:   pid,
			AuthMethod: auth,
			ModelID:    picked.ModelID,
		}
		h.thinkingEffort = llm.ResolveThinkingEffortForModel(h.provider, h.store, h.currentModel, "")
		// Stop existing runtime so next turn rebuilds with the new provider/model.
		if h.runtime != nil && h.runtime.Active() {
			h.stopPumps()
			_ = h.runtime.Stop(context.Background())
		}
		h.refreshStatus()
		h.addNotice(chat.NoticeSuccess, fmt.Sprintf("Switched model to %s (%s)", h.modelDisplayName(), picked.ProviderID))
	}
}

func (h *Host) openSessionPicker() {
	if h.sessions == nil {
		h.addNotice(chat.NoticeWarning, "Session store unavailable.")
		return
	}
	page, err := h.sessions.List(context.Background(), session.ListQuery{Limit: 40})
	if err != nil {
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to list sessions: %v", err))
		return
	}
	if len(page.Items) == 0 {
		h.addNotice(chat.NoticeInfo, "No saved sessions in this workspace.")
		return
	}
	overviews := make([]session.Overview, 0, len(page.Items))
	for _, it := range page.Items {
		if it.Err != nil || it.Trashed != nil {
			continue
		}
		ov := it.Overview
		if ov.Title == "" {
			ov.Title = it.DisplayTitle()
		}
		overviews = append(overviews, ov)
	}
	picker := overlay.NewSessionPicker(overviews, func(ov session.Overview) {
		h.dismissOverlay()
		if err := h.resumeSessionByID(context.Background(), ov.SessionID); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to resume session: %v", err))
		}
	}, h.dismissOverlay)

	h.showOverlay(picker, tui.OverlayOptions{
		Anchor:    tui.AnchorCenter,
		Width:     tui.Percent(75),
		MinWidth:  40,
		MaxHeight: tui.Percent(75),
		Margin:    tui.UniformMargin(1),
	})
}

func (h *Host) openTaskViewer() {
	if h.tasks == nil {
		h.addNotice(chat.NoticeInfo, "No background tasks.")
		return
	}
	raw := h.tasks.List()
	infos := make([]task.TaskInfo, 0, len(raw))
	for _, bg := range raw {
		infos = append(infos, bg.GetStatus())
	}
	if len(infos) == 0 {
		h.addNotice(chat.NoticeInfo, "No background tasks.")
		return
	}
	viewer := overlay.NewTaskViewer(infos, func(info task.TaskInfo) {
		h.dismissOverlay()
		preview := strings.TrimSpace(info.Output)
		if preview == "" {
			preview = info.Error
		}
		if preview == "" {
			preview = fmt.Sprintf("Task %s (%s)", info.ID, info.Status)
		}
		h.addNotice(chat.NoticeInfo, preview)
	}, h.dismissOverlay)

	h.showOverlay(viewer, tui.OverlayOptions{
		Anchor:    tui.AnchorCenter,
		Width:     tui.Percent(75),
		MinWidth:  40,
		MaxHeight: tui.Percent(75),
		Margin:    tui.UniformMargin(1),
	})
}

func (h *Host) openCommandPalette() {
	modeName := "Fullscreen"
	if h.engine.Mode() == tui.ModeInline {
		modeName = "Inline"
	}
	actions := []overlay.SettingAction{
		{ID: "model", Label: "Select Model", Description: h.modelDisplayName()},
		{ID: "resume", Label: "Resume Session", Description: "/resume"},
		{ID: "tasks", Label: "Background Tasks", Description: "/tasks"},
		{ID: "mode", Label: "Toggle TUI Mode", Description: "current: " + modeName + " (Ctrl+T)"},
		{ID: "theme", Label: "Toggle Dark / Light Theme", Description: "current: " + h.engine.Theme().Name + " (Ctrl+D)"},
		{ID: "tools", Label: "Toggle Tool Output Expansion", Description: "Ctrl+O"},
		{ID: "thinking", Label: "Cycle Thinking Display", Description: "Ctrl+E"},
		{ID: "opmode", Label: "Cycle Permission Mode", Description: "Shift+Tab"},
		{ID: "search", Label: "Search Transcript", Description: "Ctrl+F"},
		{ID: "clear", Label: "New Session / Clear", Description: "/clear"},
		{ID: "quit", Label: "Quit San", Description: "/quit"},
	}
	menu := overlay.NewSettings("Command Palette", actions, func(id string) {
		h.dismissOverlay()
		switch id {
		case "model":
			h.openModelPicker()
		case "resume":
			h.openSessionPicker()
		case "tasks":
			h.openTaskViewer()
		case "mode":
			h.ToggleTUIMode()
		case "theme":
			h.toggleTheme()
		case "tools":
			h.ToggleToolsExpanded()
		case "thinking":
			h.CycleThinkingDisplay()
		case "opmode":
			h.CycleOperationMode()
		case "search":
			h.engine.StartSearch()
		case "clear":
			h.resetConversation()
		case "quit":
			h.engine.Stop()
		}
	}, h.dismissOverlay)

	h.showOverlay(menu, tui.OverlayOptions{
		Anchor:    tui.AnchorCenter,
		Width:     tui.Percent(65),
		MinWidth:  38,
		MaxHeight: tui.Percent(75),
		Margin:    tui.UniformMargin(1),
	})
}
