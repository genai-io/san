// Provider selector: data model, overlay state, messages, and top-level
// message routing for the unified model & provider selection overlay.
//
// Navigation and selection live in on_provider_nav.go; credential entry and
// the connect/refresh flow in on_provider_auth.go; data loading in
// on_provider_data.go; rendering in on_provider_view.go.
package input

import (
	"context"
	"fmt"
	"slices"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
)

// providerTab represents which tab is active in the provider selector.
type providerTab int

const (
	providerTabModels    providerTab = iota // model selection tab
	providerTabProviders                    // provider management tab
)

// providerItemKind represents a row type in the visible-items list.
type providerItemKind int

const (
	providerItemProviderHeader providerItemKind = iota // non-selectable provider group header (Models tab)
	providerItemModel                                  // selectable model row (Models tab)
	providerItemProvider                               // provider row (Providers tab)
	providerItemAuthMethod                             // expanded auth-method sub-row (Providers tab)
)

// providerListItem is a single row in the flattened visible-items list.
type providerListItem struct {
	Kind        providerItemKind
	Model       *providerModelItem
	Provider    *providerProviderItem
	AuthMethod  *providerAuthMethodItem
	ProviderIdx int // index into allProviders
}

// providerProviderItem represents a provider with its auth methods.
type providerProviderItem struct {
	Provider    llm.ProviderID
	DisplayName string
	AuthMethods []providerAuthMethodItem
	Connected   bool // whether this provider has at least one connected auth method
}

// providerAuthMethodItem represents an auth method in the second level.
type providerAuthMethodItem struct {
	Provider        llm.ProviderID
	AuthMethod      llm.AuthMethod
	DisplayName     string
	Status          llm.Status
	EnvVars         []string
	OptionalEnvVars []string
	Hint            string
}

// providerModelItem represents a model in the provider selector.
type providerModelItem struct {
	ID            string
	Name          string
	DisplayName   string
	Description   string
	ProviderName  string
	AuthMethod    llm.AuthMethod
	IsCurrent     bool
	ContextWindow int
	MaxOutput     int
	Lifecycle     llm.ModelLifecycle
	Replacement   string
	TextOnly      bool
	Thinks        bool
	// Efforts is the model's reasoning ladder, low to high, and DefaultEffort
	// the level it runs at until one is chosen; empty when the catalog does
	// not describe one.
	Efforts       []string
	DefaultEffort string
}

func newProviderModelItem(mdl llm.ModelInfo, providerName string, authMethod llm.AuthMethod, current *llm.CurrentModelInfo) providerModelItem {
	item := providerModelItem{
		ID:            mdl.ID,
		Name:          mdl.Name,
		DisplayName:   mdl.DisplayName,
		Description:   mdl.Description,
		ProviderName:  providerName,
		AuthMethod:    authMethod,
		IsCurrent:     current != nil && current.ModelID == mdl.ID && string(current.Provider) == providerName && current.AuthMethod == authMethod,
		ContextWindow: mdl.ContextWindow,
		MaxOutput:     mdl.MaxOutput,
		Lifecycle:     mdl.Lifecycle,
		Replacement:   mdl.Replacement,
		TextOnly:      mdl.TextOnly,
		Thinks:        mdl.Reasoning != nil,
	}
	if mdl.Reasoning != nil {
		item.Efforts = slices.Clone(mdl.Reasoning.SupportedEfforts)
		item.DefaultEffort = mdl.Reasoning.DefaultEffort
	}
	return item
}

