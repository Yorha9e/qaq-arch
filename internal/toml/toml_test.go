package toml

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseArrayOfTablesAppendsNewMaps(t *testing.T) {
	input := `
[[timeline.distance_bands]]
max = 0
multiplier = 1.0
[timeline.distance_bands.metadata]
label = "first"

[[timeline.distance_bands]]
max = -1
multiplier = 0.6
`
	root := mustParse(t, input)
	timeline := root["timeline"].(map[string]any)
	bands := timeline["distance_bands"].([]any)
	if len(bands) != 2 {
		t.Fatalf("distance_bands length = %d, want 2", len(bands))
	}
	first := bands[0].(map[string]any)
	second := bands[1].(map[string]any)
	if first["max"] != int64(0) || first["multiplier"] != float64(1) {
		t.Fatalf("first band = %#v", first)
	}
	if _, ok := first["metadata"].(map[string]any); !ok {
		t.Fatalf("first band metadata = %#v", first["metadata"])
	}
	if second["max"] != int64(-1) || second["multiplier"] != float64(0.6) {
		t.Fatalf("second band = %#v", second)
	}
	if _, exists := second["metadata"]; exists {
		t.Fatalf("second band unexpectedly reused first element: %#v", second)
	}
}

func TestParseNestedArraysOfTablesUseLastElement(t *testing.T) {
	input := `
[[fruits]]
name = "apple"
[[fruits.varieties]]
name = "red"
[[fruits.varieties]]
name = "green"

[[fruits]]
name = "banana"
[[fruits.varieties]]
name = "plantain"
`
	root := mustParse(t, input)
	fruits := root["fruits"].([]any)
	if len(fruits) != 2 {
		t.Fatalf("fruits length = %d, want 2", len(fruits))
	}
	apple := fruits[0].(map[string]any)
	banana := fruits[1].(map[string]any)
	appleVarieties := apple["varieties"].([]any)
	bananaVarieties := banana["varieties"].([]any)
	if len(appleVarieties) != 2 || len(bananaVarieties) != 1 {
		t.Fatalf("variety lengths = %d, %d", len(appleVarieties), len(bananaVarieties))
	}
	if appleVarieties[1].(map[string]any)["name"] != "green" {
		t.Fatalf("apple varieties = %#v", appleVarieties)
	}
	if bananaVarieties[0].(map[string]any)["name"] != "plantain" {
		t.Fatalf("banana varieties = %#v", bananaVarieties)
	}
}

func TestParseMultilineArraysAndInlineTables(t *testing.T) {
	input := `
values = [
  "a#b", # a comment outside the string
  "c",
  [1, 2,],
  { x = 1, y = [true, false] },
  {
    nested = { value = "line#1" },
    list = [
      3,
      4,
    ]
  },
]
empty = []
table = {}
`
	root := mustParse(t, input)
	want := []any{
		"a#b",
		"c",
		[]any{int64(1), int64(2)},
		map[string]any{"x": int64(1), "y": []any{true, false}},
		map[string]any{
			"nested": map[string]any{"value": "line#1"},
			"list":   []any{int64(3), int64(4)},
		},
	}
	if !reflect.DeepEqual(root["values"], want) {
		t.Fatalf("values = %#v, want %#v", root["values"], want)
	}
	if got, ok := root["empty"].([]any); !ok || len(got) != 0 {
		t.Fatalf("empty = %#v", root["empty"])
	}
	if got, ok := root["table"].(map[string]any); !ok || len(got) != 0 {
		t.Fatalf("table = %#v", root["table"])
	}
}

func TestParseCommentsStringsAndQuotedKeys(t *testing.T) {
	input := `
double = "hash # and quote \" and slash \\" # real comment
literal = 'hash # and quote " and slash \' # real comment
"key#with=chars" = "value"
'literal.key' = 'ok'
escaped = "line\n\t\u4e16\U0001F600"
`
	root := mustParse(t, input)
	want := map[string]any{
		"double":         `hash # and quote " and slash \`,
		"literal":        `hash # and quote " and slash \`,
		"key#with=chars": "value",
		"literal.key":    "ok",
		"escaped":        "line\n\t世😀",
	}
	if !reflect.DeepEqual(root, want) {
		t.Fatalf("root = %#v, want %#v", root, want)
	}
}

