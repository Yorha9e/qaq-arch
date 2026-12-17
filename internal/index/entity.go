package index

import (
	"regexp"
	"strings"
)

// 实体/标识符抽取正则：query 与文档共用，命中后小写归一。
var entityRegexes = []*regexp.Regexp{
	regexp.MustCompile(`[a-z]+[A-Z][A-Za-z0-9]*`),
	regexp.MustCompile(`[a-z0-9]+(?:_[a-z0-9]+)+`),
	regexp.MustCompile(`[A-Za-z0-9]+(?:-[A-Za-z0-9]+)+`),
	regexp.MustCompile(`\d+\.\d+(?:\.\d+)*`),
	regexp.MustCompile(`[A-Z]{2,}`),
	regexp.MustCompile(`[A-Za-z0-9]*\d[A-Za-z0-9_.\-]*`),
}

const (
	sCamel    = 0
	sSnake    = 1
	sHyphen   = 2
	sVersion  = 3
	sAbbrev   = 4
	sDigit    = 5
	sPatternN = 6
)

// extractEntities 使用旧 S-run 切分与触发字符过滤，保持六正则全文扫描的并集语义。
// 六条正则的字符集都是 S=[A-Za-z0-9_.\-] 的子集，命中不会跨越 S-run 边界。
func extractEntities(text string) map[string]bool {
	set := make(map[string]bool)
	fillEntities(text, func(entity string) { set[entity] = true })
	return set
}

func fillEntities(text string, add func(string)) {
	if len(text) == 0 {
		return
	}
	var bufs [sPatternN]strings.Builder
	for i := 0; i < len(text); {
		for i < len(text) && !isSChar(text[i]) {
			i++
		}
		if i == len(text) {
			break
		}
		start := i
		var trig [sPatternN]bool
		for i < len(text) && isSChar(text[i]) {
			c := text[i]
			if i > start {
				prev := text[i-1]
				if isLower(prev) && isUpper(c) {
					trig[sCamel] = true
				}
				if isUpper(prev) && isUpper(c) {
					trig[sAbbrev] = true
				}
			}
			switch {
			case c == '_':
				trig[sSnake] = true
			case c == '-':
				trig[sHyphen] = true
			case c == '.':
				trig[sVersion] = true
			case isDigit(c):
				trig[sDigit] = true
			}
			i++
		}
		run := text[start:i]
		for k := 0; k < sPatternN; k++ {
			if trig[k] {
				bufs[k].WriteString(run)
				bufs[k].WriteByte('\n')
			}
		}
	}
	for k := 0; k < sPatternN; k++ {
		if bufs[k].Len() == 0 {
			continue
		}
		for _, match := range entityRegexes[k].FindAllString(bufs[k].String(), -1) {
			if entity := strings.ToLower(match); entity != "" {
				add(entity)
			}
		}
	}
}

func isSChar(c byte) bool {
	return isASCIILetter(c) || isDigit(c) || c == '_' || c == '.' || c == '-'
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
