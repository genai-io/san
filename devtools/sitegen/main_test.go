package main

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStripFrontmatter(t *testing.T) {
	in := "---\npackage: foo\nlayer: core\n---\n\n# Title\nBody\n"
	got := stripFrontmatter(in)
	if !strings.HasPrefix(got, "# Title") {
		t.Fatalf("expected frontmatter stripped, got %q", got)
	}
	plain := "# Plain\nHello"
	if stripFrontmatter(plain) != plain {
		t.Fatalf("expected plain markdown untouched")
	}
}

func TestBuildSiteEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	siteDir := filepath.Join(tmp, "site")
	docsDir := filepath.Join(tmp, "docs")
	assetsDir := filepath.Join(tmp, "assets")
	outDir := filepath.Join(tmp, "_site")

	mustWrite(t, filepath.Join(siteDir, "index.html"), `<html><body><a href="https://github.com/genai-io/san/blob/main/docs/guides/demo.md#top">Demo</a></body></html>`)
	mustWrite(t, filepath.Join(siteDir, "style.css"), `body{}`)
	mustWrite(t, filepath.Join(assetsDir, "diagram.png"), "pngdata")
	mustWrite(t, filepath.Join(docsDir, "guides", "demo.md"), "---\nlayer: feature\n---\n\n# Demo Guide\n\nA complete guide to running San in your terminal with minimal overhead.\n\n## Setup\n\nSee [blog](../blogs/post.md) and ![diagram](../../assets/diagram.png).\n")
	mustWrite(t, filepath.Join(docsDir, "blogs", "post.md"), "# First Post\n\nExploring lightweight multi-agent workflows in Go.\n\n## Details\n\nRead the [Chinese version](post.zh.md).\n")
	mustWrite(t, filepath.Join(docsDir, "blogs", "post.zh.md"), "# 第一篇文章\n\n探索原生 Go 的轻量多 Agent 协作工作流。\n\n## 细节\n\n查看[英文版](post.md)。\n")
	mustWrite(t, filepath.Join(docsDir, "blogs", "second.md"), "# Second Post\n\nHow San keeps first-turn harness context around 2.3k tokens.\n")

	err := buildSite(config{
		siteDir:   siteDir,
		docsDir:   docsDir,
		assetsDir: assetsDir,
		outDir:    outDir,
		baseURL:   "https://genai-io.github.io/san/",
		repoURL:   "https://github.com/genai-io/san",
		buildDate: "2026-12-18",
	})
	if err != nil {
		t.Fatalf("buildSite failed: %v", err)
	}

	idxBytes, err := os.ReadFile(filepath.Join(outDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(idxBytes), `href="docs/guides/demo.html#top"`) {
		t.Fatalf("expected static GitHub doc link rewritten, got %s", idxBytes)
	}

	demoBytes, err := os.ReadFile(filepath.Join(outDir, "docs", "guides", "demo.html"))
	if err != nil {
		t.Fatal(err)
	}
	demoHTML := string(demoBytes)
	for _, want := range []string{
		`<title>Demo Guide — San Docs</title>`,
		`href="../blogs/post.html"`,
		`src="../../assets/diagram.png"`,
		`href="#setup"`,
	} {
		if !strings.Contains(demoHTML, want) {
			t.Fatalf("demo.html missing %q", want)
		}
	}

	if _, err := os.Stat(filepath.Join(outDir, "assets", "diagram.png")); err != nil {
		t.Fatalf("expected referenced asset copied: %v", err)
	}

	postBytes, err := os.ReadFile(filepath.Join(outDir, "docs", "blogs", "post.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(postBytes), `hreflang="zh-Hans" href="https://genai-io.github.io/san/docs/blogs/post.zh.html"`) {
		t.Fatalf("expected hreflang pair on bilingual blog post")
	}
	if !strings.Contains(string(postBytes), `href="second.html"`) {
		t.Fatalf("expected next link to second.html on post.html")
	}

	blogHub, err := os.ReadFile(filepath.Join(outDir, "blog.html"))
	if err != nil {
		t.Fatalf("missing blog.html: %v", err)
	}
	if !strings.Contains(string(blogHub), "First Post") || !strings.Contains(string(blogHub), "Second Post") {
		t.Fatalf("blog.html missing post titles")
	}

	llmsFull, err := os.ReadFile(filepath.Join(outDir, "llms-full.txt"))
	if err != nil {
		t.Fatalf("missing llms-full.txt: %v", err)
	}
	if !strings.Contains(string(llmsFull), "Exploring lightweight multi-agent workflows in Go.") {
		t.Fatalf("llms-full.txt missing blog markdown content")
	}

	for _, xmlFile := range []string{"sitemap.xml", "feed.xml", "feed.zh.xml"} {
		data, err := os.ReadFile(filepath.Join(outDir, xmlFile))
		if err != nil {
			t.Fatalf("missing %s: %v", xmlFile, err)
		}
		var v any
		if err := xml.Unmarshal(data, &v); err != nil {
			t.Fatalf("invalid XML in %s: %v", xmlFile, err)
		}
	}

	llms, err := os.ReadFile(filepath.Join(outDir, "llms.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(llms), "https://genai-io.github.io/san/docs/guides/demo.html") {
		t.Fatalf("expected llms.txt to include rendered doc URL")
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
