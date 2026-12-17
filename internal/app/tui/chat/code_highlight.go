package chat

import (
	"strings"
	"unicode/utf8"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/theme"
	"github.com/genai-io/tui-go/widget"
)

// HighlightCodeBlock provides fast, zero-dependency syntax highlighting for
// tui-go/widget.Markdown fenced code blocks using San's active theme palette.
// Output is cached per closed block by widget.Markdown, keeping streaming O(1).
func HighlightCodeBlock(lang, code string, th *theme.Theme) []string {
	if th == nil {
		th = DarkTheme()
	}
	norm := strings.ToLower(strings.TrimSpace(lang))
	if idx := strings.IndexAny(norm, " \t{,"); idx > 0 {
		norm = norm[:idx]
	}
	if strings.ContainsRune(code, '\r') {
		code = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(code)
	}
	// Expand literal tabs to 4 spaces so terminal tab stops never drift against
	// tui-go's column width math (e.g. Go code blocks beside a right scrollbar).
	if strings.ContainsRune(code, '\t') {
		code = strings.ReplaceAll(code, "\t", "    ")
	}
	rawLines := strings.Split(code, "\n")
	if len(rawLines) == 0 {
		return nil
	}
	switch norm {
	case "sh", "bash", "zsh", "shell", "console", "fish", "powershell", "ps1", "pwsh":
		return highlightShellCodeBlock(code, norm == "powershell" || norm == "ps1" || norm == "pwsh", th)
	case "json", "jsonc", "json5":
		return highlightLines(rawLines, th, codeLangSpec{
			slashComment: norm != "json",
			blockComment: norm != "json",
			jsonKeys:     true,
			keywords:     jsonKeywords,
		})
	case "yaml", "yml":
		return highlightLines(rawLines, th, codeLangSpec{
			hashComment: true,
			yamlKeys:    true,
			keywords:    yamlKeywords,
		})
	case "toml":
		return highlightLines(rawLines, th, codeLangSpec{
			hashComment: true,
			tomlKeys:    true,
			keywords:    yamlKeywords,
		})
	case "py", "python":
		return highlightLines(rawLines, th, codeLangSpec{
			hashComment: true,
			keywords:    pythonKeywords,
		})
	case "sql":
		return highlightLines(rawLines, th, codeLangSpec{
			dashComment:  true,
			blockComment: true,
			caseFold:     true,
			keywords:     sqlKeywords,
		})
	case "go", "golang":
		return highlightLines(rawLines, th, codeLangSpec{
			slashComment: true,
			blockComment: true,
			backtickStr:  true,
			keywords:     goKeywords,
		})
	case "js", "jsx", "ts", "tsx", "javascript", "typescript", "java", "kt", "kotlin", "c", "h", "cpp", "cc", "cxx", "hpp", "cs", "csharp", "rs", "rust", "swift", "proto", "protobuf":
		return highlightLines(rawLines, th, codeLangSpec{
			slashComment: true,
			blockComment: true,
			backtickStr:  norm == "js" || norm == "jsx" || norm == "ts" || norm == "tsx" || norm == "javascript" || norm == "typescript",
			rustLifetime: norm == "rs" || norm == "rust",
			keywords:     cFamilyKeywords,
		})
	default:
		out := make([]string, len(rawLines))
		for i, line := range rawLines {
			out[i] = th.Fg(th.Text, line)
		}
		return out
	}
}

func highlightShellCodeBlock(code string, isPowerShell bool, th *theme.Theme) []string {
	spanLines := tokenizeShellCommand(code, isPowerShell)
	out := make([]string, len(spanLines))
	for i, spans := range spanLines {
		var b strings.Builder
		for _, sp := range spans {
			if sp.text == "" {
				continue
			}
			b.WriteString(styleShellToken(sp.kind, th).Render(sp.text))
		}
		out[i] = b.String()
	}
	return out
}

