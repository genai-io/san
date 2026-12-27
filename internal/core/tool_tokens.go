package core

import (
	"encoding/json"
	"math"
	"unicode/utf8"
)

const (
	toolSchemaFrameTokens = 24
	jsonASCIIPerToken     = 3.1
	jsonNonASCIIPerRune   = 1.5
)

// EstimateToolSchemaTokens estimates the wire token cost of a tool schema.
// JSON schemas tokenize more densely than English prose (~3.1 ASCII bytes/token)
// and carry per-tool provider framing overhead.
func EstimateToolSchemaTokens(schema ToolSchema) int {
	encoded, err := json.Marshal(schema)
	if err != nil {
		encoded = []byte(schema.Name + schema.Description)
	}
	return EstimateJSONTokens(encoded) + toolSchemaFrameTokens
}

// EstimateJSONTokens estimates tokens for compact JSON payloads.
func EstimateJSONTokens(raw []byte) int {
	if len(raw) == 0 {
		return 0
	}
	asciiBytes := 0
	nonASCIIRunes := 0
	for i := 0; i < len(raw); {
		if raw[i] < utf8.RuneSelf {
			asciiBytes++
			i++
			continue
		}
		_, size := utf8.DecodeRune(raw[i:])
		nonASCIIRunes++
		i += size
	}
	tokens := float64(asciiBytes)/jsonASCIIPerToken + float64(nonASCIIRunes)*jsonNonASCIIPerRune
	return max(1, int(math.Ceil(tokens)))
}
