package llm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/sdk-go/pkg/ai"
)

// TODO(sdk-go): Dynamic Copilot client version discovery, 466 header recovery,
// and non-JSON error body preservation belong in sdk-go's Copilot transport and
// oai.Details error reader.

const (
	copilotVSCodeLatestURL     = "https://update.code.visualstudio.com/api/update/linux-x64/stable/latest"
	copilotMarketplaceQueryURL = "https://marketplace.visualstudio.com/_apis/public/gallery/extensionquery"

	// Bundled modern fallbacks used when discovery is disabled, offline, or
	// timed out. Keeping Editor-Plugin-Version and User-Agent aligned avoids
	// sending mismatched client identities to GitHub Copilot.
	copilotFallbackVSCodeVersion = "1.149.1"
	copilotFallbackPluginVersion = "0.43.0"

	copilotVersionTTL             = 24 * time.Hour
	copilotVersionRetry           = 5 * time.Minute
	copilotForceRefreshCooldown   = 30 * time.Second
	copilotVersionTimeout         = 2 * time.Second
	copilotVersionMaxBytes        = 1 << 20
	copilotMarketplaceMaxBytes    = 8 << 20
	copilotErrorMaxReadBytes      = 64 << 10
	copilotErrorMaxMessageRunes   = 512
	copilotModelsMaxSniffBytes    = 8 << 20
	copilotStatusUpgradeRequired  = 466
	copilotEnvEditorVersion       = "SAN_COPILOT_EDITOR_VERSION"
	copilotEnvPluginVersion       = "SAN_COPILOT_PLUGIN_VERSION"
	copilotEnvUserAgent           = "SAN_COPILOT_USER_AGENT"
	copilotEnvAPIVersion          = "SAN_COPILOT_API_VERSION"
	copilotMarketplaceAcceptValue = "application/json;api-version=3.0-preview.1"
	copilotMarketplacePreRelKey   = "Microsoft.VisualStudio.Code.PreRelease"
)

// defaultCopilotAPIVersions lists X-GitHub-Api-Version candidates tried in
// order when GitHub Copilot rejects a retired date with HTTP 466. An empty
// entry omits X-GitHub-Api-Version so the endpoint applies its own default.
var defaultCopilotAPIVersions = []string{
	"2025-05-01",
	"2026-03-10",
	"",
}

// copilotMetadataClient fetches public VS Code and Marketplace release metadata
// without carrying Copilot credentials or cookies.
var copilotMetadataClient = &http.Client{Transport: &http.Transport{
	Proxy:             http.ProxyFromEnvironment,
	ForceAttemptHTTP2: true,
	IdleConnTimeout:   90 * time.Second,
}}

var defaultCopilotIdentity = newCopilotIdentityCache(nil)

// copilotIdentity is one resolved set of GitHub Copilot client identity headers.
type copilotIdentity struct {
	editorVersion string // e.g. "vscode/1.149.1"
	pluginVersion string // e.g. "copilot-chat/0.43.0"
	userAgent     string // e.g. "GitHubCopilotChat/0.43.0"
}

// copilotVersions holds the raw discovered VS Code and Copilot Chat versions.
type copilotVersions struct {
	vscode string
	plugin string
}

// copilotIdentityCache resolves and caches the latest stable VS Code and
// Copilot Chat versions across requests, and remembers whichever
// X-GitHub-Api-Version candidate succeeded after a 466 negotiation.
type copilotIdentityCache struct {
	mu               sync.Mutex
	vscodeVersion    string
	pluginVersion    string
	expires          time.Time
	lastForceRefresh time.Time
	pending          chan struct{}
	apiVersionIdx    int
	apiCandidates    []string
	fetch            func(context.Context) (copilotVersions, error)
	now              func() time.Time
}

func newCopilotIdentityCache(fetch func(context.Context) (copilotVersions, error)) *copilotIdentityCache {
	return &copilotIdentityCache{
		apiCandidates: append([]string(nil), defaultCopilotAPIVersions...),
		fetch:         fetch,
		now:           time.Now,
	}
}

