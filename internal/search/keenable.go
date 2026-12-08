package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const (
	keenableEndpoint       = "https://api.keenable.ai/v1/search"
	keenablePublicEndpoint = "https://api.keenable.ai/v1/search/public"
	keenableEnvKey         = "KEENABLE_API_KEY"
	// keenableAppTitle names this app for Keenable's keyless endpoint, which
	// rejects requests that carry neither a key nor an X-Keenable-Title.
	keenableAppTitle = "San"
)

// KeenableProvider implements the Keenable search provider. It works without
// a key (keyless, rate-limited per IP); a key from KEENABLE_API_KEY switches
// to the keyed endpoint and the account's own rate limit.
type KeenableProvider struct {
	apiKey string
	// endpointOverride overrides the API endpoint for both the keyed and the
	// keyless path. Empty means use the production endpoints. Only set in tests.
	endpointOverride string
}

// NewKeenableProvider creates a new Keenable provider. An empty apiKey selects
// the keyless endpoint.
func NewKeenableProvider(apiKey string) *KeenableProvider {
	return &KeenableProvider{apiKey: apiKey}
}

func (p *KeenableProvider) DisplayName() string { return "Keenable" }

// keenableRequest represents a Keenable search API request body.
type keenableRequest struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results,omitempty"`
}

// keenableResponse represents a Keenable search API response.
type keenableResponse struct {
	Results []keenableResult `json:"results"`
}

type keenableResult struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Snippet     string `json:"snippet"`
}

// Search performs a web search using Keenable.
func (p *KeenableProvider) Search(ctx context.Context, query string, opts SearchOptions) ([]SearchResult, error) {
	numResults := opts.NumResults
	if numResults <= 0 {
		numResults = 10
	}

	body, err := json.Marshal(keenableRequest{Query: query, MaxResults: numResults})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	client := &http.Client{Timeout: getTimeout(opts)}
	req, err := http.NewRequestWithContext(ctx, "POST", p.endpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("X-API-Key", p.apiKey)
	} else {
		req.Header.Set("X-Keenable-Title", keenableAppTitle)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxSearchResponseSize))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchResponseSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var keenableResp keenableResponse
	if err := json.Unmarshal(respBody, &keenableResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	results := make([]SearchResult, 0, len(keenableResp.Results))
	for _, r := range keenableResp.Results {
		if !matchesDomainFilter(r.URL, opts.AllowedDomains, opts.BlockedDomains) {
			continue
		}
		snippet := r.Snippet
		if snippet == "" {
			snippet = r.Description
		}
		results = append(results, SearchResult{
			Title:   r.Title,
			URL:     r.URL,
			Snippet: truncateSnippet(snippet, 200),
		})
	}

	return results, nil
}

// endpoint returns the URL for the keyed or keyless path, or the test override.
func (p *KeenableProvider) endpoint() string {
	if p.endpointOverride != "" {
		return p.endpointOverride
	}
	if p.apiKey != "" {
		return keenableEndpoint
	}
	return keenablePublicEndpoint
}