func styleShellToken(kind shellTokenKind, th *theme.Theme) theme.Style {
	switch kind {
	case tokCommand:
		return th.Style().Fg(th.Focus).Bold()
	case tokKeyword:
		return th.Style().Fg(th.Accent)
	case tokFlag:
		return th.Style().Fg(th.Muted)
	case tokString:
		return th.Style().Fg(th.Success)
	case tokVar:
		return th.Style().Fg(th.Warning)
	case tokOperator:
		return th.Style().Fg(th.Dim)
	case tokComment:
		return th.Style().Fg(th.Dim).Italic()
	default:
		return th.Style().Fg(th.Text)
	}
}

type codeLangSpec struct {
	slashComment bool
	blockComment bool
	hashComment  bool
	dashComment  bool
	backtickStr  bool
	jsonKeys     bool
	yamlKeys     bool
	tomlKeys     bool
	rustLifetime bool
	caseFold     bool
	keywords     map[string]bool
}

func highlightLines(lines []string, th *theme.Theme, spec codeLangSpec) []string {
	out := make([]string, len(lines))
	inBlockComment := false
	for i, line := range lines {
		out[i], inBlockComment = highlightCodeLine(line, inBlockComment, th, spec)
	}
	return out
}

func highlightCodeLine(line string, inBlockComment bool, th *theme.Theme, spec codeLangSpec) (string, bool) {
	if line == "" {
		return "", inBlockComment
	}
	commentStyle := th.Style().Fg(th.Dim).Italic()
	kwStyle := th.Style().Fg(th.Focus).Bold()
	strStyle := th.Style().Fg(th.Success)
	numStyle := th.Style().Fg(th.Warning)
	keyStyle := th.Style().Fg(th.Accent)
	plainStyle := th.Style().Fg(th.Text)

	var b strings.Builder
	n := len(line)
	i := 0

	if inBlockComment {
		if end := strings.Index(line, "*/"); end >= 0 {
			b.WriteString(commentStyle.Render(line[:end+2]))
			i = end + 2
			inBlockComment = false
		} else {
			return commentStyle.Render(line), true
		}
	}

	// Highlight YAML/TOML leading key ("  name: value" or "key = value").
	if (spec.yamlKeys || spec.tomlKeys) && i == 0 {
		ws := 0
		for ws < n && (line[ws] == ' ' || line[ws] == '\t') {
			ws++
		}
		if ws < n && line[ws] != '#' {
			prefix := ws
			if spec.yamlKeys && line[prefix] == '-' && prefix+1 < n && line[prefix+1] == ' ' {
				b.WriteString(plainStyle.Render(line[:prefix+2]))
				prefix += 2
			} else if ws > 0 {
				b.WriteString(line[:ws])
			}
			rest := line[prefix:]
			if spec.yamlKeys {
				if colon := strings.IndexByte(rest, ':'); colon > 0 &&
					(colon+1 == len(rest) || rest[colon+1] == ' ' || rest[colon+1] == '\t') &&
					!strings.ContainsAny(rest[:colon], " \t\"'#") {
					b.WriteString(keyStyle.Render(rest[:colon]))
					b.WriteString(plainStyle.Render(":"))
					i = prefix + colon + 1
				} else if prefix > 0 {
					i = prefix
				}
			} else if eq := strings.IndexByte(rest, '='); eq > 0 {
				keyRaw := rest[:eq]
				keyTrim := strings.TrimRight(keyRaw, " \t")
				if keyTrim != "" && !strings.ContainsAny(keyTrim, " \t\"'#") {
					b.WriteString(keyStyle.Render(keyTrim))
					if len(keyRaw) > len(keyTrim) {
						b.WriteString(keyRaw[len(keyTrim):])
					}
					b.WriteString(plainStyle.Render("="))
					i = prefix + eq + 1
				} else if prefix > 0 {
					i = prefix
				}
			} else if prefix > 0 {
				i = prefix
			}
		}
	}

	plainStart := i
	flushPlain := func(end int) {
		if end > plainStart {
			b.WriteString(plainStyle.Render(line[plainStart:end]))
		}
	}

	for i < n {
		ch := line[i]

		// Block comment /* ... */
		if spec.blockComment && ch == '/' && i+1 < n && line[i+1] == '*' {
			flushPlain(i)
			if end := strings.Index(line[i+2:], "*/"); end >= 0 {
				stop := i + 2 + end + 2
				b.WriteString(commentStyle.Render(line[i:stop]))
				i = stop
				plainStart = i
				continue
			}
			b.WriteString(commentStyle.Render(line[i:]))
			return b.String(), true
		}

		// Line comments: //, #, --
		if (spec.slashComment && ch == '/' && i+1 < n && line[i+1] == '/') ||
			(spec.hashComment && ch == '#') ||
			(spec.dashComment && ch == '-' && i+1 < n && line[i+1] == '-') {
			flushPlain(i)
			b.WriteString(commentStyle.Render(line[i:]))
			return b.String(), false
		}

		// Rust lifetimes ('a, 'static, '_) vs char literals ('x', '\n').
		if spec.rustLifetime && ch == '\'' {
			if end := rustCharLiteralEnd(line, i); end > 0 {
				flushPlain(i)
				b.WriteString(strStyle.Render(line[i:end]))
				i = end
				plainStart = i
				continue
			}
			if i+1 < n && isIdentStart(line[i+1]) {
				flushPlain(i)
				start := i
				i += 2
				for i < n && isIdentChar(line[i]) {
					i++
				}
				b.WriteString(keyStyle.Render(line[start:i]))
				plainStart = i
				continue
			}
			i++
			continue
		}

		// Quoted strings: "...", '...', and optional `...`
		if ch == '"' || ch == '\'' || (spec.backtickStr && ch == '`') {
			flushPlain(i)
			start := i
			quote := ch
			i++
			for i < n {
				if line[i] == '\\' && quote != '`' && i+1 < n {
					i += 2
					continue
				}
				if line[i] == quote {
					i++
					break
				}
				i++
			}
			token := line[start:i]
			if spec.jsonKeys && quote == '"' && nextNonSpaceByte(line, i) == ':' {
				b.WriteString(keyStyle.Render(token))
			} else {
				b.WriteString(strStyle.Render(token))
			}
			plainStart = i
			continue
		}

		// Numeric literals at token boundary.
		if ch >= '0' && ch <= '9' && (i == 0 || !isIdentChar(line[i-1])) {
			flushPlain(i)
			start := i
			i++
			for i < n && (isIdentChar(line[i]) || line[i] == '.') {
				i++
			}
			b.WriteString(numStyle.Render(line[start:i]))
			plainStart = i
			continue
		}

		// Identifiers & keywords.
		if isIdentStart(ch) {
			start := i
			i++
			for i < n && isIdentChar(line[i]) {
				i++
			}
			word := line[start:i]
			lookup := word
			if spec.caseFold {
				lookup = strings.ToLower(word)
			}
			if spec.keywords[lookup] {
				flushPlain(start)
				b.WriteString(kwStyle.Render(word))
				plainStart = i
			}
			continue
		}

		i++
	}
	flushPlain(n)
	return b.String(), inBlockComment
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func rustCharLiteralEnd(s string, start int) int {
	n := len(s)
	if start+2 >= n || s[start] != '\'' {
		return 0
	}
	if s[start+1] == '\\' {
		limit := min(n, start+14)
		for i := start + 2; i < limit; i++ {
			if s[i] == '\'' {
				return i + 1
			}
			if s[i] == ' ' || s[i] == '\t' {
				return 0
			}
		}
		return 0
	}
	_, size := utf8.DecodeRuneInString(s[start+1:])
	if end := start + 1 + size; end < n && s[end] == '\'' {
		return end + 1
	}
	return 0
}

func nextNonSpaceByte(s string, from int) byte {
	for i := from; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' && s[i] != '\r' && s[i] != '\n' {
			return s[i]
		}
	}
	return 0
}

