package core

import (
	"testing"
	"unicode/utf8"
)

func TestUTF8PrefixAndSuffix(t *testing.T) {
	const s = "a界b好c" // bytes: a(1) 界(3) b(1) 好(3) c(1) = 9 bytes
	for _, limit := range []int{-5, 0, 1, 2, 3, 4, 5, 8, 9, 20} {
		pre := UTF8Prefix(s, limit)
		if !utf8.ValidString(pre) || len(pre) > max(0, limit) {
			t.Fatalf("UTF8Prefix(%d) = %q (len %d)", limit, pre, len(pre))
		}
		suf := UTF8Suffix(s, limit)
		if !utf8.ValidString(suf) || len(suf) > max(0, limit) {
			t.Fatalf("UTF8Suffix(%d) = %q (len %d)", limit, suf, len(suf))
		}
	}
	if got := UTF8Suffix(s, 0); got != "" {
		t.Fatalf("UTF8Suffix(0) = %q, want empty", got)
	}
	if got := UTF8Suffix(s, -1); got != "" {
		t.Fatalf("UTF8Suffix(-1) = %q, want empty", got)
	}
	if got := UTF8Suffix(s, 3); got != "c" {
		t.Fatalf("UTF8Suffix(3) = %q, want %q", got, "c")
	}
	if got := UTF8Suffix(s, 4); got != "好c" {
		t.Fatalf("UTF8Suffix(4) = %q, want %q", got, "好c")
	}
	if got := UTF8Suffix(s, 9); got != s {
		t.Fatalf("UTF8Suffix(9) = %q, want %q", got, s)
	}
}