func (c *copilotIdentityCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func copilotHasExplicitVersionOverrides() bool {
	return strings.TrimSpace(os.Getenv(copilotEnvEditorVersion)) != "" &&
		strings.TrimSpace(os.Getenv(copilotEnvPluginVersion)) != ""
}

// resolve returns the active Copilot client identity headers, discovering the
// latest VS Code and Copilot Chat versions on a cold cache or expired TTL.
func (c *copilotIdentityCache) resolve(ctx context.Context) copilotIdentity {
	if copilotHasExplicitVersionOverrides() {
		return applyCopilotEnvOverrides(copilotIdentity{
			editorVersion: "vscode/" + copilotFallbackVSCodeVersion,
			pluginVersion: "copilot-chat/" + copilotFallbackPluginVersion,
			userAgent:     "GitHubCopilotChat/" + copilotFallbackPluginVersion,
		})
	}
	versions := c.resolveVersions(ctx, false)
	return applyCopilotEnvOverrides(copilotIdentity{
		editorVersion: "vscode/" + versions.vscode,
		pluginVersion: "copilot-chat/" + versions.plugin,
		userAgent:     "GitHubCopilotChat/" + versions.plugin,
	})
}

// cachedUserAgent returns the best known Copilot User-Agent without triggering
// outbound discovery, for lightweight auxiliary calls such as quota polling.
func (c *copilotIdentityCache) cachedUserAgent() string {
	c.mu.Lock()
	plugin := cmp.Or(c.pluginVersion, copilotFallbackPluginVersion)
	c.mu.Unlock()
	return applyCopilotEnvOverrides(copilotIdentity{
		editorVersion: "vscode/" + copilotFallbackVSCodeVersion,
		pluginVersion: "copilot-chat/" + plugin,
		userAgent:     "GitHubCopilotChat/" + plugin,
	}).userAgent
}

// forceRefresh re-queries public metadata (rate-limited by
// copilotForceRefreshCooldown) after an HTTP 466 and reports whether the
// resolved identity differs from sent.
func (c *copilotIdentityCache) forceRefresh(ctx context.Context, sent copilotIdentity) (copilotIdentity, bool) {
	if copilotHasExplicitVersionOverrides() {
		after := applyCopilotEnvOverrides(copilotIdentity{
			editorVersion: "vscode/" + copilotFallbackVSCodeVersion,
			pluginVersion: "copilot-chat/" + copilotFallbackPluginVersion,
			userAgent:     "GitHubCopilotChat/" + copilotFallbackPluginVersion,
		})
		return after, after != sent
	}
	versions := c.resolveVersions(ctx, true)
	after := applyCopilotEnvOverrides(copilotIdentity{
		editorVersion: "vscode/" + versions.vscode,
		pluginVersion: "copilot-chat/" + versions.plugin,
		userAgent:     "GitHubCopilotChat/" + versions.plugin,
	})
	return after, after != sent
}

func (c *copilotIdentityCache) resolveVersions(ctx context.Context, force bool) copilotVersions {
	if os.Getenv("SAN_DISABLE_MODEL_REFRESH") == "1" {
		c.mu.Lock()
		v := copilotVersions{
			vscode: cmp.Or(c.vscodeVersion, copilotFallbackVSCodeVersion),
			plugin: cmp.Or(c.pluginVersion, copilotFallbackPluginVersion),
		}
		c.mu.Unlock()
		return v
	}

	for {
		c.mu.Lock()
		now := c.clock()
		current := copilotVersions{
			vscode: cmp.Or(c.vscodeVersion, copilotFallbackVSCodeVersion),
			plugin: cmp.Or(c.pluginVersion, copilotFallbackPluginVersion),
		}
		if ctx.Err() != nil {
			c.mu.Unlock()
			return current
		}
		if !force && now.Before(c.expires) {
			c.mu.Unlock()
			return current
		}
		if force && !c.lastForceRefresh.IsZero() && now.Sub(c.lastForceRefresh) < copilotForceRefreshCooldown {
			c.mu.Unlock()
			return current
		}
		if pending := c.pending; pending != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return current
			case <-pending:
				force = false
				continue
			}
		}
		pending := make(chan struct{})
		c.pending = pending
		fetch := c.fetch
		c.mu.Unlock()

		if fetch == nil {
			fetch = func(ctx context.Context) (copilotVersions, error) {
				return fetchLatestCopilotVersions(ctx, copilotMetadataClient, copilotVSCodeLatestURL, copilotMarketplaceQueryURL)
			}
		}
		return c.runFetch(ctx, pending, force, fetch)
	}
}

