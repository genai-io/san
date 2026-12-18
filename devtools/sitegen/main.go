package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"html"
	"html/template"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
)

type config struct {
	siteDir   string
	docsDir   string
	assetsDir string
	outDir    string
	baseURL   string
	repoURL   string
	buildDate string
}

type docPage struct {
	relMD       string
	relHTML     string
	section     string
	lang        string
	title       string
	description string
	rawMD       string
	bodyHTML    string
	toc         []tocItem
	enURL       string
	zhURL       string
	peerRel     string
	lastMod     string
	prevHref    string
	prevTitle   string
	nextHref    string
	nextTitle   string
}

type tocItem struct {
	Level int
	ID    string
	Text  string
}

type crumb struct {
	Name string
	Href string
	URL  string
}

type sitemapURL struct {
	Loc     string
	LastMod string
	EnHref  string
	ZhHref  string
	DefHref string
}

var (
	reHeading       = regexp.MustCompile(`<h([23])\s+id="([^"]+)">(.*?)</h[23]>`)
	reHTMLTag       = regexp.MustCompile(`<[^>]+>`)
	reAttrHref      = regexp.MustCompile(`href="([^"]+)"`)
	reAttrSrc       = regexp.MustCompile(`src="([^"]+)"`)
	reMDLink        = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reInlineCode    = regexp.MustCompile("`([^`]+)`")
	reEmphasis      = regexp.MustCompile(`[*_~]+`)
	reWhitespace    = regexp.MustCompile(`\s+`)
	reGHDocBlobLink = regexp.MustCompile(`https://github\.com/genai-io/san/blob/main/docs/([^"#]+\.md)(#[^"]*)?`)
)

func main() {
	cfg := config{
		buildDate: time.Now().UTC().Format("2006-01-02"),
	}
	flag.StringVar(&cfg.siteDir, "site", "site", "source static site directory")
	flag.StringVar(&cfg.docsDir, "docs", "docs", "source markdown docs directory")
	flag.StringVar(&cfg.assetsDir, "assets", "assets", "source repo assets directory")
	flag.StringVar(&cfg.outDir, "out", "_site", "output directory for built site")
	flag.StringVar(&cfg.baseURL, "base-url", "https://genai-io.github.io/san/", "public website base URL")
	flag.StringVar(&cfg.repoURL, "repo-url", "https://github.com/genai-io/san", "GitHub repository URL")
	flag.Parse()

	if !strings.HasSuffix(cfg.baseURL, "/") {
		cfg.baseURL += "/"
	}
	cfg.repoURL = strings.TrimSuffix(cfg.repoURL, "/")

	if err := buildSite(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "sitegen:", err)
		os.Exit(1)
	}
}

func buildSite(cfg config) error {
	if err := os.RemoveAll(cfg.outDir); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.outDir, 0o755); err != nil {
		return err
	}

	docs, docSet, err := loadDocs(cfg)
	if err != nil {
		return err
	}

	if err := copySiteDir(cfg, docSet); err != nil {
		return err
	}
	if err := copyDocStaticAssets(cfg); err != nil {
		return err
	}

	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
	)

	tmpl, err := template.New("doc").Parse(docTemplate)
	if err != nil {
		return err
	}
	blogTmpl, err := template.New("blog").Parse(blogTemplate)
	if err != nil {
		return err
	}

	gitDates := loadGitLastMod(cfg.siteDir, cfg.docsDir)
	copiedAssets := make(map[string]bool)
	for i := range docs {
		d := &docs[i]
		raw, err := os.ReadFile(filepath.Join(cfg.docsDir, filepath.FromSlash(d.relMD)))
		if err != nil {
			return err
		}
		content := stripFrontmatter(string(raw))
		d.rawMD = content
		d.title = extractTitle(content, d.relMD)
		d.description = extractDescription(content, d.title, d.lang)
		d.lastMod = lookupLastMod(gitDates, "docs/"+d.relMD, cfg.buildDate)

		var buf bytes.Buffer
		if err := md.Convert([]byte(content), &buf); err != nil {
			return fmt.Errorf("render %s: %w", d.relMD, err)
		}

		rendered := buf.String()
		rendered = rewriteDocLinks(rendered, d.relMD, docSet, cfg)
		rendered, err = rewriteDocImages(rendered, d.relMD, cfg, copiedAssets)
		if err != nil {
			return err
		}
		d.bodyHTML = rendered
		d.toc = extractTOC(rendered)
	}

	linkPrevNext(docs)
	for i := range docs {
		if err := writeDocPage(cfg, tmpl, docs[i]); err != nil {
			return err
		}
	}

	if err := writeBlogHubs(cfg, blogTmpl, docs); err != nil {
		return err
	}
	if err := writeSitemap(cfg, docs, gitDates); err != nil {
		return err
	}
	if err := writeFeeds(cfg, docs); err != nil {
		return err
	}
	if err := writeLLMsTxt(cfg, docs); err != nil {
		return err
	}
	if err := writeLLMsFullTxt(cfg, docs); err != nil {
		return err
	}
	return nil
}