func TestParseBOMAndCRLF(t *testing.T) {
	input := "\ufeffroot = \"ok\"\r\n\r\n[table]\r\nvalue = [\r\n 1,\r\n 2,\r\n]\r\n"
	root := mustParse(t, input)
	want := map[string]any{
		"root": "ok",
		"table": map[string]any{
			"value": []any{int64(1), int64(2)},
		},
	}
	if !reflect.DeepEqual(root, want) {
		t.Fatalf("root = %#v, want %#v", root, want)
	}
}

func TestParseNumbersAndBooleans(t *testing.T) {
	input := `
min = -9223372036854775808
max = 9223372036854775807
plus = +42
underscored = 1_000_000
float = -1_2.3_4e+2
enabled = true
disabled = false
positive_inf = +inf
negative_inf = -inf
not_a_number = nan
`
	root := mustParse(t, input)
	if root["min"] != int64(-9223372036854775808) || root["max"] != int64(9223372036854775807) {
		t.Fatalf("int64 boundaries = %#v, %#v", root["min"], root["max"])
	}
	if root["plus"] != int64(42) || root["underscored"] != int64(1000000) {
		t.Fatalf("integers = %#v, %#v", root["plus"], root["underscored"])
	}
	if root["float"] != float64(-1234) {
		t.Fatalf("float = %#v", root["float"])
	}
	if root["enabled"] != true || root["disabled"] != false {
		t.Fatalf("booleans = %#v, %#v", root["enabled"], root["disabled"])
	}
	if !math.IsInf(root["positive_inf"].(float64), 1) || !math.IsInf(root["negative_inf"].(float64), -1) {
		t.Fatalf("infinities = %#v, %#v", root["positive_inf"], root["negative_inf"])
	}
	if !math.IsNaN(root["not_a_number"].(float64)) {
		t.Fatalf("nan = %#v", root["not_a_number"])
	}
}

func TestParseDottedAndQuotedKeys(t *testing.T) {
	input := `
a . b = 1
a.c = 2
"literal.dot" = 3
['table.with.dot']
"x.y" = true
`
	root := mustParse(t, input)
	want := map[string]any{
		"a": map[string]any{
			"b": int64(1),
			"c": int64(2),
		},
		"literal.dot": int64(3),
		"table.with.dot": map[string]any{
			"x.y": true,
		},
	}
	if !reflect.DeepEqual(root, want) {
		t.Fatalf("root = %#v, want %#v", root, want)
	}
}

func TestImplicitSuperTableAndPerElementTables(t *testing.T) {
	input := `
[a.b]
x = 1
[a]
y = 2

[[items]]
id = 1
[items.details]
x = "first"

[[items]]
id = 2
[items.details]
x = "second"
`
	root := mustParse(t, input)
	a := root["a"].(map[string]any)
	if !reflect.DeepEqual(a, map[string]any{"b": map[string]any{"x": int64(1)}, "y": int64(2)}) {
		t.Fatalf("a = %#v", a)
	}
	items := root["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items length = %d, want 2", len(items))
	}
	first := items[0].(map[string]any)
	second := items[1].(map[string]any)
	if first["details"].(map[string]any)["x"] != "first" || second["details"].(map[string]any)["x"] != "second" {
		t.Fatalf("items = %#v", items)
	}
}

func TestDottedKeyCanExtendImplicitTable(t *testing.T) {
	input := `
[a.b.c]
x = 1
[a]
b.d = 2
`
	root := mustParse(t, input)
	want := map[string]any{
		"a": map[string]any{
			"b": map[string]any{
				"c": map[string]any{"x": int64(1)},
				"d": int64(2),
			},
		},
	}
	if !reflect.DeepEqual(root, want) {
		t.Fatalf("root = %#v, want %#v", root, want)
	}
}