func (c *copilotIdentityCache) runFetch(
	ctx context.Context,
	pending chan struct{},
	force bool,
	fetch func(context.Context) (copilotVersions, error),
) (out copilotVersions) {
	var (
		discovered copilotVersions
		err        error
		completed  bool
	)
	defer func() {
		c.mu.Lock()
		if completed {
			now := c.clock()
			if force && ctx.Err() == nil {
				c.lastForceRefresh = now
			}
			updated := false
			if stableSemver(discovered.vscode) {
				c.vscodeVersion = discovered.vscode
				updated = true
			}
			if stableSemver(discovered.plugin) {
				c.pluginVersion = discovered.plugin
				updated = true
			}
			switch {
			case err == nil && updated:
				c.expires = now.Add(copilotVersionTTL)
			case updated:
				// Partial discovery succeeded; retry sooner to fill the missing side.
				c.expires = now.Add(copilotVersionRetry)
			case ctx.Err() == nil:
				c.expires = now.Add(copilotVersionRetry)
			}
			out = copilotVersions{
				vscode: cmp.Or(c.vscodeVersion, copilotFallbackVSCodeVersion),
				plugin: cmp.Or(c.pluginVersion, copilotFallbackPluginVersion),
			}
		}
		if c.pending == pending {
			close(pending)
			c.pending = nil
		}
		c.mu.Unlock()
	}()

	discovered, err = fetch(ctx)
	completed = true
	return out
}

// apiVersionOverride returns an explicit SAN_COPILOT_API_VERSION override when
// configured. ok is false when automatic negotiation should run.
func apiVersionOverride() (value string, ok bool) {
	raw, exists := os.LookupEnv(copilotEnvAPIVersion)
	if !exists {
		return "", false
	}
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", false
	}
	if strings.EqualFold(v, "none") || strings.EqualFold(v, "off") {
		return "", true
	}
	return v, true
}

// apiVersionPlan returns the ordered list of X-GitHub-Api-Version values to
// try, starting with the currently preferred candidate.
func (c *copilotIdentityCache) apiVersionPlan() (candidates []string, pinned bool) {
	if v, ok := apiVersionOverride(); ok {
		return []string{v}, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.apiCandidates)
	if n == 0 {
		return []string{""}, false
	}
	start := c.apiVersionIdx
	if start < 0 || start >= n {
		start = 0
	}
	plan := make([]string, 0, n)
	for i := range n {
		plan = append(plan, c.apiCandidates[(start+i)%n])
	}
	return plan, false
}

// rememberAPIVersion pins the winning candidate as the first choice for future
// requests in this process.
func (c *copilotIdentityCache) rememberAPIVersion(value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, candidate := range c.apiCandidates {
		if candidate == value {
			c.apiVersionIdx = i
			return
		}
	}
}

