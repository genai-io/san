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
	t.Setenv(copilotEnvAPIVersion, "")
	t.Setenv("SAN_DISABLE_MODEL_REFRESH", "")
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
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return copilotVersions{vscode: "1.151.0", plugin: "0.45.0"}, nil
		}
		return copilotVersions{vscode: "1.152.0", plugin: "0.46.0"}, nil
	})
	cache.now = currentTime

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

	advance(copilotVersionTTL - time.Minute)
	if got := cache.resolve(context.Background()); got != wantFirst || calls.Load() != 1 {
		t.Fatalf("within TTL: got %+v (calls=%d)", got, calls.Load())
	}

	advance(2 * time.Minute)
	got := cache.resolve(context.Background())
	if calls.Load() != 2 || got.editorVersion != "vscode/1.152.0" || got.pluginVersion != "copilot-chat/0.46.0" || got.userAgent != "GitHubCopilotChat/0.46.0" {
		t.Fatalf("after TTL: got %+v (calls=%d)", got, calls.Load())
	}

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

func TestCopilotIdentityCacheFailureAndPanicRecovery(t *testing.T) {
	clearCopilotEnv(t)

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		switch calls.Add(1) {
		case 1:
			panic("boom")
		case 2:
			return copilotVersions{}, errors.New("network down")
		default:
			return copilotVersions{vscode: "1.153.0", plugin: "0.47.0"}, nil
		}
	})
	cache.now = func() time.Time { return now }

	// A panicking fetch must release pending so future callers do not deadlock.
	func() {
		defer func() { _ = recover() }()
		_ = cache.resolve(context.Background())
	}()

	got := cache.resolve(context.Background())
	if got.editorVersion != "vscode/"+copilotFallbackVSCodeVersion || got.pluginVersion != "copilot-chat/"+copilotFallbackPluginVersion {
		t.Fatalf("cold failure fallback = %+v", got)
	}
	now = now.Add(time.Minute)
	_ = cache.resolve(context.Background())
	if calls.Load() != 2 {
		t.Fatalf("calls inside retry window = %d, want 2", calls.Load())
	}
	now = now.Add(copilotVersionRetry)
	got = cache.resolve(context.Background())
	if calls.Load() != 3 || got.editorVersion != "vscode/1.153.0" || got.pluginVersion != "copilot-chat/0.47.0" {
		t.Fatalf("after retry window: got %+v (calls=%d)", got, calls.Load())
	}
}

func TestCopilotAPIVersionOverride(t *testing.T) {
	clearCopilotEnv(t)
	cache := newCopilotIdentityCache(nil)

	t.Setenv(copilotEnvAPIVersion, "2026-08-01")
	plan, pinned := cache.apiVersionPlan()
	if !pinned || len(plan) != 1 || plan[0] != "2026-08-01" {
		t.Fatalf("apiVersionPlan = %v (pinned=%v)", plan, pinned)
	}

	t.Setenv(copilotEnvAPIVersion, "none")
	plan, pinned = cache.apiVersionPlan()
	if !pinned || len(plan) != 1 || plan[0] != "" {
		t.Fatalf("apiVersionPlan(none) = %v (pinned=%v)", plan, pinned)
	}
}

func TestCopilotTransportNegotiatesAPIVersionOn466AndRemembersWinner(t *testing.T) {
	clearCopilotEnv(t)

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})

	var seenVersions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"input":"nihao"}` {
			t.Errorf("request body = %q, want replayed JSON", string(body))
		}
		apiVer := r.Header.Get("X-GitHub-Api-Version")
		seenVersions = append(seenVersions, apiVer)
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

func TestCopilotTransportDoesNotRetryOrdinary400OrNonReplayableBody(t *testing.T) {
	clearCopilotEnv(t)

	cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
		return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
	})

	t.Run("ordinary 400 passes through untouched", func(t *testing.T) {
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

	t.Run("non-replayable body normalizes 466 without retrying", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(copilotStatusUpgradeRequired)
			_, _ = fmt.Fprint(w, "the specified API version is no longer supported")
		}))
		defer server.Close()

		tr := newCopilotTransport(server.Client().Transport, cache)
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
	})
}

func TestCopilotPlainText466SurfacesEndToEnd(t *testing.T) {
	clearCopilotEnv(t)

	const serverMessage = "bad request: the specified API version is no longer supported. You may need to update your client to a newer version."
	for _, tc := range []struct {
		name       string
		model      string
		endpoints  string
		wantPath   string
		wantDriver string
	}{
		{"responses", "gpt-6-luna", `["/responses"]`, "/responses", "openai-responses"},
		{"anthropic-messages", "claude-opus-4.7", `["/v1/messages"]`, "/v1/messages", "anthropic-messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := newCopilotIdentityCache(func(context.Context) (copilotVersions, error) {
				return copilotVersions{vscode: "1.149.1", plugin: "0.43.0"}, nil
			})
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/models" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"object":"model","supported_endpoints":%s}]}`, tc.model, tc.endpoints)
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
				Model:     tc.model,
				MaxTokens: 32,
				Messages:  []core.Message{core.UserMessage("nihao", nil)},
			})
			if err == nil {
				t.Fatal("expected error from 466 endpoint")
			}
			if len(paths) == 0 || paths[0] != tc.wantPath {
				t.Fatalf("paths = %q, want %s", paths, tc.wantPath)
			}
			got := err.Error()
			if !strings.Contains(got, serverMessage) || !strings.Contains(got, copilotEnvAPIVersion) || !strings.Contains(got, tc.wantDriver) {
				t.Fatalf("error = %q, want server message, %s hint, and %s driver", got, copilotEnvAPIVersion, tc.wantDriver)
			}
			var aiErr *ai.Error
			if !errors.As(err, &aiErr) || aiErr.Status != copilotStatusUpgradeRequired {
				t.Fatalf("expected *ai.Error with status 466, got %T (%v)", err, err)
			}
		})
	}
}