var (
	goKeywords = map[string]bool{
		"break": true, "case": true, "chan": true, "const": true, "continue": true,
		"default": true, "defer": true, "else": true, "fallthrough": true, "for": true,
		"func": true, "go": true, "goto": true, "if": true, "import": true,
		"interface": true, "map": true, "package": true, "range": true, "return": true,
		"select": true, "struct": true, "switch": true, "type": true, "var": true,
		"true": true, "false": true, "nil": true, "error": true,
	}
	cFamilyKeywords = map[string]bool{
		"async": true, "await": true, "break": true, "case": true, "catch": true,
		"class": true, "const": true, "continue": true, "default": true, "do": true,
		"else": true, "enum": true, "export": true, "extends": true, "false": true,
		"finally": true, "fn": true, "for": true, "from": true, "function": true,
		"if": true, "impl": true, "implements": true, "import": true, "in": true,
		"interface": true, "let": true, "loop": true, "match": true, "mod": true,
		"mut": true, "new": true, "null": true, "private": true, "pub": true,
		"public": true, "return": true, "self": true, "static": true, "struct": true,
		"switch": true, "this": true, "throw": true, "trait": true, "true": true,
		"try": true, "type": true, "typeof": true, "undefined": true, "use": true,
		"var": true, "void": true, "where": true, "while": true, "yield": true,
	}
	pythonKeywords = map[string]bool{
		"and": true, "as": true, "assert": true, "async": true, "await": true,
		"break": true, "class": true, "continue": true, "def": true, "del": true,
		"elif": true, "else": true, "except": true, "False": true, "finally": true,
		"for": true, "from": true, "global": true, "if": true, "import": true,
		"in": true, "is": true, "lambda": true, "None": true, "nonlocal": true,
		"not": true, "or": true, "pass": true, "raise": true, "return": true,
		"True": true, "try": true, "while": true, "with": true, "yield": true,
	}
	sqlKeywords = map[string]bool{
		"select": true, "from": true, "where": true, "join": true, "left": true,
		"right": true, "inner": true, "outer": true, "on": true, "group": true,
		"by": true, "order": true, "having": true, "limit": true, "offset": true,
		"insert": true, "into": true, "values": true, "update": true, "set": true,
		"delete": true, "create": true, "table": true, "index": true, "drop": true,
		"alter": true, "as": true, "and": true, "or": true, "not": true, "in": true,
		"is": true, "null": true, "distinct": true, "union": true, "all": true,
		"case": true, "when": true, "then": true, "else": true, "end": true,
	}
	jsonKeywords = map[string]bool{"true": true, "false": true, "null": true}
	yamlKeywords = map[string]bool{"true": true, "false": true, "null": true, "yes": true, "no": true}
)

// InlineCodeStyle renders Markdown inline code spans with a calm foreground
// accent (no background fill or extra padding spaces) so dense identifier
// summaries stay crisp and visually distinct from shell command cards.
func InlineCodeStyle(th *theme.Theme) theme.Style {
	if th == nil {
		th = DarkTheme()
	}
	return th.Style().Fg(adaptiveHex(th, "#7DD3FC", "#0C5A78"))
}

func newChatMarkdown() *widget.Markdown {
	return widget.NewMarkdown(widget.MarkdownOptions{
		CodeHighlighter: HighlightCodeBlock,
		InlineCodeStyle: InlineCodeStyle,
	})
}

// renderNativeMarkdown renders Markdown using tui-go's native widget.Markdown
// and zero-dependency HighlightCodeBlock without touching legacy MDRenderer.
func renderNativeMarkdown(ctx tui.RenderContext, content string, width int) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return ""
	}
	md := newChatMarkdown()
	md.SetText(trimmed)
	return strings.Join(md.Render(ctx, max(1, width)), "\n")
}