func applyCopilotEnvOverrides(id copilotIdentity) copilotIdentity {
	if raw := strings.TrimSpace(os.Getenv(copilotEnvEditorVersion)); raw != "" {
		if strings.Contains(raw, "/") {
			id.editorVersion = raw
		} else {
			id.editorVersion = "vscode/" + raw
		}
	}
	if raw := strings.TrimSpace(os.Getenv(copilotEnvPluginVersion)); raw != "" {
		if strings.Contains(raw, "/") {
			id.pluginVersion = raw
			if _, ver, ok := strings.Cut(raw, "/"); ok && ver != "" {
				id.userAgent = "GitHubCopilotChat/" + ver
			}
		} else {
			id.pluginVersion = "copilot-chat/" + raw
			id.userAgent = "GitHubCopilotChat/" + raw
		}
	}
	if raw := strings.TrimSpace(os.Getenv(copilotEnvUserAgent)); raw != "" {
		id.userAgent = raw
	}
	return id
}

// fetchLatestCopilotVersions queries Microsoft's VS Code update endpoint and
// the Visual Studio Marketplace gallery API in parallel under a shared two-
// second budget.
func fetchLatestCopilotVersions(ctx context.Context, client *http.Client, vscodeURL, marketplaceURL string) (copilotVersions, error) {
	ctx, cancel := context.WithTimeout(ctx, copilotVersionTimeout)
	defer cancel()

	var (
		wg               sync.WaitGroup
		vscode, plugin   string
		vscodeErr, mpErr error
	)

	if vscodeURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vscode, vscodeErr = fetchVSCodeVersion(ctx, client, vscodeURL)
		}()
	}
	if marketplaceURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			plugin, mpErr = fetchCopilotChatVersion(ctx, client, marketplaceURL)
		}()
	}
	wg.Wait()

	out := copilotVersions{vscode: vscode, plugin: plugin}
	if vscodeErr != nil && mpErr != nil {
		return out, fmt.Errorf("copilot version discovery failed: vscode=%v; marketplace=%v", vscodeErr, mpErr)
	}
	if vscodeErr != nil {
		return out, vscodeErr
	}
	if mpErr != nil {
		return out, mpErr
	}
	return out, nil
}

