package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateNoSymlinkComponentsAllowsMissingPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "child")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("Lstat missing path error = %v", err)
	}
	if err := validateNoSymlinkComponents(path); err != nil {
		t.Fatalf("validateNoSymlinkComponents() = %v", err)
	}
}
