package recap

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestInstructions(t *testing.T) {
	base := Instructions("", "")
	if strings.Contains(base, "already sees") || strings.Contains(base, "AutoPilot") {
		t.Fatalf("unexpected context in bare prompt: %s", base)
	}
	got := Instructions("approval needed", "ship the release")
	if !strings.HasSuffix(got, "don't repeat them: approval needed.\nThe overall goal is AutoPilot's mission: ship the release\n</system-reminder>") {
		t.Fatalf("missing recap context: %s", got)
	}
}

func TestGenerate(t *testing.T) {
	failure := errors.New("completion failed")
	for _, wantErr := range []error{nil, failure} {
		text, err := Generate(t.Context(), func(context.Context) (ai.Response, error) {
			return ai.Response{Content: ai.TextContent("  next action\n")}, wantErr
		})
		if text != "next action" || err != wantErr {
			t.Fatalf("Generate returned (%q, %v), want (%q, %v)", text, err, "next action", wantErr)
		}
	}
}

func TestParseDiagnostic(t *testing.T) {
	raw := "```json\n{\"summary\":\"Tests failed\",\"root_cause\":\"Missing REDIS_URL\",\"next_action\":\"Mock Redis\",\"next_prompt\":\"Use miniredis\"}\n```"
	d, ok := ParseDiagnostic(raw)
	if !ok {
		t.Fatal("expected ParseDiagnostic to succeed")
	}
	if d.Summary != "Tests failed" || d.RootCause != "Missing REDIS_URL" || d.NextAction != "Mock Redis" || d.NextPrompt != "Use miniredis" {
		t.Fatalf("unexpected Diagnostic: %+v", d)
	}
	if _, ok := ParseDiagnostic(`{"summary":""}`); ok {
		t.Fatal("empty summary should fail")
	}
	instr := DiagnosticInstructions("1 failed", "ship v1", "error")
	if !strings.Contains(instr, "root_cause") || !strings.Contains(instr, "Focus on why the last turn failed") {
		t.Fatalf("unexpected DiagnosticInstructions: %q", instr)
	}
}
