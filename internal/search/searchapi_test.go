package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// TestSearchApiLiveSmoke hits the real SearchApi endpoint. Gated on
// SEARCHAPI_LIVE=1 plus a real SEARCHAPI_API_KEY so CI never makes outbound
// calls.
func TestSearchApiLiveSmoke(t *testing.T) {
	if os.Getenv("SEARCHAPI_LIVE") != "1" {
		t.Skip("set SEARCHAPI_LIVE=1 to run live SearchApi smoke test")
	}
	key := os.Getenv(searchApiEnvKey)
	if key == "" {
		t.Skip("SEARCHAPI_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	results, err := NewSearchApiProvider(key).Search(ctx, "golang context cancellation best practices", SearchOptions{NumResults: 5})
	if err != nil {
		t.Fatalf("live search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected at least 1 result from live endpoint")
	}
	for i, r := range results {
		t.Logf("[%d] %s — %.80s", i+1, r.Title, r.URL)
	}
}

// searchApiSearch runs one search against a server that answers with body.
func searchApiSearch(t *testing.T, status int, body string, opts SearchOptions) ([]SearchResult, *http.Request, error) {
	t.Helper()
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	p := &SearchApiProvider{apiKey: "test-key", endpointOverride: server.URL}
	results, err := p.Search(context.Background(), "go & rust", opts)
	return results, got, err
}

const searchApiPage = `{
	"search_metadata": {"status": "Success"},
	"organic_results": [
		{"title": "Direct", "link": "https://docs.example.com/a", "snippet": "first", "domain": "docs.example.com"},
		{"title": "Redirect", "link": "https://www.google.com/goto?url=abc", "snippet": "second", "domain": "blog.example.org"},
		{"title": "Unnamed redirect", "link": "https://www.google.com/goto?url=def"},
		{"title": "No link"}
	]
}`

func TestSearchApiRequestShape(t *testing.T) {
	_, req, err := searchApiSearch(t, http.StatusOK, searchApiPage, SearchOptions{})
	if err != nil {
		t.Fatalf("search error: %v", err)
	}
	if req.Method != http.MethodGet {
		t.Fatalf("method = %s", req.Method)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer test-key" {
		t.Fatalf("Authorization = %q", got)
	}
	q := req.URL.Query()
	if len(q) != 2 || q.Get("engine") != "google" || q.Get("q") != "go & rust" {
		t.Fatalf("query = %v", q)
	}
}

func TestSearchApiNamesTheSiteBehindARedirect(t *testing.T) {
	results, _, err := searchApiSearch(t, http.StatusOK, searchApiPage, SearchOptions{})
	if err != nil {
		t.Fatalf("search error: %v", err)
	}
	want := []SearchResult{
		{Title: "Direct", URL: "https://docs.example.com/a", Snippet: "first"},
		{Title: "Redirect (blog.example.org)", URL: "https://www.google.com/goto?url=abc", Snippet: "second"},
		{Title: "Unnamed redirect", URL: "https://www.google.com/goto?url=def"},
	}
	if len(results) != len(want) {
		t.Fatalf("results = %+v", results)
	}
	for i := range want {
		if results[i] != want[i] {
			t.Errorf("result %d = %+v, want %+v", i, results[i], want[i])
		}
	}
}

func TestSearchApiFiltersByPublisherDomain(t *testing.T) {
	tests := []struct {
		name string
		opts SearchOptions
		want string
	}{
		{"allowed", SearchOptions{AllowedDomains: []string{"example.org"}}, "Redirect (blog.example.org)"},
		{"blocked", SearchOptions{BlockedDomains: []string{"example.org"}}, "Direct"},
		{"google is not the publisher", SearchOptions{AllowedDomains: []string{"google.com"}}, ""},
		{"limit counts kept results", SearchOptions{NumResults: 1, BlockedDomains: []string{"docs.example.com"}}, "Redirect (blog.example.org)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, _, err := searchApiSearch(t, http.StatusOK, searchApiPage, tt.opts)
			if err != nil {
				t.Fatalf("search error: %v", err)
			}
			titles := make([]string, 0, len(results))
			for _, r := range results {
				titles = append(titles, r.Title)
			}
			if got := strings.Join(titles, ", "); got != tt.want {
				t.Fatalf("titles = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSearchApiTellsNoResultsFromFailure(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"no results message", 200, `{"search_metadata": {"status": "Success"}, "error": "Google didn't return any results."}`, ""},
		{"no organic results", 200, `{"search_metadata": {"status": "Success"}}`, ""},
		{"other error with results", 200, `{"search_metadata": {"status": "Success"}, "error": "secret detail", "organic_results": [{"title": "T", "link": "https://example.com"}]}`, "reported an error"},
		{"unfinished search", 200, `{"search_metadata": {"status": "Processing"}}`, "Processing"},
		{"no results message from an unfinished search", 200, `{"search_metadata": {"status": "Processing"}, "error": "Google didn't return any results."}`, "Processing"},
		{"unknown shape", 200, `{}`, "did not complete"},
		{"no usable result", 200, `{"search_metadata": {"status": "Success"}, "organic_results": [{"title": "T"}]}`, "no title or link"},
		{"invalid key", 401, `{"error": "secret detail"}`, "HTTP 401"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, _, err := searchApiSearch(t, tt.status, tt.body, SearchOptions{})
			if tt.wantErr == "" {
				if err != nil || len(results) != 0 {
					t.Fatalf("results = %+v, err = %v", results, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), "secret detail") {
				t.Fatalf("error repeats the response body: %v", err)
			}
		})
	}
}

func TestSearchApiChecksTheKeyBeforeTheRequest(t *testing.T) {
	for _, key := range []string{"", "bad key", "bad\nkey", "clé"} {
		p := &SearchApiProvider{apiKey: key, endpointOverride: "http://127.0.0.1:0"}
		_, err := p.Search(context.Background(), "q", SearchOptions{})
		if err == nil || !strings.HasPrefix(err.Error(), searchApiEnvKey) {
			t.Errorf("key %q: err = %v, want it to name %s", key, err, searchApiEnvKey)
		}
		if key != "" && err != nil && strings.Contains(err.Error(), key) {
			t.Errorf("error repeats the key: %v", err)
		}
	}
}

func TestCreateProviderSearchApi(t *testing.T) {
	t.Setenv(searchApiEnvKey, "test-key")
	p, ok := CreateProvider(ProviderSearchApi).(*SearchApiProvider)
	if !ok || p.apiKey != "test-key" {
		t.Fatalf("CreateProvider returned %+v", p)
	}
	for _, m := range AllProviders() {
		if m.Name == ProviderSearchApi {
			if !m.RequiresAPIKey || len(m.EnvVars) != 1 || m.EnvVars[0] != searchApiEnvKey {
				t.Fatalf("metadata = %+v", m)
			}
			return
		}
	}
	t.Fatal("SearchApi not in AllProviders()")
}