func loadDocs(cfg config) ([]docPage, map[string]bool, error) {
	var relFiles []string
	err := filepath.WalkDir(cfg.docsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(cfg.docsDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !strings.HasSuffix(rel, ".md") || rel == "packages/TEMPLATE.md" {
			return nil
		}
		relFiles = append(relFiles, rel)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(relFiles)

	docSet := make(map[string]bool, len(relFiles))
	for _, f := range relFiles {
		docSet[f] = true
	}

	pages := make([]docPage, 0, len(relFiles))
	for _, rel := range relFiles {
		isZh := strings.HasSuffix(rel, ".zh.md")
		lang := "en"
		if isZh {
			lang = "zh"
		}
		relHTML := "docs/" + strings.TrimSuffix(rel, ".md") + ".html"
		sec := ""
		if idx := strings.IndexByte(rel, '/'); idx > 0 {
			sec = rel[:idx]
		}

		p := docPage{
			relMD:   rel,
			relHTML: relHTML,
			section: sec,
			lang:    lang,
		}
		if isZh {
			enMD := strings.TrimSuffix(rel, ".zh.md") + ".md"
			if docSet[enMD] {
				p.enURL = cfg.baseURL + "docs/" + strings.TrimSuffix(enMD, ".md") + ".html"
				p.zhURL = cfg.baseURL + relHTML
				p.peerRel = path.Base(strings.TrimSuffix(enMD, ".md") + ".html")
			}
		} else {
			zhMD := strings.TrimSuffix(rel, ".md") + ".zh.md"
			if docSet[zhMD] {
				p.enURL = cfg.baseURL + relHTML
				p.zhURL = cfg.baseURL + "docs/" + strings.TrimSuffix(zhMD, ".md") + ".html"
				p.peerRel = path.Base(strings.TrimSuffix(zhMD, ".md") + ".html")
			}
		}
		pages = append(pages, p)
	}
	return pages, docSet, nil
}

func copySiteDir(cfg config, docSet map[string]bool) error {
	return filepath.WalkDir(cfg.siteDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(cfg.siteDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		dst := filepath.Join(cfg.outDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if strings.HasSuffix(rel, ".html") {
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rewritten := rewriteStaticSiteLinks(string(raw), docSet)
			return os.WriteFile(dst, []byte(rewritten), 0o644)
		}
		return copyFile(p, dst)
	})
}

func copyDocStaticAssets(cfg config) error {
	return filepath.WalkDir(cfg.docsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(cfg.docsDir, p)
		if err != nil {
			return err
		}
		if strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, ".go") {
			return nil
		}
		dst := filepath.Join(cfg.outDir, "docs", rel)
		return copyFile(p, dst)
	})
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func rewriteStaticSiteLinks(content string, docSet map[string]bool) string {
	return reGHDocBlobLink.ReplaceAllStringFunc(content, func(match string) string {
		parts := reGHDocBlobLink.FindStringSubmatch(match)
		if len(parts) < 2 || !docSet[parts[1]] {
			return match
		}
		frag := ""
		if len(parts) > 2 {
			frag = parts[2]
		}
		return "docs/" + strings.TrimSuffix(parts[1], ".md") + ".html" + frag
	})
}

func rewriteDocLinks(rendered, relMD string, docSet map[string]bool, cfg config) string {
	docDir := path.Dir(relMD)
	if docDir == "." {
		docDir = ""
	}
	return reAttrHref.ReplaceAllStringFunc(rendered, func(match string) string {
		sub := reAttrHref.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		href := sub[1]
		if href == "" || strings.HasPrefix(href, "#") ||
			strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") ||
			strings.HasPrefix(href, "mailto:") || strings.HasPrefix(href, "javascript:") {
			return match
		}
		linkPath, frag := href, ""
		if i := strings.IndexByte(href, '#'); i >= 0 {
			linkPath = href[:i]
			frag = href[i:]
		}
		if linkPath == "" {
			return match
		}

		resolved := path.Clean(path.Join(docDir, linkPath))
		if !strings.HasPrefix(resolved, "..") {
			if strings.HasSuffix(resolved, ".md") && docSet[resolved] {
				relTarget := relPath(docDir, strings.TrimSuffix(resolved, ".md")+".html")
				return `href="` + relTarget + frag + `"`
			}
			idxMD := path.Join(resolved, "index.md")
			if docSet[idxMD] {
				relTarget := relPath(docDir, path.Join(resolved, "index.html"))
				return `href="` + relTarget + frag + `"`
			}
			return `href="` + cfg.repoURL + "/blob/main/docs/" + resolved + frag + `"`
		}

		repoRel := path.Clean(path.Join("docs", docDir, linkPath))
		if strings.HasPrefix(repoRel, "..") {
			return match
		}
		kind := "blob"
		if info, err := os.Stat(filepath.FromSlash(repoRel)); err == nil && info.IsDir() {
			kind = "tree"
		}
		return `href="` + cfg.repoURL + "/" + kind + "/main/" + repoRel + frag + `"`
	})
}

func rewriteDocImages(rendered, relMD string, cfg config, copied map[string]bool) (string, error) {
	docDir := path.Dir(relMD)
	if docDir == "." {
		docDir = ""
	}
	rootPrefix := siteRootPrefix("docs/" + relMD)
	var firstErr error
	out := reAttrSrc.ReplaceAllStringFunc(rendered, func(match string) string {
		sub := reAttrSrc.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		src := sub[1]
		if src == "" || strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "data:") {
			return match
		}
		repoRel := path.Clean(path.Join("docs", docDir, src))
		if strings.HasPrefix(repoRel, "assets/") {
			assetName := strings.TrimPrefix(repoRel, "assets/")
			srcFile := filepath.Join(cfg.assetsDir, filepath.FromSlash(assetName))
			if _, err := os.Stat(srcFile); err == nil {
				if !copied[assetName] {
					dstFile := filepath.Join(cfg.outDir, "assets", filepath.FromSlash(assetName))
					if err := copyFile(srcFile, dstFile); err != nil && firstErr == nil {
						firstErr = err
					}
					copied[assetName] = true
				}
				return `src="` + rootPrefix + "assets/" + assetName + `"`
			}
		}
		return match
	})
	return out, firstErr
}

func relPath(fromDir, toPath string) string {
	if fromDir == "" {
		return toPath
	}
	rel, err := filepath.Rel(filepath.FromSlash(fromDir), filepath.FromSlash(toPath))
	if err != nil {
		return toPath
	}
	return filepath.ToSlash(rel)
}

func siteRootPrefix(relOut string) string {
	depth := strings.Count(relOut, "/")
	return strings.Repeat("../", depth)
}

func stripFrontmatter(s string) string {
	if !strings.HasPrefix(s, "---\n") && !strings.HasPrefix(s, "---\r\n") {
		return s
	}
	rest := s[4:]
	if strings.HasPrefix(s, "---\r\n") {
		rest = s[5:]
	}
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		return strings.TrimLeft(rest[idx+5:], "\r\n")
	}
	idx = strings.Index(rest, "\r\n---\r\n")
	if idx >= 0 {
		return strings.TrimLeft(rest[idx+7:], "\r\n")
	}
	return s
}

func extractTitle(md, relMD string) string {
	inFence := false
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			return cleanInlineMD(strings.TrimSpace(trimmed[2:]))
		}
	}
	base := strings.TrimSuffix(strings.TrimSuffix(path.Base(relMD), ".zh.md"), ".md")
	return strings.ReplaceAll(base, "-", " ")
}

func extractDescription(md, title, lang string) string {
	inFence := false
	var para []string
	flush := func() string {
		if len(para) == 0 {
			return ""
		}
		text := cleanInlineMD(strings.Join(para, " "))
		para = nil
		return text
	}
	for _, rawLine := range strings.Split(md, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "```") {
			if candidate := flush(); utf8.RuneCountInString(candidate) >= 36 {
				return truncateRunes(candidate, 158)
			}
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if line == "" {
			if candidate := flush(); utf8.RuneCountInString(candidate) >= 36 {
				return truncateRunes(candidate, 158)
			}
			continue
		}
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "|") ||
			strings.HasPrefix(line, "![") || strings.HasPrefix(line, "---") ||
			strings.HasPrefix(line, "<") || strings.HasPrefix(line, "- ") ||
			strings.HasPrefix(line, "* ") {
			if candidate := flush(); utf8.RuneCountInString(candidate) >= 36 {
				return truncateRunes(candidate, 158)
			}
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, ")") && !strings.Contains(line, " — ") && (len(line) < 90 || strings.Contains(line, " · ")) {
			continue
		}
		if isMetaBoilerplate(line) {
			if candidate := flush(); len(candidate) >= 40 {
				return truncateRunes(candidate, 158)
			}
			continue
		}
		para = append(para, strings.TrimPrefix(line, "> "))
	}
	if candidate := flush(); len(candidate) >= 32 {
		return truncateRunes(candidate, 158)
	}
	if lang == "zh" {
		return fmt.Sprintf("%s — San 开源终端 AI Coding Agent 文档。", title)
	}
	return fmt.Sprintf("%s — Documentation for San, the open-source AI terminal coding agent in Go.", title)
}

