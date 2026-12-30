package blink

import (
	"strings"
	"unicode/utf8"
)

const (
	maxIdleBlinkRunes = 400
	maxIdleBlinkLines = 3
)

var warmContinuations = map[string]bool{
	"y": true, "yes": true, "ok": true, "okay": true, "sure": true, "yep": true, "yeah": true,
	"continue": true, "go": true, "go ahead": true, "proceed": true, "do it": true, "lgtm": true,
	"apply": true, "looks good": true, "sounds good": true, "ship it": true,
	"1": true, "2": true, "3": true, "4": true, "5": true,
	"a": true, "b": true, "c": true,
	"好": true, "好的": true, "行": true, "可以": true, "继续": true, "改吧": true,
	"同意": true, "确认": true, "开始": true, "执行": true, "嗯": true, "对": true, "是的": true,
}

var explicitWorkPrefixes = []string{
	"fix ", "edit ", "write ", "implement ", "refactor ", "run ", "test ",
	"commit ", "push ", "create ", "delete ", "remove ", "add ", "update ",
	"rename ", "debug ", "build ", "install ", "migrate ", "replace ",
	"帮我改", "帮我写", "帮我修", "帮我实现", "帮我重构", "帮我加", "帮我删",
	"修改", "重构", "修复", "实现", "跑一下", "运行", "执行", "提交",
	"删掉", "删除", "新建", "创建", "加上", "添加", "补上", "写个", "写一个",
}

// ShouldBypassIdle is the 0ms deterministic gate for idle-turn submissions.
// It errs conservatively toward System 2 so obvious coding tasks and warm-cache
// continuations never pay an extra fast-model hop.
func ShouldBypassIdle(input string, hasImages bool, warmCache bool) (bool, string) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return true, "empty"
	}
	if hasImages {
		return true, "images"
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "@") {
		return true, "command-or-mention"
	}
	if strings.Contains(trimmed, "```") {
		return true, "code-fence"
	}
	if strings.Count(trimmed, "\n") >= maxIdleBlinkLines {
		return true, "multiline"
	}
	if utf8.RuneCountInString(trimmed) > maxIdleBlinkRunes {
		return true, "long-input"
	}
	if hasFileRefToken(trimmed) {
		return true, "file-ref"
	}

	lower := strings.ToLower(trimmed)
	if warmCache && isWarmContinuation(lower) {
		return true, "warm-continuation"
	}
	for _, prefix := range explicitWorkPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true, "explicit-work"
		}
	}
	return false, ""
}

func isWarmContinuation(lower string) bool {
	cleaned := strings.TrimRight(strings.TrimSpace(lower), ".!?,。！？，")
	if utf8.RuneCountInString(cleaned) > 24 {
		return false
	}
	return warmContinuations[cleaned]
}

func hasFileRefToken(s string) bool {
	for _, tok := range strings.Fields(s) {
		if len(tok) > 1 && tok[0] == '@' && (strings.ContainsRune(tok, '/') || strings.ContainsRune(tok, '.')) {
			return true
		}
	}
	return false
}
