package core

import "testing"

func TestEstimateToolSchemaTokens(t *testing.T) {
	small := ToolSchema{
		Name:        "mcp__codegraph__codegraph_explore",
		Description: "Explore symbols and call paths in the indexed repository.",
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Symbol or question"},
			},
			"required": []string{"query"},
		},
	}
	large := ToolSchema{
		Name:        "mcp__github__create_pull_request",
		Description: "Create a new pull request in a GitHub repository with optional reviewers, labels, draft mode, and maintainer permissions.",
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"owner":                 map[string]any{"type": "string", "description": "Repository owner login"},
				"repo":                  map[string]any{"type": "string", "description": "Repository name"},
				"title":                 map[string]any{"type": "string", "description": "Pull request title"},
				"head":                  map[string]any{"type": "string", "description": "Source branch name"},
				"base":                  map[string]any{"type": "string", "description": "Target branch name"},
				"body":                  map[string]any{"type": "string", "description": "Markdown description"},
				"draft":                 map[string]any{"type": "boolean", "description": "Create as draft PR"},
				"maintainer_can_modify": map[string]any{"type": "boolean", "description": "Allow maintainers to edit"},
			},
			"required": []string{"owner", "repo", "title", "head", "base"},
		},
	}

	smallTok := EstimateToolSchemaTokens(small)
	largeTok := EstimateToolSchemaTokens(large)

	if smallTok < 60 || smallTok > 160 {
		t.Fatalf("small schema estimate = %d, want realistic range [60, 160]", smallTok)
	}
	if largeTok <= smallTok*2 {
		t.Fatalf("large schema (%d) should exceed 2x small schema (%d)", largeTok, smallTok)
	}
	if EstimateToolSchemaTokens(small) != smallTok {
		t.Fatal("EstimateToolSchemaTokens is not deterministic")
	}

	cjk := ToolSchema{
		Name:        "mcp__docs__search",
		Description: "按关键词检索中文技术文档并返回相关段落摘要",
		Definition:  map[string]any{"type": "object", "properties": map[string]any{}},
	}
	if got := EstimateToolSchemaTokens(cjk); got < 50 {
		t.Fatalf("CJK schema estimate = %d, want >= 50", got)
	}
}
