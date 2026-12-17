//go:build retrievegolden

package qaqd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExportLegacyRetrieveGolden(t *testing.T) {
	path := filepath.Join("..", "..", "tests", "parity", "golden", "retrieve-golden.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, legacyRetrieveGoldenBody(t), 0o644); err != nil {
		t.Fatal(err)
	}
}
