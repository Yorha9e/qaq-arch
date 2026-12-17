package toml

import (
	"fmt"
	"strings"
)

type nodeKind uint8

const (
	tableNode nodeKind = iota
	arrayOfTablesNode
	valueNode
)

// node keeps definition metadata separate from the decoded values. In
// particular, an array of inline tables and an array of tables have the same
// decoded shape but different table-header semantics.
type node struct {
	kind          nodeKind
	fields        map[string]*node
	elements      []*node
	value         any
	explicit      bool
	headerDefined bool
}

func newTableNode(explicit bool) *node {
	return &node{kind: tableNode, fields: make(map[string]*node), explicit: explicit}
}

func (n *node) toValue() any {
	switch n.kind {
	case tableNode:
		result := make(map[string]any, len(n.fields))
		for key, child := range n.fields {
			result[key] = child.toValue()
		}
		return result
	case arrayOfTablesNode:
		result := make([]any, len(n.elements))
		for index, element := range n.elements {
			result[index] = element.toValue()
		}
		return result
	default:
		return n.value
	}
}

func enterTable(root *node, keyPath []string, arrayOfTables bool) (*node, error) {
	if len(keyPath) == 0 {
		return nil, fmt.Errorf("empty table name")
	}

	current := root
	for index, key := range keyPath {
		last := index == len(keyPath)-1
		existing, exists := current.fields[key]
		partialPath := formatKeyPath(keyPath[:index+1])

		if !last {
			if !exists {
				next := newTableNode(false)
				current.fields[key] = next
				current = next
				continue
			}
			switch existing.kind {
			case tableNode:
				current = existing
			case arrayOfTablesNode:
				if len(existing.elements) == 0 {
					return nil, fmt.Errorf("array-of-tables %q has no element", partialPath)
				}
				// A nested header below an array of tables applies to its most
				// recently appended element.
				current = existing.elements[len(existing.elements)-1]
			default:
				return nil, fmt.Errorf("table %q conflicts with a value", partialPath)
			}
			continue
		}

		if arrayOfTables {
			if !exists {
				existing = &node{kind: arrayOfTablesNode}
				current.fields[key] = existing
			}
			switch existing.kind {
			case arrayOfTablesNode:
				element := newTableNode(true)
				element.headerDefined = true
				existing.elements = append(existing.elements, element)
				return element, nil
			case tableNode:
				return nil, fmt.Errorf("array-of-tables %q conflicts with a table", partialPath)
			default:
				return nil, fmt.Errorf("array-of-tables %q conflicts with a value", partialPath)
			}
		}

		if !exists {
			table := newTableNode(true)
			table.headerDefined = true
			current.fields[key] = table
			return table, nil
		}
		switch existing.kind {
		case tableNode:
			if existing.explicit {
				return nil, fmt.Errorf("duplicate table %q", partialPath)
			}
			existing.explicit = true
			existing.headerDefined = true
			return existing, nil
		case arrayOfTablesNode:
			return nil, fmt.Errorf("table %q conflicts with an array-of-tables", partialPath)
		default:
			return nil, fmt.Errorf("table %q conflicts with a value", partialPath)
		}
	}
	return nil, fmt.Errorf("empty table name")
}

// insertNode implements dotted-key insertion. Tables created by dotted keys
// count as defined, so a later table header cannot redefine them.
func insertNode(table *node, keyPath []string, value *node) error {
	if len(keyPath) == 0 {
		return fmt.Errorf("empty key")
	}

	current := table
	for index, key := range keyPath {
		existing, exists := current.fields[key]
		partialPath := formatKeyPath(keyPath[:index+1])
		if index == len(keyPath)-1 {
			if exists {
				return fmt.Errorf("duplicate key %q", partialPath)
			}
			current.fields[key] = value
			return nil
		}

		if !exists {
			next := newTableNode(true)
			current.fields[key] = next
			current = next
			continue
		}
		if existing.kind != tableNode {
			if existing.kind == arrayOfTablesNode {
				return fmt.Errorf("key %q conflicts with an array-of-tables", partialPath)
			}
			return fmt.Errorf("key %q conflicts with a value", partialPath)
		}
		if existing.headerDefined {
			return fmt.Errorf("key %q conflicts with a table", partialPath)
		}
		current = existing
	}
	return fmt.Errorf("empty key")
}

func parseTableHeader(text, path string, line int) ([]string, bool, error) {
	parser := valueParser{input: text, path: path, line: line}
	arrayOfTables := strings.HasPrefix(text, "[[")
	if arrayOfTables {
		parser.pos = 2
	} else {
		parser.pos = 1
	}

	parser.skipWhitespace()
	if parser.pos >= len(parser.input) || parser.input[parser.pos] == ']' {
		return nil, false, parser.errorf("empty table name")
	}
	keyPath, err := parser.parseKeyPath()
	if err != nil {
		return nil, false, err
	}
	parser.skipWhitespace()

	if arrayOfTables {
		if !parser.consumeString("]]") {
			return nil, false, parser.errorf("expected ']]' after array-of-tables name")
		}
	} else if !parser.consume(']') {
		return nil, false, parser.errorf("expected ']' after table name")
	}
	parser.skipWhitespace()
	if parser.pos != len(parser.input) {
		return nil, false, parser.errorf("unexpected content after table header")
	}
	return keyPath, arrayOfTables, nil
}

func formatKeyPath(keyPath []string) string {
	return strings.Join(keyPath, ".")
}