func isMetaBoilerplate(line string) bool {
	cleaned := cleanInlineMD(strings.TrimPrefix(line, "> "))
	for _, prefix := range []string{
		"English version:", "中文版本：", "中文版：", "英文版：",
		"Companion:", "姊妹篇：",
		"Layer:", "Accepted —", "For ideas that haven't shipped",
		"尚未上线的想法",
	} {
		if strings.HasPrefix(cleaned, prefix) {
			return true
		}
	}
	return strings.HasSuffix(cleaned, ":") && utf8.RuneCountInString(cleaned) < 50
}

func cleanInlineMD(s string) string {
	s = reMDLink.ReplaceAllString(s, "$1")
	s = reInlineCode.ReplaceAllString(s, "$1")
	s = reEmphasis.ReplaceAllString(s, "")
	s = reHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(reWhitespace.ReplaceAllString(s, " "))
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	cut := string(runes[:max-1])
	if i := strings.LastIndexAny(cut, " ，。；,;"); i > len(cut)*2/3 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:-") + "…"
}

func extractTOC(rendered string) []tocItem {
	matches := reHeading.FindAllStringSubmatch(rendered, -1)
	items := make([]tocItem, 0, len(matches))
	for _, m := range matches {
		level := 2
		if m[1] == "3" {
			level = 3
		}
		text := strings.TrimSpace(html.UnescapeString(reHTMLTag.ReplaceAllString(m[3], "")))
		if text == "" {
			continue
		}
		items = append(items, tocItem{Level: level, ID: m[2], Text: text})
	}
	return items
}

func sectionLabel(sec, lang string) string {
	if lang == "zh" {
		switch sec {
		case "blogs":
			return "功能博客"
		case "guides":
			return "指南"
		case "concepts":
			return "核心概念"
		case "features":
			return "功能设计"
		case "operations":
			return "运维与基准"
		case "packages":
			return "包设计"
		default:
			return "文档"
		}
	}
	switch sec {
	case "blogs":
		return "Blog"
	case "guides":
		return "Guides"
	case "concepts":
		return "Concepts"
	case "features":
		return "Features"
	case "operations":
		return "Operations"
	case "packages":
		return "Packages"
	default:
		return "Docs"
	}
}

func writeDocPage(cfg config, tmpl *template.Template, d docPage) error {
	root := siteRootPrefix(d.relHTML)
	canonical := cfg.baseURL + d.relHTML
	isZh := d.lang == "zh"

	homeHref := root + "index.html"
	docsHref := root + "docs.html"
	blogHref := root + "blog.html"
	modelsHref := root + "models.html"
	gsHref := root + "getting-started.html"
	vsHref := root + "vs-claude-code.html"
	rssHref := cfg.baseURL + "feed.xml"
	rssTitle := "San Blog (EN)"
	locale := "en_US"
	altLocale := "zh_CN"
	pageTitle := d.title + " — San Docs"
	if d.section == "blogs" {
		pageTitle = d.title + " — San Blog"
	}
	if isZh {
		homeHref = root + "index.zh.html"
		docsHref = root + "docs.zh.html"
		blogHref = root + "blog.zh.html"
		modelsHref = root + "models.zh.html"
		gsHref = root + "getting-started.zh.html"
		vsHref = root + "vs-claude-code.zh.html"
		rssHref = cfg.baseURL + "feed.zh.xml"
		rssTitle = "San 功能博客（中文）"
		locale = "zh_CN"
		altLocale = "en_US"
		pageTitle = d.title + " — San 文档"
		if d.section == "blogs" {
			pageTitle = d.title + " — San 功能博客"
		}
	}

	crumbs := []crumb{
		{Name: "San", Href: homeHref, URL: cfg.baseURL},
	}
	if isZh {
		crumbs[0].URL = cfg.baseURL + "index.zh.html"
		crumbs = append(crumbs, crumb{Name: "文档", Href: docsHref, URL: cfg.baseURL + "docs.zh.html"})
	} else {
		crumbs = append(crumbs, crumb{Name: "Docs", Href: docsHref, URL: cfg.baseURL + "docs.html"})
	}
	if d.section != "" && path.Base(d.relMD) != "index.md" {
		secHref := relPath(path.Dir(d.relMD), path.Join(d.section, "index.html"))
		secURL := cfg.baseURL + "docs/" + d.section + "/index.html"
		switch d.section {
		case "features":
			target := "features.html"
			if isZh {
				target = "features.zh.html"
			}
			secHref = relPath(path.Dir(d.relMD), target)
			secURL = cfg.baseURL + "docs/" + target
		case "blogs":
			secHref = blogHref
			if isZh {
				secURL = cfg.baseURL + "blog.zh.html"
			} else {
				secURL = cfg.baseURL + "blog.html"
			}
		}
		crumbs = append(crumbs, crumb{
			Name: sectionLabel(d.section, d.lang),
			Href: secHref,
			URL:  secURL,
		})
	}
	crumbs = append(crumbs, crumb{Name: d.title, Href: "", URL: canonical})

	schemaType := "TechArticle"
	if d.section == "blogs" && path.Base(d.relMD) != "index.md" {
		schemaType = "BlogPosting"
	}
	inLang := "en"
	if isZh {
		inLang = "zh-Hans"
	}
	ldCrumbs := make([]map[string]any, 0, len(crumbs))
	for i, c := range crumbs {
		ldCrumbs = append(ldCrumbs, map[string]any{
			"@type":    "ListItem",
			"position": i + 1,
			"name":     c.Name,
			"item":     c.URL,
		})
	}
	ldObj := map[string]any{
		"@context":     "https://schema.org",
		"@type":        schemaType,
		"headline":     d.title,
		"description":  d.description,
		"url":          canonical,
		"dateModified": d.lastMod,
		"inLanguage":   inLang,
		"image":        cfg.baseURL + "og-image.png",
		"isPartOf": map[string]any{
			"@type": "WebSite",
			"name":  "San",
			"url":   cfg.baseURL,
		},
		"breadcrumb": map[string]any{
			"@type":           "BreadcrumbList",
			"itemListElement": ldCrumbs,
		},
	}
	ldBytes, err := json.MarshalIndent(ldObj, "", "  ")
	if err != nil {
		return err
	}

	enSwitchHref := root + "docs.html"
	zhSwitchHref := root + "docs.zh.html"
	if d.enURL != "" && d.zhURL != "" {
		if isZh {
			enSwitchHref = d.peerRel
			zhSwitchHref = path.Base(d.relHTML)
		} else {
			enSwitchHref = path.Base(d.relHTML)
			zhSwitchHref = d.peerRel
		}
	} else if isZh {
		zhSwitchHref = path.Base(d.relHTML)
	} else {
		enSwitchHref = path.Base(d.relHTML)
	}

	data := struct {
		Lang         string
		IsZh         bool
		PageTitle    string
		Title        string
		Description  string
		Canonical    string
		EnURL        string
		ZhURL        string
		Locale       string
		AltLocale    string
		OGImage      string
		RSSHref      string
		RSSTitle     string
		Root         string
		HomeHref     string
		DocsHref     string
		BlogHref     string
		ModelsHref   string
		GSHref       string
		VSHref       string
		EnSwitchHref string
		ZhSwitchHref string
		RSSFooter    string
		GitHubEdit   string
		RepoURL      string
		PrevHref     string
		PrevTitle    string
		NextHref     string
		NextTitle    string
		Crumbs       []crumb
		TOC          []tocItem
		BodyHTML     template.HTML
		JSONLD       template.JS
	}{
		Lang:         d.lang,
		IsZh:         isZh,
		PageTitle:    pageTitle,
		Title:        d.title,
		Description:  d.description,
		Canonical:    canonical,
		EnURL:        d.enURL,
		ZhURL:        d.zhURL,
		Locale:       locale,
		AltLocale:    altLocale,
		OGImage:      cfg.baseURL + "og-image.png",
		RSSHref:      rssHref,
		RSSTitle:     rssTitle,
		Root:         root,
		HomeHref:     homeHref,
		DocsHref:     docsHref,
		BlogHref:     blogHref,
		ModelsHref:   modelsHref,
		GSHref:       gsHref,
		VSHref:       vsHref,
		EnSwitchHref: enSwitchHref,
		ZhSwitchHref: zhSwitchHref,
		RSSFooter:    root + map[bool]string{true: "feed.zh.xml", false: "feed.xml"}[isZh],
		GitHubEdit:   cfg.repoURL + "/blob/main/docs/" + d.relMD,
		RepoURL:      cfg.repoURL,
		PrevHref:     d.prevHref,
		PrevTitle:    d.prevTitle,
		NextHref:     d.nextHref,
		NextTitle:    d.nextTitle,
		Crumbs:       crumbs,
		TOC:          d.toc,
		BodyHTML:     template.HTML(d.bodyHTML),
		JSONLD:       template.JS(ldBytes),
	}

	dst := filepath.Join(cfg.outDir, filepath.FromSlash(d.relHTML))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return err
	}
	return os.WriteFile(dst, out.Bytes(), 0o644)
}

