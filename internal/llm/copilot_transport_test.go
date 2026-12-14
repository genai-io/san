package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
	"github.com/genai-io/sdk-go/pkg/ai/endpoint"

	"github.com/genai-io/san/internal/core"
)

func clearCopilotEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		copilotEnvEditorVersion,
		copilotEnvPluginVersion,
		copilotEnvUserAgent,
		copilotEnvAPIVersion,
		"SAN_DISABLE_MODEL_REFRESH",
	} {
		t.Setenv(key, "")
	}
}

func TestFetchLatestCopilotVersions(t *testing.T) {
	vscodeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("vscode method = %s, want GET", r.Method)
		}
		_, _ = fmt.Fprint(w, `{"name":"1.150.2","productVersion":"1.150.2"}`)
	}))
	defer vscodeServer.Close()

	marketplaceServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("marketplace method = %s, want POST", r.Method)
		}
		if got := r.Header.Get("Accept"); got != copilotMarketplaceAcceptValue {
			t.Errorf("marketplace Accept = %q", got)
		}
		reqBody, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(reqBody), `"flags":17`) {
			t.Errorf("marketplace query = %s, want flags:17 (IncludeVersions|IncludeVersionProperties)", string(reqBody))
		}
		// VS Marketplace publishes numeric pre-releases flagged by
		// Microsoft.VisualStudio.Code.PreRelease=true; discovery must skip
		// both flagged numeric pre-releases and non-stable semvers.
		_, _ = fmt.Fprint(w, `{"results":[{"extensions":[{"versions":[`+
			`{"version":"0.45.2026120101","properties":[{"key":"Microsoft.VisualStudio.Code.PreRelease","value":"true"}]},`+
			`{"version":"0.45.20261201-pre"},`+
			`{"version":"0.44.1","properties":[{"key":"Microsoft.VisualStudio.Code.Engine","value":"^1.149.0"}]}`+
			`]}]}]}`)
	}))
	defer marketplaceServer.Close()

	got, err := fetchLatestCopilotVersions(context.Background(), vscodeServer.Client(), vscodeServer.URL, marketplaceServer.URL)
	if err != nil {
		t.Fatalf("fetchLatestCopilotVersions: %v", err)
	}
	if got.vscode != "1.150.2" || got.plugin != "0.44.1" {
		t.Fatalf("got %+v, want {vscode:1.150.2 plugin:0.44.1}", got)
	}
}

func TestCopilotIdentityCacheTTLCoalescingAndOffline(t *testing.T) {
	clearCopilotEnv(t)

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	currentTime := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
			return copilotVersions{vscode: "1.151.0", plugin: "0.45.0"}, nil
		}
		return copilotVersions{vscode: "1.152.0", plugin: "0.46.0"}, nil
	})
	cache.now = currentTime

	// Two concurrent cold callers coalesce into one metadata fetch.
	var wg sync.WaitGroup
	results := make([]copilotIdentity, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = cache.resolve(context.Background())
		}(i)
	}
	<-started
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("concurrent cold fetch count = %d, want 1", calls.Load())
	}
	wantFirst := copilotIdentity{
		editorVersion: "vscode/1.151.0",
		pluginVersion: "copilot-chat/0.45.0",
		userAgent:     "GitHubCopilotChat/0.45.0",
	}
	for i, got := range results {
		if got != wantFirst {
			t.Fatalf("caller %d = %+v, want %+v", i, got, wantFirst)
		}
	}

	// Within TTL, cached value is reused without another fetch.
	advance(copilotVersionTTL - time.Minute)
	if got := cache.resolve(context.Background()); got != wantFirst || calls.Load() != 1 {
		t.Fatalf("within TTL: got %+v (calls=%d)", got, calls.Load())
	}

	// After TTL expires, next resolve fetches updated versions.
	advance(2 * time.Minute)
	got := cache.resolve(context.Background())
	if calls.Load() != 2 || got.editorVersion != "vscode/1.152.0" || got.pluginVersion != "copilot-chat/0.46.0" || got.userAgent != "GitHubCopilotChat/0.46.0" {
		t.Fatalf("after TTL: got %+v (calls=%d)", got, calls.Load())
	}

	// Offline flag skips network discovery on a fresh cache and returns bundled fallbacks.
	t.Setenv("SAN_DISABLE_MODEL_REFRESH", "1")
	var offlineCalls atomic.Int32
	offlineCache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		offlineCalls.Add(1)
		return copilotVersions{vscode: "9.9.9", plugin: "9.9.9"}, nil
	})
	offlineID := offlineCache.resolve(context.Background())
	if offlineCalls.Load() != 0 {
		t.Fatalf("offline fetch count = %d, want 0", offlineCalls.Load())
	}
	if offlineID.editorVersion != "vscode/"+copilotFallbackVSCodeVersion || offlineID.pluginVersion != "copilot-chat/"+copilotFallbackPluginVersion {
		t.Fatalf("offline fallback = %+v", offlineID)
	}
}

