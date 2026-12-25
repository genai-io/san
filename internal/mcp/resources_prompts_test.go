package mcp

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	sdkmcp "github.com/genai-io/sdk-go/pkg/agent/mcp"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestServerSetResourcesAndPrompts(t *testing.T) {
	session := newFakeSession()
	session.resources = []sdkmcp.Resource{
		{URI: "onto://schema", Name: "schema", Description: "Ontology schema", MediaType: "application/json"},
	}
	session.resourceTemplates = []sdkmcp.ResourceTemplate{
		{URITemplate: "onto://subgraph/{+nodeId}", Name: "subgraph", MediaType: "text/plain"},
	}
	session.resourceBodies = map[string][]sdkmcp.ResourceContent{
		"onto://schema": {
			{URI: "onto://schema", MediaType: "application/json", Text: `{"layers":{"cognitive_ontology":["entity","claim"]}}`},
		},
		"file:///report.pdf": {
			{URI: "file:///report.pdf", MediaType: "application/pdf", Blob: []byte("%PDF-1.7")},
		},
	}
	session.prompts = []sdkmcp.Prompt{
		{
			Name:        "skill_churn-recovery",
			Description: "Recover declining retention",
			Arguments: []sdkmcp.PromptArgument{
				{Name: "region", Description: "Target region", Required: true},
			},
		},
	}
	session.promptResults = map[string]*sdkmcp.PromptResult{
		"skill_churn-recovery": {
			Description: "Repeat Purchase Recovery SOP",
			Messages: []sdkmcp.PromptMessage{
				{Role: ai.RoleUser, Content: ai.Content{ai.TextBlock("Run recovery SOP for east-china")}},
			},
		},
	}

	set, err := NewServerSet(t.TempDir())
	if err != nil {
		t.Fatalf("NewServerSet: %v", err)
	}
	cfg := ServerConfig{Name: "ontomcp", Command: "ontomcp"}
	client := connectedClient(t, cfg, session)
	set.mu.Lock()
	set.configs["ontomcp"] = cfg
	set.clients["ontomcp"] = client
	set.mu.Unlock()

	// 1. ServerSet.ToolSchemas stays 100% pure (only real MCP server tools; no fake mcp__resources__/mcp__prompts__ entries)
	if got := set.ToolSchemas(); len(got) != 0 {
		t.Fatalf("ToolSchemas() should not synthesize fake server tools; got %+v", got)
	}

	// 2. Programmatic Resources / ResourceTemplates / Prompts APIs
	if got := set.Resources(); len(got) != 1 || got[0].URI != "onto://schema" {
		t.Fatalf("Resources() = %+v", got)
	}
	if got := set.ResourceTemplates(); len(got) != 1 || got[0].URITemplate != "onto://subgraph/{+nodeId}" {
		t.Fatalf("ResourceTemplates() = %+v", got)
	}
	if got := set.Prompts(); len(got) != 1 || got[0].Name != "skill_churn-recovery" {
		t.Fatalf("Prompts() = %+v", got)
	}
	if promptRes, err := set.GetPrompt(context.Background(), "ontomcp", "skill_churn-recovery", map[string]string{"region": "east-china"}); err != nil {
		t.Fatalf("GetPrompt failed: %v", err)
	} else if got := RenderPromptMessages(promptRes); !strings.Contains(got, "east-china") {
		t.Fatalf("unexpected rendered prompt: %s", got)
	}

	// 3. Host-level MCP Resource tools (ListMcpResources & ReadMcpResource) are exposed via AsCoreTools
	//    and Prompts are NOT injected as model tools (user-controlled slash commands per MCP spec).
	coreTools := AsCoreTools(set.ToolSchemas(), set)
	toolByName := map[string]core.Tool{}
	for _, ct := range coreTools {
		toolByName[ct.Schema().Name] = ct
	}
	if len(toolByName) != 2 || toolByName[ToolListMcpResources] == nil || toolByName[ToolReadMcpResource] == nil {
		t.Fatalf("expected only ListMcpResources & ReadMcpResource, got %v", toolByName)
	}

	listRes, err := toolByName[ToolListMcpResources].Run(context.Background(), ai.ToolCall{
		ID:    "list-1",
		Name:  ToolListMcpResources,
		Input: `{"server":"ontomcp"}`,
	})
	if err != nil {
		t.Fatalf("ListMcpResources failed: %v", err)
	}
	if !strings.Contains(listRes.Content.Text(), "onto://schema") || !strings.Contains(listRes.Content.Text(), "onto://subgraph/{+nodeId}") {
		t.Fatalf("unexpected ListMcpResources output: %s", listRes.Content.Text())
	}

	readRes, err := toolByName[ToolReadMcpResource].Run(context.Background(), ai.ToolCall{
		ID:    "read-1",
		Name:  ToolReadMcpResource,
		Input: `{"server":"ontomcp","uri":"onto://schema"}`,
	})
	if err != nil {
		t.Fatalf("ReadMcpResource failed: %v", err)
	}
	if !strings.Contains(readRes.Content.Text(), "cognitive_ontology") {
		t.Fatalf("unexpected resource body: %s", readRes.Content.Text())
	}

	// Binary non-image blob is reported descriptively rather than silently dropped
	binRes, err := toolByName[ToolReadMcpResource].Run(context.Background(), ai.ToolCall{
		ID:    "read-bin",
		Name:  ToolReadMcpResource,
		Input: `{"server":"ontomcp","uri":"file:///report.pdf"}`,
	})
	if err != nil {
		t.Fatalf("binary ReadMcpResource failed: %v", err)
	}
	if !strings.Contains(binRes.Content.Text(), "application/pdf") || !strings.Contains(binRes.Content.Text(), "8 bytes") {
		t.Fatalf("unexpected binary resource output: %s", binRes.Content.Text())
	}

	// ReconcileTools adds resource tools on connect and cleanly removes them on disconnect
	liveTools := core.NewTools()
	ReconcileTools(liveTools, AsCoreTools(set.ToolSchemas(), set), nil)
	if len(liveTools.Schemas()) != 2 {
		t.Fatalf("expected 2 reconciled resource tools, got %d", len(liveTools.Schemas()))
	}
	_ = client.Disconnect()
	ReconcileTools(liveTools, AsCoreTools(set.ToolSchemas(), set), nil)
	if len(liveTools.Schemas()) != 0 {
		t.Fatalf("expected resource tools removed after disconnect, got %+v", liveTools.Schemas())
	}

	// Unknown server returns clean error
	if _, err := set.ReadResource(context.Background(), "missing-server", "onto://schema"); err == nil {
		t.Fatal("expected error reading from unknown server")
	}
	if _, err := set.GetPrompt(context.Background(), "missing-server", "review", nil); err == nil {
		t.Fatal("expected error getting prompt from unknown server")
	}

	// Server with no resources adds zero host resource tools
	emptySet, err := NewServerSet(t.TempDir())
	if err != nil {
		t.Fatalf("NewServerSet(empty): %v", err)
	}
	emptyClient := connectedClient(t, ServerConfig{Name: "plain", Command: "plain"}, newFakeSession())
	emptySet.mu.Lock()
	emptySet.clients["plain"] = emptyClient
	emptySet.mu.Unlock()
	if got := AsCoreTools(emptySet.ToolSchemas(), emptySet); len(got) != 0 {
		t.Fatalf("expected 0 tools for server without resources, got %d", len(got))
	}
}

