package command

import (
	"strconv"
	"strings"
)

// ExpandTemplate substitutes positional placeholders ($1, $@, $ARGUMENTS,
// ${1:-default}, ${@:-default}, ${@:N}, ${@:N:L}) in body using arguments
// parsed by ScanArguments. Substitutions run in one pass so argument values
// are never re-expanded, and unrecognized $var references are left intact.
func ExpandTemplate(body, rawArgs string) string {
	if !strings.ContainsRune(body, '$') {
		return body
	}
	scanned, _ := ScanArguments(rawArgs)
	args := make([]string, len(scanned))
	for i, a := range scanned {
		args[i] = a.Value
	}
	all := strings.Join(args, " ")

	var b strings.Builder
	b.Grow(len(body))
	for i := 0; i < len(body); {
		if body[i] != '$' || i+1 >= len(body) {
			b.WriteByte(body[i])
			i++
			continue
		}
		if body[i+1] == '{' {
			if end := strings.IndexByte(body[i+2:], '}'); end >= 0 {
				expr := body[i+2 : i+2+end]
				if val, ok := evalBraceExpr(expr, args, all); ok {
					b.WriteString(val)
					i += end + 3
					continue
				}
			}
			b.WriteByte('$')
			i++
			continue
		}
		if body[i+1] == '@' {
			b.WriteString(all)
			i += 2
			continue
		}
		if strings.HasPrefix(body[i+1:], "ARGUMENTS") && !isIdentContinue(body, i+10) {
			b.WriteString(all)
			i += 10
			continue
		}
		if body[i+1] >= '1' && body[i+1] <= '9' {
			j := i + 1
			for j < len(body) && body[j] >= '0' && body[j] <= '9' {
				j++
			}
			if n, err := strconv.Atoi(body[i+1 : j]); err == nil && n >= 1 {
				if n <= len(args) {
					b.WriteString(args[n-1])
				}
				i = j
				continue
			}
		}
		b.WriteByte('$')
		i++
	}
	return b.String()
}

func evalBraceExpr(expr string, args []string, all string) (string, bool) {
	if lhs, def, ok := strings.Cut(expr, ":-"); ok {
		if lhs == "@" || lhs == "ARGUMENTS" {
			if all != "" {
				return all, true
			}
			return def, true
		}
		if n, ok := parsePositional(lhs); ok {
			if n <= len(args) && args[n-1] != "" {
				return args[n-1], true
			}
			return def, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(expr, "@:"); ok {
		startStr, lenStr, hasLen := strings.Cut(rest, ":")
		start, ok := parsePositional(startStr)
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
	if expr == "@" || expr == "ARGUMENTS" {
		return all, true
	}
	if n, ok := parsePositional(expr); ok {
		if n <= len(args) {
			return args[n-1], true
		}
		return "", true
	}
	return "", false
}

func parsePositional(s string) (int, bool) {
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