func TestCopilotIdentityCacheFailureFallsBackAndRetriesAfterCooldown(t *testing.T) {
	clearCopilotEnv(t)

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		if calls.Add(1) == 1 {
			return copilotVersions{}, errors.New("network down")
		}
		return copilotVersions{vscode: "1.153.0", plugin: "0.47.0"}, nil
	})
	cache.now = func() time.Time { return now }

	got := cache.resolve(context.Background())
	if got.editorVersion != "vscode/"+copilotFallbackVSCodeVersion || got.pluginVersion != "copilot-chat/"+copilotFallbackPluginVersion {
		t.Fatalf("cold failure fallback = %+v", got)
	}
	// Still inside 5m retry window: no extra fetch.
	now = now.Add(time.Minute)
	_ = cache.resolve(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("calls inside retry window = %d, want 1", calls.Load())
	}
	// After 5m retry window: retries and picks up new versions.
	now = now.Add(copilotVersionRetry)
	got = cache.resolve(context.Background())
	if calls.Load() != 2 || got.editorVersion != "vscode/1.153.0" || got.pluginVersion != "copilot-chat/0.47.0" {
		t.Fatalf("after retry window: got %+v (calls=%d)", got, calls.Load())
	}
}

func TestCopilotEnvOverrides(t *testing.T) {
	clearCopilotEnv(t)
	var fetches atomic.Int32
	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		fetches.Add(1)
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})

	t.Setenv(copilotEnvEditorVersion, "1.160.0")
	t.Setenv(copilotEnvPluginVersion, "0.50.0")
	t.Setenv(copilotEnvAPIVersion, "2026-08-01")

	id := cache.resolve(context.Background())
	if fetches.Load() != 0 {
		t.Fatalf("explicit version overrides triggered %d metadata fetches, want 0", fetches.Load())
	}
	if id.editorVersion != "vscode/1.160.0" || id.pluginVersion != "copilot-chat/0.50.0" || id.userAgent != "GitHubCopilotChat/0.50.0" {
		t.Fatalf("bare env overrides = %+v", id)
	}
	plan, pinned := cache.apiVersionPlan()
	if !pinned || len(plan) != 1 || plan[0] != "2026-08-01" {
		t.Fatalf("apiVersionPlan = %v (pinned=%v)", plan, pinned)
	}

	t.Setenv(copilotEnvEditorVersion, "vscode-insiders/1.161.0")
	t.Setenv(copilotEnvPluginVersion, "copilot-chat/0.51.0")
	t.Setenv(copilotEnvUserAgent, "CustomAgent/1.0")
	t.Setenv(copilotEnvAPIVersion, "none")

	id = cache.resolve(context.Background())
	if fetches.Load() != 0 {
		t.Fatalf("explicit version overrides triggered %d metadata fetches, want 0", fetches.Load())
	}
	if id.editorVersion != "vscode-insiders/1.161.0" || id.pluginVersion != "copilot-chat/0.51.0" || id.userAgent != "CustomAgent/1.0" {
		t.Fatalf("explicit env overrides = %+v", id)
	}
	plan, pinned = cache.apiVersionPlan()
	if !pinned || len(plan) != 1 || plan[0] != "" {
		t.Fatalf("apiVersionPlan(none) = %v (pinned=%v)", plan, pinned)
	}
}

