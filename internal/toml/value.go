package toml

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

type valueParser struct {
	input string
	path  string
	line  int
	pos   int
}

func parseAssignment(text, path string, line int) ([]string, any, error) {
	parser := valueParser{input: text, path: path, line: line}
	keyPath, err := parser.parseKeyPath()
	if err != nil {
		return nil, nil, err
	}
	parser.skipWhitespace()
	if !parser.consume('=') {
		return nil, nil, parser.errorf("expected '=' after key")
	}
	parser.skipWhitespace()
	if parser.pos >= len(parser.input) {
		return nil, nil, parser.errorf("missing value")
	}

	value, err := parser.parseValue(0)
	if err != nil {
		return nil, nil, err
	}
	parser.skipWhitespace()
	if parser.pos != len(parser.input) {
		return nil, nil, parser.errorf("unexpected content after value")
	}
	return keyPath, value, nil
}

func (p *valueParser) parseValue(depth int) (any, error) {
	p.skipWhitespace()
	if p.pos >= len(p.input) {
		return nil, p.errorf("missing value")
	}

	switch p.input[p.pos] {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	case '[':
		return p.parseArray(depth)
	case '{':
		return p.parseInlineTable(depth)
	default:
		return p.parseAtom()
	}
}

func (p *valueParser) parseArray(depth int) ([]any, error) {
	if depth >= maxNestingDepth {
		return nil, p.errorf("maximum nesting depth of %d exceeded", maxNestingDepth)
	}
	p.pos++ // '['
	items := make([]any, 0)
	p.skipWhitespace()
	if p.consume(']') {
		return items, nil
	}

	for {
		if p.pos >= len(p.input) {
			return nil, p.errorf("unterminated array")
		}
		if p.input[p.pos] == ',' {
			return nil, p.errorf("missing array element")
		}
		item, err := p.parseValue(depth + 1)
		if err != nil {
			return nil, err
		}
		if len(items) >= maxCollectionEntries {
			return nil, p.errorf("array exceeds maximum of %d elements", maxCollectionEntries)
		}
		items = append(items, item)

		p.skipWhitespace()
		if p.consume(']') {
			return items, nil
		}
		if !p.consume(',') {
			if p.pos >= len(p.input) {
				return nil, p.errorf("unterminated array")
			}
			return nil, p.errorf("expected ',' or ']' in array")
		}
		p.skipWhitespace()
		if p.consume(']') {
			return items, nil
		}
		if p.pos >= len(p.input) {
			return nil, p.errorf("unterminated array")
		}
	}
}

func (p *valueParser) parseInlineTable(depth int) (map[string]any, error) {
	if depth >= maxNestingDepth {
		return nil, p.errorf("maximum nesting depth of %d exceeded", maxNestingDepth)
	}
	p.pos++ // '{'
	table := newTableNode(false)
	entries := 0
	p.skipWhitespace()
	if p.consume('}') {
		return table.toValue().(map[string]any), nil
	}

	for {
		if p.pos >= len(p.input) {
			return nil, p.errorf("unterminated inline table")
		}
		if p.input[p.pos] == ',' {
			return nil, p.errorf("missing inline table entry")
		}
		keyPath, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipWhitespace()
		if !p.consume('=') {
			return nil, p.errorf("expected '=' after inline table key")
		}
		p.skipWhitespace()
		if p.pos >= len(p.input) {
			return nil, p.errorf("missing value")
		}
		value, err := p.parseValue(depth + 1)
		if err != nil {
			return nil, err
		}
		if err := insertNode(table, keyPath, &node{kind: valueNode, value: value}); err != nil {
			return nil, p.errorf("%v", err)
		}
		entries++
		if entries > maxCollectionEntries {
			return nil, p.errorf("inline table exceeds maximum of %d entries", maxCollectionEntries)
		}

		p.skipWhitespace()
		if p.consume('}') {
			return table.toValue().(map[string]any), nil
		}
		if !p.consume(',') {
			if p.pos >= len(p.input) {
				return nil, p.errorf("unterminated inline table")
			}
			return nil, p.errorf("expected ',' or '}' in inline table")
		}
		p.skipWhitespace()
		if p.pos >= len(p.input) {
			return nil, p.errorf("unterminated inline table")
		}
		if p.input[p.pos] == '}' {
			return nil, p.errorf("trailing comma is not allowed in an inline table")
		}
	}
}

