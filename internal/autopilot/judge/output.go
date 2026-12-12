package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/jsonschema"
)

// OutputText accepts only a complete, tool-free decision, even when the text
// happens to parse as JSON. Providers can return a partial reply on cancellation.
func OutputText(ctx context.Context, resp ai.Response) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if resp.Err != nil {
		return "", resp.Err
	}
	if resp.StopReason != ai.StopEndTurn || len(resp.ToolCalls()) != 0 {
		return "", errors.New("incomplete or tool-bearing copilot reply")
	}
	return resp.Text(), nil
}

// DecodeOutput enforces the same shape with or without native schema support.
// It accepts exactly one JSON value, rejects repeated keys before the decoder
// can overwrite them, and does not echo arbitrary reply text in errors.
func DecodeOutput(content string, schema *ai.Schema, dst any) error {
	invalid := fmt.Errorf("invalid %s reply", schema.Name)
	if len(content) > 32<<10 || !utf8.ValidString(content) {
		return invalid
	}
	d := json.NewDecoder(strings.NewReader(content))
	value, err := readOutputValue(d, 0)
	if err != nil {
		return invalid
	}
	if _, err := d.Token(); err != io.EOF {
		return invalid
	}
	if err := jsonschema.Check(schema.DefinitionMap(), value); err != nil {
		return invalid
	}
	return json.Unmarshal([]byte(content), dst)
}

// Read values with encoding/json's tokenizer, stopping before nested objects
// can obscure conflicting keys. Decision schemas are all shallow.
func readOutputValue(d *json.Decoder, depth int) (any, error) {
	if depth > 16 {
		return nil, errors.New("copilot reply is nested too deeply")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name := key.(string) // Token enforces object key syntax
			if _, exists := obj[name]; exists {
				return nil, errors.New("duplicate copilot reply key")
			}
			obj[name], err = readOutputValue(d, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return obj, err
	case json.Delim('['):
		items := []any{}
		for d.More() {
			item, err := readOutputValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := d.Token()
		return items, err
	default:
		return t, nil
	}
}
