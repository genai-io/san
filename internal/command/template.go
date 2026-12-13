package command

import (
	"strconv"
	"strings"
)

// ExpandTemplate substitutes positional placeholders ($1, $@, $ARGUMENTS,
// ${1:-default}, ${@:-default}, ${@:N}, ${@:N:L}) in body using arguments
// parsed by ScanArguments (falling back to whitespace splitting when quotes
// are unclosed, such as prose apostrophes). $ARGUMENTS preserves the raw
// trimmed argument string; $@ joins parsed arguments with spaces. Prefix a
// recognized placeholder with a backslash (e.g. \$1, \$@) to keep it literal.
// Substitutions run in one pass so argument values are never re-expanded, and
// unrecognized $var references are left intact.
func ExpandTemplate(body, rawArgs string) string {
	if !strings.ContainsRune(body, '$') {
		return body
	}
	args := parseTemplateArgs(rawArgs)
	joinedArgs := strings.Join(args, " ")
	trimmedArgs := strings.TrimSpace(rawArgs)

	var b strings.Builder
	b.Grow(len(body))
	for i := 0; i < len(body); {
		if body[i] == '\\' && i+1 < len(body) && body[i+1] == '$' {
			if _, next, ok := expandPlaceholder(body, i+1, args, joinedArgs, trimmedArgs); ok {
				b.WriteString(body[i+1 : next])
				i = next
				continue
			}
		}
		if body[i] == '$' {
			if val, next, ok := expandPlaceholder(body, i, args, joinedArgs, trimmedArgs); ok {
				b.WriteString(val)
				i = next
				continue
			}
		}
		b.WriteByte(body[i])
		i++
	}
	return b.String()
}

func parseTemplateArgs(rawArgs string) []string {
	scanned, err := ScanArguments(rawArgs)
	if err != nil {
		return strings.Fields(rawArgs)
	}
	args := make([]string, len(scanned))
	for i, a := range scanned {
		args[i] = a.Value
	}
	return args
}

func expandPlaceholder(body string, pos int, args []string, joinedArgs, rawArgs string) (string, int, bool) {
	if pos+1 >= len(body) {
		return "", pos, false
	}
	if body[pos+1] == '{' {
		if end := strings.IndexByte(body[pos+2:], '}'); end >= 0 {
			expr := body[pos+2 : pos+2+end]
			if val, ok := evalBracePlaceholder(expr, args, joinedArgs, rawArgs); ok {
				return val, pos + end + 3, true
			}
		}
		return "", pos, false
	}
	if body[pos+1] == '@' {
		return joinedArgs, pos + 2, true
	}
	if strings.HasPrefix(body[pos+1:], "ARGUMENTS") && !isIdentContinue(body, pos+10) {
		return rawArgs, pos + 10, true
	}
	if body[pos+1] >= '1' && body[pos+1] <= '9' {
		j := pos + 1
		for j < len(body) && body[j] >= '0' && body[j] <= '9' {
			j++
		}
		if n, err := strconv.Atoi(body[pos+1 : j]); err == nil && n >= 1 {
			if n <= len(args) {
				return args[n-1], j, true
			}
			return "", j, true
		}
	}
	return "", pos, false
}

func evalBracePlaceholder(expr string, args []string, joinedArgs, rawArgs string) (string, bool) {
	if lhs, def, ok := strings.Cut(expr, ":-"); ok {
		if lhs == "@" {
			if hasNonEmptyArg(args) {
				return joinedArgs, true
			}
			return def, true
		}
		if lhs == "ARGUMENTS" {
			if rawArgs != "" {
				return rawArgs, true
			}
			return def, true
		}
		if n, ok := parsePositionalIndex(lhs); ok {
			if n <= len(args) && args[n-1] != "" {
				return args[n-1], true
			}
			return def, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(expr, "@:"); ok {
		startStr, lenStr, hasLen := strings.Cut(rest, ":")
		start, ok := parsePositionalIndex(startStr)
		if !ok {
			return "", false
		}
		idx := start - 1
		if idx >= len(args) {
			return "", true
		}
		slice := args[idx:]
		if hasLen {
			count, err := strconv.Atoi(lenStr)
			if err != nil || count < 0 {
				return "", false
			}
			if count < len(slice) {
				slice = slice[:count]
			}
		}
		return strings.Join(slice, " "), true
	}
	if expr == "@" {
		return joinedArgs, true
	}
	if expr == "ARGUMENTS" {
		return rawArgs, true
	}
	if n, ok := parsePositionalIndex(expr); ok {
		if n <= len(args) {
			return args[n-1], true
		}
		return "", true
	}
	return "", false
}

func hasNonEmptyArg(args []string) bool {
	for _, a := range args {
		if a != "" {
			return true
		}
	}
	return false
}

func parsePositionalIndex(s string) (int, bool) {
	if s == "" || s[0] < '1' || s[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1
}

func isIdentContinue(s string, idx int) bool {
	if idx >= len(s) {
		return false
	}
	c := s[idx]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}