func loadGitLastMod(siteDir, docsDir string) map[string]string {
	cmd := exec.Command("git", "log", "-n", "500", "--format=DATE:%cs", "--name-only", "--", siteDir, docsDir)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	dates := make(map[string]string)
	curDate := ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "DATE:") {
			curDate = strings.TrimPrefix(line, "DATE:")
			continue
		}
		if curDate != "" {
			if _, exists := dates[line]; !exists {
				dates[line] = curDate
			}
		}
	}
	return dates
}

func lookupLastMod(dates map[string]string, relPath, fallback string) string {
	if d := dates[relPath]; d != "" {
		return d
	}
	return fallback
}

func linkPrevNext(docs []docPage) {
	groups := make(map[string][]int)
	for i, d := range docs {
		if d.section == "" || path.Base(d.relMD) == "index.md" {
			continue
		}
		key := d.section + ":" + d.lang
		groups[key] = append(groups[key], i)
	}
	for _, indices := range groups {
		for pos, idx := range indices {
			fromDir := path.Dir(docs[idx].relMD)
			if fromDir == "." {
				fromDir = ""
			}
			if pos > 0 {
				prev := docs[indices[pos-1]]
				docs[idx].prevHref = relPath(fromDir, strings.TrimSuffix(prev.relMD, ".md")+".html")
				docs[idx].prevTitle = prev.title
			}
			if pos+1 < len(indices) {
				next := docs[indices[pos+1]]
				docs[idx].nextHref = relPath(fromDir, strings.TrimSuffix(next.relMD, ".md")+".html")
				docs[idx].nextTitle = next.title
			}
		}
	}
}

func writeBlogHubs(cfg config, tmpl *template.Template, docs []docPage) error {
	var enPosts, zhPosts []docPage
	for _, d := range docs {
		if d.section != "blogs" || path.Base(d.relMD) == "index.md" {
			continue
		}
		if d.lang == "zh" {
			zhPosts = append(zhPosts, d)
		} else {
			enPosts = append(enPosts, d)
		}
	}
	if err := writeOneBlogHub(cfg, tmpl, false, enPosts); err != nil {
		return err
	}
	return writeOneBlogHub(cfg, tmpl, true, zhPosts)
}

func writeOneBlogHub(cfg config, tmpl *template.Template, isZh bool, posts []docPage) error {
	filename := "blog.html"
	lang := "en"
	inLang := "en"
	locale := "en_US"
	altLocale := "zh_CN"
	pageTitle := "Blog — San Open-Source AI Terminal Coding Agent"
	h1 := "San Blog"
	sub := "Feature stories, multi-agent patterns, and engineering notes from building San in Go."
	rssFile := "feed.xml"
	rssTitle := "San Blog (EN)"
	if isZh {
		filename = "blog.zh.html"
		lang = "zh"
		inLang = "zh-Hans"
		locale = "zh_CN"
		altLocale = "en_US"
		pageTitle = "功能博客 — San 开源终端 AI Coding Agent"
		h1 = "San 功能博客"
		sub = "围绕轻量终端 Agent、多 Agent 协作、工作流编排与工程实践的真实故事。"
		rssFile = "feed.zh.xml"
		rssTitle = "San 功能博客（中文）"
	}

	canonical := cfg.baseURL + filename
	ldPosts := make([]map[string]any, 0, len(posts))
	for _, p := range posts {
		ldPosts = append(ldPosts, map[string]any{
			"@type":        "BlogPosting",
			"headline":     p.title,
			"description":  p.description,
			"url":          cfg.baseURL + p.relHTML,
			"dateModified": p.lastMod,
			"inLanguage":   inLang,
		})
	}
	ldObj := map[string]any{
		"@context":    "https://schema.org",
		"@type":       "Blog",
		"name":        h1,
		"description": sub,
		"url":         canonical,
		"inLanguage":  inLang,
		"blogPost":    ldPosts,
	}
	ldBytes, err := json.MarshalIndent(ldObj, "", "  ")
	if err != nil {
		return err
	}

	type blogPostCard struct {
		Title       string
		Description string
		Href        string
	}
	cards := make([]blogPostCard, 0, len(posts))
	for _, p := range posts {
		cards = append(cards, blogPostCard{
			Title:       p.title,
			Description: p.description,
			Href:        p.relHTML,
		})
	}

	data := struct {
		Lang      string
		IsZh      bool
		PageTitle string
		H1        string
		Sub       string
		Canonical string
		EnURL     string
		ZhURL     string
		Locale    string
		AltLocale string
		OGImage   string
		RSSHref   string
		RSSTitle  string
		RSSFile   string
		RepoURL   string
		Posts     []blogPostCard
		JSONLD    template.JS
	}{
		Lang:      lang,
		IsZh:      isZh,
		PageTitle: pageTitle,
		H1:        h1,
		Sub:       sub,
		Canonical: canonical,
		EnURL:     cfg.baseURL + "blog.html",
		ZhURL:     cfg.baseURL + "blog.zh.html",
		Locale:    locale,
		AltLocale: altLocale,
		OGImage:   cfg.baseURL + "og-image.png",
		RSSHref:   cfg.baseURL + rssFile,
		RSSTitle:  rssTitle,
		RSSFile:   rssFile,
		RepoURL:   cfg.repoURL,
		Posts:     cards,
		JSONLD:    template.JS(ldBytes),
	}

	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(cfg.outDir, filename), out.Bytes(), 0o644)
}

