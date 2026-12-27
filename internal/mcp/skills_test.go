package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	sdkmcp "github.com/genai-io/sdk-go/pkg/agent/mcp"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestServerSetMCPSkillsDiscoveryAndVerifiedResourceReads(t *testing.T) {
	const (
		primaryURI = "skill://deploy/release/SKILL.md"
		refURI     = "skill://deploy/release/references/check.md"
	)
	sess := newFakeSession()
	sess.skills = []sdkmcp.Skill{{
		URI: primaryURI,
		Frontmatter: sdkmcp.SkillFrontmatter{
			Name:        "release",
			Description: "Standard release workflow",
		},
		Resources: []sdkmcp.SkillResource{
			{URI: primaryURI, Digest: "sha256:old", Size: 20},
			{URI: refURI, Digest: "sha256:ref", Size: 10},
		},
	}}
	sess.skillBodies = map[string]string{
		primaryURI: "Run release checklist.",
	}
	sess.resourceBodies = map[string][]sdkmcp.ResourceContent{
		refURI: {{URI: refURI, MediaType: "text/markdown", Text: "Checklist!"}},
	}

	set := NewServerSetForTest(map[string]ServerConfig{
		"deploy": {Name: "deploy", Command: "stub"},
	})
	set.newClientForConfig = func(cfg ServerConfig) *Client {
		return &Client{
			config: cfg,
			dial: func(context.Context, func()) (conn, error) {
				return sess, nil
			},
		}
	}

	if err := set.Connect(t.Context(), "deploy"); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !set.HasResources() {
		t.Fatal("HasResources should be true when connected server exposes skill reference resources")
	}
	skills := set.Skills()
	if len(skills) != 1 || skills[0].Server != "deploy" || skills[0].Name != "release" {
		t.Fatalf("Skills = %+v", skills)
	}
	srvList := set.List()
	if len(srvList) != 1 || srvList[0].SkillCount != 1 {
		t.Fatalf("Server.SkillCount = %+v", srvList)
	}

	body, err := set.ReadSkillInstructions(t.Context(), "deploy", skills[0].MCPSkill)
	if err != nil || body != "Run release checklist." {
		t.Fatalf("ReadSkillInstructions = (%q, %v)", body, err)
	}

	// Integrity mismatch MUST fail closed without silently trusting a refreshed manifest.
	sess.skillReadErr = map[string]error{
		primaryURI: fmt.Errorf("%w: tampered", sdkmcp.ErrIntegrityMismatch),
		refURI:     fmt.Errorf("%w: tampered ref", sdkmcp.ErrIntegrityMismatch),
	}
	_, err = set.ReadSkillInstructions(t.Context(), "deploy", skills[0].MCPSkill)
	if !errors.Is(err, sdkmcp.ErrIntegrityMismatch) || !strings.Contains(err.Error(), "reconnect MCP server deploy") {
		t.Fatalf("tampered ReadSkillInstructions err = %v, want ErrIntegrityMismatch with reconnect hint", err)
	}

	// ReadMcpResource must route skill manifest URIs through ReadVerifiedSkillResource.
	resTools := ResourceTools(set)
	if len(resTools) != 2 {
		t.Fatalf("ResourceTools = %d, want 2", len(resTools))
	}
	_, err = resTools[1].Run(t.Context(), ai.ToolCall{
		Name:  ToolReadMcpResource,
		Input: fmt.Sprintf(`{"server":"deploy","uri":%q}`, refURI),
	})
	if !errors.Is(err, sdkmcp.ErrIntegrityMismatch) {
		t.Fatalf("ReadMcpResource on tampered skill ref err = %v, want ErrIntegrityMismatch", err)
	}

	set.Disconnect("deploy")
	if got := set.Skills(); len(got) != 0 {
		t.Fatalf("Skills after disconnect = %+v, want empty", got)
	}
}
