package toml

import "strings"

// scanPhysicalLine removes comments and tracks container delimiters. Quote
// state is intentionally local to a physical line: multiline strings are not
// part of this subset, while arrays and inline tables may cross lines.
func scanPhysicalLine(line string, delimiters []byte, path string, lineNumber int) (string, []byte, error) {
	var quote byte
	escaped := false

	for index := 0; index < len(line); index++ {
		char := line[index]
		if quote != 0 {
			if char == 0x7f || (char < 0x20 && char != '\t') {
				return "", delimiters, newError(path, lineNumber, "control character in string")
			}
			if quote == '"' {
				switch {
				case escaped:
					escaped = false
				case char == '\\':
					escaped = true
				case char == '"':
					quote = 0
				}
			} else if char == '\'' {
				quote = 0
			}
			continue
		}

		switch char {
		case '#':
			return strings.TrimRight(line[:index], " \t"), delimiters, nil
		case '"', '\'':
			quote = char
		case '[', '{':
			delimiters = append(delimiters, char)
			if len(delimiters) > maxNestingDepth {
				return "", delimiters, newError(path, lineNumber, "maximum nesting depth of %d exceeded", maxNestingDepth)
			}
		case ']', '}':
			if len(delimiters) == 0 {
				return "", delimiters, newError(path, lineNumber, "unexpected closing delimiter %q", char)
			}
			opening := delimiters[len(delimiters)-1]
			if (char == ']' && opening != '[') || (char == '}' && opening != '{') {
				return "", delimiters, newError(path, lineNumber, "mismatched closing delimiter %q", char)
			}
			delimiters = delimiters[:len(delimiters)-1]
		default:
			if char == 0x7f || (char < 0x20 && char != '\t') {
				return "", delimiters, newError(path, lineNumber, "control character outside string")
			}
		}
	}

	if quote != 0 {
		return "", delimiters, newError(path, lineNumber, "unterminated string")
	}
	return strings.TrimRight(line, " \t"), delimiters, nil
}