func TestCopilotIdentityCacheCancelledForceRefreshDoesNotBurnCooldown(t *testing.T) {
	clearCopilotEnv(t)

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var fetches atomic.Int32
	cache := newCopilotIdentityCache(func(ctx context.Context) (copilotVersions, error) {
		switch fetches.Add(1) {
		case 1:
			return copilotVersions{vscode: "1.140.0", plugin: "0.35.0"}, nil
		case 2:
			<-ctx.Done()
			return copilotVersions{}, ctx.Err()
		default:
			return copilotVersions{vscode: "1.152.0", plugin: "0.46.0"}, nil
		}
	})
	cache.now = func() time.Time { return now }

	sent := cache.resolve(context.Background())
	// Run a forceRefresh whose fetch gets cancelled mid-flight (uncancelled at
	// entry, cancelled inside fetch).
	ctxMid, cancelMid := context.WithCancel(context.Background())
	go func() {
		for fetches.Load() < 2 {
			time.Sleep(time.Millisecond)
		}
		cancelMid()
	}()
	if _, changed := cache.forceRefresh(ctxMid, sent); changed {
		t.Fatal("cancelled forceRefresh unexpectedly reported changed=true")
	}

	// Immediately afterward (still inside 30s cooldown), a valid forceRefresh must run.
	refreshed, changed := cache.forceRefresh(context.Background(), sent)
	if !changed || refreshed.editorVersion != "vscode/1.152.0" || refreshed.pluginVersion != "copilot-chat/0.46.0" {
		t.Fatalf("post-cancel forceRefresh = (%+v, %v), want updated identity", refreshed, changed)
	}
	if fetches.Load() != 3 {
		t.Fatalf("fetches = %d, want 3", fetches.Load())
	}
}

func TestCopilotIdentityCachePanicReleasesPending(t *testing.T) {
	clearCopilotEnv(t)

	var fetches atomic.Int32
	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		if fetches.Add(1) == 1 {
			panic("boom")
		}
		return copilotVersions{vscode: "1.154.0", plugin: "0.48.0"}, nil
	})

	func() {
		defer func() { _ = recover() }()
		_ = cache.resolve(context.Background())
	}()

	got := cache.resolve(context.Background())
	if got.editorVersion != "vscode/1.154.0" || got.pluginVersion != "copilot-chat/0.48.0" {
		t.Fatalf("resolve after panic = %+v, want recovered fetch", got)
	}
}

func TestCopilotTransportConcurrent466BothRecoverWithRefreshedIdentity(t *testing.T) {
	clearCopilotEnv(t)

	var fetches atomic.Int32
	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		if fetches.Add(1) == 1 {
			return copilotVersions{vscode: "1.140.0", plugin: "0.35.0"}, nil
		}
		return copilotVersions{vscode: "1.152.0", plugin: "0.46.0"}, nil
	})

	// Barrier ensures both requests send their initial attempt with the stale v1
	// identity before either receives 466 and triggers forceRefresh.
	var staleSeen atomic.Int32
	bothSentStale := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Editor-Version") != "vscode/1.152.0" {
			if staleSeen.Add(1) == 2 {
				close(bothSentStale)
			}
			<-bothSentStale
			w.WriteHeader(copilotStatusUpgradeRequired)
			_, _ = fmt.Fprint(w, "client not supported: please update your client")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()

	tr := newCopilotTransport(server.Client().Transport, cache)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	statuses := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/responses", bytes.NewReader([]byte(`{"input":"hi"}`)))
			if err != nil {
				errs[idx] = err
				return
			}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				errs[idx] = err
				return
			}
			statuses[idx] = resp.StatusCode
			_ = resp.Body.Close()
		}(i)
	}
	wg.Wait()

	for i := range 2 {
		if errs[i] != nil || statuses[i] != http.StatusOK {
			t.Fatalf("caller %d: status=%d err=%v, want 200", i, statuses[i], errs[i])
		}
	}
	if fetches.Load() != 2 {
		t.Fatalf("fetches = %d, want 2 (1 cold + 1 shared forceRefresh)", fetches.Load())
	}
}

