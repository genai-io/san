package llm

import (
	"strings"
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
	// Explicit deep-thinking cues
	"ultrathink", "think hard", "think deeply", "deep dive",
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

var standardCodingSignals = []string{
	"implement", "write test", "add test", "unit test", "fix bug", "fix the",
	"create ", "build ", "edit ", "modify ", "update ", "add a ", "add an ",
	"add support", "wire ", "integrate", "patch ", "change ",
	"实现", "新增", "写测试", "补测试", "修复", "修改", "编写", "接入", "改造", "支持",
}

var simpleSignals = []string{
	"hi", "hello", "hey", "thanks", "thank you", "ok", "okay", "yes", "no", "lgtm", "continue",
	"你好", "谢谢", "好的", "可以", "继续", "行",
	"what is", "what does", "explain briefly", "summarize", "summary", "translate",
	"rename", "format", "typo", "git status", "git diff", "git log", "git branch",
	"list ", "show ", "check ", "where is", "find ", "how do i",
	"什么意思", "解释一下", "翻译", "总结", "重命名", "格式化", "拼写", "查一下", "看一下", "在哪里", "列出",
}

// ClassifyTask inspects prompt text, attachment presence, and prefix context
// size to return a conservative TaskComplexity and short human-readable reason.
func ClassifyTask(prompt string, hasImages bool, prefixTokens int) (TaskComplexity, string) {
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
	if prefixTokens >= 100_000 {
		return ComplexityComplex, "large-context"
	}

	// 2. Simple gate: strictly short, single-paragraph, text-only, no coding verbs.
	if !hasImages && codeFences == 0 && runes <= 140 && lines <= 3 {
		hasCodingVerb := false
		for _, sig := range standardCodingSignals {
			if strings.Contains(lower, sig) {
				hasCodingVerb = true
				break
			}
		}
		if !hasCodingVerb {
			for _, sig := range simpleSignals {
				if strings.Contains(lower, sig) {
					return ComplexitySimple, "simple-task"
				}
			}
			if runes <= 48 {
				return ComplexitySimple, "short-query"
			}
		}
	}

	// 3. Default conservative tier: standard engineering work.
	return ComplexityStandard, "standard"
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
