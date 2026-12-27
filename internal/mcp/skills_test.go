package mcp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	sdkmcp "github.com/genai-io/sdk-go/pkg/agent/mcp"
)

func TestServerSetMCPSkillsDiscoveryAndIntegrityRetry(t *testing.T) {
	sess := newFakeSession()
	sess.skills = []sdkmcp.Skill{{
		URI: "skill://deploy/release/SKILL.md",
		Frontmatter: sdkmcp.SkillFrontmatter{
			Name:        "release",
			Description: "Standard release workflow",
		},
		Resources: []sdkmcp.SkillResource{
			{URI: "skill://deploy/release/SKILL.md", Digest: "sha256:old", Size: 20},
			{URI: "skill://deploy/release/references/check.md", Digest: "dynamic"},
		},
	}}
	sess.skillBodies = map[string]string{
		"skill://deploy/release/SKILL.md": "Run release checklist.",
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

	// Integrity mismatch still fails closed if refreshed manifest also fails verification.
	sess.skillReadErr = map[string]error{
		"skill://deploy/release/SKILL.md": fmt.Errorf("%w: tampered", sdkmcp.ErrIntegrityMismatch),
	}
	if _, err := set.ReadSkillInstructions(t.Context(), "deploy", skills[0].MCPSkill); !errors.Is(err, sdkmcp.ErrIntegrityMismatch) {
		t.Fatalf("tampered ReadSkillInstructions err = %v, want ErrIntegrityMismatch", err)
	}

	set.Disconnect("deploy")
	if got := set.Skills(); len(got) != 0 {
		t.Fatalf("Skills after disconnect = %+v, want empty", got)
	}
}
