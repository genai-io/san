// Reaching a vendor, through github.com/genai-io/sdk-go.
//
// It is one adapter rather than one package per vendor. Every vendor San talks
// to is a row in the SDK's catalog, and the wire work — four protocols, their
// streaming shapes, their reasoning dialects — belongs to the SDK's drivers.
// What is here is the seam: San's Provider on one side, the SDK's ai.Client on
// the other, and the translation between them.
//
// The vendor_ files divide as follows, one subject each:
//
//	vendor.go              the seam: one Provider backed by one configured endpoint
//	vendor_table.go        which San provider is which catalog vendor, and how to reach it
//	vendor_convert.go      San's conversation types and the SDK's, in both directions
//	vendor_signin.go       the vendors that authenticate a person, not a service
//	vendor_credentials.go  those credentials, kept in San's own secret store
//	vendor_vertex.go       Vertex AI ADC and project auto-discovery
//	vendor_models.go       the one endpoint that answers about its models its own way
//	vendor_data.go         what the models are: lineups, limits, prices, reasoning efforts
//	vendor_data_refresh.go keeping that data current from models.dev
package llm

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
	"github.com/genai-io/sdk-go/pkg/ai/endpoint"

	"github.com/genai-io/san/internal/core"
)

// vendorProvider is one configured vendor endpoint, presented as a Provider.
type vendorProvider struct {
	// name is San's provider identity, "vendor:auth_method" — the form every
	// existing provider reports and the store keys connections by.
	name   string
	vendor catalog.Vendor
	// models says what each model is; the vendor row only how to reach it.
	models vendorModels
	// endpoint carries the credential, the host and the live model listing.
	endpoint *endpoint.Endpoint
	// turnHeaders are the headers whose value depends on what a turn sends,
	// for the one endpoint that has any. Nil everywhere else.
	turnHeaders func([]core.Message) map[string]string
	// copilotRoutes records per-model supported_endpoints from Copilot's live
	// /models listing so each model opens on its native wire API. Nil elsewhere.
	copilotRoutes *copilotRouteTable

	mu      sync.Mutex
	listed  bool                  // the endpoint's listing has been fetched
	clients map[string]*ai.Client // one client per model and header set
}

// newVendorProvider builds the adapter for one vendor endpoint.
func newVendorProvider(name string, vendor catalog.Vendor, cfg endpoint.Config) *vendorProvider {
	models := newVendorModels(vendor)
	if cfg.Models == nil {
		cfg.Models = models.list()
	}
	cfg.Resolve = models.resolve
	var copilotRoutes *copilotRouteTable
	if vendor.ID == copilotVendor {
		copilotRoutes = newCopilotRouteTable()
		cfg.HTTPClient = copilotRoutes.wrapClient(cfg.HTTPClient)
	}
	return &vendorProvider{
		name:          name,
		vendor:        vendor,
		models:        models,
		endpoint:      vendor.Endpoint(cfg),
		turnHeaders:   turnHeadersFor(vendor.ID),
		copilotRoutes: copilotRoutes,
		clients:       make(map[string]*ai.Client),
	}
}

// Name returns San's provider identity, e.g. "anthropic:api_key".
func (p *vendorProvider) Name() string { return p.name }

// ---------------------------------------------------------------------------
// Inference
// ---------------------------------------------------------------------------

// TurnHeaders returns the headers this turn needs beyond the fixed ones, for
// the one vendor whose headers vary with what the turn sends.
func (p *vendorProvider) TurnHeaders(msgs []core.Message) map[string]string {
	if p.turnHeaders == nil {
		return nil
	}
	return p.turnHeaders(msgs)
}

// Client returns the SDK client for one model and header set, building and
// caching it.
//
// A client is a request template, not a connection — the transport underneath
// is shared — so keying the cache by the headers too costs an entry per
// distinct header set rather than a new connection pool.
func (p *vendorProvider) Client(modelID string, headers map[string]string) (*ai.Client, error) {
	return p.client(context.Background(), modelID, headers)
}

