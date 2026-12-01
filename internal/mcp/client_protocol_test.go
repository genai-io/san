package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClientModernStreamableHTTP(t *testing.T) {
	const version = "2026-07-28"
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&mcpsdk.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			if got := req.ProtocolVersion(); got != version {
				t.Errorf("tool received protocol %q, want %q", got, version)
			}
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "ok"}}}, nil
		})
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{Stateless: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			method := r.Header.Get("Mcp-Method")
			if r.Header.Get("MCP-Protocol-Version") != version || method == "" || method == "initialize" || r.Header.Get("Mcp-Session-Id") != "" {
				t.Errorf("expected a modern stateless POST: %v", r.Header)
				http.Error(w, "expected modern stateless MCP", http.StatusBadRequest)
				return
			}
			if method == "tools/call" && r.Header.Get("Mcp-Name") != "echo" {
				t.Error("tool call missing Mcp-Name")
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer endpoint.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := NewClient(ServerConfig{Name: "fixture", URL: endpoint.URL})
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect()
	if tools := client.CachedTools(); len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("unexpected tool list: %+v", tools)
	}
	result, err := client.CallTool(ctx, "echo", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || ExtractContent(result.Content) != "ok" {
		t.Fatalf("unexpected tool result: %+v", result)
	}

	changed := make(chan struct{}, 1)
	client.SetOnToolsChanged(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	server.RemoveTools("echo")
	select {
	case <-changed:
		if tools := client.CachedTools(); len(tools) != 0 {
			t.Fatalf("removed tool still in catalog: %+v", tools)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for the list_changed refresh")
	}
}
