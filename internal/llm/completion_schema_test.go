package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

func TestCompletionNativeSchema(t *testing.T) {
	for _, tc := range []struct {
		name        string
		unsupported bool
		reject      bool
	}{
		{name: "native"},
		{name: "unsupported", unsupported: true},
		{name: "endpoint rejects native", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dispatches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dispatches.Add(1)
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if _, ok := body["tools"]; ok {
					t.Errorf("unexpected wire tools: %s", body["tools"])
				}
				if text, ok := body["text"]; tc.unsupported {
					if ok {
						t.Errorf("unsupported schema sent on wire: %s", text)
					}
				} else {
					var native struct {
						Format struct {
							Type   string
							Name   string
							Schema map[string]any
						}
					}
					if err := json.Unmarshal(text, &native); err != nil || native.Format.Type != "json_schema" || native.Format.Name != "decision" || native.Format.Schema["type"] != "object" {
						t.Errorf("expected native wire schema, got %s (decode: %v)", text, err)
					}
				}
				if tc.reject {
					http.Error(w, `{"error":{"message":"schema rejected"}}`, http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"resolved\",\"status\":\"completed\",\"output\":[]}}\n\n")
			}))
			defer server.Close()
			model := ai.Model{ID: "resolved", API: ai.APIOpenAIResponses, BaseURL: server.URL}
			model.Unsupported.Schema = tc.unsupported
			client, err := ai.New(ai.Config{Model: model})
			if err != nil {
				t.Fatal(err)
			}
			schema := &ai.Schema{Name: "decision", Definition: map[string]any{"type": "object"}}
			begins, finishes := 0, 0
			_, err = Complete(t.Context(), &preparedCompletionProvider{client: client}, CompletionOptions{
				Model: "alias", Schema: schema, Messages: []ai.Message{{Role: ai.RoleUser, Content: ai.TextContent("Return a JSON object")}},
				Admission: func(_ context.Context, _ string, admittedModel ai.Model, req *ai.Request) (CompletionFinish, error) {
					begins++
					if admittedModel.ID != model.ID || dispatches.Load() != 0 || len(req.Tools) != 0 {
						t.Errorf("unexpected admission: model=%v dispatches=%d tools=%v", admittedModel, dispatches.Load(), req.Tools)
					}
					if (tc.unsupported && req.Schema != nil) || (!tc.unsupported && !reflect.DeepEqual(req.Schema, schema)) {
						t.Errorf("unexpected admitted schema: %+v", req.Schema)
					}
					return func(_ context.Context, _ *ai.Response, err error) error {
						finishes++
						if (err != nil) != tc.reject || dispatches.Load() != 1 {
							t.Errorf("unexpected finish: err=%v dispatches=%d", err, dispatches.Load())
						}
						return nil
					}, nil
				},
			})
			if (err != nil) != tc.reject || begins != 1 || finishes != 1 || dispatches.Load() != 1 {
				t.Fatalf("err=%v admits=%d finishes=%d dispatches=%d", err, begins, finishes, dispatches.Load())
			}
		})
	}
}

func TestCompletionDefaultsToRequestedSchema(t *testing.T) {
	schema := &ai.Schema{Name: "decision", Definition: map[string]any{"type": "object"}}
	driver := aitest.New(aitest.Says("{}"), aitest.Says("plain text"))
	// A custom driver need not use one of the built-in protocol identifiers.
	p := &preparedCompletionProvider{client: ai.NewClientWithDriver(driver, ai.Model{ID: "custom"})}
	if _, err := Complete(t.Context(), p, CompletionOptions{Schema: schema}); err != nil {
		t.Fatal(err)
	}
	if req := driver.Last(); !reflect.DeepEqual(req.Schema, schema) || len(req.Tools) != 0 {
		t.Fatalf("expected the requested schema and no tools, got %+v", req)
	}
	if _, err := Complete(t.Context(), p, CompletionOptions{}); err != nil {
		t.Fatal(err)
	}
	if req := driver.Last(); req.Schema != nil {
		t.Fatalf("plain completion gained a schema: %+v", req.Schema)
	}
}

func TestCompletionSchemaWithDefaultToolsAndReplay(t *testing.T) {
	schema := &ai.Schema{Name: "decision", Definition: map[string]any{"type": "object"}}
	driver := aitest.New(aitest.Says("{}"), aitest.Says("{}"))
	model := ai.Model{ID: "resolved", API: ai.APIOpenAIChat}
	model.Unsupported.SchemaWithTools = true
	tool := ai.Schema{Name: "lookup", Definition: map[string]any{"type": "object"}}
	p := &preparedCompletionProvider{client: ai.NewClientWithDriver(driver, model, ai.WithTools(tool), ai.WithSchema(schema))}
	if _, err := Complete(t.Context(), p, CompletionOptions{Schema: schema}); err != nil {
		t.Fatal(err)
	}
	if req := driver.Last(); req.Schema != nil || len(req.Tools) != 1 {
		t.Fatalf("expected tools without schema, got %+v", req)
	}

	captured := &ai.Request{Schema: schema, System: "captured instructions", Messages: []ai.Message{{Role: ai.RoleUser, Content: ai.TextContent("Return JSON")}}}
	if _, err := CompleteRequest(t.Context(), p, "alias", captured, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(driver.Last(), captured) {
		t.Fatalf("replay changed capture: got %+v, want %+v", driver.Last(), captured)
	}
}