func (p *vendorProvider) client(ctx context.Context, modelID string, headers map[string]string) (*ai.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := clientKey(modelID, headers)
	p.mu.Lock()
	client, ok := p.clients[key]
	p.mu.Unlock()
	if ok {
		return client, nil
	}

	// Copilot and other endpoints can override routing in their live listing.
	// Codex uses Responses for all models; a bounded utility call can use the
	// existing catalog without holding up the turn to refresh it.
	_, bounded := ctx.Deadline()
	skipRefresh := bounded && p.vendor.ID == codexVendor
	if !skipRefresh {
		_ = p.refresh(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if client, ok := p.clients[key]; ok {
		return client, nil
	}

	cfg := p.endpoint.ConfigFor(p.model(modelID))
	if len(headers) > 0 {
		if cfg.Model.Headers == nil {
			cfg.Model.Headers = make(map[string]string, len(headers))
		}
		maps.Copy(cfg.Model.Headers, headers)
	}
	client, err := ai.New(cfg)
	if err != nil {
		return nil, err
	}
	if !skipRefresh || p.listed {
		p.clients[key] = client
	}
	return client, nil
}

// clientKey identifies one cached client: the model, plus the turn-dependent
// headers it was built with.
func clientKey(modelID string, headers map[string]string) string {
	if len(headers) == 0 {
		return modelID
	}
	names := slices.Sorted(maps.Keys(headers))
	var sb strings.Builder
	sb.WriteString(modelID)
	for _, name := range names {
		sb.WriteString("\x00")
		sb.WriteString(name)
		sb.WriteString("=")
		sb.WriteString(headers[name])
	}
	return sb.String()
}

// model resolves a model ID the way both inference and the picker must see it:
// San's data first — the reasoning ladder, the limits, the rate card, on the
// vendor's protocol — with anything the endpoint published layered over it.
//
// An ID in neither still resolves: a model newer than the data inherits its
// vendor's protocol and defaults instead of reaching the endpoint stripped of
// them.
func (p *vendorProvider) model(modelID string) ai.Model {
	for _, live := range p.endpoint.Models() {
		if strings.EqualFold(live.ID, modelID) {
			return p.resolveModel(live)
		}
	}
	return p.resolveModel(p.models.model(modelID))
}

func (p *vendorProvider) resolveModel(m ai.Model) ai.Model {
	if p.copilotRoutes != nil {
		m = p.copilotRoutes.apply(m)
	}
	return p.models.resolve(m)
}

// ---------------------------------------------------------------------------
// Models
// ---------------------------------------------------------------------------

// ListModels returns the models this endpoint serves.
//
// The endpoint's own listing is fetched once and kept; a vendor San has data
// for answers from it when the fetch fails, and one without — an aggregator, a
// local Ollama, a user's own endpoint — reports the failure, because there is
// nothing else to show and a silent empty list reads as a working connection.
//
// Every entry is resolved through San's data rather than taken from the
// listing as it arrived. Most endpoints publish an ID and nothing else, and
// reading the listing raw reports no window for those, which switches off the
// context percentage and auto-compaction without saying why.
func (p *vendorProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if err := p.refresh(ctx); err != nil {
		if isAuthError(err) || len(p.models.lineup.Models) == 0 {
			return nil, err
		}
	}

	listed := slices.DeleteFunc(p.endpoint.Models(), func(m ai.Model) bool { return !m.Stage.Available() })
	out := make([]ModelInfo, 0, len(listed))
	for _, m := range listed {
		info := toModelInfo(p.resolveModel(m))
		if cap := p.copilotRoutes.maxPromptTokens(m.ID); cap > 0 {
			info.MaxPromptTokens = cap
		}
		out = append(out, info)
	}
	return out, nil
}

func isAuthError(err error) bool {
	var aiErr *ai.Error
	return errors.As(err, &aiErr) && aiErr.Kind == ai.KindAuth && aiErr.Status != http.StatusForbidden
}

// listTimeout bounds one fetch of an endpoint's model listing.
const listTimeout = 8 * time.Second

// refresh fetches the endpoint's live listing once. A failure is reported but
// not remembered, so the next call tries again rather than sticking with a
// catalog that a passing outage froze.
func (p *vendorProvider) refresh(ctx context.Context) error {
	p.mu.Lock()
	done := p.listed
	p.mu.Unlock()
	if done {
		return nil
	}

	// The SDK puts no bound on a listing, and a slow endpoint must delay the
	// picker rather than wedge it.
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	if err := p.endpoint.Refresh(ctx); err != nil {
		return err
	}

	p.mu.Lock()
	p.listed = true
	p.mu.Unlock()
	return nil
}

// ---------------------------------------------------------------------------
// Capabilities San asks a provider about
// ---------------------------------------------------------------------------

// ThinkingEfforts returns the model's reasoning rungs, least to most.
func (p *vendorProvider) ThinkingEfforts(model string) []string {
	efforts := p.model(model).Efforts()
	if len(efforts) == 0 {
		return nil
	}
	out := make([]string, len(efforts))
	for i, effort := range efforts {
		out[i] = string(effort)
	}
	return out
}

// DefaultThinkingEffort returns the rung used when none is chosen.
func (p *vendorProvider) DefaultThinkingEffort(model string) string {
	if level, ok := defaultLevel(p.model(model)); ok {
		return string(level.Effort)
	}
	return ""
}

// SupportsImages reports whether the model accepts image input.
func (p *vendorProvider) SupportsImages(model string) bool {
	return p.model(model).Accepts(ai.ModalityImage)
}

// MaxPromptTokens returns an explicit prompt token ceiling advertised by the
// live listing when narrower than ContextWindow - MaxOutput (0 when unset).
func (p *vendorProvider) MaxPromptTokens(model string) int {
	return p.copilotRoutes.maxPromptTokens(model)
}

var (
	_ Provider               = (*vendorProvider)(nil)
	_ ThinkingEffortProvider = (*vendorProvider)(nil)
	_ ImageSupportProvider   = (*vendorProvider)(nil)
	_ ModelLimitsFetcher     = (*vendorProvider)(nil)
	_ PromptLimitProvider    = (*vendorProvider)(nil)
)
