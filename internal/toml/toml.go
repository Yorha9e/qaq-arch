// Package toml implements the strict TOML subset used by QAQ configuration.
//
// The parser supports dotted and quoted keys, tables, arrays of tables,
// single-line basic and literal strings, booleans, decimal int64 and float64
// values, nested arrays, and inline tables. Arrays may span lines and may have
// a trailing comma. Inline tables may also span lines so that callers can use
// one logical-line assembler for both container forms.
//
// Dates, multiline strings, and non-decimal integers are deliberately outside
// this subset. Tables decode to map[string]any and both arrays and arrays of
// tables decode to []any.
//
// Parse errors are returned as *Error values. Path is the filename supplied to
// ParseFile, or "<input>" for Parse. Line is one-based for syntax errors and is
// zero for file-open and file-read errors.
package toml

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	maxDocumentBytes     = 16 << 20
	maxPhysicalLineBytes = 1 << 20
	maxLogicalLineBytes  = 4 << 20
	maxNestingDepth      = 128
	maxKeyPathDepth      = 128
	maxCollectionEntries = 1 << 20
)

const inputPath = "<input>"

// Error describes a TOML parse or file error.
type Error struct {
	Path    string
	Line    int
	Message string
	Err     error
}

// Error implements error.
func (e *Error) Error() string {
	path := e.Path
	if path == "" {
		path = inputPath
	}
	message := e.Message
	if message == "" && e.Err != nil {
		message = e.Err.Error()
	}
	if e.Line > 0 {
		return fmt.Sprintf("toml: %s:%d: %s", path, e.Line, message)
	}
	return fmt.Sprintf("toml: %s: %s", path, message)
}

// Unwrap returns the underlying file error, when one exists.
func (e *Error) Unwrap() error {
	return e.Err
}

// ParseFile reads and parses a TOML file.
func ParseFile(path string) (map[string]any, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, &Error{Path: path, Message: fmt.Sprintf("open file: %v", err), Err: err}
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxDocumentBytes+1))
	if err != nil {
		return nil, &Error{Path: path, Message: fmt.Sprintf("read file: %v", err), Err: err}
	}
	return parseDocument(data, path)
}

// Parse parses a TOML document. Errors use "<input>" as their path.
func Parse(data []byte) (map[string]any, error) {
	return parseDocument(data, inputPath)
}

type logicalLine struct {
	text string
	line int
}

func parseDocument(data []byte, path string) (map[string]any, error) {
	if !utf8.Valid(data) {
		return nil, newError(path, invalidUTF8Line(data), "document is not valid UTF-8")
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if len(data) > maxDocumentBytes {
		return nil, newError(path, 1, "document exceeds maximum size of %d bytes", maxDocumentBytes)
	}

	lines, err := assembleLogicalLines(data, path)
	if err != nil {
		return nil, err
	}

	root := newTableNode(false)
	current := root
	for _, line := range lines {
		if strings.HasPrefix(line.text, "[") {
			keyPath, arrayOfTables, err := parseTableHeader(line.text, path, line.line)
			if err != nil {
				return nil, err
			}
			next, err := enterTable(root, keyPath, arrayOfTables)
			if err != nil {
				return nil, newError(path, line.line, "%v", err)
			}
			current = next
			continue
		}

		keyPath, value, err := parseAssignment(line.text, path, line.line)
		if err != nil {
			return nil, err
		}
		if err := insertNode(current, keyPath, &node{kind: valueNode, value: value}); err != nil {
			return nil, newError(path, line.line, "%v", err)
		}
	}

	return root.toValue().(map[string]any), nil
}

func assembleLogicalLines(data []byte, path string) ([]logicalLine, error) {
	var lines []logicalLine
	var builder strings.Builder
	var delimiters []byte
	startLine := 0
	header := false

	// Walk lines without bytes.Split so a document containing many short lines
	// cannot allocate a slice entry for every physical line.
	for offset, lineNumber := 0, 1; offset < len(data); lineNumber++ {
		relativeEnd := bytes.IndexByte(data[offset:], '\n')
		hadNewline := relativeEnd >= 0
		end := len(data)
		if hadNewline {
			end = offset + relativeEnd
		}
		line := string(data[offset:end])
		offset = end
		if hadNewline {
			offset++
		}
		if hadNewline && strings.HasSuffix(line, "\r") {
			line = strings.TrimSuffix(line, "\r")
		}
		if strings.ContainsRune(line, '\r') {
			return nil, newError(path, lineNumber, "bare carriage return; use LF or CRLF")
		}
		if len(line) > maxPhysicalLineBytes {
			return nil, newError(path, lineNumber, "physical line exceeds maximum length of %d bytes", maxPhysicalLineBytes)
		}

		clean, nextDelimiters, err := scanPhysicalLine(line, delimiters, path, lineNumber)
		if err != nil {
			return nil, err
		}
		delimiters = nextDelimiters
		clean = strings.Trim(clean, " \t")

		if startLine == 0 {
			if clean == "" {
				continue
			}
			startLine = lineNumber
			header = strings.HasPrefix(clean, "[")
			builder.WriteString(clean)
		} else {
			builder.WriteByte('\n')
			builder.WriteString(clean)
		}

		if builder.Len() > maxLogicalLineBytes {
			return nil, newError(path, startLine, "logical line exceeds maximum length of %d bytes", maxLogicalLineBytes)
		}

		if len(delimiters) == 0 {
			lines = append(lines, logicalLine{text: builder.String(), line: startLine})
			builder.Reset()
			startLine = 0
			header = false
			continue
		}
		if header && startLine == lineNumber {
			return nil, newError(path, lineNumber, "table header must be closed on the same line")
		}
	}

	if startLine != 0 {
		kind := "value"
		if len(delimiters) > 0 {
			switch delimiters[len(delimiters)-1] {
			case '[':
				kind = "array"
			case '{':
				kind = "inline table"
			}
		}
		return nil, newError(path, startLine, "unterminated %s", kind)
	}
	return lines, nil
}

func invalidUTF8Line(data []byte) int {
	for index := 0; index < len(data); {
		r, size := utf8.DecodeRune(data[index:])
		if r == utf8.RuneError && size == 1 {
			return bytes.Count(data[:index], []byte{'\n'}) + 1
		}
		index += size
	}
	return 1
}

func newError(path string, line int, format string, args ...any) *Error {
	if path == "" {
		path = inputPath
	}
	return &Error{Path: path, Line: line, Message: fmt.Sprintf(format, args...)}
}