func writeSitemap(cfg config, docs []docPage, gitDates map[string]string) error {
	staticDate := func(siteRel string) string {
		return lookupLastMod(gitDates, "site/"+siteRel, cfg.buildDate)
	}
	blogLastMod := cfg.buildDate
	for _, d := range docs {
		if d.section == "blogs" && d.lastMod > blogLastMod {
			blogLastMod = d.lastMod
		}
	}

	urls := []sitemapURL{
		{Loc: cfg.baseURL, LastMod: staticDate("index.html"), EnHref: cfg.baseURL, ZhHref: cfg.baseURL + "index.zh.html", DefHref: cfg.baseURL},
		{Loc: cfg.baseURL + "index.zh.html", LastMod: staticDate("index.zh.html"), EnHref: cfg.baseURL, ZhHref: cfg.baseURL + "index.zh.html", DefHref: cfg.baseURL},
		{Loc: cfg.baseURL + "getting-started.html", LastMod: staticDate("getting-started.html"), EnHref: cfg.baseURL + "getting-started.html", ZhHref: cfg.baseURL + "getting-started.zh.html", DefHref: cfg.baseURL + "getting-started.html"},
		{Loc: cfg.baseURL + "getting-started.zh.html", LastMod: staticDate("getting-started.zh.html"), EnHref: cfg.baseURL + "getting-started.html", ZhHref: cfg.baseURL + "getting-started.zh.html", DefHref: cfg.baseURL + "getting-started.html"},
		{Loc: cfg.baseURL + "docs.html", LastMod: staticDate("docs.html"), EnHref: cfg.baseURL + "docs.html", ZhHref: cfg.baseURL + "docs.zh.html", DefHref: cfg.baseURL + "docs.html"},
		{Loc: cfg.baseURL + "docs.zh.html", LastMod: staticDate("docs.zh.html"), EnHref: cfg.baseURL + "docs.html", ZhHref: cfg.baseURL + "docs.zh.html", DefHref: cfg.baseURL + "docs.html"},
		{Loc: cfg.baseURL + "blog.html", LastMod: blogLastMod, EnHref: cfg.baseURL + "blog.html", ZhHref: cfg.baseURL + "blog.zh.html", DefHref: cfg.baseURL + "blog.html"},
		{Loc: cfg.baseURL + "blog.zh.html", LastMod: blogLastMod, EnHref: cfg.baseURL + "blog.html", ZhHref: cfg.baseURL + "blog.zh.html", DefHref: cfg.baseURL + "blog.html"},
		{Loc: cfg.baseURL + "models.html", LastMod: staticDate("models.html"), EnHref: cfg.baseURL + "models.html", ZhHref: cfg.baseURL + "models.zh.html", DefHref: cfg.baseURL + "models.html"},
		{Loc: cfg.baseURL + "models.zh.html", LastMod: staticDate("models.zh.html"), EnHref: cfg.baseURL + "models.html", ZhHref: cfg.baseURL + "models.zh.html", DefHref: cfg.baseURL + "models.html"},
		{Loc: cfg.baseURL + "vs-claude-code.html", LastMod: staticDate("vs-claude-code.html"), EnHref: cfg.baseURL + "vs-claude-code.html", ZhHref: cfg.baseURL + "vs-claude-code.zh.html", DefHref: cfg.baseURL + "vs-claude-code.html"},
		{Loc: cfg.baseURL + "vs-claude-code.zh.html", LastMod: staticDate("vs-claude-code.zh.html"), EnHref: cfg.baseURL + "vs-claude-code.html", ZhHref: cfg.baseURL + "vs-claude-code.zh.html", DefHref: cfg.baseURL + "vs-claude-code.html"},
		{Loc: cfg.baseURL + "intro.html", LastMod: staticDate("intro.html")},
	}

	for _, d := range docs {
		u := sitemapURL{
			Loc:     cfg.baseURL + d.relHTML,
			LastMod: d.lastMod,
		}
		if d.enURL != "" && d.zhURL != "" {
			u.EnHref = d.enURL
			u.ZhHref = d.zhURL
			u.DefHref = d.enURL
		}
		urls = append(urls, u)
	}

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\"\n")
	b.WriteString("        xmlns:xhtml=\"http://www.w3.org/1999/xhtml\">\n")
	for _, u := range urls {
		b.WriteString("  <url>\n")
		b.WriteString("    <loc>" + xmlEscape(u.Loc) + "</loc>\n")
		b.WriteString("    <lastmod>" + xmlEscape(u.LastMod) + "</lastmod>\n")
		if u.EnHref != "" && u.ZhHref != "" {
			b.WriteString("    <xhtml:link rel=\"alternate\" hreflang=\"en\" href=\"" + xmlEscape(u.EnHref) + "\"/>\n")
			b.WriteString("    <xhtml:link rel=\"alternate\" hreflang=\"zh-Hans\" href=\"" + xmlEscape(u.ZhHref) + "\"/>\n")
			b.WriteString("    <xhtml:link rel=\"alternate\" hreflang=\"x-default\" href=\"" + xmlEscape(u.DefHref) + "\"/>\n")
		}
		b.WriteString("  </url>\n")
	}
	b.WriteString("</urlset>\n")
	return os.WriteFile(filepath.Join(cfg.outDir, "sitemap.xml"), []byte(b.String()), 0o644)
}

func writeFeeds(cfg config, docs []docPage) error {
	var enPosts, zhPosts []docPage
	for _, d := range docs {
		if d.section != "blogs" || path.Base(d.relMD) == "index.md" {
			continue
		}
		if d.lang == "zh" {
			zhPosts = append(zhPosts, d)
		} else {
			enPosts = append(enPosts, d)
		}
	}
	if err := writeOneFeed(cfg, "feed.xml", "San Blog", "Feature stories and engineering notes from San, the open-source AI terminal coding agent.", "en-us", cfg.baseURL+"blog.html", enPosts); err != nil {
		return err
	}
	return writeOneFeed(cfg, "feed.zh.xml", "San 功能博客", "San 开源终端 AI Coding Agent 的功能故事与工程实践。", "zh-cn", cfg.baseURL+"blog.zh.html", zhPosts)
}