func TestCopilotTransportRecovers466ByRefreshingClientVersion(t *testing.T) {
	clearCopilotEnv(t)

	var fetches atomic.Int32
	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		if fetches.Add(1) == 1 {
			return copilotVersions{vscode: "1.140.0", plugin: "0.35.0"}, nil
		}
		return copilotVersions{vscode: "1.152.0", plugin: "0.46.0"}, nil
	})

	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"input":"hello"}` {
			t.Errorf("request body = %q, want replayed JSON", string(body))
		}
		if r.Header.Get("Editor-Version") != "vscode/1.152.0" || r.Header.Get("Editor-Plugin-Version") != "copilot-chat/0.46.0" {
			w.WriteHeader(copilotStatusUpgradeRequired)
			_, _ = fmt.Fprint(w, "client not supported: please update your client")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()

	tr := newCopilotTransport(server.Client().Transport, cache)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/responses", bytes.NewReader([]byte(`{"input":"hello"}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d (%s), want 200", resp.StatusCode, string(body))
	}
	if attempts.Load() != 2 || fetches.Load() != 2 {
		t.Fatalf("attempts=%d fetches=%d, want 2 and 2", attempts.Load(), fetches.Load())
	}
}

func TestCopilotTransportNegotiatesAPIVersionOn466AndRemembersWinner(t *testing.T) {
	clearCopilotEnv(t)

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})

	var seenVersions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiVer := r.Header.Get("X-GitHub-Api-Version")
		seenVersions = append(seenVersions, apiVer)
		// Reject dated versions with 466; accept omitted header.
		if apiVer != "" {
			w.WriteHeader(copilotStatusUpgradeRequired)
			_, _ = fmt.Fprint(w, "bad request: the specified API version is no longer supported")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()

	tr := newCopilotTransport(server.Client().Transport, cache)
	send := func() *http.Response {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/responses", bytes.NewReader([]byte(`{"input":"nihao"}`)))
		if err != nil {
			t.Fatal(err)
		}
		// Simulate sdk-go's catalog injecting the retired date before RoundTrip.
		req.Header.Set("X-GitHub-Api-Version", "2025-04-01")
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		return resp
	}

	first := send()
	_ = first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200", first.StatusCode)
	}
	wantFirst := []string{"2025-05-01", "2026-03-10", ""}
	if len(seenVersions) != len(wantFirst) {
		t.Fatalf("first seen X-GitHub-Api-Version = %q, want %q", seenVersions, wantFirst)
	}
	for i := range wantFirst {
		if seenVersions[i] != wantFirst[i] {
			t.Fatalf("attempt %d X-GitHub-Api-Version = %q, want %q", i, seenVersions[i], wantFirst[i])
		}
	}

	// Second request should use the remembered winner immediately on attempt 1.
	seenVersions = nil
	second := send()
	_ = second.Body.Close()
	if second.StatusCode != http.StatusOK {
		t.Fatalf("second status = %d, want 200", second.StatusCode)
	}
	if len(seenVersions) != 1 || seenVersions[0] != "" {
		t.Fatalf("second seen X-GitHub-Api-Version = %q, want [\"\"]", seenVersions)
	}
}

func TestCopilotTransportRetriesVersionMismatch400NotOrdinary400(t *testing.T) {
	clearCopilotEnv(t)

	t.Run("version mismatch 400 negotiates", func(t *testing.T) {
		cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
			return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
		})
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			if r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"message":"Invalid X-GitHub-Api-Version header"}`)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		tr := newCopilotTransport(server.Client().Transport, cache)
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/responses", bytes.NewReader([]byte(`{}`)))
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || attempts.Load() != 2 {
			t.Fatalf("status=%d attempts=%d, want 200 and 2", resp.StatusCode, attempts.Load())
		}
	})

	t.Run("ordinary 400 does not retry", func(t *testing.T) {
		cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
			return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
		})
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"prompt is too long"}}`)
		}))
		defer server.Close()

		tr := newCopilotTransport(server.Client().Transport, cache)
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/responses", bytes.NewReader([]byte(`{}`)))
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || attempts.Load() != 1 {
			t.Fatalf("status=%d attempts=%d, want 400 and 1", resp.StatusCode, attempts.Load())
		}
		if string(body) != `{"error":{"message":"prompt is too long"}}` {
			t.Fatalf("valid OpenAI error JSON was altered: %s", string(body))
		}
	})
}