// ProviderSelector holds the state for the unified model & provider widgets.
type ProviderSelector struct {
	active bool
	width  int
	height int
	store  *llm.Store
	cwd    string

	// Tab
	activeTab providerTab

	// Data
	connectedProviders []providerProviderItem // providers with models (Models tab headers)
	allProviders       []providerProviderItem // all providers (Providers tab)
	allModels          []providerModelItem

	// Flattened visible-items list (rebuilt on state changes)
	visibleItems []providerListItem
	// modelColumns sizes the Models tab grid to whatever is currently listed,
	// recomputed with visibleItems.
	modelColumns modelColumnWidths
	selectedIdx  int
	scrollOffset int
	maxVisible   int

	// Providers tab: expanded provider
	expandedProviderIdx int // index into allProviders; -1 = none

	// Inline credential form (one row per env var); see on_provider_auth.go
	credForm credentialForm

	// Inline custom provider form (baseURL / apiKey); see on_provider_custom.go
	customFormActive bool
	customFormInputs [2]textinput.Model
	customFormFocus  int
	customFormErr    string

	// Inline Ollama form (base URL only); see on_provider_ollama.go
	ollamaFormActive bool
	ollamaURLInput   textinput.Model
	ollamaFormErr    string

	// Inline confirm-remove prompt
	confirmRemoveActive  bool
	confirmRemoveEnvVar  string
	confirmRemoveItemIdx int // index into visibleItems for the pending remove

	// Models tab: search filter and the two flags that disambiguate keys
	// whose meaning depends on what the user is doing.
	searchQuery    string              // active filter text; "" means no filter
	filteredModels []providerModelItem // allModels narrowed to searchQuery

	// searchFocused routes Space: true while the search box has focus (the user
	// is typing a query) so Space inserts a literal space; false while
	// navigating the list so Space marks the highlighted model instead.
	searchFocused bool

	// modelMarked routes Enter: true once the user has explicitly marked a
	// model with Space, so Enter confirms that mark regardless of cursor; false
	// until then, so Enter acts on the highlighted row. (The active model is
	// rendered [*] on open, but that display state is not a mark.)
	modelMarked bool

	// Provider connection result (shown inline)
	lastConnectResult  string
	lastConnectAuthIdx int // item index that triggered the connection
	lastConnectSuccess bool

	// loginPrompt holds the instruction for an interactive sign-in still in
	// flight — the page to open and, for device flows, the code to type there.
	// It replaces the hint line until the sign-in resolves; a zero value means
	// nothing is pending.
	loginPrompt llm.LoginPrompt

	// cancelLogin stops an interactive sign-in when the user closes the
	// selector. A device flow otherwise keeps polling GitHub every few seconds
	// for its full 15-minute lifetime with nobody left to read the result.
	cancelLogin context.CancelFunc

	// spinnerTick advances on each providerConnectingTickMsg; it is the live
	// dot's frame while a connect/refresh is in flight.
	spinnerTick int
}

// NewProviderSelector creates a new provider selector ProviderSelector.
func NewProviderSelector() ProviderSelector {
	return ProviderSelector{
		active:              false,
		selectedIdx:         0,
		maxVisible:          20,
		expandedProviderIdx: -1,
	}
}

// IsActive returns whether the selector is active.
func (s *ProviderSelector) IsActive() bool {
	return s.active
}

// providerThinkingEffortChangedMsg reports that ←/→ on a Models row saved a
// new reasoning level for that model, so the session can pick it up when the
// row is the model in use.
type providerThinkingEffortChangedMsg struct {
	ModelID string
	Effort  string
}

// providerModelSelectedMsg is sent when a model is selected.
type providerModelSelectedMsg struct {
	ModelID      string
	ProviderName string
	AuthMethod   llm.AuthMethod
	UserDefault  bool
}

// providerConnectResultMsg is sent when inline connection completes.
type providerConnectResultMsg struct {
	AuthIdx    int
	Success    bool
	Message    string
	NewStatus  llm.Status
	Provider   llm.ProviderID
	AuthMethod llm.AuthMethod
	Models     []llm.ModelInfo
}

// providerLoginPromptMsg carries the instruction an in-flight interactive
// sign-in needs the user to follow.
type providerLoginPromptMsg struct {
	AuthIdx int
	Prompt  llm.LoginPrompt
}

// providerModelsLoadedMsg is sent when async model loading completes.
type providerModelsLoadedMsg struct {
	Models []providerModelItem
}

// providerStatusDisplayInfo contains display information for a provider status.
type providerStatusDisplayInfo struct {
	icon  string
	style lipgloss.Style
	desc  string
}

// providerStatusDisplayMap maps provider status to display information.
var providerStatusDisplayMap = map[llm.Status]providerStatusDisplayInfo{
	llm.StatusConnected: {"●", widgets.SelectorStatusConnected(), ""},
	llm.StatusAvailable: {"○", widgets.SelectorStatusReady(), "(available)"},
}

// providerGetStatusDisplay returns the icon, style, and description for a provider status.
func providerGetStatusDisplay(status llm.Status) (icon string, style lipgloss.Style, desc string) {
	if info, ok := providerStatusDisplayMap[status]; ok {
		return info.icon, info.style, info.desc
	}
	return "◌", widgets.SelectorStatusNone(), ""
}

func providerBestAuthMethodStatus(methods []providerAuthMethodItem) llm.Status {
	for _, m := range methods {
		if m.Status == llm.StatusConnected {
			return llm.StatusConnected
		}
	}
	for _, m := range methods {
		if m.Status == llm.StatusAvailable {
			return llm.StatusAvailable
		}
	}
	return llm.StatusNotConfigured
}