func writeOneFeed(cfg config, filename, title, desc, lang, siteLink string, posts []docPage) error {
	selfURL := cfg.baseURL + filename
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<rss version=\"2.0\" xmlns:atom=\"http://www.w3.org/2005/Atom\">\n")
	b.WriteString("  <channel>\n")
	b.WriteString("    <title>" + xmlEscape(title) + "</title>\n")
	b.WriteString("    <link>" + xmlEscape(siteLink) + "</link>\n")
	b.WriteString("    <description>" + xmlEscape(desc) + "</description>\n")
	b.WriteString("    <language>" + xmlEscape(lang) + "</language>\n")
	b.WriteString("    <atom:link href=\"" + xmlEscape(selfURL) + "\" rel=\"self\" type=\"application/rss+xml\"/>\n")
	for _, p := range posts {
		link := cfg.baseURL + p.relHTML
		b.WriteString("    <item>\n")
		b.WriteString("      <title>" + xmlEscape(p.title) + "</title>\n")
		b.WriteString("      <link>" + xmlEscape(link) + "</link>\n")
		b.WriteString("      <guid isPermaLink=\"true\">" + xmlEscape(link) + "</guid>\n")
		b.WriteString("      <description>" + xmlEscape(p.description) + "</description>\n")
		b.WriteString("    </item>\n")
	}
	b.WriteString("  </channel>\n")
	b.WriteString("</rss>\n")
	return os.WriteFile(filepath.Join(cfg.outDir, filename), []byte(b.String()), 0o644)
}

func writeLLMsTxt(cfg config, docs []docPage) error {
	var b strings.Builder
	b.WriteString("# San\n\n")
	b.WriteString("> San is a lightweight, open-source, model-agnostic AI terminal coding agent distributed as a single native Go binary (Apache 2.0).\n\n")
	b.WriteString("San runs on macOS, Linux, and Windows with no Node.js or Python runtime required. It prioritizes minimal client and context overhead (<10 MB download, ~0.01s `version` startup, ~2.3k tokens of harness context on an empty first turn), configurable behavior (system prompts, personas, skills, plugins, MCP tools), multi-agent coordination (subagents, cross-session `/group` messaging, Flow blueprints), and explicit permission control and inspection (`san inspector`).\n\n")
	b.WriteString("## Core Pages\n\n")
	fmt.Fprintf(&b, "- [Home (English)](%s): Overview, install, comic intro, benchmark, and FAQ.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [Home (Chinese)](%sindex.zh.html): Simplified Chinese landing page.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [Getting Started](%sgetting-started.html): Install San and connect your model.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [Supported Models & Providers](%smodels.html): Anthropic, OpenAI, Copilot, Google/Vertex AI, DeepSeek, Ollama, and custom OpenAI-compatible endpoints.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [San vs Claude Code](%svs-claude-code.html): Architecture, benchmark, and feature comparison.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [Blog](%sblog.html): Feature stories and engineering notes ([RSS EN](%sfeed.xml) / [RSS ZH](%sfeed.zh.xml)).\n", cfg.baseURL, cfg.baseURL, cfg.baseURL)
	fmt.Fprintf(&b, "- [Documentation Hub](%sdocs.html): Guides, concepts, operations, and package docs.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [Full Markdown Corpus (llms-full.txt)](%sllms-full.txt): Consolidated core documentation for LLM context.\n", cfg.baseURL)
	fmt.Fprintf(&b, "- [GitHub Repository](%s): Source code, releases, and issues.\n\n", cfg.repoURL)

	b.WriteString("## Installation\n\n")
	b.WriteString("- Homebrew: `brew install genai-io/san/san`\n")
	b.WriteString("- macOS / Linux: `curl -fsSL https://raw.githubusercontent.com/genai-io/san/main/install.sh | bash`\n")
	b.WriteString("- Windows (PowerShell): `irm https://raw.githubusercontent.com/genai-io/san/main/install.ps1 | iex`\n")
	b.WriteString("- Go: `go install github.com/genai-io/san/cmd/san@latest`\n\n")

	sections := []struct {
		key   string
		title string
	}{
		{"", "Overview"},
		{"blogs", "Blog"},
		{"guides", "Guides"},
		{"concepts", "Concepts"},
		{"features", "Feature Specs"},
		{"operations", "Operations & Benchmarks"},
		{"packages", "Package Architecture"},
	}
	for _, sec := range sections {
		var items []docPage
		for _, d := range docs {
			if d.section == sec.key && d.lang == "en" {
				items = append(items, d)
			}
		}
		if len(items) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n", sec.title)
		for _, d := range items {
			fmt.Fprintf(&b, "- [%s](%s%s): %s\n", d.title, cfg.baseURL, d.relHTML, d.description)
		}
		b.WriteString("\n")
	}
	return os.WriteFile(filepath.Join(cfg.outDir, "llms.txt"), []byte(b.String()), 0o644)
}