func TestCopilotTransportNonReplayableBodyDoesNotRetry(t *testing.T) {
	clearCopilotEnv(t)

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(copilotStatusUpgradeRequired)
		_, _ = fmt.Fprint(w, "the specified API version is no longer supported")
	}))
	defer server.Close()

	tr := newCopilotTransport(server.Client().Transport, cache)
	// io.NopCloser hides the concrete reader so NewRequest leaves GetBody nil.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/responses", io.NopCloser(strings.NewReader(`{}`)))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if attempts.Load() != 1 {
		t.Fatalf("non-replayable request retried: attempts=%d", attempts.Load())
	}
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("normalized body not JSON: %s (%v)", string(body), err)
	}
	if !strings.Contains(parsed.Error.Message, "the specified API version is no longer supported") {
		t.Fatalf("normalized message lost server text: %q", parsed.Error.Message)
	}
}

func TestCopilotResponsesSurfacesPlainText466EndToEnd(t *testing.T) {
	clearCopilotEnv(t)

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})
	const serverMessage = "bad request: the specified API version is no longer supported. You may need to update your client to a newer version."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"gpt-6-luna","object":"model","supported_endpoints":["/responses"]}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(copilotStatusUpgradeRequired)
		_, _ = fmt.Fprint(w, serverMessage)
	}))
	defer server.Close()

	vendor, ok := catalog.Find(copilotVendor)
	if !ok {
		t.Fatal("the catalog has no copilot vendor")
	}
	client := server.Client()
	client.Transport = newCopilotTransport(client.Transport, cache)
	p := newVendorProvider("copilot:subscription", vendor, endpoint.Config{
		APIKey:     "test-key",
		BaseURL:    server.URL,
		HTTPClient: client,
	})

	_, _, _, err := collect(t, p, CompletionOptions{
		Model:     "gpt-6-luna",
		MaxTokens: 32,
		Messages:  []core.Message{core.UserMessage("nihao", nil)},
	})
	if err == nil {
		t.Fatal("expected error from 466 responses endpoint")
	}
	got := err.Error()
	if !strings.Contains(got, serverMessage) {
		t.Fatalf("error = %q, want original 466 message %q", got, serverMessage)
	}
	if !strings.Contains(got, copilotEnvAPIVersion) {
		t.Fatalf("error = %q, want actionable override hint mentioning %s", got, copilotEnvAPIVersion)
	}
	var aiErr *ai.Error
	if !errors.As(err, &aiErr) || aiErr.Status != copilotStatusUpgradeRequired {
		t.Fatalf("expected *ai.Error with status 466, got %T (%v)", err, err)
	}
}

func TestSelectCopilotProtocol(t *testing.T) {
	for _, tc := range []struct {
		name      string
		endpoints []string
		wantAPI   ai.API
		wantOK    bool
	}{
		{"anthropic only", []string{"/v1/messages"}, ai.APIAnthropicMessages, true},
		{"anthropic preferred over chat", []string{"/chat/completions", "/v1/messages"}, ai.APIAnthropicMessages, true},
		{"anthropic short path", []string{" /Messages "}, ai.APIAnthropicMessages, true},
		{"responses only", []string{"/responses"}, ai.APIOpenAIResponses, true},
		{"responses preferred over chat", []string{"/chat/completions", "/responses"}, ai.APIOpenAIResponses, true},
		{"responses v1 path", []string{"/v1/responses"}, ai.APIOpenAIResponses, true},
		{"chat only", []string{"/chat/completions"}, ai.APIOpenAIChat, true},
		{"chat v1 path", []string{"/v1/chat/completions"}, ai.APIOpenAIChat, true},
		{"empty", nil, "", false},
		{"unknown", []string{"/embeddings"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, _, ok := selectCopilotProtocol(tc.endpoints)
			if ok != tc.wantOK || api != tc.wantAPI {
				t.Fatalf("selectCopilotProtocol(%v) = (%q, %v), want (%q, %v)", tc.endpoints, api, ok, tc.wantAPI, tc.wantOK)
			}
		})
	}
}

