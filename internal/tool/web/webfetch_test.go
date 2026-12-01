package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestPublicDialerBlocksInternalAddresses(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	for _, host := range []string{"0.0.0.0", "::", "127.0.0.1", "::ffff:127.0.0.1", "10.0.0.1", "169.254.169.254"} {
		conn, err := publicDialer.DialContext(context.Background(), "tcp", net.JoinHostPort(host, port))
		if err == nil {
			_ = conn.Close()
			t.Errorf("dialed internal address %s", host)
		}
	}
}

func TestWebFetchEnvironmentProxy(t *testing.T) {
	// net/http caches proxy environment on first use. Use a fresh process so
	// this test exercises the production configuration without resetting it.
	const child = "SAN_TEST_WEBFETCH_PROXY"
	if os.Getenv(child) == "1" {
		for _, tc := range []struct {
			url, want string
			success   bool
		}{
			{"http://fetch.invalid/page", "proxied content", true},
			{"https://fetch.invalid/", "Forbidden", false},
			{"http://fetch.invalid/redirect", "blocked: request to private/internal address 10.0.0.1", false},
			{"https://device.local/", "blocked: request to private/internal address device.local", false},
		} {
			result := (&WebFetchTool{}).Execute(t.Context(), map[string]any{"url": tc.url}, "")
			text := result.Output
			if !tc.success {
				text = result.Error
			}
			if result.Success != tc.success || !strings.Contains(text, tc.want) {
				t.Errorf("fetch %s: got success=%v, text=%q; want success=%v and %q", tc.url, result.Success, text, tc.success, tc.want)
			}
		}

		transport := newWebFetchTransport()
		defer transport.CloseIdleConnections()
		direct := errors.New("direct route")
		transport.direct.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != "bypass.invalid:443" {
				t.Errorf("dialed %q, want bypass.invalid:443", addr)
			}
			return nil, direct
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://bypass.invalid/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := transport.RoundTrip(req); !errors.Is(err, direct) {
			if resp != nil {
				_ = resp.Body.Close()
			}
			t.Fatalf("NO_PROXY did not use the direct route: %v", err)
		}
		return
	}

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.String() == "http://fetch.invalid/page":
			_, _ = w.Write([]byte("proxied content"))
		case r.Method == http.MethodGet && r.URL.String() == "http://fetch.invalid/redirect":
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
		case r.Method == http.MethodConnect && r.Host == "fetch.invalid:443":
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("proxy received unexpected request: %s %s", r.Method, r.RequestURI)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer proxy.Close()

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWebFetchEnvironmentProxy$")
	cmd.Env = append(cmd.Environ(), child+"=1", "HTTP_PROXY="+proxy.URL, "HTTPS_PROXY="+proxy.URL, "NO_PROXY=bypass.invalid", "REQUEST_METHOD=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("proxy test subprocess: %v\n%s", err, out)
	}
}