func fetchVSCodeVersion(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("vscode version: http %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, copilotVersionMaxBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > copilotVersionMaxBytes {
		return "", fmt.Errorf("vscode version: response exceeds %d bytes", copilotVersionMaxBytes)
	}
	var payload struct {
		Name    string `json:"name"`
		Version string `json:"productVersion"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Errorf("vscode version: invalid json")
	}
	version := cmp.Or(strings.TrimSpace(payload.Name), strings.TrimSpace(payload.Version))
	if !stableSemver(version) {
		return "", fmt.Errorf("vscode version: invalid stable version %q", version)
	}
	return version, nil
}

// IncludeVersions (0x1) | IncludeVersionProperties (0x10) = 17 so Marketplace
// returns Microsoft.VisualStudio.Code.PreRelease on each version; VS Code
// Marketplace pre-releases use pure numeric semvers rather than -pre suffixes.
const copilotMarketplacePayload = `{"filters":[{"criteria":[{"filterType":7,"value":"GitHub.copilot-chat"},{"filterType":8,"value":"Microsoft.VisualStudio.Code"}],"pageNumber":1,"pageSize":1}],"assetTypes":[],"flags":17}`

type marketplaceVersion struct {
	Version    string `json:"version"`
	Properties []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"properties"`
}

func (v marketplaceVersion) isPreRelease() bool {
	for _, prop := range v.Properties {
		if strings.EqualFold(prop.Key, copilotMarketplacePreRelKey) &&
			strings.EqualFold(strings.TrimSpace(prop.Value), "true") {
			return true
		}
	}
	return false
}

func fetchCopilotChatVersion(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(copilotMarketplacePayload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", copilotMarketplaceAcceptValue)
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("copilot-chat version: http %d", res.StatusCode)
	}
	limited := &io.LimitedReader{R: res.Body, N: copilotMarketplaceMaxBytes + 1}
	version, err := decodeStableMarketplaceVersion(limited)
	if err != nil {
		if limited.N == 0 {
			return "", fmt.Errorf("copilot-chat version: response exceeds %d bytes", copilotMarketplaceMaxBytes)
		}
		return "", err
	}
	return version, nil
}

// decodeStableMarketplaceVersion streams the Marketplace query response and
// stops as soon as the first non-prerelease stable version is found, avoiding
// reading hundreds of historical versions with full property lists.
func decodeStableMarketplaceVersion(r io.Reader) (string, error) {
	dec := json.NewDecoder(r)
	version, found, err := decodeJSONObjectField(dec, "results", func(dec *json.Decoder) (string, bool, error) {
		return decodeJSONArray(dec, func(dec *json.Decoder) (string, bool, error) {
			return decodeJSONObjectField(dec, "extensions", func(dec *json.Decoder) (string, bool, error) {
				return decodeJSONArray(dec, func(dec *json.Decoder) (string, bool, error) {
					return decodeJSONObjectField(dec, "versions", func(dec *json.Decoder) (string, bool, error) {
						return decodeJSONArray(dec, func(dec *json.Decoder) (string, bool, error) {
							var ver marketplaceVersion
							if err := dec.Decode(&ver); err != nil {
								return "", false, fmt.Errorf("copilot-chat version: invalid json")
							}
							if ver.isPreRelease() {
								return "", false, nil
							}
							if v := strings.TrimSpace(ver.Version); stableSemver(v) {
								return v, true, nil
							}
							return "", false, nil
						})
					})
				})
			})
		})
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("copilot-chat version: no stable version found")
	}
	return version, nil
}

func decodeJSONObjectField(dec *json.Decoder, field string, handle func(*json.Decoder) (string, bool, error)) (string, bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", false, fmt.Errorf("copilot-chat version: invalid json")
	}
	if tok == nil {
		return "", false, nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return "", false, fmt.Errorf("copilot-chat version: invalid json")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", false, fmt.Errorf("copilot-chat version: invalid json")
		}
		key, ok := keyTok.(string)
		if !ok {
			return "", false, fmt.Errorf("copilot-chat version: invalid json")
		}
		if key != field {
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return "", false, fmt.Errorf("copilot-chat version: invalid json")
			}
			continue
		}
		if version, found, err := handle(dec); err != nil || found {
			return version, found, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", false, fmt.Errorf("copilot-chat version: invalid json")
	}
	return "", false, nil
}

func decodeJSONArray(dec *json.Decoder, handle func(*json.Decoder) (string, bool, error)) (string, bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", false, fmt.Errorf("copilot-chat version: invalid json")
	}
	if tok == nil {
		return "", false, nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return "", false, fmt.Errorf("copilot-chat version: invalid json")
	}
	for dec.More() {
		if version, found, err := handle(dec); err != nil || found {
			return version, found, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", false, fmt.Errorf("copilot-chat version: invalid json")
	}
	return "", false, nil
}

// stableSemver validates a three-part numeric semver ("major.minor.patch") with
// no pre-release suffix, matching VS Code and stable Marketplace releases.
func stableSemver(version string) bool {
	if version == "" || len(version) > 32 {
		return false
	}
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// copilotTransport wraps the SDK's Copilot auth transport to inject dynamically
// discovered client identity headers, recover automatically from HTTP 466
// version rejections, and preserve non-JSON error bodies so callers see the
// server's real diagnostic message instead of "OpenAI API error: 466".
type copilotTransport struct {
	base     http.RoundTripper
	identity *copilotIdentityCache
}

func newCopilotTransport(base http.RoundTripper, identity *copilotIdentityCache) *copilotTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	if identity == nil {
		identity = defaultCopilotIdentity
	}
	return &copilotTransport{base: base, identity: identity}
}

