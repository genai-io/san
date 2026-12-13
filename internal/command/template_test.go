package command

import "testing"

func TestExpandTemplate(t *testing.T) {
	for _, tc := range []struct {
		name, body, args, want string
	}{
		{"positional", "Focus on $1 in $2.", "concurrency internal/runtime", "Focus on concurrency in internal/runtime."},
		{"quoted arg", "Fix $1 ($2).", `"auth bug" urgent`, "Fix auth bug (urgent)."},
		{"missing positional", "A=$1 B=$2", "only", "A=only B="},
		{"default used", "Focus on ${1:-correctness} in ${2:-repo}.", "", "Focus on correctness in repo."},
		{"default overridden", "Focus on ${1:-correctness} in ${2:-repo}.", "security cmd", "Focus on security in cmd."},
		{"all args", "Args: $@ | $ARGUMENTS", "one two three", "Args: one two three | one two three"},
		{"arguments preserves quotes", "Parsed: $@ | Raw: $ARGUMENTS", `compare "foo bar" baz`, `Parsed: compare foo bar baz | Raw: compare "foo bar" baz`},
		{"unclosed apostrophe prose", "Fix $1 / $2: $ARGUMENTS", "user's login bug", "Fix user's / login: user's login bug"},
		{"all default", "Run ${@:-all tests}", "", "Run all tests"},
		{"all default empty quoted args", "Run ${@:-all tests}", `"" ""`, "Run all tests"},
		{"arguments default", "Run ${ARGUMENTS:-all tests}", "", "Run all tests"},
		{"slice tail", "Rest: ${@:2}", "a b c d", "Rest: b c d"},
		{"slice length", "Mid: ${@:2:2}", "a b c d", "Mid: b c"},
		{"slice past end", "Rest: ${@:5}", "a b", "Rest: "},
		{"no re-expansion", "$1 and $2", "$2 literal", "$2 and literal"},
		{"escaped placeholders", `awk '{print \$1}' and \$@ and \$ARGUMENTS and \${1:-x}`, "val", `awk '{print $1}' and $@ and $ARGUMENTS and ${1:-x}`},
		{"preserves shell vars and escapes", `Keep $HOME, \$HOME, ${PATH}, $$, and $ARGUMENTS_EXTRA.`, "x", `Keep $HOME, \$HOME, ${PATH}, $$, and $ARGUMENTS_EXTRA.`},
		{"no dollar fast path", "plain text", "a b", "plain text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExpandTemplate(tc.body, tc.args); got != tc.want {
				t.Fatalf("ExpandTemplate(%q, %q) = %q, want %q", tc.body, tc.args, got, tc.want)
			}
		})
	}
}