// ProviderState holds provider UI state for the TUI model.
// Domain state (LLM, Store, CurrentModel, tokens, thinking) lives
// on the parent app model, not here.
type ProviderState struct {
	Selector      ProviderSelector
	StatusMessage string // Temporary status shown in status bar
	statusToken   int64
}

// SetStatusMessage sets the temporary status message displayed in the status bar.
func (s *ProviderState) SetStatusMessage(msg string) int64 {
	s.statusToken++
	s.StatusMessage = msg
	return s.statusToken
}

// UpdateProvider routes provider connection and selection messages.
func UpdateProvider(panel PanelContext, state *ProviderState, msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case providerConnectingTickMsg:
		// Keep ticking the spinner while connect/refresh is in flight; stop once
		// the matching providerConnectResultMsg lands and IsConnecting goes false.
		if state.Selector.IsConnecting() {
			state.Selector.AdvanceSpinner()
			return providerConnectingTickCmd(), true
		}
		return nil, true
	case providerLoginPromptMsg:
		state.Selector.HandleLoginPrompt(msg)
		return nil, true
	case providerConnectResultMsg:
		cmd := state.Selector.HandleConnectResult(msg)
		if msg.Success && panel.ReloadModelStore != nil {
			panel.ReloadModelStore()
		}
		return cmd, true
	case providerModelSelectedMsg:
		return handleProviderModelSelected(panel, state, msg), true
	case providerThinkingEffortChangedMsg:
		if panel.ReloadModelStore != nil {
			panel.ReloadModelStore()
		}
		if panel.ReloadThinkingEffort != nil {
			panel.ReloadThinkingEffort()
		}
		return nil, true
	case providerModelsLoadedMsg:
		state.Selector.HandleModelsLoaded(msg)
		if panel.ReloadModelStore != nil {
			panel.ReloadModelStore()
		}
		return nil, true
	case widgets.StatusExpiredMsg:
		if msg.Token == state.statusToken {
			state.StatusMessage = ""
		}
		return nil, true
	}
	return nil, false
}

func handleProviderModelSelected(panel PanelContext, state *ProviderState, msg providerModelSelectedMsg) tea.Cmd {
	selector := &state.Selector
	var err error
	projectUnchanged := false
	if msg.UserDefault {
		err = selector.ensureStore()
		if err == nil {
			// A broken project file need not block updating only the user default.
			if reloadErr := selector.store.Reload(); reloadErr != nil && !selector.store.HasProjectModel() {
				err = reloadErr
			}
		}
		if err == nil && selector.store.HasProjectModel() {
			projectUnchanged = true
			err = selector.store.SetUserDefaultModel(msg.ModelID, llm.ProviderID(msg.ProviderName), msg.AuthMethod)
			if err == nil && panel.ReloadModelStore != nil {
				panel.ReloadModelStore()
			}
		}
	}
	if err == nil && !projectUnchanged {
		var p llm.Provider
		p, err = llm.GetProvider(context.Background(), llm.ProviderID(msg.ProviderName), msg.AuthMethod)
		if err == nil {
			err = panel.SwitchProvider(p, func() error {
				if msg.UserDefault {
					err = selector.store.SetUserDefaultModel(msg.ModelID, llm.ProviderID(msg.ProviderName), msg.AuthMethod)
				} else {
					_, err = selector.SetModel(msg.ModelID, msg.ProviderName, msg.AuthMethod)
				}
				if err != nil {
					return err
				}
				panel.SetCurrentModel(&llm.CurrentModelInfo{
					ModelID:    msg.ModelID,
					Provider:   llm.ProviderID(msg.ProviderName),
					AuthMethod: msg.AuthMethod,
				})
				return nil
			})
		}
	}
	if err != nil {
		panel.Conv.Append(core.ChatMessage{Role: core.ChatNotice, Content: "Error: " + err.Error()})
		return tea.Batch(panel.CommitMessages()...)
	}
	label := "Project model"
	if msg.UserDefault || !selector.store.HasProjectModel() {
		label = "User default"
	}
	status := fmt.Sprintf("%s: %s", label, msg.ModelID)
	if projectUnchanged {
		panel.Conv.Append(core.ChatMessage{Role: core.ChatNotice, Content: status + " (project unchanged)"})
		return tea.Batch(panel.CommitMessages()...)
	}
	token := state.SetStatusMessage(status)
	return tea.Batch(append(panel.CommitMessages(), widgets.StatusTimer(3*time.Second, token))...)
}