func TestCopilotSupportedEndpointsRoutingEndToEnd(t *testing.T) {
	const modelsListing = `{"object":"list","data":[
		{"id":"claude-fable-5","object":"model","supported_endpoints":["/chat/completions","/v1/messages"]},
		{"id":"claude-opus-4.7","object":"model","supported_endpoints":["/chat/completions","/v1/messages"]},
		{"id":"claude-haiku-4.5","object":"model","supported_endpoints":["/v1/messages"]},
		{"id":"claude-sonnet-4.5","object":"model","supported_endpoints":["/chat/completions"]},
		{"id":"gpt-5.4","object":"model","supported_endpoints":["/chat/completions","/responses"]},
		{"id":"gpt-6-luna","object":"model","supported_endpoints":["/responses"]},
		{"id":"gpt-4.1","object":"model","supported_endpoints":["/chat/completions"]}
	]}`

	var (
		mu         sync.Mutex
		lastPath   string
		lastHeader http.Header
		lastBody   string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, modelsListing)
			return
		}
		rawBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastPath = r.URL.Path
		lastHeader = r.Header.Clone()
		lastBody = string(rawBody)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude\",\"usage\":{\"input_tokens\":4}}}\n\n")
			_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n")
		case "/responses":
			_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"gpt\",\"status\":\"completed\",\"output\":[]}}\n\n")
		case "/chat/completions":
			_, _ = fmt.Fprint(w, "data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	vendor, ok := catalog.Find(copilotVendor)
	if !ok {
		t.Fatal("the catalog has no copilot vendor")
	}
	p := newVendorProvider("copilot:subscription", vendor, endpoint.Config{
		APIKey:     "test-copilot-token",
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	})

	cases := []struct {
		model       string
		wantAPI     ai.API
		wantPath    string
		wantEfforts bool
	}{
		{"claude-fable-5", ai.APIAnthropicMessages, "/v1/messages", true},
		{"claude-opus-4.7", ai.APIAnthropicMessages, "/v1/messages", true},
		{"claude-haiku-4.5", ai.APIAnthropicMessages, "/v1/messages", true},
		{"claude-sonnet-4.5", ai.APIOpenAIChat, "/chat/completions", false},
		{"gpt-5.4", ai.APIOpenAIResponses, "/responses", true},
		{"gpt-6-luna", ai.APIOpenAIResponses, "/responses", true},
		{"gpt-4.1", ai.APIOpenAIChat, "/chat/completions", false},
	}

	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			client, err := p.Client(tc.model, nil)
			if err != nil {
				t.Fatalf("Client(%s): %v", tc.model, err)
			}
			if got := client.Model().API; got != tc.wantAPI {
				t.Fatalf("Model().API = %s, want %s", got, tc.wantAPI)
			}
			efforts := p.ThinkingEfforts(tc.model)
			if (len(efforts) > 0) != tc.wantEfforts {
				t.Fatalf("ThinkingEfforts(%s) = %v, want non-empty=%v", tc.model, efforts, tc.wantEfforts)
			}
			if tc.model == "claude-fable-5" {
				if slices.Contains(efforts, string(ai.EffortOff)) {
					t.Fatalf("claude-fable-5 efforts = %v, must not offer off", efforts)
				}
				if def := p.DefaultThinkingEffort(tc.model); def == "" || def == string(ai.EffortOff) {
					t.Fatalf("claude-fable-5 default effort = %q, want non-off", def)
				}
			}
			if tc.model == "claude-opus-4.7" {
				compat := ai.CompatOf[ai.AnthropicCompat](client.Model())
				if !compat.BearerAuth || !compat.ForceAdaptiveThinking || !compat.NoTemperature {
					t.Fatalf("claude-opus-4.7 compat = %+v", compat)
				}
			}
			if tc.model == "claude-haiku-4.5" {
				compat := ai.CompatOf[ai.AnthropicCompat](client.Model())
				if !compat.BearerAuth || compat.ForceAdaptiveThinking || compat.NoTemperature {
					t.Fatalf("claude-haiku-4.5 compat = %+v, want budget_tokens + temperature allowed", compat)
				}
			}

			if _, _, _, err := collect(t, p, CompletionOptions{
				Model:     tc.model,
				MaxTokens: 32,
				Messages:  []core.Message{core.UserMessage("hi", nil)},
			}); err != nil {
				t.Fatalf("collect(%s): %v", tc.model, err)
			}

			mu.Lock()
			gotPath := lastPath
			gotHeader := lastHeader
			gotBody := lastBody
			mu.Unlock()
			if gotPath != tc.wantPath {
				t.Fatalf("wire path = %q, want %q", gotPath, tc.wantPath)
			}
			if tc.model == "claude-fable-5" && strings.Contains(gotBody, `"disabled"`) {
				t.Fatalf("claude-fable-5 default request disabled thinking: %s", gotBody)
			}
			if tc.wantAPI == ai.APIAnthropicMessages {
				if gotHeader.Get("Authorization") != "Bearer test-copilot-token" {
					t.Fatalf("anthropic Copilot request Authorization = %q", gotHeader.Get("Authorization"))
				}
				if gotHeader.Get("X-Api-Key") != "" {
					t.Fatalf("anthropic Copilot request should not send x-api-key, got %q", gotHeader.Get("X-Api-Key"))
				}
				if gotHeader.Get("Anthropic-Version") == "" {
					t.Fatal("anthropic Copilot request missing anthropic-version header")
				}
			}
		})
	}
}

