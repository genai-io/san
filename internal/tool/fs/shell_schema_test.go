package fs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	infrashell "github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/driver/openai/chat"
	"github.com/genai-io/sdk-go/pkg/ai/driver/openai/responses"
)

func TestShellDirectoryHelp(t *testing.T) {
	const help = "Directory changes apply to this command only"
	for _, shell := range []infrashell.Shell{
		{Kind: infrashell.ShellBash, Path: "bash"},
		{Kind: infrashell.ShellZsh, Path: "zsh"},
		{Kind: infrashell.ShellPowerShell, Path: "pwsh"},
		{Kind: infrashell.ShellPowerShell, Path: "powershell"},
	} {
		t.Run(shell.Label(), func(t *testing.T) {
			tool := &ShellTool{shell: shell}
			before := tool.Schema()
			custom := tool.SchemaWithDirectoryHelp(help)
			if !strings.Contains(custom.Description, help) || strings.Contains(custom.Description, "updates the session working directory") {
				t.Fatal("custom directory guidance was not applied")
			}
			if custom.Name != before.Name || !reflect.DeepEqual(custom.Definition, before.Definition) {
				t.Fatal("directory guidance changed the tool contract")
			}
			if after := tool.Schema(); !reflect.DeepEqual(after, before) {
				t.Fatal("custom guidance changed the default schema")
			}
		})
	}
}

// Inspect what reaches a provider, not just the source schema. Optional fields
// must stay nullable even when a strict endpoint requires callers to fill them.
func TestShellSchemaSentToProviders(t *testing.T) {
	for _, protocol := range []struct {
		name string
		new  func(ai.Config) (ai.Driver, error)
		sse  string
	}{
		{"chat", chat.New, "data: {\"id\":\"test\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
		{"responses", responses.New, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"test\",\"status\":\"completed\",\"output\":[]}}\n\n"},
	} {
		for _, shell := range []infrashell.Shell{{Kind: infrashell.ShellBash, Path: "bash"}, {Kind: infrashell.ShellZsh, Path: "zsh"}, {Kind: infrashell.ShellPowerShell, Path: "pwsh"}} {
			t.Run(protocol.name+"/"+string(shell.Kind), func(t *testing.T) {
				captured := make(chan map[string]any, 1)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode provider request: %v", err)
						http.Error(w, "invalid request", http.StatusBadRequest)
						return
					}
					captured <- body
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprint(w, protocol.sse)
				}))
				defer server.Close()
				driver, err := protocol.new(ai.Config{Model: ai.Model{ID: "fixture", BaseURL: server.URL + "/v1"}, APIKey: "local-test-only", HTTPClient: server.Client()})
				if err != nil {
					t.Fatal(err)
				}
				schema := (&ShellTool{shell: shell}).Schema()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				for _, err := range driver.Stream(ctx, &ai.Request{Messages: []ai.Message{ai.UserMessage("Inspect the workspace")}, Tools: []ai.Schema{schema}}) {
					if err != nil {
						t.Fatal(err)
					}
				}
				var body map[string]any
				select {
				case body = <-captured:
				default:
					t.Fatal("provider did not receive the tool schema")
				}
				tools := body["tools"].([]any)
				if len(tools) != 1 {
					t.Fatalf("provider received %d tools", len(tools))
				}
				function := tools[0].(map[string]any)
				if protocol.name == "chat" {
					function = function["function"].(map[string]any)
				}
				if function["name"] != schema.Name {
					t.Fatalf("shell tool renamed in transport: %v", function["name"])
				}
				parameters := function["parameters"].(map[string]any)
				properties := parameters["properties"].(map[string]any)
				if len(properties) != 4 || !reflect.DeepEqual(parameters["required"], []any{"command"}) {
					t.Fatalf("unexpected model arguments: %v", parameters)
				}
				for _, field := range []string{"description", "timeout_ms", "execution_mode"} {
					property := properties[field].(map[string]any)
					if types, ok := property["type"].([]any); !ok || !slices.Contains(types, any("null")) {
						t.Fatalf("optional field %s lost null semantics: %v", field, property)
					}
				}
				mode := properties["execution_mode"].(map[string]any)
				if !reflect.DeepEqual(mode["enum"], []any{shellForeground, shellBackgroundJob, shellBackgroundService, nil}) {
					t.Fatalf("execution modes changed in transport: %v", mode)
				}
				for _, legacy := range []string{"timeout", "run_in_background", "lifetime"} {
					if _, exposed := properties[legacy]; exposed || strings.Contains(schema.Description, legacy+"=") {
						t.Fatalf("legacy argument %s still advertised to the model", legacy)
					}
				}
				for _, hint := range []string{
					"foreground by default", "independent next step", "verify readiness",
					"San exits, not on session changes", "even code 0",
					"other shell state does not", "Read/Edit/Write",
				} {
					if !strings.Contains(schema.Description, hint) {
						t.Errorf("shell guidance lost %q", hint)
					}
				}
			})
		}
	}
}

