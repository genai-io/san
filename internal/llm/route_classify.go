package llm

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// TaskComplexity classifies a user prompt for quality-first cost routing.
// Uncertain or mixed prompts always bias upward (Standard or Complex) so
// complex work is never downgraded to save tokens.
type TaskComplexity string

const (
	ComplexitySimple   TaskComplexity = "simple"
	ComplexityStandard TaskComplexity = "standard"
	ComplexityComplex  TaskComplexity = "complex"
)

var complexSignals = []string{
	// Explicit deep-thinking cues (mirrors host_turn.go detectThinkingKeywords)
	"ultrathink", "think really hard", "think super hard", "maximum thinking",
	"think harder", "think hard", "think deeply", "think carefully", "deep dive",
	"仔细分析", "深入分析", "彻底排查", "认真思考",
	// Architecture, design, migration, refactoring
	"architecture", "architect", "design doc", "system design",
	"refactor", "rewrite", "migrate", "migration", "breaking change",
	"state machine", "protocol", "schema design", "trade-off", "tradeoff",
	"架构", "设计方案", "重构", "重写", "迁移", "状态机", "权衡",
	// Concurrency, reliability, security, performance, root-cause debugging
	"race condition", "deadlock", "concurrency", "concurrent", "memory leak",
	"security", "vulnerability", "audit", "root cause", "diagnose",
	"investigate", "debug", "optimize", "performance", "benchmark", "algorithm",
	"并发", "竞态", "死锁", "内存泄漏", "安全审计", "漏洞", "根因", "排查", "定位问题", "性能优化", "算法", "彻底修复",
	// Code review
	"code review", "review pr", "review this", "review the pr",
	"代码审查", "评审",
}

var stackTraceSignals = []string{
	"panic:", "goroutine ", "traceback (most recent call last)", "fail\t",
	"fatal error:", "segmentation fault", "data race",
}

var standardCodingWords = []string{
	"implement", "fix", "write", "create", "build", "edit", "modify", "update",
	"delete", "remove", "add", "wire", "integrate", "patch", "change", "test",
	"tests", "bug", "error", "fail", "failing", "flaking", "nil", "crash",
	"broken", "why",
}

var standardCodingCJK = []string{
	"实现", "新增", "写测试", "补测试", "修复", "修改", "编写", "接入", "改造", "支持", "删除", "为什么",
}

var simpleWholeUtterances = map[string]struct{}{
	"hi": {}, "hello": {}, "hey": {}, "thanks": {}, "thank you": {},
	"ok": {}, "okay": {}, "yes": {}, "no": {}, "yep": {}, "nope": {},
	"sure": {}, "lgtm": {}, "continue": {}, "go on": {}, "proceed": {},
	"你好": {}, "谢谢": {}, "好的": {}, "好": {}, "可以": {}, "继续": {}, "行": {}, "嗯": {},
}

var simpleWordSignals = []string{
	"what is", "what does", "explain briefly", "summarize", "summary", "translate",
	"rename", "format", "typo", "git status", "git diff", "git log", "git branch",
	"list", "show", "check", "where is", "find", "how do i",
}

var simpleCJKSignals = []string{
	"什么意思", "解释一下", "翻译", "总结", "重命名", "格式化", "拼写", "查一下", "看一下", "在哪里", "列出",
}

// ClassifyTask inspects prompt text and attachment presence to return a
// conservative TaskComplexity and short human-readable reason.
func ClassifyTask(prompt string, hasImages bool) (TaskComplexity, string) {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return ComplexityStandard, "standard"
	}
	lower := strings.ToLower(trimmed)
	runes := utf8.RuneCountInString(trimmed)
	lines := strings.Count(trimmed, "\n") + 1
	codeFences := strings.Count(trimmed, "```") / 2

	// 1. Complex signals are checked first so complex tasks are never downgraded.
	for _, sig := range stackTraceSignals {
		if strings.Contains(lower, sig) {
			return ComplexityComplex, "stack-trace"
		}
	}
	for _, sig := range complexSignals {
		if strings.Contains(lower, sig) {
			return ComplexityComplex, "complex-task"
		}
	}
	if codeFences >= 2 || runes >= 600 || lines >= 10 {
		return ComplexityComplex, "long-prompt"
	}
	if countListItems(trimmed) >= 3 {
		return ComplexityComplex, "multi-step"
	}
	if hasImages && runes >= 80 {
		return ComplexityComplex, "multimodal-analysis"
	}

	// 2. Simple gate: strictly short, single-paragraph, text-only, no coding cues.
	if !hasImages && codeFences == 0 && runes <= 140 && lines <= 3 {
		norm := normalizeWholeUtterance(lower)
		if _, ok := simpleWholeUtterances[norm]; ok {
			return ComplexitySimple, "simple-task"
		}
		if !hasCodingCue(lower) {
			for _, sig := range simpleWordSignals {
				if containsWordPhrase(lower, sig) {
					return ComplexitySimple, "simple-task"
				}
			}
			for _, sig := range simpleCJKSignals {
				if strings.Contains(lower, sig) {
					return ComplexitySimple, "simple-task"
				}
			}
		}
	}

	// 3. Default conservative tier: standard engineering work.
	return ComplexityStandard, "standard"
}

// FormatRouteReason maps internal router reason codes into concise,
// human-friendly status labels shared across the TUI status bar, transcript
// notices, and subagent activity rows.
func FormatRouteReason(raw string) (label string, escalated bool, isFallback bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, false
	}
	if rest, ok := strings.CutPrefix(trimmed, "sticky "); ok {
		return "cached " + strings.TrimSpace(rest), false, false
	}
	if rest, ok := strings.CutPrefix(trimmed, "escalate:"); ok {
		rest = strings.TrimSpace(rest)
		if rest == "standard" {
			return "↑ standard", true, false
		}
		sub, _, _ := FormatRouteReason(rest)
		if sub == "" {
			sub = "upgraded"
		}
		return "↑ " + sub, true, false
	}
	switch trimmed {
	case "standard":
		return "", false, false
	case "simple-task":
		return "fast", false, false
	case "complex-task":
		return "complex", false, false
	case "stack-trace":
		return "stack trace", false, false
	case "long-prompt":
		return "long prompt", false, false
	case "multi-step":
		return "multi-step", false, false
	case "multimodal-analysis":
		return "multimodal", false, false
	case "fallback", "fallback-main":
		return "fallback", false, true
	default:
		return trimmed, false, false
	}
}

func hasCodingCue(lower string) bool {
	for _, w := range standardCodingWords {
		if containsWordPhrase(lower, w) {
			return true
		}
	}
	for _, sig := range standardCodingCJK {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

func normalizeWholeUtterance(s string) string {
	trimmed := strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	return strings.Join(strings.Fields(trimmed), " ")
}

func containsWordPhrase(s, phrase string) bool {
	if phrase == "" || len(s) < len(phrase) {
		return false
	}
	for offset := 0; offset <= len(s)-len(phrase); {
		idx := strings.Index(s[offset:], phrase)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(phrase)
		leftOK := start == 0 || !isASCIIWordByte(s[start-1])
		rightOK := end == len(s) || !isASCIIWordByte(s[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func countListItems(s string) int {
	count := 0
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if len(t) < 3 {
			continue
		}
		if (t[0] == '-' || t[0] == '*') && t[1] == ' ' {
			count++
			continue
		}
		if t[0] >= '1' && t[0] <= '9' && (t[1] == '.' || t[1] == ')') && t[2] == ' ' {
			count++
		}
	}
	return count
}