func TestCopilotAnthropicMessagesSurfacesPlainText466EndToEnd(t *testing.T) {
	clearCopilotEnv(t)

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})
	const serverMessage = "bad request: the specified API version is no longer supported"
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"claude-opus-4.7","object":"model","supported_endpoints":["/v1/messages"]}]}`)
			return
		}
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(copilotStatusUpgradeRequired)
		_, _ = fmt.Fprint(w, serverMessage)
	}))
	defer server.Close()

	vendor, ok := catalog.Find(copilotVendor)
	if !ok {
		t.Fatal("the catalog has no copilot vendor")
	}
	client := server.Client()
	client.Transport = newCopilotTransport(client.Transport, cache)
	p := newVendorProvider("copilot:subscription", vendor, endpoint.Config{
		APIKey:     "test-key",
		BaseURL:    server.URL,
		HTTPClient: client,
	})

	_, _, _, err := collect(t, p, CompletionOptions{
		Model:     "claude-opus-4.7",
		MaxTokens: 32,
		Messages:  []core.Message{core.UserMessage("nihao", nil)},
	})
	if err == nil {
		t.Fatal("expected error from 466 /v1/messages endpoint")
	}
	if len(paths) == 0 || paths[0] != "/v1/messages" {
		t.Fatalf("paths = %q, want /v1/messages", paths)
	}
	if !strings.Contains(err.Error(), serverMessage) {
		t.Fatalf("error = %q, want %q", err.Error(), serverMessage)
	}
	if !strings.Contains(err.Error(), "anthropic-messages") {
		t.Fatalf("error = %q, want anthropic-messages driver", err.Error())
	}
}

func TestCopilotRouteTableReplacesStaleRoutesOnRefresh(t *testing.T) {
	table := newCopilotRouteTable()
	table.recordModelsJSON([]byte(`{"data":[{"id":"claude-opus-4.7","supported_endpoints":["/v1/messages"]},{"id":"old-model","supported_endpoints":["/responses"]}]}`))
	table.recordModelsJSON([]byte(`{"data":[{"id":"claude-opus-4.7","supported_endpoints":["/chat/completions"]}]}`))

	if got := table.apply(ai.Model{ID: "claude-opus-4.7", API: ai.APIAnthropicMessages}); got.API != ai.APIOpenAIChat {
		t.Fatalf("claude-opus-4.7 API = %s, want openai-chat-completions", got.API)
	}
	if got := table.apply(ai.Model{ID: "old-model", API: ai.APIOpenAIChat}); got.API != ai.APIOpenAIChat {
		t.Fatalf("removed model retained stale route: %s", got.API)
	}
}

func TestDecodeStableMarketplaceVersionStopsEarly(t *testing.T) {
	// Stream has a stable version followed by an enormous trailing tail;
	// streaming decode returns the stable version without reading the tail.
	prefix := `{"results":[{"extensions":[{"versions":[` +
		`{"version":"0.45.2026121401","properties":[{"key":"Microsoft.VisualStudio.Code.PreRelease","value":"true"}]},` +
		`{"version":"0.44.2","properties":[{"key":"Microsoft.VisualStudio.Code.PreRelease","value":"false"}]},`
	trailingErr := io.MultiReader(strings.NewReader(prefix), errReader{err: errors.New("should not read past stable version")})
	got, err := decodeStableMarketplaceVersion(trailingErr)
	if err != nil {
		t.Fatalf("decodeStableMarketplaceVersion: %v", err)
	}
	if got != "0.44.2" {
		t.Fatalf("version = %q, want 0.44.2", got)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