func (t *copilotTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	id := t.identity.resolve(req.Context())
	apiPlan, apiPinned := t.identity.apiVersionPlan()
	replayable := canReplayRequest(req)

	send := func(identity copilotIdentity, apiVersion string, replay bool) (*http.Response, error) {
		clone := req.Clone(req.Context())
		if replay && req.Body != nil && req.Body != http.NoBody {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			clone.Body = body
		}
		applyCopilotHeaders(clone.Header, identity, apiVersion)
		return t.base.RoundTrip(clone)
	}

	currentAPI := apiPlan[0]
	resp, err := send(id, currentAPI, false)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusBadRequest {
		return resp, nil
	}

	// Read the error response once so we can both inspect it for version
	// rejection and later normalize it for openai-go without losing the body.
	rawBody := readAndCloseErrorBody(resp)
	if !replayable || req.Context().Err() != nil || !isCopilotVersionRejection(resp.StatusCode, rawBody) {
		return finalizeCopilotErrorResponse(resp, rawBody), nil
	}

	// Step 1: refresh public VS Code / Copilot Chat versions once in case our
	// cached or fallback client version fell behind.
	if refreshed, changed := t.identity.forceRefresh(req.Context(), id); changed && req.Context().Err() == nil {
		id = refreshed
		nextResp, nextErr := send(id, currentAPI, true)
		if nextErr != nil {
			return nil, nextErr
		}
		if nextResp.StatusCode < http.StatusBadRequest {
			return nextResp, nil
		}
		resp = nextResp
		rawBody = readAndCloseErrorBody(resp)
		if !isCopilotVersionRejection(resp.StatusCode, rawBody) {
			return finalizeCopilotErrorResponse(resp, rawBody), nil
		}
	}

	// Step 2: negotiate X-GitHub-Api-Version across the remaining candidates.
	if !apiPinned {
		for _, candidate := range apiPlan[1:] {
			if req.Context().Err() != nil {
				break
			}
			nextResp, nextErr := send(id, candidate, true)
			if nextErr != nil {
				return nil, nextErr
			}
			if nextResp.StatusCode < http.StatusBadRequest {
				t.identity.rememberAPIVersion(candidate)
				return nextResp, nil
			}
			resp = nextResp
			rawBody = readAndCloseErrorBody(resp)
			if !isCopilotVersionRejection(resp.StatusCode, rawBody) {
				// Reached past the API-version gate (e.g. 429 or model error);
				// remember this candidate as working for the version check.
				t.identity.rememberAPIVersion(candidate)
				return finalizeCopilotErrorResponse(resp, rawBody), nil
			}
		}
	}

	return finalizeCopilotErrorResponse(resp, rawBody), nil
}

func applyCopilotHeaders(h http.Header, id copilotIdentity, apiVersion string) {
	if id.editorVersion != "" {
		h.Set("Editor-Version", id.editorVersion)
	}
	if id.pluginVersion != "" {
		h.Set("Editor-Plugin-Version", id.pluginVersion)
	}
	if id.userAgent != "" {
		h.Set("User-Agent", id.userAgent)
	}
	if apiVersion == "" {
		h.Del("X-GitHub-Api-Version")
	} else {
		h.Set("X-GitHub-Api-Version", apiVersion)
	}
}

func canReplayRequest(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

func isCopilotVersionRejection(status int, body []byte) bool {
	if status == copilotStatusUpgradeRequired {
		return true
	}
	if status != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "api version") ||
		strings.Contains(lower, "x-github-api-version") ||
		strings.Contains(lower, "client not supported") ||
		strings.Contains(lower, "editor-version") ||
		strings.Contains(lower, "update your client")
}

func readAndCloseErrorBody(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, copilotErrorMaxReadBytes))
	_ = resp.Body.Close()
	return raw
}

