package search

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// TestKeenableLiveSmoke hits the real Keenable keyless endpoint. Gated on
// KEENABLE_LIVE=1 so CI never makes outbound calls.
func TestKeenableLiveSmoke(t *testing.T) {
	if os.Getenv("KEENABLE_LIVE") != "1" {
		t.Skip("set KEENABLE_LIVE=1 to run live Keenable smoke test")
	}
	p := NewKeenableProvider(os.Getenv(keenableEnvKey))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	results, err := p.Search(ctx, "golang context cancellation best practices", SearchOptions{NumResults: 3})
	if err != nil {
		t.Fatalf("live search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected at least 1 result from live endpoint")
	}
}

func keenableTestServer(t *testing.T, got *http.Request, req *keenableRequest, resp keenableResponse) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r.Clone(context.Background())
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, req)
		_ = json.NewEncoder(w).Encode(resp)
	}))
}

func TestKeenableKeylessRequestShape(t *testing.T) {
	var got http.Request
	var req keenableRequest
	server := keenableTestServer(t, &got, &req, keenableResponse{
		Results: []keenableResult{{Title: "Hello", URL: "https://example.com/", Snippet: "world", Description: "ignored"}},
	})
	defer server.Close()

	p := &KeenableProvider{endpointOverride: server.URL}
	results, err := p.Search(context.Background(), "q", SearchOptions{NumResults: 4})
	if err != nil {
		t.Fatalf("search error: %v", err)
	}
	if got.Method != "POST" || got.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("method/content-type = %s %q", got.Method, got.Header.Get("Content-Type"))
	}
	if got.Header.Get("X-API-Key") != "" {
		t.Fatalf("keyless request must not send X-API-Key, got %q", got.Header.Get("X-API-Key"))
	}
	if got.Header.Get("X-Keenable-Title") != keenableAppTitle {
		t.Fatalf("X-Keenable-Title = %q", got.Header.Get("X-Keenable-Title"))
	}
	if req.Query != "q" || req.MaxResults != 4 {
		t.Fatalf("request body = %+v", req)
	}
	if len(results) != 1 || results[0].URL != "https://example.com/" || results[0].Snippet != "world" {
		t.Fatalf("results = %+v", results)
	}
}

func TestKeenableKeyedRequestUsesAPIKey(t *testing.T) {
	var got http.Request
	var req keenableRequest
	server := keenableTestServer(t, &got, &req, keenableResponse{})
	defer server.Close()

	p := &KeenableProvider{apiKey: "keen_test", endpointOverride: server.URL}
	if _, err := p.Search(context.Background(), "q", SearchOptions{}); err != nil {
		t.Fatalf("search error: %v", err)
	}
	if got.Header.Get("X-API-Key") != "keen_test" {
		t.Fatalf("X-API-Key = %q", got.Header.Get("X-API-Key"))
	}
	if got.Header.Get("X-Keenable-Title") != "" {
		t.Fatalf("keyed request should not need X-Keenable-Title, got %q", got.Header.Get("X-Keenable-Title"))
	}
	if req.MaxResults != 10 {
		t.Fatalf("default max_results = %d, want 10", req.MaxResults)
	}
}

func TestKeenableEndpointSelection(t *testing.T) {
	if got := NewKeenableProvider("").endpoint(); got != keenablePublicEndpoint {
		t.Fatalf("keyless endpoint = %s", got)
	}
	if got := NewKeenableProvider("k").endpoint(); got != keenableEndpoint {
		t.Fatalf("keyed endpoint = %s", got)
	}
}

func TestKeenableFallsBackToDescriptionAndFiltersDomains(t *testing.T) {
	var got http.Request
	var req keenableRequest
	server := keenableTestServer(t, &got, &req, keenableResponse{
		Results: []keenableResult{
			{Title: "A", URL: "https://allowed.test/x", Description: "from description"},
			{Title: "B", URL: "https://blocked.test/y", Snippet: "b"},
		},
	})
	defer server.Close()

	p := &KeenableProvider{endpointOverride: server.URL}
	results, err := p.Search(context.Background(), "q", SearchOptions{BlockedDomains: []string{"blocked.test"}})
	if err != nil {
		t.Fatalf("search error: %v", err)
	}
	if len(results) != 1 || results[0].URL != "https://allowed.test/x" || results[0].Snippet != "from description" {
		t.Fatalf("results = %+v", results)
	}
}

func TestKeenableHTTPErrorIsReported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusTooManyRequests)
	}))
	defer server.Close()
	p := &KeenableProvider{endpointOverride: server.URL}
	if _, err := p.Search(context.Background(), "q", SearchOptions{}); err == nil {
		t.Fatal("expected error on HTTP 429")
	}
}
