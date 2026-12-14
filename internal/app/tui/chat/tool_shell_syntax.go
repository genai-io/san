package chat

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type shellTokenKind uint8

const (
	tokPlain shellTokenKind = iota
	tokCommand
	tokKeyword
	tokFlag
	tokString
	tokVar
	tokOperator
	tokComment
)

type shellSpan struct {
	text string
	kind shellTokenKind
}

var posixShellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"for": true, "in": true, "do": true, "done": true,
	"while": true, "until": true, "case": true, "esac": true,
	"select": true, "function": true, "time": true,
	"return": true, "exit": true, "break": true, "continue": true,
	"export": true, "local": true, "readonly": true, "unset": true, "declare": true, "typeset": true,
	"true": true, "false": true,
}

var powerShellKeywords = map[string]bool{
	"if": true, "elseif": true, "else": true, "switch": true,
	"for": true, "foreach": true, "in": true, "while": true, "do": true, "until": true,
	"function": true, "filter": true, "param": true, "begin": true, "process": true, "end": true,
	"try": true, "catch": true, "finally": true, "throw": true, "return": true, "break": true, "continue": true,
	"exit": true,
}

var expectNextCommandKeyword = map[string]bool{
	"then": true, "do": true, "else": true, "elif": true, "time": true,
}

// tokenizeShellCommand lexes a Bash/Zsh/PowerShell command into semantic spans
// per logical line, preserving multi-line single/double quote state across lines.
func tokenizeShellCommand(command string, isPowerShell bool) [][]shellSpan {
	rawLines := strings.Split(strings.TrimSuffix(command, "\n"), "\n")
	if len(rawLines) == 0 {
		return [][]shellSpan{{}}
	}
	out := make([][]shellSpan, 0, len(rawLines))
	var openQuote byte // 0, '\'', or '"'
	for _, raw := range rawLines {
		line := sanitizeShellLine(raw)
		var spans []shellSpan
		spans, openQuote = tokenizeShellLine(line, openQuote, isPowerShell)
		out = append(out, spans)
	}
	return out
}

func tokenizeShellLine(line string, openQuote byte, isPowerShell bool) ([]shellSpan, byte) {
	if line == "" {
		return nil, openQuote
	}
	var spans []shellSpan
	appendSpan := func(text string, kind shellTokenKind) {
		if text == "" {
			return
		}
		if n := len(spans); n > 0 && spans[n-1].kind == kind {
			spans[n-1].text += text
			return
		}
		spans = append(spans, shellSpan{text: text, kind: kind})
	}

	expectCmd := openQuote == 0
	inEnvVal := false
	i := 0
	n := len(line)

	// Continue an open quote from a previous line.
	if openQuote != 0 {
		i, openQuote = consumeQuoted(line, 0, openQuote, isPowerShell, appendSpan)
	}

	for i < n {
		ch := line[i]

		// Whitespace
		if ch == ' ' {
			start := i
			for i < n && line[i] == ' ' {
				i++
			}
			appendSpan(line[start:i], tokPlain)
			inEnvVal = false
			continue
		}

		// Comment (# at token boundary)
		if ch == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == ';') {
			appendSpan(line[i:], tokComment)
			break
		}

		// Quoted strings
		if ch == '\'' || ch == '"' {
			appendSpan(line[i:i+1], tokString)
			i++
			i, openQuote = consumeQuoted(line, i, ch, isPowerShell, appendSpan)
			if !inEnvVal {
				expectCmd = false
			}
			continue
		}

		// Operators and redirections
		if opLen := matchShellOperator(line[i:], true); opLen > 0 {
			op := line[i : i+opLen]
			appendSpan(op, tokOperator)
			i += opLen
			inEnvVal = false
			if op == "|" || op == "||" || op == "&&" || op == ";" || op == "&" || op == "(" || op == "$(" {
				expectCmd = true
			}
			continue
		}

		// Standalone variable outside quotes ($VAR, ${VAR}, $?, $1)
		if ch == '$' {
			vLen := matchShellVar(line[i:])
			if vLen > 1 {
				appendSpan(line[i:i+vLen], tokVar)
				i += vLen
				if !inEnvVal {
					expectCmd = false
				}
				continue
			}
		}

		// Word token (stops at space, quote, operator, or unescaped #)
		start := i
		for i < n {
			c := line[i]
			if c == ' ' || c == '\'' || c == '"' {
				break
			}
			if c == '\\' && i+1 < n {
				i += 2
				continue
			}
			if matchShellOperator(line[i:], i == start) > 0 {
				break
			}
			if c == '$' && i > start && matchShellVar(line[i:]) > 1 {
				break
			}
			i++
		}
		word := line[start:i]
		if word == "" {
			// Single unrecognized byte; advance safely by one rune.
			_, size := utf8.DecodeRuneInString(line[i:])
			appendSpan(line[i:i+size], tokPlain)
			i += size
			continue
		}

		if inEnvVal {
			appendSpan(word, tokPlain)
			continue
		}

		kind := classifyShellWord(word, expectCmd, isPowerShell)
		appendSpan(word, kind)

		if kind == tokKeyword {
			expectCmd = expectNextCommandKeyword[strings.ToLower(word)]
		} else if isEnvAssignment(word) && expectCmd {
			// Keep expectCmd true after FOO=bar (including FOO=$BAR / FOO="bar") before the actual command.
			expectCmd = true
			if i < n && line[i] != ' ' && matchShellOperator(line[i:], true) == 0 {
				inEnvVal = true
			}
		} else {
			expectCmd = false
		}
	}

	return spans, openQuote
}

