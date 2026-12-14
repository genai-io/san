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
	copilotVersionTimeout         = 2 * time.Second
	copilotVersionMaxBytes        = 1 << 20
	copilotMarketplaceMaxBytes    = 8 << 20
	copilotErrorMaxReadBytes      = 64 << 10
	copilotErrorMaxMessageRunes   = 512
	copilotStatusUpgradeRequired  = 466
	copilotEnvAPIVersion          = "SAN_COPILOT_API_VERSION"
	copilotMarketplaceAcceptValue = "application/json;api-version=3.0-preview.1"
	copilotMarketplacePreRelKey   = "Microsoft.VisualStudio.Code.PreRelease"

	// IncludeVersions (0x1) | IncludeVersionProperties (0x10) = 17 so Marketplace
	// returns Microsoft.VisualStudio.Code.PreRelease on each version; VS Code
	// Marketplace pre-releases use pure numeric semvers rather than -pre suffixes.
	copilotMarketplacePayload = `{"filters":[{"criteria":[{"filterType":7,"value":"GitHub.copilot-chat"},{"filterType":8,"value":"Microsoft.VisualStudio.Code"}],"pageNumber":1,"pageSize":1}],"assetTypes":[],"flags":17}`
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
	mu            sync.Mutex
	vscodeVersion string
	pluginVersion string
	expires       time.Time
	pending       chan struct{}
	apiVersionIdx int
	apiCandidates []string
	fetch         func(context.Context) (copilotVersions, error)
	now           func() time.Time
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

// resolve returns the active Copilot client identity headers, discovering the
// latest VS Code and Copilot Chat versions on a cold cache or expired TTL.
func (c *copilotIdentityCache) resolve(ctx context.Context) copilotIdentity {
	versions := c.resolveVersions(ctx)
	return copilotIdentity{
		editorVersion: "vscode/" + versions.vscode,
		pluginVersion: "copilot-chat/" + versions.plugin,
		userAgent:     "GitHubCopilotChat/" + versions.plugin,
	}
}

// cachedUserAgent returns the best known Copilot User-Agent without triggering
// outbound discovery, for lightweight auxiliary calls such as quota polling.
func (c *copilotIdentityCache) cachedUserAgent() string {
	c.mu.Lock()
	plugin := cmp.Or(c.pluginVersion, copilotFallbackPluginVersion)
	c.mu.Unlock()
	return "GitHubCopilotChat/" + plugin
}

func (c *copilotIdentityCache) resolveVersions(ctx context.Context) copilotVersions {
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
		if ctx.Err() != nil || now.Before(c.expires) {
			c.mu.Unlock()
			return current
		}
		if pending := c.pending; pending != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return current
			case <-pending:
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
		return c.runFetch(ctx, pending, fetch)
	}
}