// TestOntoMCPResourcesAndPromptsIntegration performs a live stdio round-trip between
// San's MCP ServerSet and the real `ontomcp` binary across Tools, Resources, and Prompts.
func TestOntoMCPResourcesAndPromptsIntegration(t *testing.T) {
	ontomcpBin, err := exec.LookPath("ontomcp")
	if err != nil {
		t.Skip("ontomcp binary not found in PATH; skipping live integration test")
	}

	dbPath := filepath.Join(t.TempDir(), "demo.db")
	seedCmd := exec.CommandContext(t.Context(), ontomcpBin, "demo", "--db", dbPath)
	if out, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("ontomcp demo failed: %v\n%s", err, string(out))
	}

	set, err := NewServerSet(t.TempDir())
	if err != nil {
		t.Fatalf("NewServerSet: %v", err)
	}
	cfg := ServerConfig{
		Name:    "ontomcp",
		Command: ontomcpBin,
		Args:    []string{"mcp", "--db", dbPath},
	}
	client := NewClient(cfg)
	if err := client.Connect(t.Context()); err != nil {
		t.Fatalf("Connect(ontomcp): %v", err)
	}
	t.Cleanup(func() { _ = client.Disconnect() })

	set.mu.Lock()
	set.configs["ontomcp"] = cfg
	set.clients["ontomcp"] = client
	set.mu.Unlock()

	coreTools := AsCoreTools(set.ToolSchemas(), set)
	byName := map[string]core.Tool{}
	for _, ct := range coreTools {
		byName[ct.Schema().Name] = ct
	}

	// 1. Model-controlled MCP TOOLS: onto_find (staleness guard + missing-term coverage + skill discovery)
	findTool := byName["mcp__ontomcp__onto_find"]
	if findTool == nil {
		t.Fatalf("expected mcp__ontomcp__onto_find in AsCoreTools, got %v", byName)
	}
	findRes, err := findTool.Run(t.Context(), ai.ToolCall{
		ID:    "find-1",
		Name:  "mcp__ontomcp__onto_find",
		Input: `{"query":"delay compensation SLA","terms":["policy:delay-compensation","ROAS"]}`,
	})
	if err != nil {
		t.Fatalf("onto_find failed: %v", err)
	}
	findText := findRes.Content.Text()
	if !strings.Contains(findText, "claim:sla-2026") || strings.Contains(findText, `"id": "claim:sla-2024"`) {
		t.Fatalf("expected claim:sla-2026 without claim:sla-2024, got:\n%s", findText)
	}
	if !strings.Contains(findText, "ROAS") {
		t.Fatalf("expected missing-term guard for ROAS, got:\n%s", findText)
	}

	// 2. Application-controlled MCP RESOURCES via host tools: ListMcpResources + ReadMcpResource
	listTool := byName[ToolListMcpResources]
	readTool := byName[ToolReadMcpResource]
	if listTool == nil || readTool == nil {
		t.Fatalf("expected host resource tools ListMcpResources & ReadMcpResource")
	}
	listOut, err := listTool.Run(t.Context(), ai.ToolCall{
		ID:    "res-list",
		Name:  ToolListMcpResources,
		Input: `{"server":"ontomcp"}`,
	})
	if err != nil {
		t.Fatalf("ListMcpResources failed: %v", err)
	}
	if !strings.Contains(listOut.Content.Text(), "onto://schema") {
		t.Fatalf("expected onto://schema in resource list, got:\n%s", listOut.Content.Text())
	}

	schemaOut, err := readTool.Run(t.Context(), ai.ToolCall{
		ID:    "res-schema",
		Name:  ToolReadMcpResource,
		Input: `{"server":"ontomcp","uri":"onto://schema"}`,
	})
	if err != nil {
		t.Fatalf("ReadMcpResource(onto://schema) failed: %v", err)
	}
	var schemaMap map[string]any
	if err := json.Unmarshal([]byte(schemaOut.Content.Text()), &schemaMap); err != nil {
		t.Fatalf("onto://schema was not valid JSON: %v", err)
	}

	subOut, err := readTool.Run(t.Context(), ai.ToolCall{
		ID:    "res-sub",
		Name:  ToolReadMcpResource,
		Input: `{"server":"ontomcp","uri":"onto://subgraph/claim:cache-cold-start"}`,
	})
	if err != nil {
		t.Fatalf("ReadMcpResource(onto://subgraph/...) failed: %v", err)
	}
	if !strings.Contains(subOut.Content.Text(), "--[semantic: causes]-->") {
		t.Fatalf("expected semantic causal edge in subgraph resource, got:\n%s", subOut.Content.Text())
	}

	// 3. User-controlled MCP PROMPTS via ServerSet.Prompts + GetPrompt (wired to /mcp__<server>__<prompt>)
	prompts := set.Prompts()
	var sawSkill, sawBuild bool
	for _, p := range prompts {
		if p.Name == "skill_churn-recovery" {
			sawSkill = true
		}
		if p.Name == "build_ontology" {
			sawBuild = true
		}
	}
	if !sawSkill || !sawBuild {
		t.Fatalf("expected skill_churn-recovery and build_ontology in Prompts(), got %+v", prompts)
	}

	promptRes, err := set.GetPrompt(t.Context(), "ontomcp", "skill_churn-recovery", map[string]string{"region": "east-china"})
	if err != nil {
		t.Fatalf("GetPrompt failed: %v", err)
	}
	promptBody := RenderPromptMessages(promptRes)
	if !strings.Contains(promptBody, "Repeat Purchase Recovery SOP") || !strings.Contains(promptBody, "east-china") {
		t.Fatalf("unexpected skill prompt output:\n%s", promptBody)
	}
}