func writeLLMsFullTxt(cfg config, docs []docPage) error {
	coreOrder := []string{
		"guides/getting-started.md",
		"features.md",
		"operations/benchmark.md",
		"guides/configuration.md",
		"guides/slash-commands.md",
		"guides/claude-permission-compat.md",
		"concepts/context-management.md",
		"concepts/permission-model.md",
		"concepts/architecture.md",
	}
	byRel := make(map[string]docPage, len(docs))
	for _, d := range docs {
		byRel[d.relMD] = d
	}

	var b strings.Builder
	b.WriteString("# San — Full Core Documentation\n\n")
	fmt.Fprintf(&b, "Source: %s | Repository: %s\n\n", cfg.baseURL, cfg.repoURL)

	included := make(map[string]bool)
	appendDoc := func(d docPage) {
		if included[d.relMD] {
			return
		}
		included[d.relMD] = true
		fmt.Fprintf(&b, "\n---\n\n<!-- Source: %s%s -->\n\n%s\n", cfg.baseURL, d.relHTML, strings.TrimSpace(d.rawMD))
	}
	for _, rel := range coreOrder {
		if d, ok := byRel[rel]; ok {
			appendDoc(d)
		}
	}
	for _, d := range docs {
		if d.section == "blogs" && d.lang == "en" && path.Base(d.relMD) != "index.md" {
			appendDoc(d)
		}
	}
	return os.WriteFile(filepath.Join(cfg.outDir, "llms-full.txt"), []byte(b.String()), 0o644)
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

const docTemplate = `<!DOCTYPE html>
<html lang="{{.Lang}}">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<meta name="theme-color" content="#f6f5f1">
<title>{{.PageTitle}}</title>
<meta name="description" content="{{.Description}}">
<link rel="canonical" href="{{.Canonical}}">
{{- if and .EnURL .ZhURL}}
<link rel="alternate" hreflang="en" href="{{.EnURL}}">
<link rel="alternate" hreflang="zh-Hans" href="{{.ZhURL}}">
<link rel="alternate" hreflang="x-default" href="{{.EnURL}}">
{{- end}}
<link rel="alternate" type="application/rss+xml" title="{{.RSSTitle}}" href="{{.RSSHref}}">
<meta property="og:site_name" content="San">
<meta property="og:locale" content="{{.Locale}}">
<meta property="og:locale:alternate" content="{{.AltLocale}}">
<meta property="og:title" content="{{.PageTitle}}">
<meta property="og:description" content="{{.Description}}">
<meta property="og:type" content="article">
<meta property="og:url" content="{{.Canonical}}">
<meta property="og:image" content="{{.OGImage}}">
<meta property="og:image:width" content="1200">
<meta property="og:image:height" content="630">
<meta name="twitter:card" content="summary_large_image">
<meta name="twitter:title" content="{{.PageTitle}}">
<meta name="twitter:description" content="{{.Description}}">
<meta name="twitter:image" content="{{.OGImage}}">
<link rel="icon" href="{{.Root}}favicon.svg" type="image/svg+xml">
<link rel="icon" href="{{.Root}}favicon-96x96.png" type="image/png" sizes="96x96">
<link rel="icon" href="{{.Root}}favicon.ico" sizes="32x32">
<link rel="apple-touch-icon" href="{{.Root}}apple-touch-icon.png">
<link rel="manifest" href="{{.Root}}site.webmanifest">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Bangers&family=Geist:wght@400;500;600;700;800&display=swap">
<link rel="stylesheet" href="{{.Root}}style.css">
<script src="{{.Root}}site.js" defer></script>
<script type="application/ld+json">
{{.JSONLD}}
</script>
</head>
<body>
<a class="skip-link" href="#top">{{if .IsZh}}跳到正文{{else}}Skip to content{{end}}</a>

<nav id="nav" aria-label="{{if .IsZh}}主导航{{else}}Main navigation{{end}}">
  <div class="wrap">
    <span class="logo"><a href="{{.HomeHref}}"><img class="logo-mark" src="{{.Root}}logo.svg" alt="" width="28" height="25"><span class="wordmark">San<span class="spark">三</span></span></a></span>
    <button class="nav-toggle" aria-label="{{if .IsZh}}切换菜单{{else}}Toggle menu{{end}}" aria-controls="nav-links" aria-expanded="false">{{if .IsZh}}菜单{{else}}Menu{{end}}</button>
    <div class="nav-links" id="nav-links">
      <a href="{{.HomeHref}}#why">{{if .IsZh}}为什么选 San{{else}}Why San{{end}}</a>
      <a href="{{.ModelsHref}}">{{if .IsZh}}支持模型{{else}}Models{{end}}</a>
      <a href="{{.VSHref}}">{{if .IsZh}}对比 Claude Code{{else}}vs Claude Code{{end}}</a>
      <a href="{{.BlogHref}}">{{if .IsZh}}博客{{else}}Blog{{end}}</a>
      <span class="nav-sep" aria-hidden="true"></span>
      <a href="{{.GSHref}}">{{if .IsZh}}快速开始{{else}}Get started{{end}}</a>
      <a href="{{.DocsHref}}" aria-current="page">{{if .IsZh}}文档{{else}}Docs{{end}}</a>
      <span class="lang-switch">
        <button class="lang-btn" id="lang-btn" aria-controls="lang-menu" aria-expanded="false"><span id="lang-label">{{if .IsZh}}中文{{else}}EN{{end}}</span><span aria-hidden="true">⌄</span></button>
        <div class="lang-menu" id="lang-menu" data-static="1"><a href="{{.EnSwitchHref}}" lang="en" hreflang="en"{{if not .IsZh}} aria-current="page"{{end}}>EN</a><a href="{{.ZhSwitchHref}}" lang="zh" hreflang="zh"{{if .IsZh}} aria-current="page"{{end}}>中文</a></div>
      </span>
      <a class="nav-cta" href="{{.RepoURL}}">GitHub</a>
    </div>
  </div>
</nav>

<main id="top">
  <div class="wrap">
    <div class="doc-shell{{if not .TOC}} no-toc{{end}}">
      <article class="doc-prose">
        <nav class="breadcrumb" aria-label="{{if .IsZh}}面包屑导航{{else}}Breadcrumb{{end}}">
          {{- range $i, $c := .Crumbs}}
          {{- if $i}}<span aria-hidden="true">/</span>{{end}}
          {{- if $c.Href}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{else}}<span aria-current="page">{{$c.Name}}</span>{{end}}
          {{- end}}
        </nav>
        {{.BodyHTML}}
        {{- if or .PrevHref .NextHref}}
        <nav class="doc-pager" aria-label="{{if .IsZh}}相邻文档{{else}}Adjacent documentation{{end}}">
          {{- if .PrevHref}}
          <a href="{{.PrevHref}}"><span class="pager-label">← {{if .IsZh}}上一篇{{else}}Previous{{end}}</span><span class="pager-title">{{.PrevTitle}}</span></a>
          {{- end}}
          {{- if .NextHref}}
          <a class="pager-next" href="{{.NextHref}}"><span class="pager-label">{{if .IsZh}}下一篇{{else}}Next{{end}} →</span><span class="pager-title">{{.NextTitle}}</span></a>
          {{- end}}
        </nav>
        {{- end}}
        <div class="doc-meta-footer">
          <a href="{{.DocsHref}}">← {{if .IsZh}}返回文档目录{{else}}All documentation{{end}}</a>
          <a href="{{.GitHubEdit}}">{{if .IsZh}}在 GitHub 上查看源码 ↗{{else}}View source on GitHub ↗{{end}}</a>
        </div>
      </article>
      {{- if .TOC}}
      <aside class="doc-toc" aria-label="{{if .IsZh}}本页目录{{else}}On this page{{end}}">
        <p class="doc-toc-title">{{if .IsZh}}本页目录{{else}}On this page{{end}}</p>
        <ul>
          {{- range .TOC}}
          <li class="toc-h{{.Level}}"><a href="#{{.ID}}">{{.Text}}</a></li>
          {{- end}}
        </ul>
      </aside>
      {{- end}}
    </div>
  </div>
</main>

<footer>
  <div class="wrap">
    <span>© <span id="year">2026</span> San · Apache 2.0</span>
    <span>
      <a href="{{.RepoURL}}">GitHub</a> ·
      <a href="{{.DocsHref}}">{{if .IsZh}}文档{{else}}Docs{{end}}</a> ·
      <a href="{{.BlogHref}}">{{if .IsZh}}博客{{else}}Blog{{end}}</a> ·
      <a href="{{.ModelsHref}}">{{if .IsZh}}支持模型{{else}}Models{{end}}</a> ·
      <a href="{{.VSHref}}">{{if .IsZh}}对比 Claude Code{{else}}vs Claude Code{{end}}</a> ·
      <a href="{{.RSSFooter}}">RSS</a> ·
      <a href="{{.RepoURL}}/blob/main/CONTRIBUTING.md">{{if .IsZh}}参与贡献{{else}}Contributing{{end}}</a>
    </span>
  </div>
</footer>
</body>
</html>
`

const blogTemplate = `<!DOCTYPE html>
<html lang="{{.Lang}}">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<meta name="theme-color" content="#f6f5f1">
<title>{{.PageTitle}}</title>
<meta name="description" content="{{.Sub}}">
<link rel="canonical" href="{{.Canonical}}">
<link rel="alternate" hreflang="en" href="{{.EnURL}}">
<link rel="alternate" hreflang="zh-Hans" href="{{.ZhURL}}">
<link rel="alternate" hreflang="x-default" href="{{.EnURL}}">
<link rel="alternate" type="application/rss+xml" title="{{.RSSTitle}}" href="{{.RSSHref}}">
<meta property="og:site_name" content="San">
<meta property="og:locale" content="{{.Locale}}">
<meta property="og:locale:alternate" content="{{.AltLocale}}">
<meta property="og:title" content="{{.PageTitle}}">
<meta property="og:description" content="{{.Sub}}">
<meta property="og:type" content="website">
<meta property="og:url" content="{{.Canonical}}">
<meta property="og:image" content="{{.OGImage}}">
<meta property="og:image:width" content="1200">
<meta property="og:image:height" content="630">
<meta name="twitter:card" content="summary_large_image">
<meta name="twitter:title" content="{{.PageTitle}}">
<meta name="twitter:description" content="{{.Sub}}">
<meta name="twitter:image" content="{{.OGImage}}">
<link rel="icon" href="favicon.svg" type="image/svg+xml">
<link rel="icon" href="favicon-96x96.png" type="image/png" sizes="96x96">
<link rel="icon" href="favicon.ico" sizes="32x32">
<link rel="apple-touch-icon" href="apple-touch-icon.png">
<link rel="manifest" href="site.webmanifest">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Bangers&family=Geist:wght@400;500;600;700;800&display=swap">
<link rel="stylesheet" href="style.css">
<script src="site.js" defer></script>
<script type="application/ld+json">
{{.JSONLD}}
</script>
</head>
<body>
<a class="skip-link" href="#top">{{if .IsZh}}跳到正文{{else}}Skip to content{{end}}</a>

<nav id="nav" aria-label="{{if .IsZh}}主导航{{else}}Main navigation{{end}}">
  <div class="wrap">
    <span class="logo"><a href="{{if .IsZh}}index.zh.html{{else}}index.html{{end}}"><img class="logo-mark" src="logo.svg" alt="" width="28" height="25"><span class="wordmark">San<span class="spark">三</span></span></a></span>
    <button class="nav-toggle" aria-label="{{if .IsZh}}切换菜单{{else}}Toggle menu{{end}}" aria-controls="nav-links" aria-expanded="false">{{if .IsZh}}菜单{{else}}Menu{{end}}</button>
    <div class="nav-links" id="nav-links">
      <a href="{{if .IsZh}}index.zh.html{{else}}index.html{{end}}#why">{{if .IsZh}}为什么选 San{{else}}Why San{{end}}</a>
      <a href="{{if .IsZh}}models.zh.html{{else}}models.html{{end}}">{{if .IsZh}}支持模型{{else}}Models{{end}}</a>
      <a href="{{if .IsZh}}vs-claude-code.zh.html{{else}}vs-claude-code.html{{end}}">{{if .IsZh}}对比 Claude Code{{else}}vs Claude Code{{end}}</a>
      <a href="{{if .IsZh}}blog.zh.html{{else}}blog.html{{end}}" aria-current="page">{{if .IsZh}}博客{{else}}Blog{{end}}</a>
      <span class="nav-sep" aria-hidden="true"></span>
      <a href="{{if .IsZh}}getting-started.zh.html{{else}}getting-started.html{{end}}">{{if .IsZh}}快速开始{{else}}Get started{{end}}</a>
      <a href="{{if .IsZh}}docs.zh.html{{else}}docs.html{{end}}">{{if .IsZh}}文档{{else}}Docs{{end}}</a>
      <span class="lang-switch">
        <button class="lang-btn" id="lang-btn" aria-controls="lang-menu" aria-expanded="false"><span id="lang-label">{{if .IsZh}}中文{{else}}EN{{end}}</span><span aria-hidden="true">⌄</span></button>
        <div class="lang-menu" id="lang-menu"><a href="blog.html" lang="en" hreflang="en">EN</a><a href="blog.zh.html" lang="zh" hreflang="zh">中文</a></div>
      </span>
      <a class="nav-cta" href="{{.RepoURL}}">GitHub</a>
    </div>
  </div>
</nav>

<main id="top">
<header class="page-hero">
  <div class="wrap">
    <span class="kicker">{{if .IsZh}}博客 / 功能故事{{else}}Blog / Feature stories{{end}}</span>
    <h1>{{.H1}}</h1>
    <p>{{.Sub}}</p>
  </div>
</header>

<section style="padding-top: 24px;">
  <div class="wrap">
    <div class="blog-grid">
      {{- range .Posts}}
      <article class="blog-card">
        <h2><a href="{{.Href}}">{{.Title}}</a></h2>
        <p>{{.Description}}</p>
        <p class="more"><a href="{{.Href}}">{{if $.IsZh}}阅读全文 →{{else}}Read article →{{end}}</a></p>
      </article>
      {{- end}}
    </div>

    <div class="cta-box" style="margin-top: 48px;">
      <h2>{{if .IsZh}}订阅更新{{else}}Subscribe via RSS{{end}}</h2>
      <p>{{if .IsZh}}通过 RSS 订阅 San 的最新功能文章与工程实践。{{else}}Follow new feature stories and architecture notes in your RSS reader.{{end}}</p>
      <div class="hero-actions">
        <a class="btn btn-primary" href="{{.RSSFile}}">{{if .IsZh}}订阅中文 RSS{{else}}Subscribe to RSS{{end}}</a>
        <a class="btn btn-ghost" href="{{if .IsZh}}docs.zh.html{{else}}docs.html{{end}}">{{if .IsZh}}浏览文档{{else}}Browse docs{{end}}</a>
      </div>
    </div>
  </div>
</section>
</main>

<footer>
  <div class="wrap">
    <span>© <span id="year">2026</span> San · Apache 2.0</span>
    <span>
      <a href="{{.RepoURL}}">GitHub</a> ·
      <a href="{{if .IsZh}}docs.zh.html{{else}}docs.html{{end}}">{{if .IsZh}}文档{{else}}Docs{{end}}</a> ·
      <a href="{{if .IsZh}}blog.zh.html{{else}}blog.html{{end}}">{{if .IsZh}}博客{{else}}Blog{{end}}</a> ·
      <a href="{{if .IsZh}}models.zh.html{{else}}models.html{{end}}">{{if .IsZh}}支持模型{{else}}Models{{end}}</a> ·
      <a href="{{if .IsZh}}vs-claude-code.zh.html{{else}}vs-claude-code.html{{end}}">{{if .IsZh}}对比 Claude Code{{else}}vs Claude Code{{end}}</a> ·
      <a href="{{.RSSFile}}">RSS</a> ·
      <a href="{{.RepoURL}}/blob/main/CONTRIBUTING.md">{{if .IsZh}}参与贡献{{else}}Contributing{{end}}</a>
    </span>
  </div>
</footer>
</body>
</html>
`
