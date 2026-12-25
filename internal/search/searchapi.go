package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	searchApiEndpoint = "https://www.searchapi.io/api/v1/search"
	searchApiEnvKey   = "SEARCHAPI_API_KEY"
	// searchApiNoResults is the error SearchApi puts in a successful response
	// when Google has nothing for the query.
	searchApiNoResults = "Google didn't return any results."
)

// SearchApiProvider implements the SearchApi provider (Google results).
type SearchApiProvider struct {
	apiKey string
	// endpointOverride overrides the API endpoint. Only set in tests.
	endpointOverride string
}

// NewSearchApiProvider creates a new SearchApi provider.
func NewSearchApiProvider(apiKey string) *SearchApiProvider {
	return &SearchApiProvider{apiKey: apiKey}
}

func (p *SearchApiProvider) DisplayName() string { return "SearchApi (Google)" }

// searchApiResponse represents a SearchApi response.
type searchApiResponse struct {
	Metadata struct {
		Status string `json:"status"`
	} `json:"search_metadata"`
	Error   string            `json:"error"`
	Organic []searchApiResult `json:"organic_results"`
}

type searchApiResult struct {
	Title   string `json:"title"`
	Link    string `json:"link"`
	Snippet string `json:"snippet"`
	// Domain is the publisher's host. Link can be a google.com redirect.
	Domain string `json:"domain"`
}

// Search performs a web search using SearchApi.
func (p *SearchApiProvider) Search(ctx context.Context, query string, opts SearchOptions) ([]SearchResult, error) {
	if p.apiKey == "" {
		return nil, fmt.Errorf("%s environment variable is not set", searchApiEnvKey)
	}
	// Checked here because net/http would report a bad header without saying
	// which setting to fix.
	if strings.ContainsFunc(p.apiKey, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, fmt.Errorf("%s contains characters that are not valid in a key", searchApiEnvKey)
	}

	numResults := opts.NumResults
	if numResults <= 0 {
		numResults = 10
	}

	endpoint := searchApiEndpoint
	if p.endpointOverride != "" {
		endpoint = p.endpointOverride
	}
	params := url.Values{"engine": {"google"}, "q": {query}}

	client := &http.Client{Timeout: getTimeout(opts)}
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("SearchApi returned HTTP %d", resp.StatusCode)
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchResponseSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var searchResp searchApiResponse
	if err := json.Unmarshal(respBody, &searchResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	if err := searchResp.check(); err != nil {
		return nil, err
	}

	results := make([]SearchResult, 0, len(searchResp.Organic))
	usable := false
	for _, r := range searchResp.Organic {
		if r.Title == "" || r.Link == "" {
			continue
		}
		usable = true
		if !r.matchesFilter(opts) {
			continue
		}
		if len(results) == numResults {
			break
		}
		results = append(results, SearchResult{
			Title:   r.displayTitle(),
			URL:     r.Link,
			Snippet: truncateSnippet(r.Snippet, 200),
		})
	}
	if len(searchResp.Organic) > 0 && !usable {
		return nil, errors.New("SearchApi results have no title or link")
	}

	return results, nil
}

// check separates a search that found nothing from one that failed. SearchApi
// can report either in the body of an HTTP 200 response.
func (r *searchApiResponse) check() error {
	if r.Error != "" && r.Error != searchApiNoResults {
		return errors.New("SearchApi reported an error for this search")
	}
	if r.Metadata.Status != "Success" {
		return fmt.Errorf("SearchApi did not complete the search (status %q)", r.Metadata.Status)
	}
	return nil
}

// isRedirect reports whether the link is a Google redirect, which hides the
// publisher's address.
func (r *searchApiResult) isRedirect() bool {
	u, err := url.Parse(r.Link)
	if err != nil {
		return false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	return host == "google.com" && u.Path == "/goto"
}

// matchesFilter applies the domain filter to the publisher's host. A redirect
// that doesn't name its site can't be checked, so an active filter drops it.
func (r *searchApiResult) matchesFilter(opts SearchOptions) bool {
	link := r.Link
	if r.isRedirect() {
		if r.Domain == "" {
			return len(opts.AllowedDomains) == 0 && len(opts.BlockedDomains) == 0
		}
		link = "https://" + r.Domain
	}
	return matchesDomainFilter(link, opts.AllowedDomains, opts.BlockedDomains)
}

// displayTitle names the site behind a redirect, so the source stays visible.
func (r *searchApiResult) displayTitle() string {
	if r.Domain == "" || !r.isRedirect() {
		return r.Title
	}
	return fmt.Sprintf("%s (%s)", r.Title, r.Domain)
}