func (c *copilotIdentityCache) runFetch(
	ctx context.Context,
	pending chan struct{},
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
			case updated || ctx.Err() == nil:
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
	return out, cmp.Or(vscodeErr, mpErr)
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
	raw, err := io.ReadAll(io.LimitReader(res.Body, copilotMarketplaceMaxBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > copilotMarketplaceMaxBytes {
		return "", fmt.Errorf("copilot-chat version: response exceeds %d bytes", copilotMarketplaceMaxBytes)
	}
	var payload struct {
		Results []struct {
			Extensions []struct {
				Versions []struct {
					Version    string `json:"version"`
					Properties []struct {
						Key   string `json:"key"`
						Value string `json:"value"`
					} `json:"properties"`
				} `json:"versions"`
			} `json:"extensions"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Errorf("copilot-chat version: invalid json")
	}
	for _, result := range payload.Results {
		for _, ext := range result.Extensions {
			for _, ver := range ext.Versions {
				preRelease := false
				for _, prop := range ver.Properties {
					if strings.EqualFold(prop.Key, copilotMarketplacePreRelKey) &&
						strings.EqualFold(strings.TrimSpace(prop.Value), "true") {
						preRelease = true
						break
					}
				}
				if preRelease {
					continue
				}
				if v := strings.TrimSpace(ver.Version); stableSemver(v) {
					return v, nil
				}
			}
		}
	}
	return "", fmt.Errorf("copilot-chat version: no stable version found")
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
// discovered client identity headers, negotiate X-GitHub-Api-Version on HTTP
// 466, and preserve non-JSON error bodies so callers see the server's real
// diagnostic message instead of "OpenAI API error: 466".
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
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil

	send := func(apiVersion string, replay bool) (*http.Response, error) {
		clone := req.Clone(req.Context())
		if replay && req.Body != nil && req.Body != http.NoBody {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			clone.Body = body
		}
		applyCopilotHeaders(clone.Header, id, apiVersion)
		return t.base.RoundTrip(clone)
	}

	resp, err := send(apiPlan[0], false)
	if err != nil || resp.StatusCode < http.StatusBadRequest {
		return resp, err
	}

	// Read the error response once so we can both check for 466 negotiation
	// and normalize non-JSON error bodies for the OpenAI/Anthropic drivers.
	rawBody := readAndCloseErrorBody(resp)
	if resp.StatusCode != copilotStatusUpgradeRequired || apiPinned || !replayable || req.Context().Err() != nil {
		return finalizeCopilotErrorResponse(resp, rawBody), nil
	}

	for _, candidate := range apiPlan[1:] {
		if req.Context().Err() != nil {
			break
		}
		nextResp, nextErr := send(candidate, true)
		if nextErr != nil {
			return nil, nextErr
		}
		if nextResp.StatusCode < http.StatusBadRequest {
			t.identity.rememberAPIVersion(candidate)
			return nextResp, nil
		}
		resp = nextResp
		rawBody = readAndCloseErrorBody(resp)
		if resp.StatusCode != copilotStatusUpgradeRequired {
			// Reached past the API-version gate (e.g. 429 or model error);
			// remember this candidate as working for the version check.
			t.identity.rememberAPIVersion(candidate)
			return finalizeCopilotErrorResponse(resp, rawBody), nil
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

func readAndCloseErrorBody(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, copilotErrorMaxReadBytes))
	_ = resp.Body.Close()
	return raw
}

// finalizeCopilotErrorResponse ensures the OpenAI and Anthropic SDK drivers can
// extract a meaningful message from Copilot error responses. Plain-text or
// non-envelope responses (such as Copilot's HTTP 466) would otherwise collapse
// to "OpenAI API error: 466".
func finalizeCopilotErrorResponse(resp *http.Response, raw []byte) *http.Response {
	if resp == nil {
		return nil
	}
	msg, hasEnvelope := parseCopilotErrorMessage(raw)
	if hasEnvelope && resp.StatusCode != copilotStatusUpgradeRequired {
		replaceResponseBody(resp, raw, "")
		return resp
	}

	if resp.StatusCode == copilotStatusUpgradeRequired {
		hint := fmt.Sprintf("GitHub Copilot rejected the client or API version; override via %s or update san", copilotEnvAPIVersion)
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

func parseCopilotErrorMessage(raw []byte) (msg string, hasEnvelope bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	var nested struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(trimmed, &nested) == nil && strings.TrimSpace(nested.Error.Message) != "" {
		return compactErrorText(nested.Error.Message), true
	}
	var flat struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if json.Unmarshal(trimmed, &flat) == nil {
		if text := cmp.Or(strings.TrimSpace(flat.Message), strings.TrimSpace(flat.Detail), strings.TrimSpace(flat.Error)); text != "" {
			return compactErrorText(text), false
		}
	}
	return compactErrorText(string(trimmed)), false
}

func compactErrorText(s string) string {
	collapsed := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(collapsed)
	if len(runes) > copilotErrorMaxMessageRunes {
		return string(runes[:copilotErrorMaxMessageRunes]) + "…"
	}
	return collapsed
}