func TestParseRejectsConflictsAndDuplicates(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		line    int
		message string
	}{
		{name: "duplicate key", input: "a = 1\na = 2\n", line: 2, message: "duplicate key"},
		{name: "duplicate table", input: "[a]\n[a]\n", line: 2, message: "duplicate table"},
		{name: "duplicate nested table", input: "[a.b]\n[a.b]\n", line: 2, message: "duplicate table"},
		{name: "scalar then table", input: "a = 1\n[a]\n", line: 2, message: "conflicts with a value"},
		{name: "table then scalar child", input: "[a]\nb = 1\n[a.b]\n", line: 3, message: "conflicts with a value"},
		{name: "inline table then header", input: "a = { b = 1 }\n[a]\n", line: 2, message: "conflicts with a value"},
		{name: "array then array of tables", input: "a = [{ b = 1 }]\n[[a]]\n", line: 2, message: "conflicts with a value"},
		{name: "table then array of tables", input: "[a]\n[[a]]\n", line: 2, message: "conflicts with a table"},
		{name: "array of tables then table", input: "[[a]]\n[a]\n", line: 2, message: "conflicts with an array-of-tables"},
		{name: "dotted key then header", input: "a.b = 1\n[a]\n", line: 2, message: "duplicate table"},
		{name: "dotted child then header", input: "[a]\nb.c = 1\n[a.b]\n", line: 3, message: "duplicate table"},
		{name: "header table then dotted child", input: "[a.b]\nc = 1\n[a]\nb.d = 2\n", line: 4, message: "conflicts with a table"},
		{name: "duplicate inline key", input: "a = { b = 1, b = 2 }\n", line: 1, message: "duplicate key"},
		{name: "inline dotted conflict", input: "a = { b = 1, b.c = 2 }\n", line: 1, message: "conflicts with a value"},
		{name: "inline trailing comma", input: "a = { b = 1, }\n", line: 1, message: "trailing comma"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Parse([]byte(test.input))
			requireParseError(t, err, inputPath, test.line, test.message)
		})
	}
}

func TestUnterminatedValuesReportPathAndLine(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		line    int
		message string
	}{
		{name: "array", input: "ok = 1\nbad = [1,\n 2,\n", line: 2, message: "unterminated array"},
		{name: "inline table", input: "ok = 1\n\nbad = { a = 1\n", line: 3, message: "unterminated inline table"},
		{name: "basic string", input: "ok = 1\nbad = \"unterminated\n", line: 2, message: "unterminated string"},
		{name: "literal string", input: "ok = 1\nbad = 'unterminated\n", line: 2, message: "unterminated string"},
		{name: "mismatched delimiter", input: "ok = 1\nbad = [1}\n", line: 2, message: "mismatched closing delimiter"},
		{name: "missing value", input: "ok = 1\nbad =\n", line: 2, message: "missing value"},
		{name: "table header", input: "ok = 1\n[bad\n", line: 2, message: "table header"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Parse([]byte(test.input))
			requireParseError(t, err, inputPath, test.line, test.message)
		})
	}
}

func TestParseFileReportsFilenameAndClosesFile(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "profile.toml")
	if err := os.WriteFile(path, []byte("ok = 1\nbad = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ParseFile(path)
	requireParseError(t, err, path, 2, "unterminated array")
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove parsed file: %v", err)
	}

	validPath := filepath.Join(directory, "valid.toml")
	if err := os.WriteFile(validPath, []byte("\ufeffa = [\r\n 1,\r\n]\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := ParseFile(validPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(root, map[string]any{"a": []any{int64(1)}}) {
		t.Fatalf("root = %#v", root)
	}
	if err := os.Remove(validPath); err != nil {
		t.Fatalf("remove parsed file: %v", err)
	}
}

func TestParseFileMissingFileRetainsUnderlyingError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.toml")
	_, err := ParseFile(path)
	parseErr := requireParseError(t, err, path, 0, "open file")
	if !errors.Is(parseErr, os.ErrNotExist) {
		t.Fatalf("error does not wrap os.ErrNotExist: %v", err)
	}
}

