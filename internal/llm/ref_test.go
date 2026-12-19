package llm

import "testing"

func TestParseModelRef(t *testing.T) {
	tests := []struct {
		name    string
		ref     string
		want    ModelRef
		wantErr bool
	}{
		{name: "empty", ref: "", want: ModelRef{Inherit: true}},
		{name: "whitespace", ref: "   ", want: ModelRef{Inherit: true}},
		{name: "inherit", ref: "inherit", want: ModelRef{Inherit: true}},
		{name: "inherit case", ref: "INHERIT", want: ModelRef{Inherit: true}},
		{name: "bare model", ref: "claude-sonnet-4-6", want: ModelRef{ModelID: "claude-sonnet-4-6"}},
		{name: "ollama bare tag", ref: "qwen3:32b", want: ModelRef{ModelID: "qwen3:32b"}},
		{name: "unregistered slash prefix", ref: "xiaomi/mimo-v2-flash", want: ModelRef{ModelID: "xiaomi/mimo-v2-flash"}},
		{name: "provider and model", ref: "ollama/qwen3:32b", want: ModelRef{Provider: Ollama, ModelID: "qwen3:32b"}},
		{name: "provider auth and tag model", ref: "ollama:api_key/qwen3:32b", want: ModelRef{Provider: Ollama, AuthMethod: AuthAPIKey, ModelID: "qwen3:32b"}},
		{name: "openai subscription", ref: "openai:subscription/gpt-5.3-codex", want: ModelRef{Provider: OpenAI, AuthMethod: AuthSubscription, ModelID: "gpt-5.3-codex"}},
		{name: "openai api key", ref: "openai:api_key/gpt-5-mini", want: ModelRef{Provider: OpenAI, AuthMethod: AuthAPIKey, ModelID: "gpt-5-mini"}},
		{name: "google vertex claude", ref: "google:vertex/claude-sonnet-4-6", want: ModelRef{Provider: Google, AuthMethod: AuthVertex, ModelID: "claude-sonnet-4-6"}},
		{name: "google vertex gemini", ref: "google:vertex/gemini-2.5-pro", want: ModelRef{Provider: Google, AuthMethod: AuthVertex, ModelID: "gemini-2.5-pro"}},
		{name: "deprecated anthropic vertex", ref: "anthropic:vertex/claude-sonnet-4-6", want: ModelRef{Provider: Google, AuthMethod: AuthVertex, ModelID: "claude-sonnet-4-6", Deprecated: true}},
		{name: "unknown auth method", ref: "openai:bogus/gpt-5", wantErr: true},
		{name: "missing auth method", ref: "openai:/gpt-5", wantErr: true},
		{name: "missing model id", ref: "openai/", wantErr: true},
		{name: "missing model id with auth", ref: "openai:api_key/", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseModelRef(tc.ref)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseModelRef(%q) = %+v, want error", tc.ref, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseModelRef(%q) error = %v", tc.ref, err)
			}
			if got != tc.want {
				t.Fatalf("ParseModelRef(%q) = %+v, want %+v", tc.ref, got, tc.want)
			}
		})
	}
}

func TestFormatModelRef(t *testing.T) {
	if got := FormatModelRef("", "", "gpt-5"); got != "gpt-5" {
		t.Fatalf("bare = %q", got)
	}
	if got := FormatModelRef(OpenAI, "", "gpt-5"); got != "openai/gpt-5" {
		t.Fatalf("provider/model = %q", got)
	}
	if got := FormatModelRef(OpenAI, AuthSubscription, "gpt-5.3-codex"); got != "openai:subscription/gpt-5.3-codex" {
		t.Fatalf("provider:auth/model = %q", got)
	}
	if got := FormatModelRef(Anthropic, AuthVertex, "claude-sonnet-4-6"); got != "google:vertex/claude-sonnet-4-6" {
		t.Fatalf("normalized vertex = %q", got)
	}
}