func (p *valueParser) parseAtom() (any, error) {
	start := p.pos
	for p.pos < len(p.input) && !isValueDelimiter(p.input[p.pos]) {
		p.pos++
	}
	if p.pos == start {
		return nil, p.errorf("missing value")
	}
	token := p.input[start:p.pos]
	switch token {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "inf", "+inf":
		return math.Inf(1), nil
	case "-inf":
		return math.Inf(-1), nil
	case "nan", "+nan", "-nan":
		return math.NaN(), nil
	}

	if validDecimalInteger(token) {
		value, err := strconv.ParseInt(strings.ReplaceAll(token, "_", ""), 10, 64)
		if err != nil {
			return nil, p.errorf("integer %s is outside the int64 range", shortValue(token))
		}
		return value, nil
	}
	if validDecimalFloat(token) {
		value, err := strconv.ParseFloat(strings.ReplaceAll(token, "_", ""), 64)
		if err != nil {
			return nil, p.errorf("invalid float64 value %s", shortValue(token))
		}
		return value, nil
	}
	return nil, p.errorf("invalid value %s", shortValue(token))
}

func (p *valueParser) parseKeyPath() ([]string, error) {
	keys := make([]string, 0, 2)
	for {
		p.skipWhitespace()
		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		if len(keys) >= maxKeyPathDepth {
			return nil, p.errorf("maximum key path depth of %d exceeded", maxKeyPathDepth)
		}
		keys = append(keys, key)

		p.skipWhitespace()
		if p.pos < len(p.input) && p.input[p.pos] == '.' {
			p.pos++
			continue
		}
		return keys, nil
	}
}

func (p *valueParser) parseKey() (string, error) {
	if p.pos >= len(p.input) {
		return "", p.errorf("expected key")
	}
	switch p.input[p.pos] {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	}

	start := p.pos
	for p.pos < len(p.input) && isBareKeyByte(p.input[p.pos]) {
		p.pos++
	}
	if p.pos == start {
		return "", p.errorf("expected bare or quoted key")
	}
	return p.input[start:p.pos], nil
}

func (p *valueParser) parseBasicString() (string, error) {
	if strings.HasPrefix(p.input[p.pos:], `"""`) {
		return "", p.errorf("multiline strings are not supported")
	}
	p.pos++ // opening quote
	var result strings.Builder
	for p.pos < len(p.input) {
		char := p.input[p.pos]
		switch char {
		case '"':
			p.pos++
			return result.String(), nil
		case '\\':
			p.pos++
			if p.pos >= len(p.input) {
				return "", p.errorf("unterminated basic string")
			}
			escape := p.input[p.pos]
			p.pos++
			switch escape {
			case '"':
				result.WriteByte('"')
			case '\\':
				result.WriteByte('\\')
			case 'b':
				result.WriteByte('\b')
			case 't':
				result.WriteByte('\t')
			case 'n':
				result.WriteByte('\n')
			case 'f':
				result.WriteByte('\f')
			case 'r':
				result.WriteByte('\r')
			case 'u':
				value, err := p.parseUnicodeEscape(4)
				if err != nil {
					return "", err
				}
				result.WriteRune(value)
			case 'U':
				value, err := p.parseUnicodeEscape(8)
				if err != nil {
					return "", err
				}
				result.WriteRune(value)
			default:
				return "", p.errorf("invalid escape sequence \\%c", escape)
			}
		default:
			if char == 0x7f || (char < 0x20 && char != '\t') {
				return "", p.errorf("control character in basic string")
			}
			result.WriteByte(char)
			p.pos++
		}
	}
	return "", p.errorf("unterminated basic string")
}

func (p *valueParser) parseLiteralString() (string, error) {
	if strings.HasPrefix(p.input[p.pos:], "'''") {
		return "", p.errorf("multiline strings are not supported")
	}
	p.pos++ // opening quote
	start := p.pos
	for p.pos < len(p.input) {
		char := p.input[p.pos]
		if char == '\'' {
			value := p.input[start:p.pos]
			p.pos++
			return value, nil
		}
		if char == 0x7f || (char < 0x20 && char != '\t') {
			return "", p.errorf("control character in literal string")
		}
		p.pos++
	}
	return "", p.errorf("unterminated literal string")
}