func TestShellSchemaAdaptsToEnvironmentAndCommands(t *testing.T) {
	const help = "A successful cd updates the session working directory"

	cases := []struct {
		name     string
		shell    infrashell.Shell
		toolName string
		tools    infrashell.DiscoveryTools
		want     []string
		forbid   []string
	}{
		{
			name:     "bash with rg",
			shell:    infrashell.Shell{Kind: infrashell.ShellBash, Path: "/bin/bash"},
			toolName: tool.ToolBash,
			tools:    infrashell.DiscoveryTools{Search: []string{"rg"}, Files: []string{"find", "ls"}, Bounds: []string{"head", "wc"}, HasRipgrep: true},
			want:     []string{"Executes a bash command", "(rg/find/ls); bound large output with head/wc"},
			forbid:   []string{"rg is not on PATH", "zsh -f"},
		},
		{
			name:     "zsh with rg and fd",
			shell:    infrashell.Shell{Kind: infrashell.ShellZsh, Path: "/bin/zsh"},
			toolName: tool.ToolBash,
			tools:    infrashell.DiscoveryTools{Search: []string{"rg"}, Files: []string{"fd", "find", "ls"}, Bounds: []string{"head", "wc"}, HasRipgrep: true},
			want:     []string{"Executes a zsh command", "(rg/fd/find/ls); bound large output with head/wc", "zsh -f"},
			forbid:   []string{"rg is not on PATH"},
		},
		{
			name:     "zsh without rg with grep",
			shell:    infrashell.Shell{Kind: infrashell.ShellZsh, Path: "/bin/zsh"},
			toolName: tool.ToolBash,
			tools:    infrashell.DiscoveryTools{Search: []string{"grep"}, Files: []string{"find", "ls"}, Bounds: []string{"head", "wc"}},
			want:     []string{"Executes a zsh command", "(grep/find/ls; rg is not on PATH); bound large output with head/wc", "zsh -f"},
			forbid:   []string{"(rg/find/ls)"},
		},
		{
			name:     "minimal unix without search or bounds",
			shell:    infrashell.Shell{Kind: infrashell.ShellBash, Path: "/bin/bash"},
			toolName: tool.ToolBash,
			tools:    infrashell.DiscoveryTools{},
			want:     []string{"(rg is not on PATH); keep output bounded"},
			forbid:   []string{"head/wc", "grep"},
		},
		{
			name:     "powershell 5.1 with rg",
			shell:    infrashell.Shell{Kind: infrashell.ShellPowerShell, Path: filepath.Join("C:", "Windows", "System32", "WindowsPowerShell", "v1.0", "powershell.exe")},
			toolName: tool.ToolPowerShell,
			tools:    infrashell.DiscoveryTools{Search: []string{"Select-String", "rg"}, Files: []string{"Get-ChildItem"}, Bounds: []string{"Select-Object -First"}, HasRipgrep: true},
			want:     []string{"Windows PowerShell 5.1", "On 5.1, no && or ||", "(Get-ChildItem/Select-String/rg); limit output with Select-Object -First"},
			forbid:   []string{"rg is not on PATH"},
		},
		{
			name:     "powershell 5.1 without rg",
			shell:    infrashell.Shell{Kind: infrashell.ShellPowerShell, Path: filepath.Join("C:", "Windows", "System32", "WindowsPowerShell", "v1.0", "powershell.exe")},
			toolName: tool.ToolPowerShell,
			tools:    infrashell.DiscoveryTools{Search: []string{"Select-String"}, Files: []string{"Get-ChildItem"}, Bounds: []string{"Select-Object -First"}},
			want:     []string{"Windows PowerShell 5.1", "On 5.1, no && or ||", "(Get-ChildItem/Select-String; rg is not on PATH); limit output with Select-Object -First"},
			forbid:   []string{"Select-String/rg"},
		},
		{
			name:     "pwsh 7 with rg",
			shell:    infrashell.Shell{Kind: infrashell.ShellPowerShell, Path: filepath.Join("C:", "Program Files", "PowerShell", "7", "pwsh.exe")},
			toolName: tool.ToolPowerShell,
			tools:    infrashell.DiscoveryTools{Search: []string{"Select-String", "rg"}, Files: []string{"Get-ChildItem"}, Bounds: []string{"Select-Object -First"}, HasRipgrep: true},
			want:     []string{"PowerShell 7 (pwsh)", "$env:NAME", "(Get-ChildItem/Select-String/rg); limit output with Select-Object -First"},
			forbid:   []string{"On 5.1", "rg is not on PATH"},
		},
		{
			name:     "pwsh 7 without rg",
			shell:    infrashell.Shell{Kind: infrashell.ShellPowerShell, Path: filepath.Join("C:", "Program Files", "PowerShell", "7", "pwsh.exe")},
			toolName: tool.ToolPowerShell,
			tools:    infrashell.DiscoveryTools{Search: []string{"Select-String"}, Files: []string{"Get-ChildItem"}, Bounds: []string{"Select-Object -First"}},
			want:     []string{"PowerShell 7 (pwsh)", "$env:NAME", "(Get-ChildItem/Select-String; rg is not on PATH); limit output with Select-Object -First"},
			forbid:   []string{"On 5.1", "Select-String/rg"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatShellDescription(tc.shell, tc.toolName, help, tc.tools)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("description missing %q:\n%s", w, got)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(got, f) {
					t.Errorf("description unexpectedly contains %q:\n%s", f, got)
				}
			}
		})
	}
}

func TestShellSchemaReflectsInheritedPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE")
	}
	writeStubs := func(dir string, names ...string) {
		t.Helper()
		for _, name := range names {
			if runtime.GOOS == "windows" {
				name += ".exe"
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	zsh := &ShellTool{shell: infrashell.Shell{Kind: infrashell.ShellZsh, Path: "/bin/zsh"}}
	withoutRG := t.TempDir()
	writeStubs(withoutRG, "grep", "find", "ls", "head", "wc")
	t.Setenv("PATH", withoutRG)
	if desc := zsh.Schema().Description; !strings.Contains(desc, "(grep/find/ls; rg is not on PATH); bound large output with head/wc") {
		t.Fatalf("expected grep fallback when rg is absent from PATH:\n%s", desc)
	}

	withRG := t.TempDir()
	writeStubs(withRG, "rg", "fd", "find", "ls", "head")
	t.Setenv("PATH", withRG)
	if desc := zsh.Schema().Description; !strings.Contains(desc, "(rg/fd/find/ls); bound large output with head.") {
		t.Fatalf("expected dynamically detected tools from PATH:\n%s", desc)
	}
}