func TestParseLimits(t *testing.T) {
	t.Run("nesting boundary", func(t *testing.T) {
		valid := "value = " + strings.Repeat("[", maxNestingDepth) + "0" + strings.Repeat("]", maxNestingDepth)
		mustParse(t, valid)

		invalid := "value = " + strings.Repeat("[", maxNestingDepth+1) + "0" + strings.Repeat("]", maxNestingDepth+1)
		_, err := Parse([]byte(invalid))
		requireParseError(t, err, inputPath, 1, "maximum nesting depth")
	})

	t.Run("key path depth", func(t *testing.T) {
		valid := strings.Repeat("a.", maxKeyPathDepth-1) + "a = 1"
		mustParse(t, valid)

		invalid := strings.Repeat("a.", maxKeyPathDepth) + "a = 1"
		_, err := Parse([]byte(invalid))
		requireParseError(t, err, inputPath, 1, "maximum key path depth")
	})

	t.Run("physical line length", func(t *testing.T) {
		input := "value = \"" + strings.Repeat("x", maxPhysicalLineBytes) + "\"\n"
		_, err := Parse([]byte(input))
		requireParseError(t, err, inputPath, 1, "physical line exceeds maximum length")
	})

	t.Run("logical line length", func(t *testing.T) {
		physical := strings.Repeat("0,", maxPhysicalLineBytes/2)
		input := "value = [\n" + strings.Repeat(physical+"\n", maxLogicalLineBytes/len(physical)+2) + "]\n"
		_, err := Parse([]byte(input))
		requireParseError(t, err, inputPath, 1, "logical line exceeds maximum length")
	})

	t.Run("document length", func(t *testing.T) {
		_, err := Parse([]byte(strings.Repeat(" ", maxDocumentBytes+1)))
		requireParseError(t, err, inputPath, 1, "document exceeds maximum size")
	})
}

func TestParseRejectsInvalidNumbersAndUnsupportedValues(t *testing.T) {
	tests := []string{
		"value = 01",
		"value = 1_",
		"value = _1",
		"value = 1__0",
		"value = .5",
		"value = 1.",
		"value = 1e",
		"value = 0x10",
		"value = 9223372036854775808",
		"value = 1e9999",
		"value = 1979-05-27T07:32:00Z",
		"value = \"\"\"multiline\"\"\"",
	}
	for _, input := range tests {
		t.Run(input, func(t *testing.T) {
			if _, err := Parse([]byte(input)); err == nil {
				t.Fatalf("Parse(%q) succeeded, want error", input)
			}
		})
	}
}

func TestParseRejectsInvalidUTF8AndBareCR(t *testing.T) {
	_, err := Parse([]byte("ok = 1\nbad = \xff\n"))
	requireParseError(t, err, inputPath, 2, "not valid UTF-8")

	_, err = Parse([]byte("ok = 1\rbad = 2\r"))
	requireParseError(t, err, inputPath, 1, "bare carriage return")
}

func TestParseEmptyDocument(t *testing.T) {
	for _, input := range []string{"", " \t\n# comment\n", "\ufeff"} {
		root := mustParse(t, input)
		if root == nil || len(root) != 0 {
			t.Fatalf("Parse(%q) = %#v, want non-nil empty map", input, root)
		}
	}
}

func mustParse(t *testing.T, input string) map[string]any {
	t.Helper()
	root, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse() error: %v", err)
	}
	return root
}

func requireParseError(t *testing.T, err error, path string, line int, message string) *Error {
	t.Helper()
	if err == nil {
		t.Fatal("Parse() succeeded, want error")
	}
	var parseErr *Error
	if !errors.As(err, &parseErr) {
		t.Fatalf("error type = %T, want *Error: %v", err, err)
	}
	if parseErr.Path != path {
		t.Fatalf("error path = %q, want %q", parseErr.Path, path)
	}
	if parseErr.Line != line {
		t.Fatalf("error line = %d, want %d: %v", parseErr.Line, line, err)
	}
	if !strings.Contains(err.Error(), message) {
		t.Fatalf("error = %q, want substring %q", err.Error(), message)
	}
	if !strings.Contains(err.Error(), path+":") {
		t.Fatalf("error %q does not contain path %q", err.Error(), path)
	}
	return parseErr
}
