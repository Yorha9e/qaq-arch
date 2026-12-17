package index

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "to": true,
	"and": true, "or": true, "is": true, "are": true, "was": true,
	"were": true, "for": true, "on": true, "in": true, "with": true,
	"that": true, "this": true,
}

// tokenize 与旧 recall 包保持相同的英文/数字/汉字二元组口径。
func tokenize(text string) []string {
	var out []string
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case isASCIILetter(c):
			j := i + 1
			for j < len(text) && isTokenCont(text[j]) {
				j++
			}
			t := strings.ToLower(text[i:j])
			if len(t) >= 2 && !stopwords[t] {
				out = append(out, t)
			}
			i = j
		case isDigit(c):
			j := i
			for j < len(text) && isDigit(text[j]) {
				j++
			}
			for j < len(text) && text[j] == '.' && j+1 < len(text) && isDigit(text[j+1]) {
				j += 2
				for j < len(text) && isDigit(text[j]) {
					j++
				}
			}
			if j-i >= 2 {
				out = append(out, text[i:j])
			}
			i = j
		case c >= utf8.RuneSelf:
			r, size := utf8.DecodeRuneInString(text[i:])
			if !unicode.Is(unicode.Han, r) {
				i += size
				continue
			}
			j := i
			for j < len(text) {
				r2, s2 := utf8.DecodeRuneInString(text[j:])
				if !unicode.Is(unicode.Han, r2) {
					break
				}
				j += s2
			}
			out = append(out, cjkBigrams(text[i:j])...)
			i = j
		default:
			i++
		}
	}
	return out
}

func cjkBigrams(run string) []string {
	out := make([]string, 0, len(run)/3+1)
	prevStart, prevEnd, count := -1, -1, 0
	for i := 0; i < len(run); {
		_, size := utf8.DecodeRuneInString(run[i:])
		if prevStart >= 0 {
			out = append(out, run[prevStart:i+size])
		}
		prevStart, prevEnd = i, i+size
		count++
		i += size
	}
	if count == 1 {
		out = append(out, run[prevStart:prevEnd])
	}
	return out
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool       { return c >= '0' && c <= '9' }
func isTokenCont(c byte) bool {
	return isASCIILetter(c) || isDigit(c) || c == '_' || c == '.' || c == '-'
}

func isSignificant(token string) bool {
	if len(token) >= 3 {
		return true
	}
	for _, r := range token {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}