func consumeQuoted(line string, start int, quote byte, isPowerShell bool, emit func(string, shellTokenKind)) (int, byte) {
	i := start
	n := len(line)
	segStart := i
	for i < n {
		ch := line[i]
		// Escape character: backslash in POSIX / double-quotes, backtick in PowerShell
		if quote == '"' && ((ch == '\\' && !isPowerShell) || (ch == '`' && isPowerShell)) && i+1 < n {
			i += 2
			continue
		}
		if quote == '"' && ch == '$' {
			if vLen := matchShellVar(line[i:]); vLen > 1 {
				emit(line[segStart:i], tokString)
				emit(line[i:i+vLen], tokVar)
				i += vLen
				segStart = i
				continue
			}
		}
		if ch == quote {
			emit(line[segStart:i+1], tokString)
			return i + 1, 0
		}
		i++
	}
	emit(line[segStart:n], tokString)
	return n, quote
}

func matchShellOperator(s string, atTokenStart bool) int {
	if len(s) >= 2 {
		switch s[:2] {
		case "&&", "||", ">>", "<<", "$(", "&>":
			return 2
		case "2>":
			if !atTokenStart {
				return 0
			}
			if len(s) >= 4 && s[:4] == "2>&1" {
				return 4
			}
			return 2
		}
	}
	if len(s) >= 1 {
		switch s[0] {
		case '|', ';', '>', '<', '&', '(', ')':
			return 1
		}
	}
	return 0
}

func matchShellVar(s string) int {
	if len(s) < 2 || s[0] != '$' {
		return 0
	}
	if s[1] == '{' {
		if end := strings.IndexByte(s[2:], '}'); end >= 0 {
			return end + 3
		}
		return len(s)
	}
	switch s[1] {
	case '?', '$', '!', '#', '*', '@', '-':
		return 2
	}
	i := 1
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			break
		}
		i += size
	}
	return i
}

func classifyShellWord(word string, expectCmd, isPowerShell bool) shellTokenKind {
	if isPowerShell {
		if powerShellKeywords[strings.ToLower(word)] {
			return tokKeyword
		}
	} else {
		if posixShellKeywords[word] {
			return tokKeyword
		}
	}
	if expectCmd {
		if isEnvAssignment(word) {
			return tokVar
		}
		return tokCommand
	}
	if strings.HasPrefix(word, "-") && len(word) > 1 {
		return tokFlag
	}
	return tokPlain
}

func isEnvAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range word[:eq] {
		if i == 0 && !unicode.IsLetter(r) && r != '_' {
			return false
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

// wrapShellSpanLines wraps tokenized logical lines into physical rows of at
// most room display columns while preserving every token's syntax kind.
func wrapShellSpanLines(lines [][]shellSpan, room int) [][]shellSpan {
	room = max(1, room)
	var out [][]shellSpan
	for _, spans := range lines {
		if len(spans) == 0 {
			out = append(out, nil)
			continue
		}
		var cur []shellSpan
		curW := 0
		flush := func() {
			out = append(out, cur)
			cur = nil
			curW = 0
		}
		for _, sp := range spans {
			rem := sp.text
			for rem != "" {
				w := ansi.Width(rem)
				if curW+w <= room {
					cur = append(cur, shellSpan{text: rem, kind: sp.kind})
					curW += w
					break
				}
				avail := room - curW
				if avail <= 0 {
					flush()
					avail = room
				}
				head, tail := splitByDisplayWidth(rem, avail)
				if head == "" {
					// Single wide rune wider than remaining space on a non-empty row.
					if curW > 0 {
						flush()
						continue
					}
					_, size := utf8.DecodeRuneInString(rem)
					head, tail = rem[:size], rem[size:]
				}
				cur = append(cur, shellSpan{text: head, kind: sp.kind})
				curW += ansi.Width(head)
				rem = tail
				if rem != "" {
					flush()
				}
			}
		}
		if len(cur) > 0 || len(spans) == 0 {
			out = append(out, cur)
		}
	}
	if len(out) == 0 {
		return [][]shellSpan{{}}
	}
	return out
}

func splitByDisplayWidth(s string, maxW int) (head, tail string) {
	if maxW <= 0 {
		return "", s
	}
	w := 0
	for i, r := range s {
		rw := ansi.Width(string(r))
		if w+rw > maxW {
			return s[:i], s[i:]
		}
		w += rw
	}
	return s, ""
}

func renderShellSpans(spans []shellSpan, th *theme.Theme, bg theme.Color) (rendered string, width int) {
	var sb strings.Builder
	for _, sp := range spans {
		width += ansi.Width(sp.text)
		sb.WriteString(shellTokenStyle(sp.kind, th, bg).Render(sp.text))
	}
	return sb.String(), width
}

func shellTokenStyle(kind shellTokenKind, th *theme.Theme, bg theme.Color) theme.Style {
	switch kind {
	case tokCommand:
		return th.Style().Fg(th.TextBright).Bg(bg)
	case tokKeyword:
		return th.Style().Fg(th.Focus).Bg(bg)
	case tokFlag:
		return th.Style().Fg(th.Accent).Bg(bg)
	case tokString:
		return th.Style().Fg(th.Success).Bg(bg)
	case tokVar:
		return th.Style().Fg(th.Warning).Bg(bg)
	case tokOperator:
		return th.Style().Fg(th.Muted).Bg(bg)
	case tokComment:
		return th.Style().Fg(th.Dim).Bg(bg).Italic()
	default:
		return th.Style().Fg(th.Text).Bg(bg)
	}
}