func (p *valueParser) parseUnicodeEscape(digits int) (rune, error) {
	if p.pos+digits > len(p.input) {
		return 0, p.errorf("incomplete Unicode escape")
	}
	var value uint32
	for index := 0; index < digits; index++ {
		char := p.input[p.pos]
		p.pos++
		var digit byte
		switch {
		case char >= '0' && char <= '9':
			digit = char - '0'
		case char >= 'a' && char <= 'f':
			digit = char - 'a' + 10
		case char >= 'A' && char <= 'F':
			digit = char - 'A' + 10
		default:
			return 0, p.errorf("invalid Unicode escape")
		}
		value = value*16 + uint32(digit)
	}
	if value > utf8.MaxRune || (value >= 0xd800 && value <= 0xdfff) {
		return 0, p.errorf("invalid Unicode scalar value")
	}
	return rune(value), nil
}

func (p *valueParser) skipWhitespace() {
	for p.pos < len(p.input) {
		switch p.input[p.pos] {
		case ' ', '\t', '\n':
			p.pos++
		default:
			return
		}
	}
}

func (p *valueParser) consume(char byte) bool {
	if p.pos >= len(p.input) || p.input[p.pos] != char {
		return false
	}
	p.pos++
	return true
}

func (p *valueParser) consumeString(suffix string) bool {
	if !strings.HasPrefix(p.input[p.pos:], suffix) {
		return false
	}
	p.pos += len(suffix)
	return true
}

func (p *valueParser) errorf(format string, args ...any) error {
	position := p.pos
	if position > len(p.input) {
		position = len(p.input)
	}
	line := p.line + strings.Count(p.input[:position], "\n")
	return newError(p.path, line, format, args...)
}

func isValueDelimiter(char byte) bool {
	switch char {
	case ' ', '\t', '\n', ',', ']', '}':
		return true
	default:
		return false
	}
}

func isBareKeyByte(char byte) bool {
	return (char >= 'a' && char <= 'z') ||
		(char >= 'A' && char <= 'Z') ||
		(char >= '0' && char <= '9') ||
		char == '_' || char == '-'
}

func validDecimalInteger(token string) bool {
	if token == "" {
		return false
	}
	index := 0
	if token[index] == '+' || token[index] == '-' {
		index++
		if index == len(token) {
			return false
		}
	}
	if token[index] == '0' {
		return index+1 == len(token)
	}
	if token[index] < '1' || token[index] > '9' {
		return false
	}
	index++
	for index < len(token) {
		if isDigit(token[index]) {
			index++
			continue
		}
		if token[index] != '_' || index+1 >= len(token) || !isDigit(token[index+1]) {
			return false
		}
		index += 2
	}
	return true
}

func validDecimalFloat(token string) bool {
	if token == "" {
		return false
	}
	number := token
	if number[0] == '+' || number[0] == '-' {
		number = number[1:]
		if number == "" {
			return false
		}
	}

	exponent := strings.IndexAny(number, "eE")
	if exponent >= 0 {
		if !validExponent(number[exponent+1:]) {
			return false
		}
		number = number[:exponent]
	}

	point := strings.IndexByte(number, '.')
	if point < 0 {
		return exponent >= 0 && validDecimalInteger(number)
	}
	if strings.IndexByte(number[point+1:], '.') >= 0 {
		return false
	}
	integerPart := number[:point]
	fractionPart := number[point+1:]
	return validDecimalInteger(integerPart) && validDecimalDigits(fractionPart)
}

func validExponent(token string) bool {
	if token == "" {
		return false
	}
	if token[0] == '+' || token[0] == '-' {
		token = token[1:]
	}
	return validDecimalDigits(token)
}

func validDecimalDigits(token string) bool {
	if token == "" {
		return false
	}
	for index := 0; index < len(token); index++ {
		if isDigit(token[index]) {
			continue
		}
		if token[index] != '_' || index+1 >= len(token) || !isDigit(token[index+1]) {
			return false
		}
		index++
	}
	return true
}

func isDigit(char byte) bool {
	return char >= '0' && char <= '9'
}

func shortValue(value string) string {
	if len(value) <= 80 {
		return strconv.Quote(value)
	}
	return strconv.Quote(value[:77] + "...")
}