// finalizeCopilotErrorResponse ensures openai-go/v3 can extract a meaningful
// message from Copilot error responses. openai-go only reads top-level
// {"error": ...} JSON, so plain-text or non-envelope responses (such as
// Copilot's HTTP 466) would otherwise collapse to "OpenAI API error: 466".
func finalizeCopilotErrorResponse(resp *http.Response, raw []byte) *http.Response {
	if resp == nil {
		return nil
	}
	if hasOpenAIErrorMessage(raw) && resp.StatusCode != copilotStatusUpgradeRequired {
		replaceResponseBody(resp, raw, "")
		return resp
	}

	msg := extractCopilotErrorMessage(raw)
	if resp.StatusCode == copilotStatusUpgradeRequired {
		hint := fmt.Sprintf("GitHub Copilot rejected the client or API version; you can override via %s / %s / %s or update san",
			copilotEnvAPIVersion, copilotEnvEditorVersion, copilotEnvPluginVersion)
		if msg == "" {
			msg = hint
		} else {
			msg = msg + " (" + hint + ")"
		}
	}
	if msg == "" {
		replaceResponseBody(resp, raw, "")
		return resp
	}

	envelope := struct {
		Type  string `json:"type"`
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}{Type: "error"}
	envelope.Error.Message = msg
	envelope.Error.Type = fmt.Sprintf("copilot_http_%d", resp.StatusCode)
	envelope.Error.Code = strconv.Itoa(resp.StatusCode)
	encoded, err := json.Marshal(envelope)
	if err != nil {
		replaceResponseBody(resp, raw, "")
		return resp
	}
	replaceResponseBody(resp, encoded, "application/json")
	return resp
}

func replaceResponseBody(resp *http.Response, body []byte, contentType string) {
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	if resp.Header == nil {
		resp.Header = make(http.Header)
	}
	if contentType != "" {
		resp.Header.Set("Content-Type", contentType)
	}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Transfer-Encoding")
}

func hasOpenAIErrorMessage(raw []byte) bool {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	return json.Unmarshal(raw, &parsed) == nil && strings.TrimSpace(parsed.Error.Message) != ""
}

func extractCopilotErrorMessage(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var nested struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(trimmed, &nested) == nil && strings.TrimSpace(nested.Error.Message) != "" {
		return compactErrorText(nested.Error.Message)
	}
	var flat struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if json.Unmarshal(trimmed, &flat) == nil {
		if text := cmp.Or(strings.TrimSpace(flat.Message), strings.TrimSpace(flat.Detail), strings.TrimSpace(flat.Error)); text != "" {
			return compactErrorText(text)
		}
	}
	return compactErrorText(string(trimmed))
}

func compactErrorText(s string) string {
	collapsed := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(collapsed)
	if len(runes) > copilotErrorMaxMessageRunes {
		return string(runes[:copilotErrorMaxMessageRunes]) + "…"
	}
	return collapsed
}

// ---------------------------------------------------------------------------
// Per-model Copilot protocol routing (/v1/messages vs /responses vs /chat/completions)
// ---------------------------------------------------------------------------

// TODO(sdk-go): Parsing /v1/messages and preferring /responses from Copilot's
// supported_endpoints belongs in sdk-go's model listing and endpoint.MergeListing.

// copilotRoute holds the wire protocol and base Compat selected for one Copilot
// model from the endpoint's live supported_endpoints list.
type copilotRoute struct {
	api    ai.API
	compat any
}

// copilotRouteTable records per-model supported_endpoints observed from
// Copilot's GET /models responses so each model opens on its native wire API
// (Anthropic Messages, OpenAI Responses, or OpenAI Chat Completions).
type copilotRouteTable struct {
	mu     sync.RWMutex
	routes map[string]copilotRoute
}

func newCopilotRouteTable() *copilotRouteTable {
	return &copilotRouteTable{routes: make(map[string]copilotRoute)}
}

// wrapClient returns a shallow copy of client whose Transport observes GET
// /models responses without altering caller ownership or making extra requests.
func (r *copilotRouteTable) wrapClient(client *http.Client) *http.Client {
	if client == nil {
		return &http.Client{Transport: &copilotRouteSniffer{base: http.DefaultTransport, routes: r}}
	}
	out := *client
	inner := out.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	out.Transport = &copilotRouteSniffer{base: inner, routes: r}
	return &out
}

// apply stamps a Copilot model with the protocol advertised in its live
// supported_endpoints list. When the protocol changes from the endpoint's
// default, Compat is replaced with that protocol's base Compat and Reasoning is
// cleared so vendorModels.resolve rebuilds the reasoning ladder for the real
// wire dialect.
func (r *copilotRouteTable) apply(m ai.Model) ai.Model {
	if r == nil || m.ID == "" {
		return m
	}
	r.mu.RLock()
	route, ok := r.routes[strings.ToLower(m.ID)]
	r.mu.RUnlock()
	if !ok {
		return m
	}
	if m.API != route.api {
		m.API = route.api
		m.Compat = route.compat
		m.Reasoning = nil
	}
	return m
}

func (r *copilotRouteTable) recordModelsJSON(raw []byte) {
	var listing struct {
		Data []struct {
			ID                 string   `json:"id"`
			SupportedEndpoints []string `json:"supported_endpoints"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &listing) != nil || len(listing.Data) == 0 {
		return
	}
	next := make(map[string]copilotRoute, len(listing.Data))
	for _, item := range listing.Data {
		if item.ID == "" || len(item.SupportedEndpoints) == 0 {
			continue
		}
		if api, compat, ok := selectCopilotProtocol(item.SupportedEndpoints); ok {
			next[strings.ToLower(item.ID)] = copilotRoute{api: api, compat: compat}
		}
	}
	r.mu.Lock()
	r.routes = next
	r.mu.Unlock()
}

// selectCopilotProtocol maps a Copilot model's advertised supported_endpoints to
// the wire protocol San should speak for it:
//  1. Anthropic Messages (/v1/messages) when advertised (native for Claude
//     models; enterprise endpoints that omit /v1/messages fall through cleanly).
//  2. OpenAI Responses (/responses) when advertised (required for Responses-only
//     models and preferred over Chat Completions for dual-endpoint GPT-5+ models).
//  3. OpenAI Chat Completions (/chat/completions) otherwise.
func selectCopilotProtocol(endpoints []string) (ai.API, any, bool) {
	var hasMessages, hasResponses, hasChat bool
	for _, ep := range endpoints {
		switch strings.ToLower(strings.TrimSpace(ep)) {
		case "/v1/messages", "/messages":
			hasMessages = true
		case "/responses", "/v1/responses":
			hasResponses = true
		case "/chat/completions", "/v1/chat/completions":
			hasChat = true
		}
	}
	switch {
	case hasMessages:
		return ai.APIAnthropicMessages, ai.AnthropicCompat{
			BearerAuth:            true,
			ForceAdaptiveThinking: true,
			NoTemperature:         true,
		}, true
	case hasResponses:
		return ai.APIOpenAIResponses, ai.OpenAIResponsesCompat{NoMaxOutputTokens: true}, true
	case hasChat:
		return ai.APIOpenAIChat, ai.OpenAIChatCompat{}, true
	default:
		return "", nil, false
	}
}

type copilotRouteSniffer struct {
	base   http.RoundTripper
	routes *copilotRouteTable
}

func (s *copilotRouteSniffer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	if req.Method != http.MethodGet || resp.StatusCode != http.StatusOK || !isCopilotModelsPath(req.URL.Path) {
		return resp, nil
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, copilotModelsMaxSniffBytes+1))
	if readErr != nil {
		_ = resp.Body.Close()
		return nil, readErr
	}
	if len(raw) <= copilotModelsMaxSniffBytes {
		_ = resp.Body.Close()
		s.routes.recordModelsJSON(raw)
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return resp, nil
	}
	// Oversized listing: pass the entire original stream through without truncating.
	orig := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{
		Reader: io.MultiReader(bytes.NewReader(raw), orig),
		Closer: orig,
	}
	return resp, nil
}

func isCopilotModelsPath(path string) bool {
	trimmed := strings.TrimRight(path, "/")
	return trimmed == "/models" || strings.HasSuffix(trimmed, "/models")
}
